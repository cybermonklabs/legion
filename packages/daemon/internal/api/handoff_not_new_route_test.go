package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The completion route reads no pull request for an implementer's completion the workflow refuses
// HANDOFF_NOT_NEW (record.HandoffNotNew), and the fact it applies carries when Dispatch wrote the
// record it names. The implementer's row stands on entry 1, raised at raised, and its claim serves
// that entry. A completion naming a record Dispatch wrote an hour before raised reads nothing of
// GitHub; one naming a record written a minute after it reads the open pull requests on its branch.
// Each fact carries the record's time and the entry. The recorder ahead of the workflow takes both,
// so the read is the route's own decision.
//
// Its control is the route's check without the time half (record.HandoffNamedBefore, the rows
// alone), under which the completion naming the record written before raised reads GitHub too.
func TestTheRouteReadsNoPullRequestForARecordWrittenBeforeItsRun(t *testing.T) {
	raised := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		written time.Time
		reads   bool
	}{
		{"a record written before the run began", raised.Add(-time.Hour), false},
		{"a record written in the run", raised.Add(time.Minute), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Entry: 1,
					EntryTask: "implement LEGION-208", EntryRaisedAt: raised})
			}); err != nil {
				t.Fatalf("put the implementer's row on entry 1: %v", err)
			}
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			takeTask(t, h, implementer.token, "outbox:1", "implement LEGION-208", 1, 1)
			named := implementer.writeHandoff("implement", 1)
			seeded := h.handoffs.handoffs[named]
			seeded.CreatedAt = tc.written
			h.handoffs.handoffs[named] = seeded

			completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, HandoffID: named, HandoffVersion: 1}))
			if served := github.serves(); (len(served) > 0) != tc.reads {
				t.Fatalf("GitHub served %v for the completion naming a record written at %s, the entry raised at %s; want a read %t",
					served, tc.written, raised, tc.reads)
			}
			if fact := lastCompletion(t, facts); !fact.HandoffWrittenAt.Equal(tc.written) || fact.Entry != 1 || fact.HandoffRecord != named {
				t.Fatalf("the completion's fact = %+v, want %s written at %s, serving entry 1", fact, named, tc.written)
			}
		})
	}
}
