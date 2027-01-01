package cipherclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/roundtrip"
)

const (
	tokenFileSetting = "DISPATCH_BROKER_TOKEN_FILE"
	keyFileSetting   = "DISPATCH_BROKER_DPOP_KEY_FILE"
)

func TestDispatchTokenFilesSettings(t *testing.T) {
	const pair, key = tokenFileSetting, keyFileSetting
	const public = "DISPATCH_PUBLIC_URL"
	files := map[string]string{pair: "token.txt", key: "key.pem", "DISPATCH_URL": "https://dispatch.example"}
	with := func(extra map[string]string) map[string]string {
		env := maps.Clone(files)
		for name, value := range extra {
			if value == "" {
				delete(env, name)
			} else {
				env[name] = value
			}
		}
		return env
	}
	refusalPrefix := ""
	refusals := map[string]string{}
	for _, tc := range []struct {
		name     string
		env      map[string]string
		want     TokenFiles
		problems []string
		names    []string
		absent   []string
		group    string
		set      bool
	}{
		{name: "neither file", env: map[string]string{"DISPATCH_URL": "some other credential's setting"}},
		{name: "missing key and URL", env: map[string]string{pair: "token.txt"}, problems: []string{key, "DISPATCH_URL"}, set: true},
		{name: "missing token", env: with(map[string]string{pair: ""}), problems: []string{pair}, set: true},
		{name: "missing URL", env: with(map[string]string{"DISPATCH_URL": ""}), problems: []string{"DISPATCH_URL"}, set: true},
		{name: "files and URL", env: with(map[string]string{"DISPATCH_URL": "https://dispatch.example/api///"}), want: TokenFiles{"token.txt", "key.pem", "https://dispatch.example/api", ""}, set: true},
		{name: "non HTTP URL", env: with(map[string]string{"DISPATCH_URL": "file:///example"}), names: []string{"DISPATCH_URL", "http", "https"}, absent: []string{public, "file:///example"}, group: "url", set: true},
		{name: "unparseable public URL", env: with(map[string]string{public: "http://["}), names: []string{public, "http", "https"}, absent: []string{"http://["}, group: "public", set: true},
		{name: "public port zero", env: with(map[string]string{public: "http://dispatch.example:0"}), names: []string{public, "http", "https"}, absent: []string{"dispatch.example:0"}, group: "public", set: true},
		{name: "same public origin", env: with(map[string]string{public: "https://DISPATCH.example:443/some-path"}), want: TokenFiles{"token.txt", "key.pem", "https://dispatch.example", ""}, set: true},
		{name: "public origin for Service", env: with(map[string]string{"DISPATCH_URL": "http://dispatch.namespace.svc.cluster.local:8766", public: "https://DISPATCH.example:443/some-path"}), want: TokenFiles{"token.txt", "key.pem", "http://dispatch.namespace.svc.cluster.local:8766", "https://dispatch.example"}, set: true},
		{name: "different public origin at another host", env: with(map[string]string{"DISPATCH_URL": "http://dispatch.namespace.svc.cluster.local.example", public: "https://dispatch.example"}), names: []string{"DISPATCH_URL", public, ".svc.cluster.local"}, absent: []string{"dispatch.namespace.svc.cluster.local.example"}, group: "origin", set: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, selected, err := DispatchTokenFiles(func(name string) string { return tc.env[name] })
			if got != tc.want || selected != tc.set || (err != nil) != (tc.problems != nil || tc.names != nil) {
				t.Fatalf("DispatchTokenFiles = %#v, %t, %v; want %#v, %t", got, selected, err, tc.want, tc.set)
			}
			if err == nil {
				return
			}
			if strings.ContainsAny(err.Error(), "\r\n") {
				t.Fatalf("DispatchTokenFiles: %q; want one line", err)
			}
			if tc.problems != nil {
				prefix, problems := dispatchFileProblems(t, err)
				if refusalPrefix == "" {
					refusalPrefix = prefix
				}
				if prefix != refusalPrefix {
					t.Fatalf("DispatchTokenFiles: %q begins %q; want %q, as for every other incomplete pair", err, prefix, refusalPrefix)
				}
				if !slices.Equal(problems, tc.problems) {
					t.Fatalf("DispatchTokenFiles: %q names the problems of %q; want %q", err, problems, tc.problems)
				}
				return
			}
			for _, name := range tc.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("DispatchTokenFiles: %q; want it to name %s", err, name)
				}
			}
			for _, value := range tc.absent {
				if strings.Contains(err.Error(), value) {
					t.Errorf("DispatchTokenFiles: %q names %q; want only the settings named", err, value)
				}
			}
			for group, said := range refusals {
				if (group == tc.group) != (said == err.Error()) {
					t.Errorf("DispatchTokenFiles: %q for %s, and %q for %s; want one refusal per setting problem", err, tc.group, said, group)
				}
			}
			refusals[tc.group] = err.Error()
		})
	}
	read := map[string]bool{}
	if _, _, err := DispatchTokenFiles(func(name string) string { read[name] = true; return files[name] }); err != nil {
		t.Fatalf("DispatchTokenFiles with the file pair and DISPATCH_URL alone: %v", err)
	}
	var others []string
	for name := range read {
		if _, ok := files[name]; !ok && name != public {
			others = append(others, name)
		}
	}
	slices.Sort(others)
	for _, source := range []string{BrokerURLVar, IdentityVar, "DISPATCH_TOKEN", "DISPATCH_TOKEN_BROKER"} {
		if !slices.Contains(others, source) {
			t.Errorf("DispatchTokenFiles reads %q beside the file pair; want it to read %s, which chooses another credential", others, source)
		}
	}
	for _, setting := range others {
		t.Run(setting, func(t *testing.T) {
			_, selected, err := DispatchTokenFiles(func(name string) string { return with(map[string]string{setting: " "})[name] })
			if !selected || err == nil {
				t.Fatalf("DispatchTokenFiles with %s beside the file pair = %t, %v; want it refused", setting, selected, err)
			}
			prefix, problems := dispatchFileProblems(t, err)
			if prefix != refusalPrefix || !slices.Equal(problems, []string{setting}) {
				t.Fatalf("DispatchTokenFiles: %q; want %q and the one problem of %s", err, refusalPrefix, setting)
			}
		})
	}
}

