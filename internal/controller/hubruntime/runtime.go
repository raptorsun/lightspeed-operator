package hubruntime

import (
	"context"
	"encoding/json"
	"fmt"

	hubv1 "github.com/openshift/lightspeed-hub/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const injection = "service.beta.openshift.io/inject-cabundle"
const fieldManager = "lightspeed-hub-runtime"

func (r *Reconciler) ensure(ctx context.Context, h *hubv1.HubConfig) (*appsv1.Deployment, error) {
	if r.HubImage == "" || r.AdapterImage == "" {
		return nil, fmt.Errorf("hub and adapter images must both be configured")
	}
	cm := &corev1.ConfigMap{}
	err := r.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: caName}, cm)
	switch {
	case apierrors.IsNotFound(err):
		cm.ObjectMeta = metav1.ObjectMeta{Name: caName, Namespace: r.Namespace, Annotations: map[string]string{ownerUID: string(h.UID), injection: "true"}}
		err = r.Create(ctx, cm)
	case err == nil:
		if err = owned(cm, h); err != nil {
			return nil, err
		}
		if cm.Annotations[injection] != "true" {
			base := cm.DeepCopy()
			cm.Annotations[injection] = "true"
			err = r.Patch(ctx, cm, lockedPatch(base))
		}
	}
	if err != nil {
		return nil, err
	}
	desired := r.deployment(h)
	var existing appsv1.Deployment
	err = r.Get(ctx, client.ObjectKeyFromObject(desired), &existing)
	if apierrors.IsNotFound(err) {
		return desired, r.Create(ctx, desired, client.FieldOwner(fieldManager))
	}
	if err != nil {
		return nil, err
	}
	if err = owned(&existing, h); err != nil {
		return nil, err
	}
	// Apply only runtime-owned fields. The resourceVersion prevents adopting a racing replacement.
	desired.ResourceVersion = existing.ResourceVersion
	payload, err := json.Marshal(map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": desired.ObjectMeta, "spec": desired.Spec})
	if err != nil {
		return nil, err
	}
	err = r.Patch(ctx, &existing, client.RawPatch(types.ApplyPatchType, payload), client.FieldOwner(fieldManager), client.ForceOwnership)
	return &existing, err
}
func (r *Reconciler) deployment(h *hubv1.HubConfig) *appsv1.Deployment {
	labels := map[string]string{"control-plane": "hub-controller-manager", "app.kubernetes.io/name": "lightspeed-hub"}
	probe := func(path string, delay, period int32) *corev1.Probe {
		return &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: intstr.FromInt(8081)}}, InitialDelaySeconds: delay, PeriodSeconds: period}
	}
	container := corev1.Container{
		Name: "manager", Image: r.HubImage, Command: []string{"/manager"},
		Args: []string{
			"--leader-elect", "--health-probe-bind-address=:8081",
			"--namespace=" + r.Namespace, "--alerts-adapter-image=" + r.AdapterImage,
		},
		Ports:          []corev1.ContainerPort{{Name: "health", ContainerPort: 8081, Protocol: corev1.ProtocolTCP}},
		ReadinessProbe: probe("/readyz", 5, 10), LivenessProbe: probe("/healthz", 15, 20),
		SecurityContext: &corev1.SecurityContext{
			ReadOnlyRootFilesystem: ptr.To(true), AllowPrivilegeEscalation: ptr.To(false),
			Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
		},
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: r.Namespace, Name: managerName, Labels: labels, Annotations: map[string]string{ownerUID: string(h.UID)}},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To(int32(1)), Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					ServiceAccountName: managerName, TerminationGracePeriodSeconds: ptr.To(int64(10)),
					SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: ptr.To(true), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
					Containers:      []corev1.Container{container},
				},
			},
		},
	}
}
