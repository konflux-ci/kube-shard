package resources

import (
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestBuildSecondaryAffinity_SingleReplica_NoColocate(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.Secondary.Replicas = 1
	shard.Spec.ColocateComponents = ptr.To(false)

	affinity := BuildSecondaryAffinity(shard)

	g.Expect(affinity).To(BeNil())
}

func TestBuildSecondaryAffinity_MultiReplica_AntiAffinity(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.Secondary.Replicas = 3
	shard.Spec.ColocateComponents = ptr.To(false)

	affinity := BuildSecondaryAffinity(shard)

	g.Expect(affinity).ToNot(BeNil())
	g.Expect(affinity.PodAntiAffinity).ToNot(BeNil())
	prefs := affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution
	g.Expect(prefs).To(HaveLen(1))
	g.Expect(prefs[0].Weight).To(Equal(int32(100)))
	g.Expect(prefs[0].PodAffinityTerm.TopologyKey).To(Equal("kubernetes.io/hostname"))
	labels := prefs[0].PodAffinityTerm.LabelSelector.MatchLabels
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/component", "apiserver"))
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/instance", "test-shard"))
	g.Expect(affinity.PodAffinity).To(BeNil())
}

func TestBuildSecondaryAffinity_MultiReplica_WithColocate(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.Secondary.Replicas = 3
	shard.Spec.ColocateComponents = ptr.To(true)

	affinity := BuildSecondaryAffinity(shard)

	g.Expect(affinity).ToNot(BeNil())
	g.Expect(affinity.PodAntiAffinity).ToNot(BeNil())
	g.Expect(affinity.PodAffinity).ToNot(BeNil())
	prefs := affinity.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution
	g.Expect(prefs).To(HaveLen(1))
	g.Expect(prefs[0].Weight).To(Equal(int32(80)))
	labels := prefs[0].PodAffinityTerm.LabelSelector.MatchLabels
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/component", "storage"))
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/instance", "test-shard"))
}

func TestBuildSecondaryAffinity_ColocateDefault_NilMeansTrue(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.Secondary.Replicas = 3
	shard.Spec.ColocateComponents = nil

	affinity := BuildSecondaryAffinity(shard)

	g.Expect(affinity).ToNot(BeNil())
	g.Expect(affinity.PodAffinity).ToNot(BeNil())
}

func TestBuildSecondaryAffinity_SingleReplica_WithColocate(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.Secondary.Replicas = 1
	shard.Spec.ColocateComponents = ptr.To(true)

	affinity := BuildSecondaryAffinity(shard)

	g.Expect(affinity).ToNot(BeNil())
	g.Expect(affinity.PodAntiAffinity).To(BeNil())
	g.Expect(affinity.PodAffinity).ToNot(BeNil())
}

func TestBuildKineAffinity_SingleReplica(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.Kine.Replicas = 1

	affinity := BuildKineAffinity(shard)

	g.Expect(affinity).To(BeNil())
}

func TestBuildKineAffinity_MultiReplica(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.Kine.Replicas = 3

	affinity := BuildKineAffinity(shard)

	g.Expect(affinity).ToNot(BeNil())
	g.Expect(affinity.PodAntiAffinity).ToNot(BeNil())
	prefs := affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution
	g.Expect(prefs).To(HaveLen(1))
	labels := prefs[0].PodAffinityTerm.LabelSelector.MatchLabels
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/component", "storage"))
	g.Expect(labels).To(HaveKeyWithValue("app.kubernetes.io/instance", "test-shard"))
	g.Expect(affinity.PodAffinity).To(BeNil())
}

// TestPriorityClassName_DefaultWhenEmpty verifies that PriorityClassName falls back
// to DefaultPriorityClassName when the APIShard spec field is empty.
func TestPriorityClassName_DefaultWhenEmpty(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.PriorityClassName = ""

	g.Expect(PriorityClassName(shard)).To(Equal(DefaultPriorityClassName))
}

// TestPriorityClassName_Custom verifies that PriorityClassName returns the
// custom PriorityClass configured on the APIShard spec.
func TestPriorityClassName_Custom(t *testing.T) {
	g := NewGomegaWithT(t)
	shard := newTestShard()
	shard.Spec.PriorityClassName = "high-priority"

	g.Expect(PriorityClassName(shard)).To(Equal("high-priority"))
}

// TestValidatePriorityClass verifies that ValidatePriorityClass permits classes
// up to MaxAllowedPriorityValue and rejects classes exceeding the ceiling.
func TestValidatePriorityClass(t *testing.T) {
	g := NewGomegaWithT(t)

	g.Expect(ValidatePriorityClass(&schedulingv1.PriorityClass{
		ObjectMeta: metav1.ObjectMeta{Name: DefaultPriorityClassName},
		Value:      MaxAllowedPriorityValue,
	})).To(Succeed())

	g.Expect(ValidatePriorityClass(&schedulingv1.PriorityClass{
		ObjectMeta: metav1.ObjectMeta{Name: "custom-low"},
		Value:      1000,
	})).To(Succeed())

	err := ValidatePriorityClass(&schedulingv1.PriorityClass{
		ObjectMeta: metav1.ObjectMeta{Name: "system-node-critical"},
		Value:      2000001000,
	})
	g.Expect(err).To(HaveOccurred())
	g.Expect(err.Error()).To(ContainSubstring("system-node-critical"))
	g.Expect(err.Error()).To(ContainSubstring("exceeds"))
}

// TestHasPodLocalDataVolume verifies detection of emptyDir volumes named "data".
func TestHasPodLocalDataVolume(t *testing.T) {
	g := NewGomegaWithT(t)

	g.Expect(HasPodLocalDataVolume(corev1.PodSpec{
		Volumes: []corev1.Volume{
			{Name: dataVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		},
	})).To(BeTrue())

	g.Expect(HasPodLocalDataVolume(corev1.PodSpec{
		Volumes: []corev1.Volume{
			{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		},
	})).To(BeFalse())
}
