// Package hubruntime manages the hub process, not the fleet or its static RBAC.
package hubruntime

import (
	"context"
	"fmt"
	"time"

	configv1 "github.com/openshift/api/config/v1"
	hubv1 "github.com/openshift/lightspeed-hub/api/v1alpha1"
	"github.com/openshift/lightspeed-operator/internal/controller/utils"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
)

const (
	finalizer   = "ols.openshift.io/hub-controller-cleanup"
	managerName = "lightspeed-hub-controller-manager"
	caName      = "lightspeed-hub-proxy-ca"
	ownerUID    = "ols.openshift.io/hubconfig-uid"
)

type Reconciler struct {
	client.Client
	Namespace, HubImage, AdapterImage string
}

// +kubebuilder:rbac:groups=hub.openshift.io,resources=hubconfigs,verbs=get;list;watch
// +kubebuilder:rbac:groups=hub.openshift.io,resources=hubconfigs,resourceNames=cluster,verbs=patch
// +kubebuilder:rbac:groups=hub.openshift.io,resources=hubconfigs/status,resourceNames=cluster,verbs=patch
// +kubebuilder:rbac:groups=hub.openshift.io,resources=hubconfigs/finalizers,resourceNames=cluster,verbs=update

func (r *Reconciler) SetupWithManager(m ctrl.Manager) error {
	enqueue := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		switch o.(type) {
		case *configv1.ClusterVersion:
			if o.GetName() != "version" {
				return nil
			}
		case *corev1.ConfigMap:
			if o.GetNamespace() != r.Namespace || o.GetName() != caName {
				return nil
			}
		case *appsv1.Deployment:
			if o.GetNamespace() != r.Namespace || o.GetName() != managerName {
				return nil
			}
		}
		return []ctrl.Request{{NamespacedName: types.NamespacedName{Name: "cluster"}}}
	})
	return ctrl.NewControllerManagedBy(m).Named("hub-runtime").For(&hubv1.HubConfig{}).Watches(&configv1.ClusterVersion{}, enqueue).Watches(&corev1.ConfigMap{}, enqueue).Watches(&appsv1.Deployment{}, enqueue).Complete(r)
}

func lockedPatch(o client.Object) client.Patch {
	return client.MergeFromWithOptions(o, client.MergeFromWithOptimisticLock{})
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var hc hubv1.HubConfig
	if req.Name != "cluster" {
		return ctrl.Result{}, nil
	}
	if err := r.Get(ctx, req.NamespacedName, &hc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	terminating := !hc.DeletionTimestamp.IsZero()
	if terminating {
		if !controllerutil.ContainsFinalizer(&hc, finalizer) {
			return ctrl.Result{}, nil
		}
		if hc.HasCurrentShutdownCompletion() {
			return r.finish(ctx, &hc)
		}
	} else {
		v, err := utils.ReadAgenticVersion(r.Client, ctx)
		if err != nil {
			return ctrl.Result{}, err
		}
		switch v.State {
		case utils.AgenticGateDisabled:
			return ctrl.Result{}, r.availability(ctx, &hc, false, "UnsupportedOCPVersion", "Hub requires a completed OpenShift 5.0 or newer release")
		case utils.AgenticGateUnknown:
			return ctrl.Result{RequeueAfter: time.Minute}, nil
		}
		if !controllerutil.ContainsFinalizer(&hc, finalizer) {
			base := hc.DeepCopy()
			controllerutil.AddFinalizer(&hc, finalizer)
			return ctrl.Result{}, r.Patch(ctx, &hc, lockedPatch(base))
		}
	}
	dep, err := r.ensure(ctx, &hc)
	if err != nil {
		if statusErr := r.availability(ctx, &hc, false, "RuntimeError", err.Error()); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
		return ctrl.Result{}, err
	}
	ready := dep.Generation == dep.Status.ObservedGeneration && dep.Status.UpdatedReplicas == 1 && dep.Status.AvailableReplicas == 1 && dep.Status.Replicas == 1
	if ready {
		return ctrl.Result{}, r.availability(ctx, &hc, true, "Available", "Current hub controller rollout is available")
	}
	return ctrl.Result{}, r.availability(ctx, &hc, false, "Starting", "Waiting for the current hub controller rollout")
}

func (r *Reconciler) availability(ctx context.Context, h *hubv1.HubConfig, available bool, reason, msg string) error {
	base := h.DeepCopy()
	status := metav1.ConditionFalse
	if available {
		status = metav1.ConditionTrue
	}
	if !meta.SetStatusCondition(&h.Status.Conditions, metav1.Condition{Type: hubv1.ConditionControllerAvailable, Status: status, Reason: reason, Message: msg, ObservedGeneration: h.Generation}) {
		return nil
	}
	return r.Status().Patch(ctx, h, lockedPatch(base))
}

func (r *Reconciler) finish(ctx context.Context, h *hubv1.HubConfig) (ctrl.Result, error) {
	for _, o := range []client.Object{&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: managerName}}, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: caName}}} {
		err := r.Get(ctx, client.ObjectKey{Name: o.GetName(), Namespace: r.Namespace}, o)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return ctrl.Result{}, err
		}
		if err = owned(o, h); err != nil {
			return ctrl.Result{}, err
		}
		uid := o.GetUID()
		rv := o.GetResourceVersion()
		if o.GetDeletionTimestamp() == nil {
			err = r.Delete(ctx, o, client.Preconditions{UID: &uid, ResourceVersion: &rv}, client.PropagationPolicy(metav1.DeletePropagationForeground))
			if client.IgnoreNotFound(err) != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	base := h.DeepCopy()
	controllerutil.RemoveFinalizer(h, finalizer)
	return ctrl.Result{}, r.Patch(ctx, h, lockedPatch(base))
}
func owned(o client.Object, h *hubv1.HubConfig) error {
	if h.UID == "" || o.GetAnnotations()[ownerUID] != string(h.UID) {
		return fmt.Errorf("%s/%s is not owned by HubConfig UID %s", o.GetNamespace(), o.GetName(), h.UID)
	}
	return nil
}
