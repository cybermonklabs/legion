package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const stallGapIssue = "LEGION-208"

func stallGapConflictRows(t *testing.T, pool *pgxpool.Pool) []record.RoleMessage {
	t.Helper()
	var rows []record.RoleMessage
	for _, row := range queuedRows(t, pool) {
		if msg, ok := row.payload.(record.RoleMessage); ok && msg.Conflict != nil {
			if row.issue != stallGapIssue {
				t.Fatalf("conflict message %+v queued on %s, want %s", msg, row.issue, stallGapIssue)
			}
			rows = append(rows, msg)
		}
	}
	return rows
}

func stallGapAssertNotices(t *testing.T, pool *pgxpool.Pool, want ...record.RoleMessage) {
	t.Helper()
	if got := stallGapConflictRows(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("ordinary conflict rows = %+v, want %+v", got, want)
	}
}

func stallGapNotice(t *testing.T, to claim.Role, at phase.Phase, head string) record.RoleMessage {
	t.Helper()
	return record.RoleMessage{
		Role:     treeRoleToken(t, stallGapIssue, to),
		Body:     record.ConflictNotice(&record.PullRequest{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, Base: "main"}),
		Conflict: &record.ConflictDelivery{Generation: 1, Phase: at, Repo: "sjawhar/legion", Number: 42, Head: head},
	}
}

func stallGapNoChecksRedNotice(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if got := noticeCount(t, pool, "checks-red"); got != 0 {
		t.Fatalf("architect checks-red rows = %d, want none", got)
	}
}

func stallGapTesterReport(t *testing.T, head, verdict string) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: stallGapIssue,
		Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested", Verdict: verdict,
		Commit: head, HandoffRecord: "test-1", HandoffVersion: 1}
}

func TestStallProducerTestingReportBeforePullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict string
		want    phase.Phase
	}{{"pass", phase.Reviewing}, {"fail", phase.Implementing}} {
		t.Run(tc.verdict, func(t *testing.T) {
			pool := migratedPool(t)
			standsIn(t, pool, phase.Testing, "testing")
			stallGapAssertNoPullRequest(t, pool)
			applyRefusingNothing(t, pool, readsAfter(time.Minute), stallGapTesterReport(t, conflictHead, tc.verdict))
			assertPhase(t, pool, tc.want)
			stallGapAssertNoPullRequest(t, pool)
		})
	}
}

func TestStallProducerOwnerSignsOffBeforePullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	standsIn(t, pool, phase.Accepting, "needs_review")
	stallGapAssertNoPullRequest(t, pool)
	engine := readsAfter(time.Minute)
	fact := rootsSignOff(t, pool, engine, stallGapIssue)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		refusal, err := engine.SignOffRefusal(t.Context(), tx, fact)
		if err != nil || refusal != nil {
			t.Fatalf("sign-off gate refusal %+v, error %v; want none without a pull request", refusal, err)
		}
		return nil
	})
	applyRefusingNothing(t, pool, engine, fact)
	assertPhase(t, pool, phase.Retro)
	stallGapAssertNoPullRequest(t, pool)
}

func stallGapAssertNoPullRequest(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from pull_requests where issue = $1`, stallGapIssue).Scan(&count); err != nil || count != 0 {
		t.Fatalf("pull requests of %s = %d, error %v; want none", stallGapIssue, count, err)
	}
	stallGapAssertNotices(t, pool)
	stallGapNoChecksRedNotice(t, pool)
}
