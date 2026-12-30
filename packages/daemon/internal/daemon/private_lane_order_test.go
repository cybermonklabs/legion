package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAnIssuesEventsAcrossAChangeOfVisibilityApplyOnceInOrder publishes a stop notice at 2 on one
// lane and an edit at 3 on the other. A scoped daemon reads the lanes through two durables, so the
// edit reaches the issue worker first there.
func TestAnIssuesEventsAcrossAChangeOfVisibilityApplyOnceInOrder(t *testing.T) {
	t.Parallel()
	const root, source = "LEGION-380", "OTHER-1"
	public := func(kind string) string { return "notifications.dispatch.issue.LEGION." + root + "." + kind }
	private := func(kind string) string { return "private.LEGION." + public(kind) }
	for _, tc := range []struct {
		name                string
		scoped              bool
		before, after       func(string) string
		beforeAs, afterAs   string
		beforeRev, afterRev int64
	}{
		{name: "made private, the default daemon", before: public, beforeAs: "public", after: private, afterAs: "private", afterRev: 1},
		{name: "made private, a scoped daemon", scoped: true, before: public, beforeAs: "public", after: private, afterAs: "private", afterRev: 1},
		{name: "made public, the default daemon", before: private, beforeAs: "private", beforeRev: 1, after: public, afterAs: "public", afterRev: 2},
		{name: "made public, a scoped daemon", scoped: true, before: private, beforeAs: "private", beforeRev: 1, after: public, afterAs: "public", afterRev: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $2, $3, 1, 'ses-root', '/sessions/root.jsonl', 'idle', 0, 0, 0, 0)`,
				string(mustClaimToken(t, root, claim.RoleImplementer)), root, string(claim.RoleImplementer)); err != nil {
				t.Fatalf("seed the implementer claim of %s: %v", root, err)
			}

			person := dispatch.Actor{Kind: "user", ID: "smoke"}
			edit := func(seq int64) json.RawMessage {
				return issueEvent(root, seq, "issue.updated", person, map[string]any{"key": root, "title": root, "status": "in_progress",
					"rank": "U", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{"title"}})
			}
			notice := issueEvent(root, 2, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": 14, "cause": "backlog"})
			log := []json.RawMessage{edit(1), notice, edit(3)}
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 3}
			board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1001: log[0], 1002: log[1], 1003: log[2]}},
				log: map[string][]json.RawMessage{root: log}, snapshot: &snapshot}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

			type handedHint struct {
				hint intake.IssueHint
				done func(error)
			}
			handed := make(chan handedHint, 2)
			js := testnats.JetStream(t)
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS",
				Subjects: []string{"notifications.>", "private.*.notifications.>"}})
			consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
				Project: "LEGION", Scoped: tc.scoped, AckWait: time.Minute, Logger: quietLogger(), ReadDispatchEvent: board.IssueEvent,
				ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the order of an issue's two lanes"),
				HandoffIssue: func(_ context.Context, hint intake.IssueHint, done func(error)) bool {
					handed <- handedHint{hint, done}
					return true
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer consumers.Close()
			if err := consumers.StartDispatch(ctx); err != nil {
				t.Fatal(err)
			}
			publish := func(subject string, id int64, event json.RawMessage, visibility string, revision int64) {
				t.Helper()
				var frame map[string]any
				if err := json.Unmarshal(event, &frame); err != nil {
					t.Fatal(err)
				}
				frame["project"], frame["sent_visibility"], frame["sent_revision"] = "LEGION", visibility, revision
				stamped, err := json.Marshal(frame)
				if err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(dispatchEnvelope(subject, id, stamped))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := js.Publish(ctx, subject, data); err != nil {
					t.Fatalf("publish on %s: %v", subject, err)
				}
			}
			apply := func(read handedHint, revision int64) {
				t.Helper()
				if read.hint.Issue != root || read.hint.Revision != revision || read.hint.Event != 1000+revision {
					t.Fatalf("the issue worker was handed %+v, want %s at %d", read.hint, root, revision)
				}
				err := queue.reconcile(ctx, read.hint)
				read.done(err)
				if err != nil {
					t.Fatalf("the worker's read of %s at %d: %v", root, revision, err)
				}
			}
			assertStoppedOnce := func(after string) {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+root, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return records.StopsSeen(ctx, tx, root)
				})
				if err != nil {
					t.Fatal(err)
				}
				got, releases := readIssue(t, pool, root), releasesOf(t, pool, root, claim.RoleImplementer)
				if got.StoppedBy != source || seen[source].BySeq != 14 || len(releases) != 1 {
					t.Fatalf("after %s, %s is stopped by %q with receipt %d and releases %+v; want it stopped once by %s at 14",
						after, root, got.StoppedBy, seen[source].BySeq, releases, source)
				}
			}

			publish(tc.before(intake.StopReachedEventType), 1002, notice, tc.beforeAs, tc.beforeRev)
			first := testwait.Receive(t, "the stop notice before the change of visibility", handed)
			if !tc.scoped {
				apply(first, 2)
				assertStoppedOnce("the notice")
			}
			publish(tc.after("issue.updated"), 1003, edit(3), tc.afterAs, tc.afterRev)
			second := testwait.Receive(t, "the edit after the change of visibility", handed)
			apply(second, 3)
			assertStoppedOnce("the edit")
			if tc.scoped {
				apply(first, 2)
				assertStoppedOnce("the notice that arrived late")
			}

			names := []string{"legion-go-LEGION-dispatch"}
			if tc.scoped {
				names = append(names, consumernames.DaemonConsumerName("LEGION", consumernames.DaemonPrivateDispatch))
			}
			for _, name := range names {
				testwait.Eventually(t, "every message of "+name+" to be acknowledged", func() bool {
					consumer, err := stream.Consumer(ctx, name)
					return err == nil && consumer.CachedInfo().NumPending == 0 && consumer.CachedInfo().NumAckPending == 0
				})
			}
			var open int
			if err := pool.QueryRow(ctx, `select count(*) from intake_failures`).Scan(&open); err != nil || open != 0 {
				t.Fatalf("the two deliveries left %d intake failures (%v), want none", open, err)
			}
		})
	}
}
