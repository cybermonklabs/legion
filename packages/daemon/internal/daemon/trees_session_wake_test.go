package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// An agent's message and a followed topic take the tree of the claim that holds their session
// (intake.ScopeOf, treelock.ForSessions), and the wake's reads of that claim by its session
// (store's PodRecords.ClaimInReleaseBySession and ClaimBySession) are reads of one claim, by the
// claims' session index: so each wake commits on its first attempt, shared, holding that tree's
// key alone, and marks the claim for its message. The control puts treelock.ProjectRead back as
// the first statement of either read: the wake is refused under its tree (needs exclusive), runs
// again exclusive, and the test fails on its takes and its fallback.
func TestASessionsWakeRunsOnTheTreeOfTheClaimThatHoldsTheSession(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const tree, session = "CAPTURE-1", "ses_capture_1"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	seedLiveTree(t, pool, tree)
	seedTickMirror(t, pool, tree, "in_progress", 1)
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	role := claim.Token("legion-" + token + "-capture-1-implementer")
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values ($1, $2, $3, $3, 'implementer', 1, $4, '', 'ready', 0, 0, 0, 0)`,
		string(role), token, tree, session); err != nil {
		t.Fatalf("record the claim: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `insert into claim_sessions (project, kind, name, claim) values ($1, 'session', $2, $3)`,
		token, session, string(role)); err != nil {
		t.Fatalf("record the claim's session: %v", err)
	}
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	for _, wake := range []struct {
		name string
		fact intake.ListenerWake
	}{
		{"an agent's message", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: session, At: time.Now().UTC(), Report: "agent-1"}},
		{"a followed topic", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: session, Topic: "topic", At: time.Now().UTC(), Report: "followed-1"}},
	} {
		before := len(fallbacks())
		if _, err := intake.ApplyFact(markHold(context.Background(), wake.name), w.pool, "wake", wake.fact.Report, wake.fact, w.handlers...); err != nil {
			t.Fatalf("%s: %v", wake.name, err)
		}
		if got := fallbacks()[before:]; len(got) != 0 {
			t.Errorf("%s fell back %v, want it committed on its first, shared attempt", wake.name, got)
		}
		if got := takes.of(wake.name); !slices.Equal(got, []string{"trees [" + tree + "]"}) {
			t.Errorf("%s took %v, want the key of %s, the tree of the claim that holds its session, alone", wake.name, got, tree)
		}
	}
	var marked bool
	if err := pool.QueryRow(context.Background(), `select message_mark_at is not null from claims where token = $1`, string(role)).Scan(&marked); err != nil {
		t.Fatalf("read the claim's message mark: %v", err)
	}
	if !marked {
		t.Errorf("the claim %s holds no message mark after its session's wakes", role)
	}
}