func dispatchFileProblems(t *testing.T, err error) (string, []string) {
	t.Helper()
	prefix, list, ok := strings.Cut(err.Error(), ": ")
	if !ok || !strings.Contains(prefix, tokenFileSetting) || !strings.Contains(prefix, keyFileSetting) || !strings.Contains(prefix, "DISPATCH_URL") {
		t.Fatalf("DispatchTokenFiles: %q; want the two file settings and DISPATCH_URL named before the problems", err)
	}
	var names []string
	for problem := range strings.SplitSeq(list, "; ") {
		name, _, _ := strings.Cut(problem, " ")
		names = append(names, name)
	}
	return prefix, names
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
	base := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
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
	base := roundtrip.Func(func(*http.Request) (*http.Response, error) {
		t.Error("an invalid credential or foreign request reached the base transport")
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	rt, err := NewTokenFilesTransport(files, base)
	if err != nil {
		t.Fatal("the transport refused valid settings")
	}
	said := map[string]string{}
	for _, tc := range []struct {
		name, token string
		key         []byte
		setting     string
		group       string
	}{
		{"blank", " \r\n", validKey, tokenFileSetting, "no token"},
		{"space", "example\u2003value", validKey, tokenFileSetting, "space in the token"},
		{"control", "example\u0085value", validKey, tokenFileSetting, "space in the token"},
		{"embedded junk", "example", append([]byte("junk\n"), validKey...), keyFileSetting, "not one PEM key"},
		{"two PEM blocks", "example", append(append([]byte{}, validKey...), validKey...), keyFileSetting, "not one PEM key"},
		{"invalid DER", "example", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("abc")}), keyFileSetting, "not PKCS#8"},
		{"other curve", "example", credentialPEM(t, p384), keyFileSetting, "P-384"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credentialFileWrite(t, files.TokenFile, []byte(tc.token))
			credentialFileWrite(t, files.KeyFile, tc.key)
			_, err := credentialCall(t.Context(), rt, files.URL)
			if err == nil || !strings.Contains(err.Error(), tc.setting) || strings.ContainsAny(err.Error(), "\r\n") {
				t.Fatalf("request: %v; want a one-line refusal naming %s", err, tc.setting)
			}
			other := tokenFileSetting
			if tc.setting == other {
				other = keyFileSetting
			}
			for _, leak := range []string{other, dir, "example\u2003value", "example\u0085value", "YWJj"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("request: %q names %q", err, leak)
				}
			}
			if tc.group == "P-384" && !strings.Contains(err.Error(), "P-384") {
				t.Fatalf("request: %q; want the key's curve, P-384, named", err)
			}
			for group, before := range said {
				if (group == tc.group) != (before == err.Error()) {
					t.Errorf("request: %q for %s, and %q for %s; want one refusal per fault", err, tc.group, before, group)
				}
			}
			said[tc.group] = err.Error()
		})
	}
	for _, path := range []string{files.TokenFile, files.KeyFile} {
		if err := os.Remove(path); err != nil {
			t.Fatal("could not remove fixture file")
		}
	}
	foreign, err := credentialCall(t.Context(), rt, "https://other.example")
	if foreign != 0 || err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "DISPATCH_URL") ||
		!strings.Contains(err.Error(), "(https://dispatch.example)") || !strings.Contains(err.Error(), "https://other.example") {
		t.Errorf("request for another origin: %v; want it refused before the files were read, naming DISPATCH_URL's origin and the request's", err)
	}
	_, err = credentialCall(t.Context(), rt, files.URL)
	if !errors.Is(err, syscall.ENOENT) || !strings.Contains(err.Error(), "(ENOENT)") || !strings.Contains(err.Error(), tokenFileSetting) || strings.Contains(err.Error(), dir) {
		t.Errorf("request with no token file: %v; want ENOENT for %s, and not the path", err, tokenFileSetting)
	}
}
