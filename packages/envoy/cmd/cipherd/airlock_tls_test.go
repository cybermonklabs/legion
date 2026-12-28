package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
)

func TestAirlockTLSListenerRefusesCleartext(t *testing.T) {
	t.Parallel()
	certFixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer certFixture.Close()
	serve := func(t *testing.T, ln net.Listener) string {
		t.Helper()
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "fixture reached")
		}), ReadHeaderTimeout: time.Second}
		t.Cleanup(func() { server.Close() })
		go func() { _ = server.Serve(ln) }()
		return ln.Addr().String()
	}
	refusesCleartext := func(t *testing.T, addr string) bool {
		t.Helper()
		clear := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}}
		resp, err := clear.Get("http://" + addr)
		if err != nil {
			t.Fatalf("cleartext request to %s: %v; want an answer", addr, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return err == nil && resp.StatusCode == http.StatusBadRequest && string(body) != "fixture reached"
	}

	t.Run("the control: a listener that takes cleartext fails the check", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if refusesCleartext(t, serve(t, ln)) {
			t.Fatal("the check says a cleartext listener refuses cleartext; it cannot tell the TLS port from one")
		}
	})

	ln, err := listenAirlockTLS("127.0.0.1:0", certFixture.TLS.Certificates[0])
	if err != nil {
		t.Fatal(err)
	}
	addr := serve(t, ln)
	if !refusesCleartext(t, addr) {
		t.Fatal("the TLS listener answered a cleartext request; want 400 before the handler")
	}
	secure := certFixture.Client()
	secure.Timeout = 2 * time.Second
	resp, err := secure.Get("https://" + addr)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 || string(body) != "fixture reached" {
		t.Fatalf("TLS request got %q, %v", body, err)
	}
}

func TestAirlockTLSSettingsAreAllOrNothing(t *testing.T) {
	certFile, keyFile, roots := writeAirlockKeyPair(t)
	full := config.Config{AirlockTLSListenAddr: "127.0.0.1:0", AirlockTLSCertFile: certFile, AirlockTLSKeyFile: keyFile}
	proxied := []string{"profile"}

	if bind, err := airlockTLSBind(config.Config{}, proxied); bind != nil || err != nil {
		t.Fatalf("no TLS settings = %v, %v; want no second port and no error", bind != nil, err)
	}
	for name, cfg := range map[string]config.Config{
		"no address":             {AirlockTLSCertFile: certFile, AirlockTLSKeyFile: keyFile},
		"no cert":                {AirlockTLSListenAddr: "127.0.0.1:0", AirlockTLSKeyFile: keyFile},
		"no key":                 {AirlockTLSListenAddr: "127.0.0.1:0", AirlockTLSCertFile: certFile},
		"key is the certificate": {AirlockTLSListenAddr: "127.0.0.1:0", AirlockTLSCertFile: certFile, AirlockTLSKeyFile: certFile},
	} {
		if _, err := airlockTLSBind(cfg, proxied); err == nil {
			t.Errorf("%s: the broker would start; want a refusal", name)
		}
	}
	if _, err := airlockTLSBind(full, nil); err == nil {
		t.Error("TLS settings with no proxy profiles: the broker would start; want a refusal")
	}

	bind, err := airlockTLSBind(full, proxied)
	if err != nil || bind == nil {
		t.Fatalf("all three settings = %v, %v; want a TLS port", bind != nil, err)
	}
	ln, err := bind()
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.(*tls.Conn).Handshake()
			conn.Close()
		}
	}()
	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{ServerName: "airlock.test", RootCAs: roots, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("TLS to the bound port with the configured certificate: %v", err)
	}
	conn.Close()
}

func writeAirlockKeyPair(t *testing.T) (certFile, keyFile string, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"airlock.test"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	roots = x509.NewCertPool()
	roots.AddCert(cert)
	return certFile, keyFile, roots
}
