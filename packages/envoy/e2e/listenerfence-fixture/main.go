// listenerfence-fixture provides TLS termination and runner-side actor provisioning.
package main

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)
var dispatchProjectRoute = regexp.MustCompile(`^/api/(v1/projects/[A-Z0-9-]+/membership|v2/projects/[A-Z0-9-]+/privacy-state(/acks/envoy-listener)?)$`)

func front(mode string) error {
	upstream := &url.URL{Scheme: "http", Host: "127.0.0.1:13380"}
	addr := ":4341"
	if mode == "dispatch" {
		upstream.Host = "127.0.0.1:18777"
		addr = ":4342"
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(upstream)
	}}
	s := http.Server{Addr: addr, ReadHeaderTimeout: 5*time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode == "dispatch" && r.URL.Path != "/healthz" {
			// The dev sign-in and mint routes are reachable only via a separate
			// loopback kubectl port-forward; never proxy cookies or those routes.
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") ||
				(r.URL.Path != "/api/v1/whoami" && r.URL.Path != "/api/v1/access/person" && !dispatchProjectRoute.MatchString(r.URL.Path)) {
				http.NotFound(w, r)
				return
			}
			r.Header.Del("Cookie")
		}
		proxy.ServeHTTP(w, r)
	})}
	return s.ListenAndServeTLS("/fixture-tls/tls.crt", "/fixture-tls/tls.key")
}

func main() {
	var err error
	switch {
	case len(os.Args) == 3 && os.Args[1] == "front" && (os.Args[2] == "broker" || os.Args[2] == "dispatch"):
		err = front(os.Args[2])
	case len(os.Args) == 2 && os.Args[1] == "actors":
		err = provisionActors()
	default:
		err = fmt.Errorf("expected front broker, front dispatch, or actors")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
