package daemon

import (
	"fmt"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// restConfigOf also returns the user of the kubeconfig context that it selects, as the file writes
// that user, and no user for in-cluster credentials. For a server that it does not reach over TLS,
// client-go leaves the user's exec and auth-provider blocks out of the rest.Config.
func restConfigOf(kubeconfig, kubeContext, key string) (*rest.Config, *clientcmdapi.AuthInfo, error) {
	if kubeconfig == "" {
		rc, err := rest.InClusterConfig()
		if err != nil {
			return nil, nil, fmt.Errorf("%s names no kubeconfig, so the daemon reads in-cluster credentials: %w", key, err)
		}
		return rc, nil, nil
	}
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig}, &clientcmd.ConfigOverrides{CurrentContext: kubeContext})
	if kubeContext == "" {
		raw, err := loader.RawConfig()
		if err != nil {
			return nil, nil, fmt.Errorf("read %s.kubeconfig %s: %w", key, kubeconfig, err)
		}
		if raw.CurrentContext == "" {
			return nil, nil, fmt.Errorf("%s.context is required: the kubeconfig %s sets no current context", key, kubeconfig)
		}
		kubeContext = raw.CurrentContext
	}
	rc, err := loader.ClientConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("%s.kubeconfig %s: %w", key, kubeconfig, err)
	}
	raw, err := loader.RawConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("read %s.kubeconfig %s: %w", key, kubeconfig, err)
	}
	var user *clientcmdapi.AuthInfo
	if selected := raw.Contexts[kubeContext]; selected != nil {
		user = raw.AuthInfos[selected.AuthInfo]
	}
	return rc, user, nil
}
