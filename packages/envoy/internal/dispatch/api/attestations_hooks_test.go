//go:build testhooks

package api

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenAttestation) }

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
