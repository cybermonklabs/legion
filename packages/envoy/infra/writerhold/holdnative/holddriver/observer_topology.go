//go:build linux

package holddriver

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

func (s *stack) enableAuthorizationObserver(ctx context.Context) error {
	addresses, err := s.observerTopology(ctx)
	if err != nil {
		return err
	}
	var observer *dialobserve.Observer
	s.authorization, observer = newAuthorizationObserver(ctx, s, addresses)
	s.host = observedHost{Host: s.host, observer: observer}
	return nil
}

// observerTopology checks the immutable configuration used to launch this stack,
// then reads each server's identity and advertised client URLs once, before
// installing a host capability. Failure leaves NewOperator on its unobserved path.
func (s *stack) observerTopology(ctx context.Context) (map[string]struct{}, error) {
	addresses := make(map[string]struct{}, len(s.servers))
	routes := make(map[string]struct{}, len(s.servers))
	for _, server := range s.servers {
		addresses[fmt.Sprintf("127.0.0.1:%d", server.clientPort)] = struct{}{}
		routes[fmt.Sprintf("127.0.0.1:%d", server.clusterPort)] = struct{}{}
	}
	if len(s.observerConfigs) != len(s.servers) || len(s.servers) == 0 {
		return nil, fmt.Errorf("missing immutable launch configuration")
	}
	for _, text := range s.observerConfigs {
		if err := literalTopologyConfig(text, addresses, routes); err != nil {
			return nil, err
		}
	}
	for _, server := range s.servers {
		var v struct {
			writerhold.Varz
			Port        int      `json:"port"`
			ConnectURLs []string `json:"connect_urls"`
		}
		monitor := writerhold.NewHTTPMonitor(fmt.Sprintf("http://127.0.0.1:%d", server.monitorPort), s.httpClient)
		if err := monitor.Get(ctx, "/varz", &v); err != nil {
			return nil, fmt.Errorf("%s advertised client URLs: %w", server.name, err)
		}
		if v.ServerName != server.name || v.Port != server.clientPort {
			return nil, fmt.Errorf("%s /varz identity mismatch: server_name=%q port=%d, want server_name=%q port=%d",
				server.name, v.ServerName, v.Port, server.name, server.clientPort)
		}
		for _, addr := range v.ConnectURLs {
			if !declaredLiteral(addr, addresses) {
				return nil, fmt.Errorf("%s advertised a client address outside the declared literal-IP set", server.name)
			}
		}
	}
	return addresses, nil
}

func declaredLiteral(addr string, declared map[string]struct{}) bool {
	_, ok := declared[addr]
	return ok && dialobserve.LiteralAddress(addr)
}

func literalTopologyConfig(text string, clients, routes map[string]struct{}) error {
	config, err := conf.Parse(text)
	if err != nil {
		return fmt.Errorf("parse immutable server configuration: %w", err)
	}
	client, _ := config["listen"].(string)
	if !declaredLiteral(client, clients) {
		return fmt.Errorf("client bind is not a declared literal IP")
	}
	advertise, exists := config["client_advertise"]
	if exists {
		addr, ok := advertise.(string)
		if !ok || !declaredLiteral(addr, clients) {
			return fmt.Errorf("client advertisement is not a declared literal IP")
		}
	}
	cluster, ok := config["cluster"].(map[string]any)
	if !ok {
		return fmt.Errorf("missing declared route configuration")
	}
	bind, _ := cluster["listen"].(string)
	if !declaredLiteral(bind, routes) {
		return fmt.Errorf("route bind is not a declared literal IP")
	}
	if advertise, exists := cluster["advertise"]; exists {
		addr, ok := advertise.(string)
		if !ok || !declaredLiteral(addr, routes) {
			return fmt.Errorf("route advertisement is not a declared literal IP")
		}
	}
	// Suppress client connect-URL advertisements, not implicit route discovery.
	if cluster["no_advertise"] != true {
		return fmt.Errorf("client connect-URL advertising is not disabled")
	}
	peers, ok := cluster["routes"].([]any)
	if !ok || len(peers) != len(routes) {
		return fmt.Errorf("route list is incomplete")
	}
	seen := make(map[string]bool, len(peers))
	for _, peer := range peers {
		raw, ok := peer.(string)
		if !ok {
			return fmt.Errorf("route is not a URL")
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "nats-route" || !declaredLiteral(u.Host, routes) || seen[u.Host] {
			return fmt.Errorf("route is not a unique declared literal IP")
		}
		seen[u.Host] = true
	}
	// These transports would require a different observed dial implementation.
	for _, key := range []string{"tls", "websocket", "mqtt", "leafnodes", "gateway"} {
		if _, exists := config[key]; exists {
			return fmt.Errorf("configuration enables %s outside the observed topology", key)
		}
	}
	return nil
}

// Values are the already-quoted NATS configuration literals passed in each
// child's immutable environment. Parsing never changes this process's environment.
func resolvedObserverConfig(natsConf, authConf string, env []string) string {
	text := strings.Replace(natsConf, "include auth.conf;", authConf, 1)
	replacements := make([]string, 0, 2*len(env))
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			replacements = append(replacements, "$"+name, value)
		}
	}
	return strings.NewReplacer(replacements...).Replace(text)
}
