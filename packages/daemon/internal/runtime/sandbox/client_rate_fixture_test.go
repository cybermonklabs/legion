package sandbox

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/flowcontrol"
)

func limited(ctx context.Context, limit flowcontrol.RateLimiter) error {
	err := limit.Wait(ctx)
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("client rate limiter Wait returned an error: %w", err)
	}
	return err
}

type limitedKube struct {
	kubernetes.Interface
	limit flowcontrol.RateLimiter
	asked func(name string)
}

func (k limitedKube) CoreV1() corev1client.CoreV1Interface {
	return limitedCore{k.Interface.CoreV1(), k.limit, k.asked}
}

type limitedCore struct {
	corev1client.CoreV1Interface
	limit flowcontrol.RateLimiter
	asked func(name string)
}

func (c limitedCore) Secrets(namespace string) corev1client.SecretInterface {
	return limitedSecrets{c.CoreV1Interface.Secrets(namespace), c.limit, c.asked}
}

func (c limitedCore) Pods(namespace string) corev1client.PodInterface {
	return limitedPods{c.CoreV1Interface.Pods(namespace), c.limit}
}

type limitedSecrets struct {
	corev1client.SecretInterface
	limit flowcontrol.RateLimiter
	asked func(name string)
}

func (s limitedSecrets) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Secret, error) {
	s.asked(name)
	if err := limited(ctx, s.limit); err != nil {
		return nil, err
	}
	return s.SecretInterface.Get(ctx, name, opts)
}

func (s limitedSecrets) Create(ctx context.Context, secret *corev1.Secret, opts metav1.CreateOptions) (*corev1.Secret, error) {
	if err := limited(ctx, s.limit); err != nil {
		return nil, err
	}
	return s.SecretInterface.Create(ctx, secret, opts)
}

func (s limitedSecrets) Update(ctx context.Context, secret *corev1.Secret, opts metav1.UpdateOptions) (*corev1.Secret, error) {
	if err := limited(ctx, s.limit); err != nil {
		return nil, err
	}
	return s.SecretInterface.Update(ctx, secret, opts)
}

func (s limitedSecrets) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	if err := limited(ctx, s.limit); err != nil {
		return err
	}
	return s.SecretInterface.Delete(ctx, name, opts)
}

type limitedPods struct {
	corev1client.PodInterface
	limit flowcontrol.RateLimiter
}

func (p limitedPods) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Pod, error) {
	if err := limited(ctx, p.limit); err != nil {
		return nil, err
	}
	return p.PodInterface.Get(ctx, name, opts)
}

func (p limitedPods) List(ctx context.Context, opts metav1.ListOptions) (*corev1.PodList, error) {
	if err := limited(ctx, p.limit); err != nil {
		return nil, err
	}
	return p.PodInterface.List(ctx, opts)
}

type limitedDynamic struct {
	dynamic.Interface
	limit flowcontrol.RateLimiter
}

func (d limitedDynamic) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	if gvr != sandboxGVR {
		return d.Interface.Resource(gvr)
	}
	return limitedResource{d.Interface.Resource(gvr), d.limit}
}

type limitedResource struct {
	dynamic.NamespaceableResourceInterface
	limit flowcontrol.RateLimiter
}

func (r limitedResource) Namespace(namespace string) dynamic.ResourceInterface {
	return limitedSandboxes{r.NamespaceableResourceInterface.Namespace(namespace), r.limit}
}

type limitedSandboxes struct {
	dynamic.ResourceInterface
	limit flowcontrol.RateLimiter
}

func (s limitedSandboxes) Get(ctx context.Context, name string, opts metav1.GetOptions, subresources ...string) (*unstructured.Unstructured, error) {
	if err := limited(ctx, s.limit); err != nil {
		return nil, err
	}
	return s.ResourceInterface.Get(ctx, name, opts, subresources...)
}

func (s limitedSandboxes) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	if err := limited(ctx, s.limit); err != nil {
		return nil, err
	}
	return s.ResourceInterface.List(ctx, opts)
}

func (s limitedSandboxes) Create(ctx context.Context, obj *unstructured.Unstructured, opts metav1.CreateOptions, subresources ...string) (*unstructured.Unstructured, error) {
	if err := limited(ctx, s.limit); err != nil {
		return nil, err
	}
	return s.ResourceInterface.Create(ctx, obj, opts, subresources...)
}

func (s limitedSandboxes) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, subresources ...string) (*unstructured.Unstructured, error) {
	if err := limited(ctx, s.limit); err != nil {
		return nil, err
	}
	return s.ResourceInterface.Patch(ctx, name, pt, data, opts, subresources...)
}

func (s limitedSandboxes) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, subresources ...string) error {
	if err := limited(ctx, s.limit); err != nil {
		return err
	}
	return s.ResourceInterface.Delete(ctx, name, opts, subresources...)
}

func (g *rig) askedSecret(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.secretGetsAsked == nil {
		g.secretGetsAsked = map[string]int{}
	}
	g.secretGetsAsked[name]++
}
