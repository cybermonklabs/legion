package dispatchtool

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// The CLI has a file-based DPoP client, but the daemon's key and the delegated token must
// never leave this process. Give this one CLI process a capability for a loopback server
// instead. Only the upstream transport knows the delegation credential.
func dispatchBridge(ctx context.Context, rawURL string, transport http.RoundTripper, run func(string, string) Result) Result {
	upstream, err := url.Parse(rawURL)
	if err != nil || upstream.Host == "" || (upstream.Scheme != "https" && upstream.Scheme != "http") || upstream.User != nil || transport == nil {
		return Result{Output: "refused: invalid delegated Dispatch transport", Exit: -1}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return Result{Output: "refused: cannot open the delegated Dispatch transport", Exit: -1}
	}
	capability := rand.Text()
	authorization := "Bearer " + capability
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(upstream)
			// Nothing that routes, authenticates, or forwards a request comes from the CLI.
			for name := range req.Out.Header {
				switch name {
				case "Accept", "Accept-Language", "Content-Type", "Dispatch-Asks", "Idempotency-Key", "If-Match", "If-Modified-Since", "If-None-Match", "User-Agent":
				default:
					delete(req.Out.Header, name)
				}
			}
		},
		ModifyResponse: func(response *http.Response) error {
			if response.StatusCode >= 300 && response.StatusCode < 400 {
				return errors.New("delegated Dispatch transport refuses redirects")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			// Do not print transport errors, request headers, or upstream redirect locations.
			http.Error(w, "delegated Dispatch request could not be sent", http.StatusBadGateway)
		},
	}
	server := &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			auth := req.Header.Values("Authorization")
			if len(auth) != 1 || subtle.ConstantTimeCompare([]byte(auth[0]), []byte(authorization)) != 1 {
				http.Error(w, "not authorized for the Dispatch tool", http.StatusUnauthorized)
				return
			}
			if req.URL.IsAbs() || req.Method == http.MethodConnect || !strings.HasPrefix(req.URL.Path, "/api/v1/") {
				http.Error(w, "not a Dispatch API request", http.StatusBadRequest)
				return
			}
			proxy.ServeHTTP(w, req)
		}),
	}
	defer server.Close()
	// Close the listener even when the command returns before Serve has registered it.
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()
	result := run("http://"+listener.Addr().String(), capability)
	result.Output = strings.ReplaceAll(result.Output, capability, "[redacted]")
	return result
}
