package proxyrulestest_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

const (
	servingPool   = "projects/example-project/locations/us-west1/caPools/proxy"
	candidatePool = "projects/example-project/locations/us-west1/caPools/proxy-next"
	otherPool     = "projects/example-project/locations/us-west1/caPools/other"
)

func answered(t *testing.T, stand *proxyrulestest.CAStand, path, query string, body any) []byte {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	if !stand.Answer(recorder, nil, proxyrulestest.Request{Method: http.MethodPost, Path: path, Query: query, Body: string(encoded)}) {
		t.Fatalf("POST %s: the stand left it to the service", path)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST %s = %d %s; want 200", path, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

// issuedFrom is the intermediate pool issues for a new key, checked against the stand's root.
func issuedFrom(t *testing.T, stand *proxyrulestest.CAStand, pool string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	answer := answered(t, stand, "/v1/"+pool+"/certificates", "certificateId=one", map[string]string{
		"pemCsr":   string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})),
		"lifetime": "604800s",
	})
	var issued struct {
		PEMCertificate string `json:"pemCertificate"`
	}
	if err := json.Unmarshal(answer, &issued); err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(issued.PEMCertificate))
	if block == nil {
		t.Fatalf("the pool %s answered no PEM certificate: %s", pool, answer)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := cert.CheckSignatureFrom(stand.Root().Certificate()); err != nil {
		t.Fatalf("the intermediate of the pool %s is not under the stand's root: %v", pool, err)
	}
	return cert
}

func TestEachPoolOfTheCAStandIssuesForItsOwnPolicy(t *testing.T) {
	t.Parallel()
	stand, err := proxyrulestest.NewCAStand(proxyrulestest.CAOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wants := func(step string, names map[string][]string) {
		t.Helper()
		for pool, want := range names {
			if got := issuedFrom(t, stand, pool).PermittedDNSDomains; !slices.Equal(got, want) {
				t.Errorf("%s: the pool %s issued for %v; want %v", step, pool, got, want)
			}
		}
	}
	served, next := []string{"s.airlock.test"}, []string{"s.airlock.test", "t.airlock.test"}

	if got, want := string(answered(t, stand, "/policy", "", map[string]any{"names": served})), "{\"names\":[\"s.airlock.test\"]}\n"; got != want {
		t.Errorf("POST /policy with no pool answered %q; want %q", got, want)
	}
	wants("a policy with no pool", map[string][]string{servingPool: served, candidatePool: served, otherPool: served})

	answered(t, stand, "/policy", "", map[string]any{"pool": candidatePool, "names": next})
	wants("a policy of the candidate's pool", map[string][]string{servingPool: served, candidatePool: next, otherPool: served})

	moved := []string{"u.airlock.test"}
	stand.SetNames(moved)
	wants("another policy with no pool", map[string][]string{servingPool: moved, candidatePool: next, otherPool: moved})

	stand.SetPoolNames(candidatePool, nil)
	wants("the candidate's policy taken away", map[string][]string{candidatePool: moved})
}
