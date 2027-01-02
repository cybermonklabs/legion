//go:build testhooks

package sight_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/routedrives"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func seedHiddenAttestation(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	ctx := t.Context()
	tx, err := tour.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the attestation of HIDDEN's issue: %v", err)
	}
	defer tx.Rollback(ctx)
	daemon := model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + apitest.SightHidden, Proven: true}
	readHead := apitest.CiRecordSHA(112)
	f.Plant(readHead, "the head that an attestation of a hidden issue read", f.Hidden.Issue)
	if _, err := workflowstore.PutAttestation(ctx, tx, workflowstore.AttestationWrite{
		Issue: f.Hidden.Issue, Project: apitest.SightHidden, Generation: 1, Task: "a", Attester: "c", Place: 1,
		Step: uuid.NewString(), Entry: 1, Attempt: 1, SourceHead: apitest.HexOf("a"), ReadHead: readHead,
		Verdict: workflowstore.VerdictPass,
	}, daemon, time.Now()); err != nil {
		t.Fatalf("record an attestation of HIDDEN's issue %s: %v", f.Hidden.Issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the attestation of HIDDEN's issue: %v", err)
	}
}
