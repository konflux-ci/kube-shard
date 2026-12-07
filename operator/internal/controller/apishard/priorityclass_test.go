/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package apishard

import (
	"context"
	"errors"
	"testing"

	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"

	kubeshardv1alpha1 "github.com/konflux-ci/kube-shard/operator/api/v1alpha1"
	"github.com/konflux-ci/kube-shard/operator/internal/resources"
)

// newPriorityClassTestScheme builds a runtime.Scheme containing the types
// needed by APIShard reconciliation unit tests.
func newPriorityClassTestScheme(g Gomega) *runtime.Scheme {
	s := runtime.NewScheme()
	g.Expect(clientgoscheme.AddToScheme(s)).To(Succeed())
	g.Expect(kubeshardv1alpha1.AddToScheme(s)).To(Succeed())
	return s
}

// newFakeAPIShard creates a minimal APIShard test object with the given storage
// type and optional PriorityClassName.
func newFakeAPIShard(name, ns string, storageType kubeshardv1alpha1.StorageType, pcName string) *kubeshardv1alpha1.APIShard {
	return &kubeshardv1alpha1.APIShard{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Generation: 1,
		},
		Spec: kubeshardv1alpha1.APIShardSpec{
			TargetNamespace: ns,
			APIGroups: []kubeshardv1alpha1.APIGroupSpec{
				{Group: "tekton.dev", Versions: []string{"v1"}},
			},
			Storage: kubeshardv1alpha1.StorageSpec{
				Type: storageType,
			},
			NamespaceSync: kubeshardv1alpha1.NamespaceSyncConfig{
				LabelSelector: metav1.LabelSelector{
					MatchLabels: map[string]string{"type": "tenant"},
				},
			},
			PriorityClassName: pcName,
		},
	}
}

// newPriorityClass builds a schedulingv1.PriorityClass test object.
func newPriorityClass(name string, value int32) *schedulingv1.PriorityClass {
	return &schedulingv1.PriorityClass{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Value:      value,
	}
}

// newTrackingClientForTest constructs a tracking.Client backed by the given client.
func newTrackingClientForTest(c client.Client, shard *kubeshardv1alpha1.APIShard) *tracking.Client {
	return tracking.NewClientWithOwnership(c, tracking.OwnershipConfig{
		Owner:             shard,
		OwnerLabelKey:     ownerLabelKey,
		ComponentLabelKey: componentLabelKey,
		Component:         "apishard",
		FieldManager:      fieldManager,
	})
}

