package kubeclient

import (
	"errors"
	"net/url"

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

func WithoutAddress(err error) error {
	var request *url.Error
	if errors.As(err, &request) {
		return request.Err
	}
	return err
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
