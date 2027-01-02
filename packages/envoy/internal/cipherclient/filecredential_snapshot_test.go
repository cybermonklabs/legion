package cipherclient

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
)

func TestDispatchFileCredentialSnapshotKeepsTokenAndKey(t *testing.T) {
	dir := t.TempDir()
	files := TokenFiles{
		TokenFile: filepath.Join(dir, "token"), KeyFile: filepath.Join(dir, "key"),
		URL: "http://dispatch.namespace.svc.cluster.local", ProofOrigin: "https://dispatch.example",
	}
	original := testKey(t)
	credentialFileWrite(t, files.TokenFile, []byte("example-one"))
	credentialFileWrite(t, files.KeyFile, credentialPEM(t, original))
	var proofs []string
	base := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "DPoP example-one" {
			t.Error("A retry used the replacement token")
		}
		proof := r.Header.Get("DPoP")
		assertCredentialProof(t, "DPoP example-one", proof, "GET", "https://dispatch.example/route", original)
		proofs = append(proofs, proof)
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	})
	transport, err := NewTokenFilesSnapshotTransport(files, base, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := credentialCall(t.Context(), transport, files.URL+"/route"); err != nil {
		t.Fatal(err)
	}
	credentialFileWrite(t, files.TokenFile, []byte("example-two"))
	credentialFileWrite(t, files.KeyFile, credentialPEM(t, testKey(t)))
	if _, err := credentialCall(t.Context(), transport, files.URL+"/route"); err != nil {
		t.Fatal(err)
	}
	if len(proofs) != 2 || proofs[0] == proofs[1] {
		t.Fatal("Expected a fresh proof for each of the two exchanges")
	}
}
