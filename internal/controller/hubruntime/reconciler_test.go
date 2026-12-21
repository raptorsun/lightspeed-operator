package hubruntime

import (
	"context"
	"testing"
	"time"

	"github.com/onsi/gomega"
	configv1 "github.com/openshift/api/config/v1"
	hubv1 "github.com/openshift/lightspeed-hub/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// Use a real API server for status concurrency, finalizers, Deployment defaults and apply.
// ClusterVersion is an independent read-only input; no OpenShift controllers run in envtest.
type versionClient struct {
	client.Client
	versions client.Reader
}

func (c versionClient) Get(ctx context.Context, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	if _, ok := o.(*configv1.ClusterVersion); ok {
		return c.versions.Get(ctx, k, o, opts...)
	}
	return c.Client.Get(ctx, k, o, opts...)
}
func TestProtectedRuntime(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	env := envtest.Environment{CRDDirectoryPaths: []string{"../../../config/hub/crd/bases", "../../../.testcrds/openshift-config-clusterversion-crd.yaml"}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	g.Expect(err).NotTo(gomega.HaveOccurred())
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	s := runtime.NewScheme()
	g.Expect(clientgoscheme.AddToScheme(s)).To(gomega.Succeed())
	g.Expect(hubv1.AddToScheme(s)).To(gomega.Succeed())
	g.Expect(configv1.AddToScheme(s)).To(gomega.Succeed())
	c, err := client.New(cfg, client.Options{Scheme: s})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	ns := "default"
	key := client.ObjectKey{Name: "cluster"}
	r := &Reconciler{Namespace: ns, HubImage: "registry.redhat.io/openshift-lightspeed/lightspeed-hub-rhel9-operator@sha256:336debb4c15e36f98db2fbcf106bd59fcc496f8a78d99b6e6245c0306b3559da", AdapterImage: "test/adapter:1"}
	version := func(v string) {
		cv := &configv1.ClusterVersion{ObjectMeta: metav1.ObjectMeta{Name: "version"}}
		cv.Status.Desired.Version = v
		if v != "" {
			cv.Status.History = []configv1.UpdateHistory{{State: configv1.CompletedUpdate, Version: v}}
		}
		r.Client = versionClient{c, fake.NewClientBuilder().WithScheme(s).WithObjects(cv).Build()}
	}
	reconcile := func() {
		t.Helper()
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		g.Expect(err).NotTo(gomega.HaveOccurred())
	}
	hc := func() *hubv1.HubConfig {
		t.Helper()
		var h hubv1.HubConfig
		g.Expect(c.Get(ctx, key, &h)).To(gomega.Succeed())
		return &h
	}
	depKey := client.ObjectKey{Namespace: ns, Name: managerName}
	cmKey := client.ObjectKey{Namespace: ns, Name: caName}
	var dep appsv1.Deployment
	var cm corev1.ConfigMap
	version("5.0.1")
	reconcile()
	g.Expect(c.Create(ctx, &hubv1.HubConfig{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Finalizers: []string{"test.example/observer"}}})).To(gomega.Succeed())
	version("4.22.0")
	reconcile()
	version("")
	reconcile()
	g.Expect(hc().Finalizers).NotTo(gomega.ContainElement(finalizer))
	version("5.0.1")
	reconcile()
	g.Expect(hc().Finalizers).To(gomega.ContainElement(finalizer))
	g.Expect(apierrors.IsNotFound(c.Get(ctx, depKey, &dep))).To(gomega.BeTrue())
	reconcile()
	g.Expect(c.Get(ctx, depKey, &dep)).To(gomega.Succeed())
	g.Expect(dep.Spec.Template.Spec.ServiceAccountName).To(gomega.Equal(managerName))
	g.Expect(dep.Spec.Template.Spec.Containers[0].Image).To(gomega.Equal(r.HubImage))
	g.Expect(dep.Spec.Template.Spec.Containers[0].Args).To(gomega.ContainElement("--alerts-adapter-image=" + r.AdapterImage))
	g.Expect(c.Get(ctx, cmKey, &cm)).To(gomega.Succeed())
	cm.Annotations[ownerUID] = "foreign"
	g.Expect(c.Update(ctx, &cm)).To(gomega.Succeed())
	_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not owned")))
	g.Expect(c.Get(ctx, cmKey, &cm)).To(gomega.Succeed())
	g.Expect(cm.Annotations[ownerUID]).To(gomega.Equal("foreign"))
	cm.Annotations[ownerUID] = string(hc().UID)
	cm.Data = map[string]string{"service-ca.crt": "injected"}
	delete(cm.Annotations, injection)
	g.Expect(c.Update(ctx, &cm)).To(gomega.Succeed())
	dep.Spec.Template.Spec.Containers[0].Image = "test/wrong:1"
	g.Expect(c.Update(ctx, &dep)).To(gomega.Succeed())
	reconcile()
	g.Expect(c.Get(ctx, depKey, &dep)).To(gomega.Succeed())
	g.Expect(dep.Spec.Template.Spec.Containers[0].Image).To(gomega.Equal(r.HubImage))
	g.Expect(c.Get(ctx, cmKey, &cm)).To(gomega.Succeed())
	g.Expect(cm.Data["service-ca.crt"]).To(gomega.Equal("injected"))
	g.Expect(cm.Annotations[injection]).To(gomega.Equal("true"))
	rv := dep.ResourceVersion
	reconcile()
	g.Expect(c.Get(ctx, depKey, &dep)).To(gomega.Succeed())
	g.Expect(dep.ResourceVersion).To(gomega.Equal(rv))
	h := hc()
	meta.SetStatusCondition(&h.Status.Conditions, metav1.Condition{Type: "DiscoveryReady", Status: metav1.ConditionTrue, Reason: "InventoryAvailable", Message: "test"})
	g.Expect(c.Status().Update(ctx, h)).To(gomega.Succeed())
	dep.Status = appsv1.DeploymentStatus{ObservedGeneration: dep.Generation, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1, ReadyReplicas: 1}
	g.Expect(c.Status().Update(ctx, &dep)).To(gomega.Succeed())
	reconcile()
	g.Expect(meta.IsStatusConditionTrue(hc().Status.Conditions, "ControllerAvailable")).To(gomega.BeTrue())
	g.Expect(meta.IsStatusConditionTrue(hc().Status.Conditions, "DiscoveryReady")).To(gomega.BeTrue())
	g.Expect(c.Delete(ctx, hc())).To(gomega.Succeed())
	version("")
	g.Expect(c.Delete(ctx, &dep)).To(gomega.Succeed())
	reconcile()
	g.Expect(c.Get(ctx, depKey, &dep)).To(gomega.Succeed())
	h = hc()
	h.Status.ShutdownCompletion = &hubv1.ShutdownCompletion{UID: "old", DeletionTimestamp: *h.DeletionTimestamp}
	g.Expect(c.Status().Update(ctx, h)).To(gomega.Succeed())
	reconcile()
	g.Expect(hc().Finalizers).To(gomega.ContainElement(finalizer))
	h = hc()
	h.Status.ShutdownCompletion.UID = h.UID
	h.Status.ShutdownCompletion.DeletionTimestamp = metav1.NewTime(h.DeletionTimestamp.Add(-time.Minute))
	g.Expect(c.Status().Update(ctx, h)).To(gomega.Succeed())
	reconcile()
	g.Expect(hc().Finalizers).To(gomega.ContainElement(finalizer))
	h = hc()
	h.Status.ShutdownCompletion.DeletionTimestamp = *h.DeletionTimestamp
	g.Expect(c.Status().Update(ctx, h)).To(gomega.Succeed())
	// envtest has no garbage collector: emulate only its confirmation on the two runtime objects.
	for _, o := range []client.Object{&dep, &cm} {
		reconcile()
		g.Expect(c.Get(ctx, client.ObjectKeyFromObject(o), o)).To(gomega.Succeed())
		g.Expect(o.GetDeletionTimestamp()).NotTo(gomega.BeNil())
		g.Expect(hc().Finalizers).To(gomega.ContainElement(finalizer))
		o.SetFinalizers(nil)
		g.Expect(c.Update(ctx, o)).To(gomega.Succeed())
	}
	reconcile()
	g.Expect(hc().Finalizers).To(gomega.Equal([]string{"test.example/observer"}))

	// Verify actual watch wiring on a fresh incarnation, without calling Reconcile directly.
	h = hc()
	h.Finalizers = nil
	g.Expect(c.Update(ctx, h)).To(gomega.Succeed())
	m, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: s, Metrics: metricsserver.Options{BindAddress: "0"}, HealthProbeBindAddress: "0"})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	version("5.0.1")
	r.Client = versionClient{m.GetClient(), r.Client.(versionClient).versions}
	g.Expect(r.SetupWithManager(m)).To(gomega.Succeed())
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- m.Start(run) }()
	defer func() { cancel(); g.Eventually(done, 10*time.Second).Should(gomega.Receive(gomega.BeNil())) }()
	g.Expect(c.Create(ctx, &hubv1.HubConfig{ObjectMeta: metav1.ObjectMeta{Name: key.Name}})).To(gomega.Succeed())
	g.Eventually(func() error { return c.Get(ctx, depKey, &dep) }, 15*time.Second).Should(gomega.Succeed())
	g.Expect(dep.Annotations[ownerUID]).To(gomega.Equal(string(hc().UID)))
	uid := dep.UID
	g.Expect(c.Delete(ctx, &dep)).To(gomega.Succeed())
	g.Eventually(func() bool { return c.Get(ctx, depKey, &dep) == nil && dep.UID != uid }, 10*time.Second).Should(gomega.BeTrue())
}
