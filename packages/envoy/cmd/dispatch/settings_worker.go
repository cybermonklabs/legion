package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	workerListenAddr   = "DISPATCH_AGENT_LISTEN_ADDR"
	workerTLSCertFile  = "DISPATCH_AGENT_TLS_CERT_FILE"
	workerTLSKeyFile   = "DISPATCH_AGENT_TLS_KEY_FILE"
	workerOIDCIssuer   = "DISPATCH_AGENT_OIDC_ISSUER"
	workerOIDCAudience = "DISPATCH_AGENT_OIDC_AUDIENCE"
	workerNamespace    = "DISPATCH_AGENT_NAMESPACE"
	workerAccount      = "DISPATCH_AGENT_SERVICE_ACCOUNT"
	workerChatToken    = "DISPATCH_AGENT_CHAT_TOKEN_FILE"
	workerAddress      = "DISPATCH_AGENT_ENDPOINT"
	workerTLSName      = "DISPATCH_AGENT_TLS_SERVER_NAME"
	workerTLSCAFile    = "DISPATCH_AGENT_TLS_CA_FILE"
	workerTokenFile    = "DISPATCH_AGENT_PROJECTED_TOKEN_FILE"
	workerChatEndpoint = "DISPATCH_AGENT_CHAT_ENDPOINT"
	workerChatAddr     = "DISPATCH_AGENT_CHAT_ADDRESS"
	workerChatModel    = "DISPATCH_AGENT_CHAT_MODEL"
	workerChatQuota    = "DISPATCH_AGENT_CHAT_TOKENS_PER_MINUTE"

	workerPlanConfidence = "DISPATCH_AGENT_PLAN_CONFIDENCE"
)

var _ = declareSettingGroup(settingGroup{
	Order: 111,
	Settings: []setting{
		{Name: workerListenAddr, Required: "no", Description: "Address and port for the separate private TLS worker listener. Unset disables the listener."},
		{Name: workerTLSCertFile, Required: "when `DISPATCH_AGENT_LISTEN_ADDR` is set", Description: "Server certificate chain for the private worker listener."},
		{Name: workerTLSKeyFile, Required: "when `DISPATCH_AGENT_LISTEN_ADDR` is set", Description: "Private key for the worker listener certificate. Mount only in Dispatch."},
		{Name: workerOIDCIssuer, Required: "when `DISPATCH_AGENT_LISTEN_ADDR` is set", Description: "Exact HTTPS issuer of the worker's projected service-account token."},
		{Name: workerOIDCAudience, Required: "when `DISPATCH_AGENT_LISTEN_ADDR` is set", Description: "Audience of the worker's projected token, distinct from Dispatch's public API audience."},
		{Name: workerNamespace, Required: "when `DISPATCH_AGENT_LISTEN_ADDR` is set", Description: "Namespace of the permitted worker service account."},
		{Name: workerAccount, Required: "when `DISPATCH_AGENT_LISTEN_ADDR` is set", Description: "Name of the permitted worker service account."},
		{Name: workerChatToken, Required: "when `DISPATCH_AGENT_LISTEN_ADDR` is set", Description: "Server-only file that holds the worker's scoped chat gateway key. Dispatch rereads it for each request for chat authorization."},
		{Name: workerAddress, Required: "when running `envoy-dispatch agent`", Description: "Private Dispatch worker endpoint's numeric IP address and port."},
		{Name: workerTLSName, Required: "when running `envoy-dispatch agent`", Description: "DNS name the worker must verify in Dispatch's server certificate. This does not change the address it dials."},
		{Name: workerTLSCAFile, Required: "no", Description: "PEM trust roots for the private Dispatch worker endpoint. If unset, the worker uses the system trust store."},
		{Name: workerTokenFile, Required: "when running `envoy-dispatch agent`", Description: "File that holds the worker's projected service-account token, reread for every Dispatch call."},
		{Name: workerChatEndpoint, Required: "when running `envoy-dispatch agent`", Description: "HTTPS chat gateway base URL (Anthropic Messages API). The request and TLS verification use this name, but dialing uses DISPATCH_AGENT_CHAT_ADDRESS."},
		{Name: workerChatAddr, Required: "when running `envoy-dispatch agent`", Description: "Chat gateway's allocated Service IP and port. The worker does not resolve it through DNS."},
		{Name: workerChatModel, Required: "when running `envoy-dispatch agent`", Description: "The chat model alias the worker can call with the scoped gateway key."},
		{Name: workerChatQuota, Required: "when running `envoy-dispatch agent`", Description: "The chat deployment's tokens-per-minute quota, of which the worker uses three quarters."},
		{Name: workerPlanConfidence, Required: "when drafting Do plans or using Auto-review", Description: "Minimum probability for a typed planning judgment. Set it from the held-out decision evaluation, in (0.5, 1]. If unset on the worker, Do refuses to draft. If unset on the server, all changes wait for review."},
		{Name: "DISPATCH_AGENT_SLOTS", Required: "no", Description: "Maximum number of runs this worker works at once. Defaults to one."},
		{Name: "DISPATCH_AGENT_SOCKET", Required: "no", Description: "Unix socket set by the local test supervisor. Not used by a production worker."},
		{Name: "XDG_RUNTIME_DIR", Required: "no", Description: "Parent directory for the local test supervisor's Unix socket."},
		{Name: "DISPATCH_TEST_AGENT_HOOKS", Required: "no", Description: "Enable command bar worker fault hooks under `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_AGENT_WATCHDOG", Required: "no", Description: "Replace the worker watchdog duration for a process test."},
	},
})

