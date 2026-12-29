package census

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/censusfixturetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/stretchr/testify/require"
)

const operatorTokenPath = "/api/v1/namespaces/operators/serviceaccounts/envoy-operator/token"

func operatorTransportServer(t *testing.T, handler http.Handler, secure bool) *httptest.Server {
	t.Helper()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	server := httptest.NewUnstartedServer(handler)
	require.NoError(t, server.Listener.Close())
	server.Listener = listener
	if secure {
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server
}

func operatorTransportProxy(t *testing.T, routes map[string]string) (string, *recorder) {
	t.Helper()
	var mu sync.Mutex
	var connections []net.Conn
	closed := false
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	requests := &recorder{}
	proxy := operatorTransportServer(t, http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		requests.record(r)
		target := r.Host
		if _, _, err := net.SplitHostPort(target); err != nil && r.Method != http.MethodConnect {
			target = net.JoinHostPort(target, "80")
		}
		address, ok := routes[target]
		if !ok {
			http.Error(out, "unlisted operator transport fixture target", http.StatusBadGateway)
			return
		}
		if r.Method != http.MethodConnect {
			request := r.Clone(r.Context())
			request.RequestURI = ""
			request.URL.Host = address
			answer, err := transport.RoundTrip(request)
			if err != nil {
				http.Error(out, "operator transport fixture target failed", http.StatusBadGateway)
				return
			}
			defer answer.Body.Close()
			for name, values := range answer.Header {
				out.Header()[name] = values
			}
			out.WriteHeader(answer.StatusCode)
			_, _ = io.Copy(out, answer.Body)
			return
		}
		var dialer net.Dialer
		upstream, err := dialer.DialContext(r.Context(), "tcp", address)
		if err != nil {
			http.Error(out, "operator transport fixture tunnel failed", http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		client, buffered, err := out.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		mu.Lock()
		if closed {
			mu.Unlock()
			return
		}
		connections = append(connections, upstream, client)
		mu.Unlock()
		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		go func() { _, _ = io.Copy(upstream, buffered); _ = upstream.Close() }()
		_, _ = io.Copy(client, upstream)
	}), false)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		closed = true
		for _, connection := range connections {
			_ = connection.Close()
		}
	})
	return proxy.URL, requests
}

func operatorTransportKubeconfig(t *testing.T, server, proxy string, ca []byte, insecure bool, auth map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": "operator-transport",
		"contexts": []any{map[string]any{"name": "operator-transport", "context": map[string]string{"cluster": "operator-transport", "user": "apply"}}},
		"clusters": []any{map[string]any{"name": "operator-transport", "cluster": map[string]any{
			"server": server, "proxy-url": proxy, "tls-server-name": "example.com", "certificate-authority-data": base64.StdEncoding.EncodeToString(ca), "insecure-skip-tls-verify": insecure,
		}}},
		"users": []any{map[string]any{"name": "apply", "user": auth}},
	})
	require.NoError(t, err)
	return string(encoded)
}

func requireOperatorTransportReading(t *testing.T, w *startWorld, result Result) {
	t.Helper()
	require.NotNil(t, result.Reading, "%+v", result.NoReading)
	require.Equal(t, 2, w.fixture.Effects().Mints)
	require.Equal(t, 2, w.fixture.Effects().HoldReads)
	require.Equal(t, []censusfixturetest.TokenRequest{
		{Namespace: "operators", Name: "envoy-operator", Audiences: []string{w.fixture.BrokerAudience}, ExpirationSeconds: 3600},
		{Namespace: "operators", Name: "envoy-operator", Audiences: []string{w.fixture.BrokerAudience}, ExpirationSeconds: 3600},
	}, w.fixture.TokenRequests())
}

