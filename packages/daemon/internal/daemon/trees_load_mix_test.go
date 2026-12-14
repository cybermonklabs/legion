package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// Three of the four fact types Task C3 Step 5 gates (DispatchIssue, PullRequestChecks,
// ListenerWake), in the shapes the admission load cell publishes (admission_load_rig_live_test.go),
// apply with no fallback: a Dispatch update of a slot holder at work, of a root waiting in the line
// in todo, of an issue the daemon does not record and that does not carry the legion label, and of
// a child that does not carry it; a CI settlement of a holder's pull request; and a role message on
// a holder's claim. The load cell's smoke at 27e85b77 counted 33 fallbacks in 78 Dispatch updates:
// an update of an issue that does not carry the label, or that Dispatch shows accepted, is a cue
// whose read of the steps resting on that issue crosses trees (workflow's readBasisOnCue), and
// before intake.ScopeOf gave such an update the exclusive barrier it took its tree's key, was
// refused and ran again (or, for an issue the daemon does not record, was refused at the take).
// The fourth type, a review App approval that moves its issue out of reviewing, is measured in the
// load cell; its scope is held by intake's TestEveryFactTypeHasItsScope. Only a fallback the runner
// logs fails this test: a fact whose handlers answer an error or a refusal is logged, not judged.
func TestTheLoadMixsFactsRunUnderTheirScopes(t *testing.T) {
	// Not parallel: the default logger, where the runner writes each fallback, is the process's.
	const holder, line, child, unrecorded = "CAPTURE-1", "CAPTURE-2", "CAPTURE-3", "CAPTURE-50"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	seedLiveTree(t, pool, holder)
	seedTickMirror(t, pool, holder, "in_progress", 1)
	seedWaitingRoot(t, pool, line, "B")
	seedTickMirror(t, pool, line, "todo", 1)
	seedHeldChild(t, pool, child, holder)
	head := strings.Repeat("a", 40)
	if _, err := pool.Exec(context.Background(), `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
		values ($1, 'acme/widgets', 42, $2, 'main', $3, now() - interval '1 hour', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
		holder, claim.IssueBranch(holder), head); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	role := claim.Token("legion-" + token + "-capture-1-implementer")
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values ($1, $2, $3, $4, 'implementer', 1, '', '', 'ready', 0, 0, 0, 0)`,
		string(role), token, holder, holder); err != nil {
		t.Fatalf("record the claim: %v", err)
	}
	// Each update carries the issue's parent as the load cell publishes it ("parent" in the event's
	// payload): an update of a child that left it out would read as the parent's removal, whose
	// admission pass runs in the fact's own transaction and so exclusive.
	update := func(key, parent, status, rank string, handed bool, seq int64) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: rank,
			ResolvedRepo: "acme/widgets", HandedOver: handed}
	}
	facts := []struct {
		name string
		fact intake.Fact
	}{
		{"a holder's Dispatch update", update(holder, "", "in_progress", "A", true, 2)},
		{"a line root's Dispatch update", update(line, "", "todo", "B", true, 2)},
		{"an unrecorded, unlabelled issue's Dispatch update", update(unrecorded, "", "in_progress", "Z", false, 1)},
		{"an unlabelled child's Dispatch update", update(child, holder, "todo", "A", false, 2)},
		{"a holder's CI settlement", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: head, Generation: 1,
			Snapshot: "settled-1", Failing: []string{}}},
		{"a role message on a holder's claim", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(role), At: time.Now().UTC()}},
	}
	fallbacks := fallbackLines(t)
	for i, c := range facts {
		before := len(fallbacks())
		result, err := intake.ApplyFact(context.Background(), w.pool, "mix", fmt.Sprintf("mix-%d", i), c.fact, w.handlers...)
		if err != nil || result.Refusal != nil {
			t.Logf("%s: the handlers answered %+v, %v (not judged)", c.name, result.Refusal, err)
		}
		if got := fallbacks()[before:]; len(got) != 0 {
			t.Errorf("%s fell back from its scope %+v: %v", c.name, intake.ScopeOf(c.fact), got)
		}
	}
}
