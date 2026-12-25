package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

func (g *githubFake) apply(id string, fact intake.Fact) {
	g.t.Helper()
	if result := applyFacts(g.t, g.pool, g.engine)(id, fact); result.Refusal != nil {
		g.t.Fatalf("%s was refused: %+v", id, result.Refusal)
	}
	g.serve()
}

func (g *githubFake) serve() {
	g.t.Helper()
	for g.reads > 0 {
		g.reads--
		g.read()
	}
}

func (g *githubFake) read() {
	g.t.Helper()
	head := recordedPR(g.t, g.pool, "LEGION-208").HeadSHA
	g.at = g.at.Add(g.step)
	clockReads(g.engine, g.at)
	g.answered = append(g.answered, g.state)
	if result := applyFacts(g.t, g.pool, g.engine)("read-"+g.at.Format(time.RFC3339), intake.PullRequestMergeability{
		Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: head, Mergeable: g.mergeable, MergeState: g.state,
		ReviewsRequested: new(g.requested), HeadChecks: g.checks, ReadAt: g.at}); result.Refusal != nil {
		g.t.Fatalf("GitHub's answer %s for %s was refused: %+v", g.state, head, result.Refusal)
	}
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