// TestReconcile_PriorityClass_Validation verifies pre-reconciliation PriorityClass
// validation for default, custom, missing, API error, and priority-ceiling cases,
// ensuring live workload templates remain untouched on failure and recover when created.
func TestReconcile_PriorityClass_Validation(t *testing.T) {
	ctx := context.Background()

	t.Run("permits built-in default system-cluster-critical", func(t *testing.T) {
		g := NewGomegaWithT(t)
		s := newPriorityClassTestScheme(g)
		shard := newFakeAPIShard("shard-default", "ns-default", kubeshardv1alpha1.StorageTypeSQLite, "")
		c := fake.NewClientBuilder().
			WithScheme(s).
			WithStatusSubresource(&kubeshardv1alpha1.APIShard{}).
			WithObjects(shard, newPriorityClass(resources.DefaultPriorityClassName, resources.MaxAllowedPriorityValue)).
			Build()
		r := &Reconciler{Client: c, Scheme: s}

		g.Expect(r.validatePriorityClass(ctx, shard)).To(Succeed())
	})

	t.Run("permits custom class below and at ceiling", func(t *testing.T) {
		g := NewGomegaWithT(t)
		s := newPriorityClassTestScheme(g)
		shardLow := newFakeAPIShard("shard-low", "ns-low", kubeshardv1alpha1.StorageTypeSQLite, "custom-low")
		shardCeiling := newFakeAPIShard("shard-ceil", "ns-ceil", kubeshardv1alpha1.StorageTypeSQLite, "custom-ceil")
		c := fake.NewClientBuilder().
			WithScheme(s).
			WithObjects(
				newPriorityClass("custom-low", 1000),
				newPriorityClass("custom-ceil", resources.MaxAllowedPriorityValue),
			).
			Build()
		r := &Reconciler{Client: c, Scheme: s}

		g.Expect(r.validatePriorityClass(ctx, shardLow)).To(Succeed())
		g.Expect(r.validatePriorityClass(ctx, shardCeiling)).To(Succeed())
	})

	t.Run("rejects system-node-critical and custom class exceeding ceiling without mutating workloads", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			pcName string
			value  int32
		}{
			{name: "system-node-critical", pcName: "system-node-critical", value: 2000001000},
			{name: "custom-above-ceiling", pcName: "ultra-high", value: resources.MaxAllowedPriorityValue + 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewGomegaWithT(t)
				s := newPriorityClassTestScheme(g)
				shard := newFakeAPIShard("shard-esc", "ns-esc", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, tc.pcName)
				liveSts := resources.BuildPostgreSQLStatefulSet(newFakeAPIShard("shard-esc", "ns-esc", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, "custom-ok"))
				liveKine := resources.BuildKineDeployment(newFakeAPIShard("shard-esc", "ns-esc", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, "custom-ok"))
				liveSec := resources.BuildSecondaryDeployment(newFakeAPIShard("shard-esc", "ns-esc", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, "custom-ok"), []string{"front-proxy"}, []string{"https://kubernetes.default.svc"})

				c := fake.NewClientBuilder().
					WithScheme(s).
					WithStatusSubresource(&kubeshardv1alpha1.APIShard{}).
					WithObjects(shard, newPriorityClass(tc.pcName, tc.value), liveSts, liveKine, liveSec).
					Build()
				r := &Reconciler{Client: c, Scheme: s}

				_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: shard.Name}})
				g.Expect(err).To(HaveOccurred())
				g.Expect(err.Error()).To(ContainSubstring(tc.pcName))
				g.Expect(err.Error()).To(ContainSubstring("exceeds"))

				updatedShard := &kubeshardv1alpha1.APIShard{}
				g.Expect(c.Get(ctx, types.NamespacedName{Name: shard.Name}, updatedShard)).To(Succeed())
				g.Expect(updatedShard.Status.Phase).To(Equal(kubeshardv1alpha1.PhaseError))
				g.Expect(updatedShard.Status.Message).To(ContainSubstring(tc.pcName))
				cond := meta.FindStatusCondition(updatedShard.Status.Conditions, kubeshardv1alpha1.ConditionReconciled)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))

				gotSts := &appsv1.StatefulSet{}
				g.Expect(c.Get(ctx, types.NamespacedName{Name: liveSts.Name, Namespace: liveSts.Namespace}, gotSts)).To(Succeed())
				g.Expect(gotSts.Spec.Template.Spec.PriorityClassName).To(Equal("custom-ok"))

				gotKine := &appsv1.Deployment{}
				g.Expect(c.Get(ctx, types.NamespacedName{Name: liveKine.Name, Namespace: liveKine.Namespace}, gotKine)).To(Succeed())
				g.Expect(gotKine.Spec.Template.Spec.PriorityClassName).To(Equal("custom-ok"))

				gotSec := &appsv1.Deployment{}
				g.Expect(c.Get(ctx, types.NamespacedName{Name: liveSec.Name, Namespace: liveSec.Namespace}, gotSec)).To(Succeed())
				g.Expect(gotSec.Spec.Template.Spec.PriorityClassName).To(Equal("custom-ok"))
			})
		}
	})

	t.Run("rejects missing custom class, preserves live workloads, and recovers once created", func(t *testing.T) {
		g := NewGomegaWithT(t)
		s := newPriorityClassTestScheme(g)
		shard := newFakeAPIShard("shard-missing", "ns-missing", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, "missing-class")
		shard.Spec.Storage.InCluster = &kubeshardv1alpha1.InClusterStorage{
			Persistence: &kubeshardv1alpha1.PersistenceSpec{
				Size: resource.MustParse("10Gi"),
			},
		}
		liveShard := newFakeAPIShard("shard-missing", "ns-missing", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, "existing-class")
		liveShard.Spec.Storage.InCluster = shard.Spec.Storage.InCluster
		liveSts := resources.BuildPostgreSQLStatefulSet(liveShard)
		liveKine := resources.BuildKineDeployment(liveShard)

		c := fake.NewClientBuilder().
			WithScheme(s).
			WithStatusSubresource(&kubeshardv1alpha1.APIShard{}).
			WithObjects(shard, liveSts, liveKine).
			Build()
		r := &Reconciler{Client: c, Scheme: s}

		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: shard.Name}})
		g.Expect(err).To(HaveOccurred())
		g.Expect(err.Error()).To(ContainSubstring("missing-class"))
		g.Expect(err.Error()).To(ContainSubstring("not found"))

		updatedShard := &kubeshardv1alpha1.APIShard{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: shard.Name}, updatedShard)).To(Succeed())
		g.Expect(updatedShard.Status.Phase).To(Equal(kubeshardv1alpha1.PhaseError))
		g.Expect(updatedShard.Status.Message).To(ContainSubstring("missing-class"))

		gotSts := &appsv1.StatefulSet{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: liveSts.Name, Namespace: liveSts.Namespace}, gotSts)).To(Succeed())
		g.Expect(gotSts.Spec.Template.Spec.PriorityClassName).To(Equal("existing-class"))

		gotKine := &appsv1.Deployment{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: liveKine.Name, Namespace: liveKine.Namespace}, gotKine)).To(Succeed())
		g.Expect(gotKine.Spec.Template.Spec.PriorityClassName).To(Equal("existing-class"))

		// Creating the missing PriorityClass triggers priorityClassMapper and unblocks validation + storage reconcile.
		missingPC := newPriorityClass("missing-class", 5000)
		g.Expect(c.Create(ctx, missingPC)).To(Succeed())

		reqs := priorityClassMapper(c)(ctx, missingPC)
		g.Expect(reqs).To(ConsistOf(reconcile.Request{NamespacedName: types.NamespacedName{Name: shard.Name}}))

		g.Expect(r.validatePriorityClass(ctx, shard)).To(Succeed())
		tc := newTrackingClientForTest(c, shard)
		g.Expect(r.reconcileStorage(ctx, tc, shard)).To(Succeed())

		g.Expect(c.Get(ctx, types.NamespacedName{Name: liveSts.Name, Namespace: liveSts.Namespace}, gotSts)).To(Succeed())
		g.Expect(gotSts.Spec.Template.Spec.PriorityClassName).To(Equal("missing-class"))
		g.Expect(c.Get(ctx, types.NamespacedName{Name: liveKine.Name, Namespace: liveKine.Namespace}, gotKine)).To(Succeed())
		g.Expect(gotKine.Spec.Template.Spec.PriorityClassName).To(Equal("missing-class"))
	})

	t.Run("handles Kubernetes API retrieval errors without mutating workloads", func(t *testing.T) {
		g := NewGomegaWithT(t)
		s := newPriorityClassTestScheme(g)
		shard := newFakeAPIShard("shard-apierr", "ns-apierr", kubeshardv1alpha1.StorageTypeSQLite, "custom-err")
		liveKine := resources.BuildKineDeployment(newFakeAPIShard("shard-apierr", "ns-apierr", kubeshardv1alpha1.StorageTypeSQLite, "existing-ok"))

		c := fake.NewClientBuilder().
			WithScheme(s).
			WithStatusSubresource(&kubeshardv1alpha1.APIShard{}).
			WithObjects(shard, liveKine).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*schedulingv1.PriorityClass); ok {
						return apierrors.NewForbidden(schema.GroupResource{Group: "scheduling.k8s.io", Resource: "priorityclasses"}, key.Name, errors.New("rbac denied"))
					}
					return cl.Get(ctx, key, obj, opts...)
				},
			}).
			Build()
		r := &Reconciler{Client: c, Scheme: s}

		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: shard.Name}})
		g.Expect(err).To(HaveOccurred())
		g.Expect(err.Error()).To(ContainSubstring("custom-err"))
		g.Expect(apierrors.IsForbidden(err)).To(BeTrue())

		gotKine := &appsv1.Deployment{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: liveKine.Name, Namespace: liveKine.Namespace}, gotKine)).To(Succeed())
		g.Expect(gotKine.Spec.Template.Spec.PriorityClassName).To(Equal("existing-ok"))
	})
}

