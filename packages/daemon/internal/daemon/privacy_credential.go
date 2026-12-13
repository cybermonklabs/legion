package daemon

import (
	"net/http"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// privacyCredential has no synchronous stderr path. The state poller's token cache and lock
// belong only to it; a main-client trade blocked writing its diagnostic cannot hold a state read.
// Construct it before dispatchCredential installs the process's TLS-timeout recorder. Both the
// broker HTTP call and any identity exchange explicitly bypass that recorder, even on later boots
// in the same process. Trading is lazy and the normal boot credential still logs as before.
func privacyCredential(cfg config.Config, bearer string, getenv func(string) string) (http.RoundTripper, error) {
	if cfg.DispatchURL == "" {
		return nil, nil
	}
	if !cfg.DispatchTokenBroker {
		return dispatch.BearerTransport(bearer, http.DefaultTransport), nil
	}
	plain := &http.Client{Transport: http.DefaultTransport, Timeout: bootTimeout}
	client, _, err := newDaemonBrokerClient(cfg, brokerReason(cfg), getenv, nil, plain)
	if err != nil {
		return nil, err
	}
	return cipherclient.NewTokenTransport(client, http.DefaultTransport), nil
}
