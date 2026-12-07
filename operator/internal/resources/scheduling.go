package resources

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kubeshardv1alpha1 "github.com/konflux-ci/kube-shard/operator/api/v1alpha1"
)

const (
	LabelName      = "app.kubernetes.io/name"
	LabelInstance  = "app.kubernetes.io/instance"
	LabelManagedBy = "app.kubernetes.io/managed-by"
	LabelComponent = "app.kubernetes.io/component"

	ManagedByValue      = "kube-shard-operator"
	ComponentAPIServer  = "apiserver"
	ComponentStorage    = "storage"
	ComponentDatabase   = "database"
	ComponentMonitoring = "monitoring"

	NameKine          = "kine"
	NameAPIServer     = "kube-apiserver"
	NameOTelCollector = "otel-collector"

	CACertKey = "ca.crt"

	// DefaultPriorityClassName is the default PriorityClass assigned to managed pods
	// to prevent them from being preempted under resource pressure.
	DefaultPriorityClassName = kubeshardv1alpha1.DefaultPriorityClassName

	// MaxAllowedPriorityValue is the maximum PriorityClass numeric value an
	// APIShard may select, matching Kubernetes' built-in system-cluster-critical
	// priority (2000000000). This prevents APIShard editors from escalating to
	// higher-priority system classes such as system-node-critical (2000001000).
	MaxAllowedPriorityValue int32 = 2000000000

	// LabelOTelConfig is used by the hashedconfigmap utility to track OTel Collector ConfigMaps.
	LabelOTelConfig = "kube-shard.konflux-ci.dev/otel-config"
)

// PriorityClassName returns the effective PriorityClass name for managed pods
// in the given shard. It defaults to DefaultPriorityClassName ("system-cluster-critical")
// if PriorityClassName is omitted or empty.
func PriorityClassName(shard *kubeshardv1alpha1.APIShard) string {
	if shard.Spec.PriorityClassName != "" {
		return shard.Spec.PriorityClassName
	}
	return DefaultPriorityClassName
}

// ValidatePriorityClass verifies that the resolved PriorityClass does not
// exceed MaxAllowedPriorityValue.
func ValidatePriorityClass(pc *schedulingv1.PriorityClass) error {
	if pc == nil {
		return fmt.Errorf("priorityClass must not be nil")
	}
	if pc.Value > MaxAllowedPriorityValue {
		return fmt.Errorf(
			"priorityClass %q has priority %d, which exceeds the maximum allowed priority %d (%s)",
			pc.Name, pc.Value, MaxAllowedPriorityValue, DefaultPriorityClassName,
		)
	}
	return nil
}

// HasPodLocalDataVolume reports whether the given PodSpec uses a pod-local
// emptyDir volume for its "data" volume.
func HasPodLocalDataVolume(podSpec corev1.PodSpec) bool {
	for i := range podSpec.Volumes {
		if podSpec.Volumes[i].Name == dataVolumeName && podSpec.Volumes[i].EmptyDir != nil {
			return true
		}
	}
	return false
}

// isColocateEnabled returns true if component colocation is enabled for the shard.
// Colocation is enabled by default when ColocateComponents is nil.
func isColocateEnabled(shard *kubeshardv1alpha1.APIShard) bool {
	return shard.Spec.ColocateComponents == nil || *shard.Spec.ColocateComponents
}

// BuildSecondaryAffinity returns the pod affinity/anti-affinity rules for the
// secondary apiserver deployment. It spreads replicas across nodes and optionally
// colocates them with the storage (Kine) pods. Returns nil if no rules apply.
func BuildSecondaryAffinity(shard *kubeshardv1alpha1.APIShard) *corev1.Affinity {
	replicas := shard.Spec.Secondary.Replicas
	if replicas == 0 {
		replicas = 1
	}
	colocate := isColocateEnabled(shard)

	if replicas <= 1 && !colocate {
		return nil
	}

	affinity := &corev1.Affinity{}

	if replicas > 1 {
		affinity.PodAntiAffinity = &corev1.PodAntiAffinity{
			PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
				{
					Weight: 100,
					PodAffinityTerm: corev1.PodAffinityTerm{
						LabelSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{
								LabelInstance:  shard.Name,
								LabelComponent: ComponentAPIServer,
							},
						},
						TopologyKey: "kubernetes.io/hostname",
					},
				},
			},
		}
	}

	if colocate {
		affinity.PodAffinity = &corev1.PodAffinity{
			PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
				{
					Weight: 80,
					PodAffinityTerm: corev1.PodAffinityTerm{
						LabelSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{
								LabelInstance:  shard.Name,
								LabelComponent: ComponentStorage,
							},
						},
						TopologyKey: "kubernetes.io/hostname",
					},
				},
			},
		}
	}

	return affinity
}

// BuildKineAffinity returns the pod anti-affinity rules for the Kine deployment
// to spread replicas across different nodes. Returns nil for single-replica deployments.
func BuildKineAffinity(shard *kubeshardv1alpha1.APIShard) *corev1.Affinity {
	replicas := shard.Spec.Kine.Replicas
	if replicas == 0 {
		replicas = 1
	}

	if replicas <= 1 {
		return nil
	}

	return &corev1.Affinity{
		PodAntiAffinity: &corev1.PodAntiAffinity{
			PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
				{
					Weight: 100,
					PodAffinityTerm: corev1.PodAffinityTerm{
						LabelSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{
								LabelInstance:  shard.Name,
								LabelComponent: ComponentStorage,
							},
						},
						TopologyKey: "kubernetes.io/hostname",
					},
				},
			},
		},
	}
}
