package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A move to backlog pauses an issue whose run has started, the one that has agents and work to
// save: it holds its admission slot or has stood in a phase of its run (record.Issue.TakenBack).
// An issue that never started has neither, and its return through the line could start nothing,
// since the line's return resumes claims and opens no tree and starts no first phase. A root whose
// tree the operator holds is the operator's to clean up. Each of those leaves as an icebox does.
func TestABacklogPausesOnlyAnIssueWhoseRunStarted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		key       string
		takenBack bool
		slot      bool
		operator  bool
		paused    bool
	}{
		{name: "a root whose run stood in a phase", key: "LEGION-208", takenBack: true, paused: true},
		{name: "a root that holds its slot while its architect writes the design", key: "LEGION-208", slot: true, paused: true},
		{name: "a root that waits in the line for its tree to open", key: "LEGION-208"},
		{name: "a root that ran before, waiting under the operator's tree", key: "LEGION-208", takenBack: true, operator: true},
		{name: "a released child that never started", key: "LEGION-209"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 7, Status: "todo", DispatchStatus: "todo", Rank: "U",
				HandedOver: true, LastDispatchSeq: 1}
			seedAt(t, pool, root, phase.Admitted)
			if tc.key != root.Key {
				parent := root.Key
				seedAt(t, pool, record.Issue{Key: tc.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root.Key,
					Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo",
					Rank: "V", LastDispatchSeq: 1}, phase.Admitted)
				seedTreeLifecycle(t, pool, root.Key)
			}
			if tc.takenBack {
				if _, err := pool.Exec(t.Context(), `update issues set taken_back = true where key = $1`, tc.key); err != nil {
					t.Fatal(err)
				}
			}
			switch {
			case tc.slot:
				seedSlot(t, pool, record.Slot{Issue: tc.key, AdmittedAt: time.Now().UTC()})
			case tc.operator:
				seedOperatorTree(t, pool, root.Key)
			}
			issue := storedIssue(t, pool, tc.key)
			engine := testEngine(config.DesignGateRootIssues, nil)

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.leave(ctx, tx, issue, record.BacklogStatus, "a test")
			})

			if got := storedIssue(t, pool, tc.key); (got.Backlog != nil) != tc.paused {
				t.Fatalf("%s after its backlog: pause %+v at phase %s; want paused %t", tc.key, got.Backlog, got.Phase, tc.paused)
			}
		})
	}
}

// A person's answer to a question on a root a backlog paused is kept for the root's architect,
// which the pause stopped with its session, and the project's controller is told, as for a parked
// tree: nobody in the tree hears it until a todo and a slot bring the root back. It is so while
// the root stands in backlog and while it waits in todo for that slot.
func TestAPersonsAnswerOnAPausedRootIsKeptAndTheControllerTold(t *testing.T) {
	t.Parallel()
	const ref = "dispatch://LEGION-208/ask/ask-q"
	at := func(seq int64) record.EventMark {
		return record.EventMark{Seq: seq, At: time.Date(2026, 9, 22, 12, 0, int(seq), 0, time.UTC)}
	}
	for _, status := range []string{record.BacklogStatus, "todo"} {
		t.Run(status, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: status, DispatchStatus: status, Rank: "U",
				HandedOver: true, LastDispatchSeq: 1}, phase.Implementing)
			seedTreeLifecycle(t, pool, "LEGION-208")
			if _, err := pool.Exec(t.Context(), `update issues set backlog_paused_at = now(), backlog_saved_at = now() where key = 'LEGION-208'`); err != nil {
				t.Fatal(err)
			}
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			apply("opened", intake.DispatchAskOpened{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Mark: at(3)})
			apply("answered", intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, State: "answered", Actor: askPerson, Mark: at(4)})

			if kept := keptDecision(t, pool, ref); kept == nil || kept.Decision != record.DecisionAskAnswered {
				t.Fatalf("the decision kept for the paused root = %+v, want the person's answer", kept)
			}
			if got, want := parkedDecisionRefs(t, pool), []string{string(record.DecisionAskAnswered) + " " + ref}; !slices.Equal(got, want) {
				t.Fatalf("the parked-decision notices = %q, want %q", got, want)
			}
		})
	}
}

// A person's done or icebox on a paused child takes it out of the workflow as it does any child,
// and ends the pause: a pause left on a record at done would make a later todo wait in the line
// as the pause's return, which nothing promotes for a child at done, rather than re-enter it.
func TestAMoveOutOfTheWorkflowEndsAPause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ status, event string }{{"done", "issue.closed"}, {"icebox", "issue.updated"}} {
		t.Run(tc.status, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U",
				HandedOver: true, LastDispatchSeq: 1}, phase.Implementing)
			parent := "LEGION-208"
			seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: record.BacklogStatus,
				DispatchStatus: record.BacklogStatus, Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
			seedTreeLifecycle(t, pool, "LEGION-208")
			if _, err := pool.Exec(t.Context(), `update issues set backlog_paused_at = now(), backlog_saved_at = now() where key = 'LEGION-209'`); err != nil {
				t.Fatal(err)
			}
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			apply("moved", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: tc.event, Status: tc.status,
				Title: "child", Parent: parent, Rank: "V"})

			if got := storedIssue(t, pool, "LEGION-209"); got.Backlog != nil || got.Phase != phase.Done {
				t.Fatalf("the paused child after a person's %s = phase %s, pause %+v; want it at done with its pause ended", tc.status, got.Phase, got.Backlog)
			}
		})
	}
}

// A backlog on a paused issue that a todo brought back to wait for its slot pauses it again as it
// stood: its agents stopped and its work saved at the first pause, so nothing is saved again and
// no save row is queued, which no running role could make.
func TestABacklogOfAPauseWaitingForItsSlotKeepsTheSavedPause(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "U",
		HandedOver: true, TakenBack: true, LastDispatchSeq: 1}, phase.Implementing)
	seedTreeLifecycle(t, pool, "LEGION-208")
	if _, err := pool.Exec(t.Context(), `update issues set taken_back = true, backlog_paused_at = now() - interval '1 hour', backlog_saved_at = now() - interval '1 hour'
		where key = 'LEGION-208'`); err != nil {
		t.Fatal(err)
	}
	before := storedIssue(t, pool, "LEGION-208")
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	apply("backlog-again", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: record.BacklogStatus,
		Title: "root", Rank: "U", HandedOver: true})

	got := storedIssue(t, pool, "LEGION-208")
	if got.Backlog == nil || got.Backlog.SavedAt == nil || !got.Backlog.SavedAt.Equal(*before.Backlog.SavedAt) {
		t.Fatalf("the pause after a second backlog = %+v, want the saved pause %+v as it stood", got.Backlog, before.Backlog)
	}
	if saves := outboxStrings(t, pool, "select kind from outbox where issue = $1 and payload->>'save' = 'true'", "LEGION-208"); len(saves) != 0 {
		t.Fatalf("the second backlog queued the saves %q, want none", saves)
	}
}
