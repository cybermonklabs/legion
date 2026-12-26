package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type githubFake struct {
	t         *testing.T
	pool      *pgxpool.Pool
	engine    *Engine
	mergeable record.Mergeability
	state     record.MergeState
	requested int
	checks    record.HeadChecks
	reads     int
	answered  []record.MergeState
	at        time.Time
	step      time.Duration
}

func waitsOnGitHub(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	pr := recordedPR(t, pool, "LEGION-208")
	issue := issueRecord(t, pool, "LEGION-208")
	return classify.RoundWaitsOnMergeState(issue.Phase, issue.ReviewRoundOpen(), reviewerRow(t, pool), &pr)
}

func standsUntold(t *testing.T, pool *pgxpool.Pool, want phase.Phase, why string) {
	t.Helper()
	if got := issuePhase(t, pool); got != want {
		t.Fatalf("LEGION-208 is in %s, want %s: %s", got, want, why)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the architect was told the round was stuck %+v, want nothing: %s", told, why)
	}
}

func waits(t *testing.T, pool *pgxpool.Pool, why string) {
	t.Helper()
	standsUntold(t, pool, phase.Reviewing, why)
	if !waitsOnGitHub(t, pool) {
		t.Fatalf("the round waits on no answer of GitHub's, want the wait the state shows: %s", why)
	}
}
