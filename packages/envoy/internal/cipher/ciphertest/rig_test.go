// packages/envoy/internal/cipher/ciphertest/rig_test.go

package ciphertest

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestNewRigConnectsAndServesHealthz is the rig's own smoke test: NewRig migrates a real schema
// and mounts a real broker that answers its public healthz route.
func TestNewRigConnectsAndServesHealthz(t *testing.T) {
	rig := NewRig(t)
	var servingDatabase, servingLogin, adminDatabase, adminLogin string
	if err := rig.Store.Pool.QueryRow(t.Context(), `select current_database(), current_user`).Scan(&servingDatabase, &servingLogin); err != nil {
		t.Fatalf("read the serving connection's identity: %v", err)
	}
	if err := rig.Admin.QueryRow(t.Context(), `select current_database(), current_user`).Scan(&adminDatabase, &adminLogin); err != nil {
		t.Fatalf("read the administrator connection's identity: %v", err)
	}
	if servingDatabase != adminDatabase || servingLogin == adminLogin {
		t.Fatalf("serving uses %s as %s and administrator uses %s as %s; want separate logins on one database",
			servingDatabase, servingLogin, adminDatabase, adminLogin)
	}
	status, body := rig.Req(t, http.MethodGet, "/healthz", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200: %s", status, body)
	}
}

// TestTheRigsIdentitiesStopReadingTheirIssuersWhenTheirTestEnds: a registry newIdentities boots
// for a test, naming a second cluster issuer whose discovery document it cannot read, reads that
// issuer again in the background (oidc.IssuerSet.Run) while the test runs, and stops once the test
// has ended (bootIdentities). A read that outlived its test went on to the closed issuer's
// address, where a later test's server on the same port counted a request it never made
// (INFRA-6469). The control is the read seen running inside the test, so a frame renamed from
// under issuerReadFrame fails the test rather than passing it. Named revert: boot on
// context.Background() (bootIdentities), and the read still runs after the test has ended.
func TestTheRigsIdentitiesStopReadingTheirIssuersWhenTheirTestEnds(t *testing.T) {
	second := oidctest.New(t)
	second.FailDiscovery(http.StatusServiceUnavailable)
	before := goroutinetest.Running(issuerReadFrame)
	var reads []uint64
	t.Run("a registry that cannot read its second cluster issuer at boot", func(t *testing.T) {
		newIdentities(t, oidctest.New(t), nil, second)
		testwait.Eventually(t, "the background read of the second issuer to start", func() bool {
			reads = slices.DeleteFunc(goroutinetest.Running(issuerReadFrame), func(id uint64) bool { return slices.Contains(before, id) })
			return len(reads) > 0
		})
	})
	if len(reads) == 0 {
		t.Fatal("no background read of the second issuer was seen running, so none was checked to end")
	}
	for _, id := range reads {
		testwait.Eventually(t, "the background read of the second issuer to end with its test", func() bool { return !goroutinetest.Live(id) })
	}
}

// issuerReadFrame is the frame of the goroutine that reads, in the background, each cluster issuer
// a boot could not read (identity/kubernetes' issuerReads.run).
const issuerReadFrame = "github.com/sjawhar/envoy/internal/oidc.(*IssuerSet).Run("
