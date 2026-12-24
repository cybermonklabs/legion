package actors

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"golang.org/x/oauth2"
	"google.golang.org/grpc"
)

type volumeControl struct{ ateapi.ControlClient }

func (volumeControl) GetExternalVolume(context.Context, *ateapi.GetExternalVolumeRequest, ...grpc.CallOption) (*ateapi.ExternalVolume, error) {
	return &ateapi.ExternalVolume{Metadata: &ateapi.ResourceMetadata{Name: "data", Atespace: "legion-example", Uid: "volume-a"},
		Status: &ateapi.ExternalVolumeStatus{Csi: &ateapi.CsiVolumeStatus{}}}, nil
}

func TestActorVolumeIssuerRefusesWrongPeerAndOwnership(t *testing.T) {
	actor := &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Name: "issue-a", Atespace: "legion-example", Uid: "actor-a"},
		Status: &ateapi.ActorStatus{ExternalVolumes: []*ateapi.ActorExternalVolume{{ExternalVolume: &ateapi.ObjectRef{Name: "data", Atespace: "legion-example"}}}}}
	dir := t.TempDir()
	ca := filepath.Join(dir, "issuer-ca.pem")
	write := func(file string, body []byte) {
		t.Helper()
		if err := os.WriteFile(file, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	var owner, volume = "actor-a", "volume-a"
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		var got claimRequest
		if r.Method != http.MethodPost || r.URL.Path != "/v1/actor-claims" || json.NewDecoder(r.Body).Decode(&got) != nil ||
			got != (claimRequest{ActorUID: "actor-a", ActorName: "issue-a", Atespace: "legion-example", Purpose: "start-token"}) {
			http.Error(w, "wrong request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(claimAnswer{ActorUID: owner, ExternalVolumeUID: volume, Namespace: startTokenNamespace,
			ClaimName: "actor-test", ClaimUID: "claim-a", VolumeName: "pv-a", ReadOnly: new(false)})
	}))
	defer issuer.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issuer.Certificate().Raw})
	write(ca, cert)
	token := &oauth2.Token{AccessToken: "first"}
	source := oauth2.StaticTokenSource(token)
	if err := checkVolumeIssuerOrigin(issuer.URL, issuer.URL+"/"); err == nil {
		t.Fatal("issuer accepted an audience different from its exact origin")
	}
	if err := checkVolumeIssuerOrigin(issuer.URL+"/v1/actor-claims", issuer.URL+"/v1/actor-claims"); err == nil {
		t.Fatal("issuer accepted an origin with a path")
	}
	client, err := volumeClaimClient(issuer.URL, ca, volumeControl{}, source)
	if err != nil {
		t.Fatal(err)
	}
	if claim, err := client.StartTokenClaim(t.Context(), actor); err != nil || claim.ClaimName != "actor-test" {
		t.Fatalf("trusted claim = %+v, %v", claim, err)
	}
	token.AccessToken = "rotated"
	if _, err := client.StartTokenClaim(t.Context(), actor); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "Bearer first" || seen[1] != "Bearer rotated" {
		t.Fatalf("claims did not use the current identity token: received %d requests", len(seen))
	}
	owner = "actor-other"
	if _, err := client.StartTokenClaim(t.Context(), actor); err == nil {
		t.Fatal("foreign actor claim accepted")
	}
	owner, volume = "actor-a", "volume-other"
	if _, err := client.StartTokenClaim(t.Context(), actor); err == nil {
		t.Fatal("foreign volume claim accepted")
	}
	write(ca, newTestServingCA(t))
	wrongRoots, err := volumeClaimClient(issuer.URL, ca, volumeControl{}, source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrongRoots.StartTokenClaim(t.Context(), actor); err == nil || len(seen) != 4 {
		t.Fatalf("wrong CA reached issuer: %v, %d requests", err, len(seen))
	}
}

func newTestServingCA(t *testing.T) []byte {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
