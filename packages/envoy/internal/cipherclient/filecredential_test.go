package cipherclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDispatchTokenFilesSettings(t *testing.T) {
	const combined = "DISPATCH_BROKER_TOKEN_FILE and DISPATCH_BROKER_DPOP_KEY_FILE go together, with DISPATCH_URL, as the dispatch command's only Dispatch credential: "
	const pair = "DISPATCH_BROKER_TOKEN_FILE"
	const key = "DISPATCH_BROKER_DPOP_KEY_FILE"
	for _, tc := range []struct {
		name    string
		env     map[string]string
		want    TokenFiles
		wantErr string
		set     bool
	}{
		{name: "neither file", env: map[string]string{"DISPATCH_URL": "some other credential's setting"}},
		{name: "missing key and URL", env: map[string]string{pair: "token.txt"}, wantErr: combined + key + " is not set; DISPATCH_URL is not set", set: true},
		{name: "missing token", env: map[string]string{key: "key.pem", "DISPATCH_URL": "https://dispatch.example"}, wantErr: combined + pair + " is not set", set: true},
		{name: "missing URL", env: map[string]string{pair: "token.txt", key: "key.pem"}, wantErr: combined + "DISPATCH_URL is not set", set: true},
		{name: "files and URL", env: map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "https://dispatch.example/api///"}, want: TokenFiles{"token.txt", "key.pem", "https://dispatch.example/api", ""}, set: true},
		{name: "non HTTP URL", env: map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "file:///example"}, wantErr: "DISPATCH_URL must be an http or https URL", set: true},
		{name: "unparseable public URL", env: map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "https://dispatch.example", "DISPATCH_PUBLIC_URL": "http://["}, wantErr: "DISPATCH_PUBLIC_URL must be an http or https URL", set: true},
		{name: "public port zero", env: map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "https://dispatch.example", "DISPATCH_PUBLIC_URL": "http://dispatch.example:0"}, wantErr: "DISPATCH_PUBLIC_URL must be an http or https URL", set: true},
		{name: "same public origin", env: map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "https://dispatch.example", "DISPATCH_PUBLIC_URL": "https://DISPATCH.example:443/some-path"}, want: TokenFiles{"token.txt", "key.pem", "https://dispatch.example", ""}, set: true},
		{name: "public origin for Service", env: map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "http://dispatch.namespace.svc.cluster.local:8766", "DISPATCH_PUBLIC_URL": "https://DISPATCH.example:443/some-path"}, want: TokenFiles{"token.txt", "key.pem", "http://dispatch.namespace.svc.cluster.local:8766", "https://dispatch.example"}, set: true},
		{name: "different public origin at another host", env: map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "http://dispatch.namespace.svc.cluster.local.example", "DISPATCH_PUBLIC_URL": "https://dispatch.example"}, wantErr: "DISPATCH_URL is neither on DISPATCH_PUBLIC_URL's origin nor at a Kubernetes Service name (a host that ends in .svc.cluster.local), and beside the token files it must be one of the two: each proof the token files sign names DISPATCH_PUBLIC_URL's origin, and the dispatch command sends such a proof to that origin or to a Service name alone, never to another server", set: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, selected, err := DispatchTokenFiles(func(name string) string { return tc.env[name] })
			message := ""
			if err != nil {
				message = err.Error()
			}
			if got != tc.want || selected != tc.set || message != tc.wantErr {
				t.Error("file credential resolution differed from the Dispatch rules")
			}
		})
	}
	for _, setting := range []string{"DISPATCH_TOKEN_BROKER", "DISPATCH_TOKEN_BROKER_READ", "DISPATCH_TOKEN_BROKER_AS_OF", "DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE", "AGENT_SECRETS_URL", "AGENT_SECRETS_MACHINE_IDENTITY"} {
		t.Run(setting, func(t *testing.T) {
			env := map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "https://dispatch.example", setting: " "}
			_, selected, err := DispatchTokenFiles(func(name string) string { return env[name] })
			if !selected || err == nil || err.Error() != combined+setting+" is set" {
				t.Error("a setting beside the file pair was not refused")
			}
		})
	}
}

func credentialFileWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal("could not write a credential fixture")
	}
}

