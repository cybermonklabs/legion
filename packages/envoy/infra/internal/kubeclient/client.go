package kubeclient

import (
	"errors"
	"fmt"
	"net/url"

	appsv1 "k8s.io/api/apps/v1"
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

// WithoutAddress is err without the address of its request, which can hold a credential.
func WithoutAddress(err error) error {
	var request *url.Error
	if errors.As(err, &request) {
		return request.Err
	}
	return err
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
