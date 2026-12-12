package secretstest

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"os"
	"reflect"
	"testing"
)

// TestARequestWithoutThePodsTokenIsRefusedAndChangesNothing: the stand-in answers 401 to a create
// and a TokenRequest that carry no bearer or another token than the pod's, records each with that
// status, makes no account and issues no token for them, as the cluster's API refuses a caller it
// cannot authenticate. A later read with the pod's token finds no account. A stand-in that served
// such a request would let a minter that lost the pod's token pass every test that uses it.
func TestARequestWithoutThePodsTokenIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	cluster := NewKubernetes(t, KubernetesOptions{Issuer: "https://cluster.example"})
	authority, err := os.ReadFile(cluster.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authority) {
		t.Fatal("the stand-in's CA file holds no certificate")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	send := func(method, path, bearer string, body []byte) int {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, "https://"+cluster.Address+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return response.StatusCode
	}
	const name = "azure.example.probe"
	create := []byte(`{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"` + name + `","namespace":"cipher-azure"}}`)
	tokenRequest := []byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"TokenRequest","spec":{"audiences":["` + ExchangeAudience + `"],"expirationSeconds":3600}}`)
	for _, bearer := range []string{"", "another-pod-token"} {
		if got := send(http.MethodPost, ServiceAccountsPath, bearer, create); got != http.StatusUnauthorized {
			t.Errorf("a create with the bearer %q answered %d; want 401", bearer, got)
		}
	}
	cluster.Hold("azure.theorem.read")
	if got := send(http.MethodPost, ServiceAccountsPath+"/azure.theorem.read/token", "", tokenRequest); got != http.StatusUnauthorized {
		t.Errorf("a TokenRequest with no bearer for an account the stand-in holds answered %d; want 401", got)
	}
	if issued := cluster.LastIssued(); issued != "" {
		t.Error("the stand-in issued a token to a request without the pod's token")
	}
	if got := send(http.MethodGet, ServiceAccountsPath+"/"+name, PodToken, nil); got != http.StatusNotFound {
		t.Errorf("a read with the pod's token of the account the refused creates named answered %d; want 404", got)
	}
	refusedToken := RequestToken("azure.theorem.read")
	refusedToken.Status = http.StatusUnauthorized
	want := []Call{
		CreateAccount(name, http.StatusUnauthorized),
		CreateAccount(name, http.StatusUnauthorized),
		refusedToken,
		GetAccount(name, http.StatusNotFound),
	}
	if got := cluster.Recorded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the stand-in recorded %+v; want %+v", got, want)
	}
}
