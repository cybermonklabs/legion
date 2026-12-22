//go:build testhooks

package api

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenAttestation) }

// seedHiddenAttestation records one attestation of HIDDEN's issue as HIDDEN's own daemon writes it
// (workflowstore.PutAttestation), so GET /api/v1|v2/issues/{key}/attestations answers a viewer that
// sees HIDDEN that attestation at HIDDEN's values, and the mounted walk can tell the read holds it
// to its caller: the outsider and the restricted member read none of it.
func seedHiddenAttestation(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	ctx := t.Context()
	tx, err := tour.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the attestation of HIDDEN's issue: %v", err)
	}
	defer tx.Rollback(ctx)
	daemon := model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + sightHidden, Proven: true}
	if _, err := workflowstore.PutAttestation(ctx, tx, workflowstore.AttestationWrite{
		Issue: f.hidden.issue, Project: sightHidden, Generation: 1, Task: "a", Attester: "c", Place: 1,
		Step: uuid.NewString(), Entry: 1, Attempt: 1, SourceHead: hexOf("a"), ReadHead: hexOf("c"),
		Verdict: workflowstore.VerdictPass,
	}, daemon, time.Now()); err != nil {
		t.Fatalf("record an attestation of HIDDEN's issue %s: %v", f.hidden.issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the attestation of HIDDEN's issue: %v", err)
	}
}
