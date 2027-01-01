package kubeclient

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

func Config(kubeconfig string) (*rest.Config, error) {
	config, err := clientcmd.RESTConfigFromKubeConfig([]byte(kubeconfig))
	if err != nil {
		return nil, errors.New("kubeconfig must contain a usable explicit Kubernetes configuration")
	}
	server, _, err := rest.DefaultServerUrlFor(config)
	if err != nil {
		return nil, errors.New("the kubeconfig's server is no usable address")
	}
	if server.User != nil {
		return nil, errors.New("the kubeconfig's server address carries user information: give the user's credentials in its users entry")
	}
	return config, nil
}

type unanswered struct{ error }

func (u unanswered) Unwrap() error { return u.error }

// WithoutAddress is err, which a request to the Kubernetes API gave, without the address of that request,
// which can hold a credential.
func WithoutAddress(err error) error {
	if err == nil || errors.As(err, new(apierrors.APIStatus)) {
		return err
	}
	var request *url.Error
	if errors.As(err, &request) {
		err = request.Err
	}
	return unanswered{err}
}

// Unanswered is whether err holds one of WithoutAddress whose request got no whole answer, as where its
// connection failed or the kubeconfig's command gave no credential.
func Unanswered(err error) bool { return errors.As(err, new(unanswered)) }

// StatefulSet is the StatefulSet namespace/name. An error names it.
func StatefulSet(ctx context.Context, client kubernetes.Interface, namespace, name string) (*appsv1.StatefulSet, error) {
	held, err := client.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("the StatefulSet %s/%s: %w", namespace, name, WithoutAddress(err))
	}
	return held, nil
}

// DeclaredRange is the range of ordinals that a StatefulSet declares: count servers, from first on. It
// is the one server 0 where the StatefulSet gives neither.
func DeclaredRange(held *appsv1.StatefulSet) (first, count int) {
	count = 1
	if held.Spec.Replicas != nil {
		count = int(*held.Spec.Replicas)
	}
	if held.Spec.Ordinals != nil {
		first = int(held.Spec.Ordinals.Start)
	}
	return first, count
}

// DeclaredServers are the names of the servers that a hub's StatefulSet declares: count of them, from
// the ordinal first on.
func DeclaredServers(statefulSet string, first, count int) []string {
	names := make([]string, count)
	for i := range names {
		names[i] = fmt.Sprintf("%s-%d", statefulSet, first+i)
	}
	return names
}

// EndOf is the condition with which a Job ended, and whether it has ended.
func EndOf(job *batchv1.Job) (ended batchv1.JobCondition, done bool) {
	for _, condition := range job.Status.Conditions {
		if (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) && condition.Status == corev1.ConditionTrue {
			return condition, true
		}
	}
	return batchv1.JobCondition{}, false
}

// DeleteJob removes the Job that has this UID, after its pods. It leaves another Job of the same name.
func DeleteJob(ctx context.Context, client kubernetes.Interface, namespace, name string, uid types.UID) error {
	if uid == "" {
		return errors.New("the Job has no UID to delete it by")
	}
	return client.BatchV1().Jobs(namespace).Delete(ctx, name, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(uid)), PropagationPolicy: new(metav1.DeletePropagationForeground)})
}

// PodsOf are the pods that this Job itself started.
func PodsOf(ctx context.Context, client kubernetes.Interface, job *batchv1.Job) ([]corev1.Pod, error) {
	held, err := client.CoreV1().Pods(job.Namespace).List(ctx, metav1.ListOptions{LabelSelector: batchv1.ControllerUidLabel + "=" + string(job.UID)})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(held.Items, func(pod corev1.Pod) bool { return !metav1.IsControlledBy(&pod, job) }), nil
}

func Open(kubeconfig string) (kubernetes.Interface, error) {
	config, err := Config(kubeconfig)
	if err != nil {
		return nil, err
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, errors.New("kubeconfig could not initialize the Kubernetes client")
	}
	return client, nil
}

// InCluster is a client that acts as the ServiceAccount of the pod that this process runs in.
func InCluster() (kubernetes.Interface, error) {
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("this process runs in no pod with a ServiceAccount's token")
	}
	return kubernetes.NewForConfig(config)
}