// TestReconcile_PriorityClass_UpgradeSafety verifies that newly created pod-local
// workloads receive the default PriorityClass, existing pod-local workloads retain
// their live PriorityClass across upgrades, and persistent PostgreSQL workloads
// safely update their PriorityClass.
func TestReconcile_PriorityClass_UpgradeSafety(t *testing.T) {
	ctx := context.Background()

	t.Run("newly created SQLite and nonpersistent PostgreSQL receive default", func(t *testing.T) {
		g := NewGomegaWithT(t)
		s := newPriorityClassTestScheme(g)

		sqliteShard := newFakeAPIShard("new-sqlite", "ns-new-sqlite", kubeshardv1alpha1.StorageTypeSQLite, "")
		pgShard := newFakeAPIShard("new-pg", "ns-new-pg", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, "")
		pgShard.Spec.Storage.InCluster = &kubeshardv1alpha1.InClusterStorage{}

		c := fake.NewClientBuilder().
			WithScheme(s).
			WithStatusSubresource(&kubeshardv1alpha1.APIShard{}).
			WithObjects(sqliteShard, pgShard).
			Build()
		r := &Reconciler{Client: c, Scheme: s}

		g.Expect(r.reconcileKine(ctx, newTrackingClientForTest(c, sqliteShard), sqliteShard)).To(Succeed())
		kineDeploy := &appsv1.Deployment{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: resources.KineDeploymentName(sqliteShard), Namespace: sqliteShard.Spec.TargetNamespace}, kineDeploy)).To(Succeed())
		g.Expect(kineDeploy.Spec.Template.Spec.PriorityClassName).To(Equal(resources.DefaultPriorityClassName))

		g.Expect(r.reconcileInClusterPostgreSQL(ctx, newTrackingClientForTest(c, pgShard), pgShard)).To(Succeed())
		pgSts := &appsv1.StatefulSet{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: resources.PostgreSQLStatefulSetName(pgShard), Namespace: pgShard.Spec.TargetNamespace}, pgSts)).To(Succeed())
		g.Expect(pgSts.Spec.Template.Spec.PriorityClassName).To(Equal(resources.DefaultPriorityClassName))
	})

	t.Run("existing SQLite retains live empty or custom priority on upgrade and is idempotent", func(t *testing.T) {
		for _, livePC := range []string{"", "legacy-sqlite-pc"} {
			g := NewGomegaWithT(t)
			s := newPriorityClassTestScheme(g)

			preUpgrade := resources.BuildKineDeployment(newFakeAPIShard("upg-sqlite", "ns-upg-sqlite", kubeshardv1alpha1.StorageTypeSQLite, ""))
			preUpgrade.Spec.Template.Spec.PriorityClassName = livePC

			upgradedShard := newFakeAPIShard("upg-sqlite", "ns-upg-sqlite", kubeshardv1alpha1.StorageTypeSQLite, resources.DefaultPriorityClassName)
			c := fake.NewClientBuilder().
				WithScheme(s).
				WithStatusSubresource(&kubeshardv1alpha1.APIShard{}).
				WithObjects(upgradedShard, preUpgrade).
				Build()
			r := &Reconciler{Client: c, Scheme: s}
			tc := newTrackingClientForTest(c, upgradedShard)

			g.Expect(r.reconcileKine(ctx, tc, upgradedShard)).To(Succeed())
			got := &appsv1.Deployment{}
			g.Expect(c.Get(ctx, types.NamespacedName{Name: preUpgrade.Name, Namespace: preUpgrade.Namespace}, got)).To(Succeed())
			g.Expect(got.Spec.Template.Spec.PriorityClassName).To(Equal(livePC))
			templateAfterFirst := got.Spec.Template.DeepCopy()

			// Repeated reconciliation must be idempotent without PodTemplateSpec changes.
			g.Expect(r.reconcileKine(ctx, tc, upgradedShard)).To(Succeed())
			g.Expect(c.Get(ctx, types.NamespacedName{Name: preUpgrade.Name, Namespace: preUpgrade.Namespace}, got)).To(Succeed())
			g.Expect(got.Spec.Template.Spec.PriorityClassName).To(Equal(livePC))
			g.Expect(&got.Spec.Template).To(BeEquivalentTo(templateAfterFirst))
		}
	})

	t.Run("existing nonpersistent PostgreSQL retains live priority even if desired spec requests persistence", func(t *testing.T) {
		g := NewGomegaWithT(t)
		s := newPriorityClassTestScheme(g)

		preUpgradeShard := newFakeAPIShard("upg-pg-local", "ns-upg-pg-local", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, "")
		preUpgradeShard.Spec.Storage.InCluster = &kubeshardv1alpha1.InClusterStorage{}
		preUpgradeSts := resources.BuildPostgreSQLStatefulSet(preUpgradeShard)
		preUpgradeSts.Spec.Template.Spec.PriorityClassName = ""

		// Desired spec requests Persistence and system-cluster-critical, but live StatefulSet uses emptyDir.
		desiredShard := newFakeAPIShard("upg-pg-local", "ns-upg-pg-local", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, resources.DefaultPriorityClassName)
		desiredShard.Spec.Storage.InCluster = &kubeshardv1alpha1.InClusterStorage{
			Persistence: &kubeshardv1alpha1.PersistenceSpec{
				Size: resource.MustParse("10Gi"),
			},
		}

		c := fake.NewClientBuilder().
			WithScheme(s).
			WithStatusSubresource(&kubeshardv1alpha1.APIShard{}).
			WithObjects(desiredShard, preUpgradeSts).
			Build()
		r := &Reconciler{Client: c, Scheme: s}
		tc := newTrackingClientForTest(c, desiredShard)

		g.Expect(r.reconcileInClusterPostgreSQL(ctx, tc, desiredShard)).To(Succeed())

		got := &appsv1.StatefulSet{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: preUpgradeSts.Name, Namespace: preUpgradeSts.Namespace}, got)).To(Succeed())
		g.Expect(got.Spec.Template.Spec.PriorityClassName).To(Equal(""))
		g.Expect(resources.IsStatefulSetPodLocalStorage(got)).To(BeTrue())
	})

	t.Run("existing persistent PostgreSQL safely updates PriorityClass", func(t *testing.T) {
		g := NewGomegaWithT(t)
		s := newPriorityClassTestScheme(g)

		preUpgradeShard := newFakeAPIShard("upg-pg-pvc", "ns-upg-pg-pvc", kubeshardv1alpha1.StorageTypeInClusterPostgreSQL, "")
		preUpgradeShard.Spec.Storage.InCluster = &kubeshardv1alpha1.InClusterStorage{
			Persistence: &kubeshardv1alpha1.PersistenceSpec{
				Size: resource.MustParse("20Gi"),
			},
		}
		preUpgradeSts := resources.BuildPostgreSQLStatefulSet(preUpgradeShard)
		preUpgradeSts.Spec.Template.Spec.PriorityClassName = ""

		desiredShard := preUpgradeShard.DeepCopy()
		desiredShard.Spec.PriorityClassName = resources.DefaultPriorityClassName

		c := fake.NewClientBuilder().
			WithScheme(s).
			WithStatusSubresource(&kubeshardv1alpha1.APIShard{}).
			WithObjects(desiredShard, preUpgradeSts).
			Build()
		r := &Reconciler{Client: c, Scheme: s}
		tc := newTrackingClientForTest(c, desiredShard)

		g.Expect(r.reconcileInClusterPostgreSQL(ctx, tc, desiredShard)).To(Succeed())

		got := &appsv1.StatefulSet{}
		g.Expect(c.Get(ctx, types.NamespacedName{Name: preUpgradeSts.Name, Namespace: preUpgradeSts.Namespace}, got)).To(Succeed())
		g.Expect(got.Spec.Template.Spec.PriorityClassName).To(Equal(resources.DefaultPriorityClassName))
	})
}