func TestOperatorTokenRequestValidatesTransportBeforeAnyMint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, host, scheme string
		insecure, ca       bool
		proxy, want        string
	}{
		{"loopback HTTP", "127.0.0.1", "http", false, false, "", ""},
		{"implicit loopback HTTP", "127.0.0.1", "", false, false, "", ""},
		{"off-loopback HTTP", "cluster.example", "http", false, false, "fixture", "https"},
		{"trusted HTTPS", "cluster.example", "https", false, true, "fixture", ""},
		{"implicit trusted HTTPS", "cluster.example", "", false, true, "fixture", ""},
		{"implicit off-loopback HTTP", "cluster.example", "", false, false, "fixture", "https"},
		{"loopback insecure TLS", "127.0.0.1", "https", true, false, "", ""},
		{"implicit loopback insecure TLS", "127.0.0.1", "", true, false, "", ""},
		{"off-loopback insecure TLS", "cluster.example", "https", true, false, "fixture", "insecure-skip-tls-verify off loopback"},
		{"loopback HTTP via loopback proxy", "127.0.0.1", "http", false, false, "fixture", "proxy-url"},
		{"implicit loopback HTTP via loopback proxy", "127.0.0.1", "", false, false, "fixture", "proxy-url"},
		{"loopback insecure TLS via loopback proxy", "127.0.0.1", "https", true, false, "fixture", "proxy-url"},
		{"implicit loopback insecure TLS via loopback proxy", "127.0.0.1", "", true, false, "fixture", "proxy-url"},
		{"loopback HTTP via off-loopback HTTP proxy", "127.0.0.1", "http", false, false, "http://proxy.example:3128", "proxy-url"},
		{"loopback HTTP via off-loopback HTTPS proxy", "127.0.0.1", "http", false, false, "https://proxy.example:3128", "proxy-url"},
		{"loopback HTTP via off-loopback SOCKS5 proxy", "127.0.0.1", "http", false, false, "socks5://proxy.example:1080", "proxy-url"},
		{"loopback insecure TLS via off-loopback HTTP proxy", "127.0.0.1", "https", true, false, "http://proxy.example:3128", "proxy-url"},
		{"loopback insecure TLS via off-loopback HTTPS proxy", "127.0.0.1", "https", true, false, "https://proxy.example:3128", "proxy-url"},
		{"loopback insecure TLS via off-loopback SOCKS5 proxy", "127.0.0.1", "https", true, false, "socks5://proxy.example:1080", "proxy-url"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			public, private := holdKey(t)
			w := operatorWorld(t, public)
			answerHold(t, w, signedRelease(t, private, 1))
			clusterRequests := &recorder{}
			secure := row.scheme == "https" || row.scheme == "" && (row.ca || row.insecure)
			cluster := operatorTransportServer(t, clusterRequests.before(w.fixture), secure)
			address := cluster.Listener.Addr().String()
			_, port, err := net.SplitHostPort(address)
			require.NoError(t, err)
			host := net.JoinHostPort(row.host, port)
			if row.host == "127.0.0.1" {
				host = address
			}
			proxyURL, proxyRequests := operatorTransportProxy(t, map[string]string{host: address})
			proxy := row.proxy
			if proxy == "fixture" {
				proxy = proxyURL
			}
			var ca []byte
			if row.ca {
				ca = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cluster.Certificate().Raw})
			}
			server := host
			if row.scheme != "" {
				server = row.scheme + "://" + host
			}
			w.req.Kubeconfig = operatorTransportKubeconfig(t, server, proxy, ca, row.insecure, map[string]any{"token": "unusable-apply-token"})
			if row.proxy != "" && row.proxy != "fixture" {
				_, err := operatorClusterConfig(w.req.Kubeconfig)
				require.Error(t, err)
				require.Contains(t, err.Error(), "proxy-url")
			}
			if row.want == "" && proxy == "" {
				config, err := operatorClusterConfig(w.req.Kubeconfig)
				require.NoError(t, err)
				require.NotNil(t, config.Proxy, "loopback exceptions must bypass ambient proxies")
				request, err := http.NewRequest(http.MethodPost, config.Host+operatorTokenPath, nil)
				require.NoError(t, err)
				selected, err := config.Proxy(request)
				require.NoError(t, err)
				require.Nil(t, selected, "loopback exceptions must use direct transport")
			}
			result := w.run(t)
			if row.want == "" {
				requireOperatorTransportReading(t, w, result)
				require.Len(t, clusterRequests.requests(), 2)
				if proxy == "" {
					require.Empty(t, proxyRequests.requests())
				} else {
					require.Len(t, proxyRequests.requests(), 2, "verified HTTPS must use the explicit proxy")
				}
				return
			}
			require.Zero(t, w.fixture.Effects().Mints, "an untrusted operator server must be refused before IAM minting")
			noReading(t, result, ReasonTokenMint)
			require.Contains(t, result.NoReading.Message, "operator TokenRequest")
			require.Contains(t, result.NoReading.Message, "server")
			require.Contains(t, result.NoReading.Message, row.want)
			require.Empty(t, w.fixture.TokenRequests())
			require.Empty(t, clusterRequests.requests())
			require.Empty(t, proxyRequests.requests(), "an unsafe operator transport must be refused before any proxy request")
			for _, request := range w.fixture.Trace() {
				require.NotEqual(t, "/sts/token", request.Path, "an untrusted operator server must be refused before STS exchange")
			}
		})
	}
}

func TestOperatorTokenRequestUsesOnlyExplicitClusterAndMintedToken(t *testing.T) {
	t.Parallel()
	for _, auth := range []struct {
		name  string
		value func(string) map[string]any
	}{
		{"static apply token", func(string) map[string]any { return map[string]any{"token": "unusable-apply-token"} }},
		{"unreadable apply token file", func(dir string) map[string]any {
			return map[string]any{"tokenFile": filepath.Join(dir, "absent-apply-token")}
		}},
		{"apply exec plugin", func(dir string) map[string]any {
			return map[string]any{"exec": map[string]any{"apiVersion": "client.authentication.k8s.io/v1", "command": filepath.Join(dir, "absent-apply-plugin"), "interactiveMode": "Never"}}
		}},
		{"apply impersonation", func(string) map[string]any {
			return map[string]any{"token": "unusable-apply-token", "as": "unusable-apply-user", "as-groups": []string{"unusable-apply-group"}}
		}},
	} {
		t.Run(auth.name, func(t *testing.T) {
			t.Parallel()
			public, private := holdKey(t)
			w := operatorWorld(t, public)
			answerHold(t, w, signedRelease(t, private, 1))
			var mu sync.Mutex
			var impersonation []string
			cluster := operatorTransportServer(t, http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				mu.Lock()
				impersonation = append(impersonation, r.Header.Values("Impersonate-User")...)
				impersonation = append(impersonation, r.Header.Values("Impersonate-Group")...)
				mu.Unlock()
				w.fixture.ServeHTTP(out, r)
			}), true)
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cluster.Certificate().Raw})
			proxy, proxyRequests := operatorTransportProxy(t, map[string]string{"cluster.example:443": cluster.Listener.Addr().String()})
			w.req.Kubeconfig = operatorTransportKubeconfig(t, "https://cluster.example", proxy, ca, false, auth.value(t.TempDir()))
			requireOperatorTransportReading(t, w, w.run(t))
			require.Len(t, proxyRequests.requests(), 2)
			mu.Lock()
			defer mu.Unlock()
			require.Empty(t, impersonation)
		})
	}
}

func TestOperatorTokenRequestFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		location string
	}{
		{"same HTTPS host without redirect", ""},
		{"same HTTPS host 307", "/redirected-token"},
		{"HTTPS to HTTP 307", "http://target.example" + operatorTokenPath},
		{"cross-host HTTPS 307", "https://target.example" + operatorTokenPath},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			public, private := holdKey(t)
			w := operatorWorld(t, public)
			answerHold(t, w, signedRelease(t, private, 1))
			targetRequests, clusterRequests := &recorder{}, &recorder{}
			httpTarget := operatorTransportServer(t, targetRequests.before(w.fixture), false)
			httpsTarget := operatorTransportServer(t, targetRequests.before(w.fixture), true)
			cluster := operatorTransportServer(t, http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected-token" {
					targetRequests.record(r)
					r = r.Clone(r.Context())
					r.URL.Path = operatorTokenPath
				} else {
					clusterRequests.record(r)
					if row.location != "" {
						http.Redirect(out, r, row.location, http.StatusTemporaryRedirect)
						return
					}
				}
				w.fixture.ServeHTTP(out, r)
			}), true)
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cluster.Certificate().Raw})
			ca = append(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: httpsTarget.Certificate().Raw})...)
			proxy, proxyRequests := operatorTransportProxy(t, map[string]string{
				"cluster.example:443": cluster.Listener.Addr().String(),
				"target.example:80":   httpTarget.Listener.Addr().String(),
				"target.example:443":  httpsTarget.Listener.Addr().String(),
			})
			w.req.Kubeconfig = operatorTransportKubeconfig(t, "https://cluster.example", proxy, ca, false, map[string]any{"token": "unusable-apply-token"})
			result := w.run(t)
			require.Empty(t, targetRequests.requests(), "the operator sends no access token or request to a redirect target")
			if row.location == "" {
				requireOperatorTransportReading(t, w, result)
				require.Len(t, clusterRequests.requests(), 2)
				require.Len(t, proxyRequests.requests(), 2)
				return
			}
			noReading(t, result, ReasonTokenMint)
			require.Contains(t, result.NoReading.Message, "operator Kubernetes TokenRequest")
			require.Equal(t, 1, w.fixture.Effects().Mints)
			require.Zero(t, w.fixture.Effects().HoldReads)
			require.Empty(t, w.fixture.TokenRequests())
			require.Len(t, clusterRequests.requests(), 1)
			require.Len(t, proxyRequests.requests(), 1)
		})
	}
}

func TestOperatorTokenRequestRequiresAnExplicitClusterBeforeAnyMint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		edit     func(map[string]any)
		accepted bool
	}{
		{"explicit selected cluster", func(map[string]any) {}, true},
		{"missing current context", func(config map[string]any) { delete(config, "current-context") }, false},
		{"unknown current context", func(config map[string]any) { config["current-context"] = "absent-context" }, false},
		{"missing selected cluster", func(config map[string]any) { config["clusters"] = []any{} }, false},
		{"empty server", func(config map[string]any) {
			config["clusters"].([]any)[0].(map[string]any)["cluster"].(map[string]any)["server"] = ""
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			public, private := holdKey(t)
			w := operatorWorld(t, public)
			answerHold(t, w, signedRelease(t, private, 1))
			var config map[string]any
			require.NoError(t, json.Unmarshal([]byte(operatorTransportKubeconfig(t, w.req.BrokerURL, "", nil, false, map[string]any{})), &config))
			row.edit(config)
			raw, err := json.Marshal(config)
			require.NoError(t, err)
			w.req.Kubeconfig = string(raw)
			result := w.run(t)
			if row.accepted {
				requireOperatorTransportReading(t, w, result)
				return
			}
			noReading(t, result, ReasonTokenMint)
			require.Contains(t, result.NoReading.Message, "explicit kubeconfig")
			require.Zero(t, w.fixture.Effects().Mints)
			require.Empty(t, w.fixture.TokenRequests())
			for _, request := range w.fixture.Trace() {
				require.NotEqual(t, "/sts/token", request.Path)
			}
		})
	}
}
