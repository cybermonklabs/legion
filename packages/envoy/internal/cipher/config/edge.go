package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

var EdgeSettings = []string{"BROKER_EDGE_LISTEN_ADDR", "BROKER_EDGE_URL", "BROKER_EDGE_MACHINE_LOGIN_URL"}

const workspaceDomainsSetting = "BROKER_SIGNIN_WORKSPACE_DOMAINS"

func loadEdge(cfg *Config) error {
	values := []string{cfg.EdgeListenAddr, cfg.EdgeURL, cfg.EdgeMachineLoginURL}
	var missing []string
	for i, setting := range EdgeSettings {
		if values[i] == "" {
			missing = append(missing, setting)
		}
	}
	switch len(missing) {
	case len(EdgeSettings):
		return nil
	case 0:
	default:
		return fmt.Errorf("the broker's edge needs %s; missing %s", strings.Join(EdgeSettings, ", "), strings.Join(missing, ", "))
	}
	_, edgePortText, err := net.SplitHostPort(cfg.EdgeListenAddr)
	if err != nil {
		return fmt.Errorf("BROKER_EDGE_LISTEN_ADDR must be host:port, such as 0.0.0.0:13383, got %q", cfg.EdgeListenAddr)
	}
	edgePort, err := strconv.ParseUint(edgePortText, 10, 16)
	if err != nil {
		return fmt.Errorf("BROKER_EDGE_LISTEN_ADDR must name its port as a number from 0 to 65535, such as 0.0.0.0:13383, got %q", cfg.EdgeListenAddr)
	}
	if edgePort != 0 {
		for _, other := range []struct{ setting, addr string }{
			{"BROKER_LISTEN_ADDR", cfg.ListenAddr},
			{"BROKER_METRICS_LISTEN_ADDR", cfg.MetricsListenAddr},
			{"BROKER_AIRLOCK_LISTEN_ADDR", cfg.AirlockListenAddr},
			{"BROKER_AIRLOCK_TLS_LISTEN_ADDR", cfg.AirlockTLSListenAddr},
		} {
			if port, ok := listenPort(other.addr); ok && port == int(edgePort) {
				return fmt.Errorf("BROKER_EDGE_LISTEN_ADDR (%s) and %s (%s) name the same port, %d: the edge is a listener of its own, which the public load balancer reaches and no other caller does, so give it a port no other listener of the broker binds",
					cfg.EdgeListenAddr, other.setting, other.addr, edgePort)
			}
		}
	}
	edgeURL, err := url.Parse(cfg.EdgeURL)
	if err != nil || (edgeURL.Scheme != "http" && edgeURL.Scheme != "https") || edgeURL.Host == "" || edgeURL.Path != "" {
		return fmt.Errorf("BROKER_EDGE_URL must be an absolute http or https URL with no path: %q", redact.URL(cfg.EdgeURL))
	}
	if record.SameOrigin(cfg.EdgeURL, cfg.PublicURL) {
		return fmt.Errorf("BROKER_EDGE_URL (%s) is BROKER_PUBLIC_URL's origin: the edge's callers name an address of its own in their request objects and proofs, so that one made for either listener is never spent at the other", redact.URL(cfg.EdgeURL))
	}
	if err := httpURLSetting("BROKER_EDGE_MACHINE_LOGIN_URL", cfg.EdgeMachineLoginURL); err != nil {
		return err
	}
	if cfg.MachineLoginURL == "" {
		return fmt.Errorf("BROKER_EDGE_LISTEN_ADDR needs BROKER_MACHINE_LOGIN_URL: the edge serves the device grant, which the broker composes only with a machine-login page")
	}
	if cfg.PolicyConfiguration.SignInOff {
		return fmt.Errorf("BROKER_EDGE_LISTEN_ADDR needs BROKER_SIGNIN_DOMAIN: the edge refuses a machine login naming a person of the Workspace, and %s=%s names no Workspace", signInSwitchSetting, signInOffValue)
	}
	return nil
}

func listenPort(addr string) (int, bool) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, false
	}
	n, err := net.LookupPort("tcp", port)
	return n, err == nil
}

func parseWorkspaceDomains(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	entries := strings.Split(raw, ",")
	domains := make([]string, len(entries))
	for i, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("%s entry %d of %d is empty", workspaceDomainsSetting, i+1, len(entries))
		}
		ascii, ok := oidc.WorkspaceDomainALabel(entry)
		if !ok {
			return nil, oidc.DomainNameRefusal(fmt.Sprintf("%s entry %d of %d", workspaceDomainsSetting, i+1, len(entries)), entry)
		}
		domains[i] = ascii
	}
	return domains, nil
}

func signInDomainOK(domain string) bool {
	name := strings.TrimSuffix(domain, ".")
	if !strings.Contains(name, ".") {
		name = "a." + name
	}
	_, ok := oidc.DomainALabels(name)
	return ok
}

func (c *Config) WorkspaceDomains() []string {
	if c.SignIn.Domain == "" {
		return nil
	}
	domain, ok := oidc.DomainALabels(c.SignIn.Domain)
	if !ok {
		domain = c.SignIn.Domain
	}
	return append([]string{domain}, c.SignInWorkspaceDomains...)
}
