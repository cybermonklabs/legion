package policy

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	jose "github.com/go-jose/go-jose/v4"
)

func TestSealedGitHubProfileRequiresReadOnlyRepositoryScopeAndKeepsTheProxy(t *testing.T) {
	private, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	spki := base64.StdEncoding.EncodeToString(der)
	file := `{"profiles":[{"name":"SCOPED_APP","source":"APP","tier":"agent","requesters":["operator"],` +
		`"github":{"accounts":["example"],"repositories":["example/repo"],"permissions":{"metadata":"read","contents":"read"},"value":"token",` +
		`"sealPublicKey":"` + spki + `"},"proxy":{"hosts":["api.github.com"],"headers":["Authorization"]}}]}`
	p, err := ParseProfiles([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	profile := p.Lookup("SCOPED_APP")
	if profile == nil || profile.GitHub == nil {
		t.Fatal("cannot find the sealed GitHub profile")
	}
	token := "ghs_123_" + strings.Repeat("x", 600)
	body, err := json.Marshal(map[string]string{"token": token, "nonce": strings.Repeat("a", 32)})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := profile.GitHub.Seal(body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, token) {
		t.Fatal("a sealed release contains plaintext")
	}
	object, err := jose.ParseEncrypted(sealed, []jose.KeyAlgorithm{jose.RSA_OAEP_256}, []jose.ContentEncryption{jose.A256GCM})
	if err != nil {
		t.Fatal(err)
	}
	out, err := object.Decrypt(private)
	if err != nil || string(out) != string(body) {
		t.Fatal("the configured private key did not recover the exact payload")
	}
	for _, c := range []struct{ old, replacement string }{
		{`"contents":"read"`, `"contents":"write"`},
		{`"repositories":["example/repo"],`, ""},
		{`"value":"token"`, `"value":"installations"`},
		{`,"proxy":{"hosts":["api.github.com"],"headers":["Authorization"]}`, ""},
		{spki, "not-a-public-key"},
	} {
		if _, err := ParseProfiles([]byte(strings.Replace(file, c.old, c.replacement, 1))); err == nil {
			t.Errorf("sealed profile accepted %q", c.replacement)
		}
	}
}
