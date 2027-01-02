package sandbox

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

type apiRetryKey struct{}

func launching(ctx context.Context) context.Context {
	return context.WithValue(ctx, apiRetryKey{}, "launch")
}

func isLaunch(ctx context.Context) bool {
	return ctx.Value(apiRetryKey{}) == "launch"
}

func launchRequestError(ctx context.Context, op fault.Op, err error) error {
	if !isLaunch(ctx) {
		return err
	}
	return fault.KubernetesLaunchError(op, err)
}

func resend[T any](ctx context.Context, r *Runtime, op fault.Op, what string, send func() (T, error)) (answer T, err error) {
	defer func() { err = launchRequestError(ctx, op, err) }()
	answer, err = send()
	operation, _ := ctx.Value(apiRetryKey{}).(string)
	if operation == "" || !fault.Kubernetes(fault.KubeResend, err).RecognizedTransient() {
		return answer, err
	}
	start := time.Now()
	deadline := start.Add(r.bootTimeout)
	if bound, ok := ctx.Deadline(); ok && bound.Before(deadline) {
		deadline = bound
	}
	r.log.Warn(fmt.Sprintf("sandbox runtime: the API server answered a %s's request overloaded; sending it again after a backoff", operation),
		"request", what, "error", err, "deadline", deadline)
	for overloaded := 1; ; overloaded++ {
		wait := backoff.Wait(r.busyBackoff, overloaded)
		stopped := ""
		if !time.Now().Add(wait).Before(deadline) {
			stopped = fmt.Sprintf("until the %s's deadline for it", operation)
		} else if ended := backoff.Sleep(ctx, wait); ended != nil {
			stopped = fmt.Sprintf("until the %s's context ended: %s", operation, ended)
		}
		if stopped != "" {
			return answer, fmt.Errorf("%w (the API server answered %s overloaded %d times in %s, %s)",
				err, what, overloaded, time.Since(start).Round(time.Millisecond), stopped)
		}
		if answer, err = send(); !fault.Kubernetes(fault.KubeResend, err).RecognizedTransient() {
			r.log.Info(fmt.Sprintf("sandbox runtime: the API server answered a %s's request it had answered overloaded", operation),
				"request", what, "overloaded", overloaded, "after", time.Since(start).Round(time.Millisecond), "error", err)
			return answer, err
		}
	}
}

type patientDynamic struct {
	dynamic.Interface
	r *Runtime
}

func (d patientDynamic) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return patientResource{d.Interface.Resource(gvr), d.r, gvr.Resource}
}

type patientResource struct {
	dynamic.NamespaceableResourceInterface
	r        *Runtime
	resource string
}

func (p patientResource) Namespace(namespace string) dynamic.ResourceInterface {
	return patientObjects{p.NamespaceableResourceInterface.Namespace(namespace), p.r, p.resource}
}

type patientObjects struct {
	dynamic.ResourceInterface
	r        *Runtime
	resource string
}

func (p patientObjects) Get(ctx context.Context, name string, opts metav1.GetOptions, subresources ...string) (*unstructured.Unstructured, error) {
	return resend(ctx, p.r, fault.KubeSandboxGet, "get "+p.resource+" "+name, func() (*unstructured.Unstructured, error) {
		return p.ResourceInterface.Get(ctx, name, opts, subresources...)
	})
}

func (p patientObjects) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	return resend(ctx, p.r, fault.KubeSandboxList, "list "+p.resource, func() (*unstructured.UnstructuredList, error) {
		return p.ResourceInterface.List(ctx, opts)
	})
}

func (p patientObjects) Create(ctx context.Context, obj *unstructured.Unstructured, opts metav1.CreateOptions, subresources ...string) (*unstructured.Unstructured, error) {
	return resend(ctx, p.r, fault.KubeSandboxCreate, "create "+p.resource+" "+obj.GetName(), func() (*unstructured.Unstructured, error) {
		return p.ResourceInterface.Create(ctx, obj, opts, subresources...)
	})
}