func credentialPEM(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("could not marshal fixture key")
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func TestDispatchFileCredentialReadsBothFilesAndSignsThePublicOrigin(t *testing.T) {
	dir := t.TempDir()
	files := TokenFiles{TokenFile: filepath.Join(dir, "token.txt"), KeyFile: filepath.Join(dir, "key.pem"), URL: "http://dispatch.namespace.svc.cluster.local/api", ProofOrigin: "https://dispatch.example"}
	key := testKey(t)
	wantAuthorization := "DPoP example-one"
	count := 0
	base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		count++
		if r.URL.Host != "dispatch.namespace.svc.cluster.local" || r.Header.Get("Authorization") != wantAuthorization {
			t.Error("transport did not send to the service with the current token")
		}
		assertCredentialProof(t, r.Header.Get("Authorization"), r.Header.Get("DPoP"), "GET", "https://dispatch.example/api/a%2Fb", key)
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	rt, err := NewTokenFilesTransport(files, base)
	if err != nil {
		t.Fatal("the transport refused valid settings")
	}
	credentialFileWrite(t, files.TokenFile, []byte(" \nexample-one\n"))
	credentialFileWrite(t, files.KeyFile, credentialPEM(t, key))
	if _, err := credentialCall(t.Context(), rt, files.URL+"/a%2Fb?q=hidden#fragment"); err != nil {
		t.Error("first request failed")
	}
	key = testKey(t)
	wantAuthorization = "DPoP example-two"
	credentialFileWrite(t, files.TokenFile, []byte("example-two"))
	credentialFileWrite(t, files.KeyFile, credentialPEM(t, key))
	if _, err := credentialCall(t.Context(), rt, files.URL+"/a%2Fb"); err != nil {
		t.Error("request after replacing the files failed")
	}
	if count != 2 {
		t.Errorf("sent %d requests, want 2", count)
	}
}

func TestDispatchFileCredentialRefusesMalformedFilesAndForeignOrigin(t *testing.T) {
	dir := t.TempDir()
	files := TokenFiles{TokenFile: filepath.Join(dir, "token.txt"), KeyFile: filepath.Join(dir, "key.pem"), URL: "https://dispatch.example"}
	validKey := credentialPEM(t, testKey(t))
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal("could not generate fixture key")
	}
	base := roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("an invalid credential or foreign request reached the base transport")
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	rt, err := NewTokenFilesTransport(files, base)
	if err != nil {
		t.Fatal("the transport refused valid settings")
	}
	const keyFormat = "which does not hold one P-256 private key in PKCS#8 PEM"
	for _, tc := range []struct {
		name, token string
		key         []byte
		want        string
	}{
		{"blank", " \r\n", validKey, "which holds no token: it is empty or blank"},
		{"space", "example\u2003value", validKey, "which holds whitespace or a control character inside its token"},
		{"control", "example\u0085value", validKey, "which holds whitespace or a control character inside its token"},
		{"embedded junk", "example", append([]byte("junk\n"), validKey...), keyFormat},
		{"two PEM blocks", "example", append(append([]byte{}, validKey...), validKey...), keyFormat},
		{"invalid DER", "example", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("abc")}), "does not parse as a PKCS#8 PEM private key"},
		{"other curve", "example", credentialPEM(t, p384), "is not a P-256 key (EC P-384), and a DPoP proof is signed ES256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credentialFileWrite(t, files.TokenFile, []byte(tc.token))
			credentialFileWrite(t, files.KeyFile, tc.key)
			_, err := credentialCall(t.Context(), rt, files.URL)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "example\u2003value") || strings.Contains(err.Error(), "example\u0085value") || strings.Contains(err.Error(), "YWJj") {
				t.Error("file refusal was missing or did not use the safe form")
			}
		})
	}
	for _, path := range []string{files.TokenFile, files.KeyFile} {
		if err := os.Remove(path); err != nil {
			t.Fatal("could not remove fixture file")
		}
	}
	if _, err := credentialCall(t.Context(), rt, "https://other.example"); err == nil || !strings.Contains(err.Error(), "goes to DISPATCH_URL's origin (https://dispatch.example) alone, and this request is for https://other.example") {
		t.Error("foreign request was not refused before the files were read")
	}
	if _, err := credentialCall(t.Context(), rt, files.URL); err == nil || !strings.Contains(err.Error(), "which could not be read (ENOENT)") {
		t.Error("missing file refusal did not carry the safe operating-system code")
	}
}
