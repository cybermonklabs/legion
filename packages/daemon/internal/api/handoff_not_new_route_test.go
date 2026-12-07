package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The completion route reads no pull request for an implementer's completion the workflow refuses
// HANDOFF_NOT_NEW, one naming a record a row of the completing agent holds
// (record.HandoffNamedBefore). The implementer's row stands on entry 1 holding implement v1, and
// its claim serves that entry. A completion naming v1 reads nothing of GitHub; one naming v2, which
// no row holds, reads the open pull requests on its branch. The recorder ahead of the workflow takes
// both, so the read is the route's own decision.
//
// Its control is the route's check left out (the route reading HandoffNamedBefore's answer as
// false), under which the completion naming v1 reads GitHub too.
func TestTheRouteReadsNoPullRequestForARecordItsAgentNamedBefore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		reads   bool
	}{
		{"a record the agent's row holds", 1, false},
		{"a record no row holds", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			held := implementer.writeHandoff("implement", 1)
			if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Entry: 1,
					EntryTask: "implement LEGION-208", LastHandoff: held})
			}); err != nil {
				t.Fatalf("put the implementer's row on entry 1: %v", err)
			}
			takeTask(t, h, implementer.token, "outbox:1", "implement LEGION-208", 1, 1)
			named := implementer.writeHandoff("implement", tc.version)

			completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, HandoffID: named, HandoffVersion: tc.version}))
			if served := github.serves(); (len(served) > 0) != tc.reads {
				t.Fatalf("GitHub served %v for the completion naming %s, the row holding %s; want a read %t", served, named, held, tc.reads)
			}
			if fact := lastCompletion(t, facts); fact.Entry != 1 || fact.HandoffRecord != named {
				t.Fatalf("the completion's fact = %+v, want %s serving entry 1", fact, named)
			}
		})
	}
}
