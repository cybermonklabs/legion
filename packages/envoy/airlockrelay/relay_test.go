package airlockrelay_test

import (
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/airlockrelay"
)

func TestFixedVerifiedProxyPeer(t *testing.T) {
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer other.Close()
	airlock := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.Header.Get("Proxy-Authorization") != "Basic Zml4dHVyZTpmaXh0dXJl" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Host != "allowed.example" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		io.WriteString(w, "airlock fixture")
	}))
	defer airlock.Close()

	roots := x509.NewCertPool()
	roots.AddCert(airlock.Certificate())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	relay, err := airlockrelay.Start(ctx, airlock.URL, roots)
	if err != nil {
		t.Fatal(err)
	}
	if !net.ParseIP(relay.Hostname()).IsLoopback() || relay.Scheme != "http" {
		t.Fatalf("relay endpoint = %s; want plain HTTP on loopback", relay)
	}
	// Check routing on a fresh connection for each destination.
	tr := &http.Transport{Proxy: http.ProxyURL(relay), DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	for _, tc := range []struct {
		name, target string
		status       int
		body         string
	}{
		{"allowed", "http://allowed.example/path", http.StatusOK, "airlock fixture"},
		{"different target must not choose the TLS peer", strings.Replace(other.URL, "https:", "http:", 1), http.StatusForbidden, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, tc.target, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Proxy-Authorization", "Basic Zml4dHVyZTpmaXh0dXJl")
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != tc.status || string(body) != tc.body {
				t.Fatalf("response = %d %q, %v; want %d %q", res.StatusCode, body, err, tc.status, tc.body)
			}
		})
	}
}

func TestWrongProxyCertificateNameIsRefused(t *testing.T) {
	called := make(chan struct{}, 1)
	reached := make(chan struct{}, 1)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			select {
			case reached <- struct{}{}:
			default:
			}
		}
	}
	upstream.StartTLS()
	defer upstream.Close()
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	outer, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	// This address reaches the same socket. Only the certificate name changes.
	outer.Host = net.JoinHostPort("localhost", outer.Port())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	relay, err := airlockrelay.Start(ctx, outer.String(), roots)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{Proxy: http.ProxyURL(relay)}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	res, err := client.Get("http://allowed.example/")
	if err == nil {
		res.Body.Close()
		t.Fatalf("wrong-name certificate reached the proxy: HTTP %d", res.StatusCode)
	}
	select {
	case <-called:
		t.Fatal("proxy handled a request despite its wrong certificate name")
	default:
	}
	select {
	case <-reached:
	default:
		t.Fatal("the relay never connected to the upstream, so its certificate name was not what refused it")
	}
}
