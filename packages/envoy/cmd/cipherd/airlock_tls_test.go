package main

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAirlockTLSListenerRefusesCleartext(t *testing.T) {
	certFixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer certFixture.Close()
	ln, err := listenAirlockTLS("127.0.0.1:0", certFixture.TLS.Certificates[0])
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "fixture reached")
	}), ReadHeaderTimeout: time.Second}
	defer server.Close()
	go func() { _ = server.Serve(ln) }()

	clear := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}}
	if resp, err := clear.Get("http://" + ln.Addr().String()); err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("cleartext request got %d; want refusal", resp.StatusCode)
		}
	}
	secure := certFixture.Client()
	secure.Timeout = 2 * time.Second
	resp, err := secure.Get("https://" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 || string(body) != "fixture reached" {
		t.Fatalf("TLS request got %q, %v", body, err)
	}
}