func (p patientObjects) Update(ctx context.Context, obj *unstructured.Unstructured, opts metav1.UpdateOptions, subresources ...string) (*unstructured.Unstructured, error) {
	return resend(ctx, p.r, fault.KubeSandboxUpdate, "update "+p.resource+" "+obj.GetName(), func() (*unstructured.Unstructured, error) {
		return p.ResourceInterface.Update(ctx, obj, opts, subresources...)
	})
}

func (p patientObjects) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, subresources ...string) (*unstructured.Unstructured, error) {
	return resend(ctx, p.r, fault.KubeSandboxPatch, "patch "+p.resource+" "+name, func() (*unstructured.Unstructured, error) {
		return p.ResourceInterface.Patch(ctx, name, pt, data, opts, subresources...)
	})
}

func (p patientObjects) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, subresources ...string) error {
	_, err := resend(ctx, p.r, fault.KubeSandboxDelete, "delete "+p.resource+" "+name, func() (struct{}, error) {
		return struct{}{}, p.ResourceInterface.Delete(ctx, name, opts, subresources...)
	})
	return err
}

type patientKube struct {
	kubernetes.Interface
	r *Runtime
}

func (k patientKube) CoreV1() corev1client.CoreV1Interface {
	return patientCore{k.Interface.CoreV1(), k.r}
}

type patientCore struct {
	corev1client.CoreV1Interface
	r *Runtime
}

func (c patientCore) Secrets(namespace string) corev1client.SecretInterface {
	return patientSecrets{c.CoreV1Interface.Secrets(namespace), c.r}
}

func (c patientCore) Pods(namespace string) corev1client.PodInterface {
	return patientPods{c.CoreV1Interface.Pods(namespace), c.r}
}

type patientSecrets struct {
	corev1client.SecretInterface
	r *Runtime
}

func (s patientSecrets) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Secret, error) {
	return resend(ctx, s.r, fault.KubeSecretGet, "get secrets "+name, func() (*corev1.Secret, error) {
		return s.SecretInterface.Get(ctx, name, opts)
	})
}

func (s patientSecrets) Create(ctx context.Context, secret *corev1.Secret, opts metav1.CreateOptions) (*corev1.Secret, error) {
	return resend(ctx, s.r, fault.KubeSecretCreate, "create secrets "+secret.Name, func() (*corev1.Secret, error) {
		return s.SecretInterface.Create(ctx, secret, opts)
	})
}

func (s patientSecrets) Update(ctx context.Context, secret *corev1.Secret, opts metav1.UpdateOptions) (*corev1.Secret, error) {
	return resend(ctx, s.r, fault.KubeSecretUpdate, "update secrets "+secret.Name, func() (*corev1.Secret, error) {
		return s.SecretInterface.Update(ctx, secret, opts)
	})
}

func (s patientSecrets) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	_, err := resend(ctx, s.r, fault.KubeSecretDelete, "delete secrets "+name, func() (struct{}, error) {
		return struct{}{}, s.SecretInterface.Delete(ctx, name, opts)
	})
	return err
}

type patientPods struct {
	corev1client.PodInterface
	r *Runtime
}

func (p patientPods) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Pod, error) {
	return resend(ctx, p.r, fault.KubePodGet, "get pods "+name, func() (*corev1.Pod, error) {
		return p.PodInterface.Get(ctx, name, opts)
	})
}

func (p patientPods) List(ctx context.Context, opts metav1.ListOptions) (*corev1.PodList, error) {
	pods, err := p.PodInterface.List(ctx, opts)
	return pods, launchRequestError(ctx, fault.KubePodList, err)
}

func (p patientPods) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, subresources ...string) (*corev1.Pod, error) {
	pod, err := p.PodInterface.Patch(ctx, name, pt, data, opts, subresources...)
	return pod, launchRequestError(ctx, fault.KubePodUpdate, err)
}