type workerListenerSettings struct {
	address, certFile, keyFile string
	issuer, audience           string
	namespace, account         string
	chatTokenFile              string
}

func resolveWorkerListener(env settingValues, publicAudience string) (workerListenerSettings, error) {
	value := func(name string) string { return strings.TrimSpace(env.get(name)) }
	var cfg workerListenerSettings
	cfg.address = value(workerListenAddr)
	for _, row := range []struct {
		name string
		into *string
	}{
		{workerTLSCertFile, &cfg.certFile}, {workerTLSKeyFile, &cfg.keyFile},
		{workerOIDCIssuer, &cfg.issuer}, {workerOIDCAudience, &cfg.audience},
		{workerNamespace, &cfg.namespace}, {workerAccount, &cfg.account}, {workerChatToken, &cfg.chatTokenFile},
	} {
		*row.into = value(row.name)
		if cfg.address == "" && *row.into != "" {
			return cfg, fmt.Errorf("%s requires %s", row.name, workerListenAddr)
		}
		if cfg.address != "" && *row.into == "" {
			return cfg, fmt.Errorf("%s requires %s", workerListenAddr, row.name)
		}
	}
	if cfg.address == "" {
		return cfg, nil
	}
	if _, err := netip.ParseAddrPort(cfg.address); err != nil {
		return cfg, fmt.Errorf("%s needs a numeric bind address and port", workerListenAddr)
	}
	if err := oidc.IssuerRefusal(workerOIDCIssuer, cfg.issuer); err != nil {
		return cfg, err
	}
	issuer, err := url.Parse(cfg.issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Hostname() == "" {
		return cfg, fmt.Errorf("%s needs an HTTPS issuer URL", workerOIDCIssuer)
	}
	if cfg.audience == publicAudience {
		return cfg, fmt.Errorf("%s must differ from DISPATCH_OIDC_AUDIENCE", workerOIDCAudience)
	}
	return cfg, nil
}

func (cfg workerListenerSettings) listen(background api.Background) (*api.AgentListener, error) {
	cert, err := tls.LoadX509KeyPair(cfg.certFile, cfg.keyFile)
	if err != nil {
		return nil, fmt.Errorf("could not load the certificate and key from %s and %s", workerTLSCertFile, workerTLSKeyFile)
	}
	listener, err := net.Listen("tcp", cfg.address)
	if err != nil {
		return nil, fmt.Errorf("bind %s: %w", workerListenAddr, err)
	}
	bound, err := background.ListenWorkerTLS(listener, cert, api.WorkerTLSConfig{
		Issuer: cfg.issuer, Audience: cfg.audience, Namespace: cfg.namespace, Account: cfg.account,
		ChatToken: func(context.Context) (string, error) {
			raw, err := os.ReadFile(cfg.chatTokenFile)
			if err != nil {
				return "", errors.New("could not read the scoped worker chat key")
			}
			return strings.TrimSpace(string(raw)), nil
		},
	})
	if err != nil {
		_ = listener.Close()
	}
	return bound, err
}

func commandConfidence(raw string) (float64, error) {
	if raw == "" {
		return 0, nil
	}
	confidence, err := strconv.ParseFloat(raw, 64)
	if err != nil || !(confidence > .5 && confidence <= 1) {
		return 0, fmt.Errorf("%s needs a probability greater than 0.5 and at most 1", workerPlanConfidence)
	}
	return confidence, nil
}

func resolvePrivateWorker(env settingValues) (agentwire.Client, agent.Config, error) {
	value := func(name string) string { return strings.TrimSpace(env.get(name)) }
	for _, name := range []string{workerAddress, workerTLSName, workerTokenFile, workerChatEndpoint,
		workerChatAddr, workerChatModel, workerChatQuota} {
		if value(name) == "" {
			return agentwire.Client{}, agent.Config{}, fmt.Errorf("%s is required", name)
		}
	}
	var roots *x509.CertPool
	if path := value(workerTLSCAFile); path != "" {
		pem, err := os.ReadFile(path)
		if err != nil {
			return agentwire.Client{}, agent.Config{}, fmt.Errorf("could not read %s", workerTLSCAFile)
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return agentwire.Client{}, agent.Config{}, fmt.Errorf("%s contains no certificate", workerTLSCAFile)
		}
	}
	client, err := agentwire.NewTLSClient(value(workerAddress), value(workerTLSName), value(workerTokenFile), roots)
	if err != nil {
		return agentwire.Client{}, agent.Config{}, err
	}
	base, err := httpURLSetting(workerChatEndpoint, "the chat gateway URL", value(workerChatEndpoint))
	if err != nil {
		return agentwire.Client{}, agent.Config{}, err
	}
	if scheme, _, _ := strings.Cut(base, ":"); !strings.EqualFold(scheme, "https") {
		return agentwire.Client{}, agent.Config{}, fmt.Errorf("%s needs an HTTPS chat gateway URL", workerChatEndpoint)
	}
	target, err := netip.ParseAddrPort(value(workerChatAddr))
	if err != nil || target.Port() == 0 || target.Addr().Zone() != "" || target.Addr().IsUnspecified() {
		return agentwire.Client{}, agent.Config{}, fmt.Errorf("%s needs a numeric IP and port", workerChatAddr)
	}
	quota, err := strconv.Atoi(value(workerChatQuota))
	if err != nil || quota <= 0 {
		return agentwire.Client{}, agent.Config{}, fmt.Errorf("%s needs a positive integer", workerChatQuota)
	}
	slots := 1
	if raw := value("DISPATCH_AGENT_SLOTS"); raw != "" {
		slots, err = strconv.Atoi(raw)
		if err != nil || slots <= 0 {
			return agentwire.Client{}, agent.Config{}, errors.New("DISPATCH_AGENT_SLOTS needs a positive integer")
		}
	}
	confidence, err := commandConfidence(value(workerPlanConfidence))
	if err != nil {
		return agentwire.Client{}, agent.Config{}, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	var dialer net.Dialer
	address := target.String()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, address)
	}
	model := agentloop.Model{ID: value(workerChatModel), Effort: "off", Endpoint: agentloop.Endpoint{
		Kind: agentloop.AnthropicMessages, BaseURL: base, Transport: transport,
	}}
	return client, agent.Config{Model: model, Slots: slots, TokensPerMinute: quota, PlanConfidence: confidence}, nil
}
