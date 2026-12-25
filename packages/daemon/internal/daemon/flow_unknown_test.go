package daemon

import (
	"context"
	"math/big"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestFlowReadingIsUnknownForEachExistingRule(t *testing.T) {
	t.Parallel()
	const otherRepo = "acme/other"
	for _, tc := range []struct {
		reason string
		all    bool
		mark   func(*flowDeliveryRig, *workflowRuntime)
	}{
		{"repository-change-pending", false, func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return r.records.NoteIssueRepositoryChange(ctx, tx, r.issue.Key, &record.RepositoryChange{Pending: otherRepo, Reason: "the current workspace is still in use"})
			})
		}},
		{"repository-unread", false, func(r *flowDeliveryRig, w *workflowRuntime) {
			w.followOwed = map[string]bool{r.issue.Key: true}
		}},
		{"repository-unfilled", true, func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set repo='' where key=$1`, r.issue.Key)
				return err
			})
		}},
		{"record-behind-dispatch", false, func(r *flowDeliveryRig, w *workflowRuntime) {
			w.admission = admit.New(r.records, r.engine, 4, r.issue.Project, quietLogger())
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := w.admission.Reconcile(ctx, tx, []intake.DispatchIssue{{Key: r.issue.Key, Seq: 20,
					ResolvedRepo: r.issue.Repo, Title: r.issue.Title, Status: "in_progress", Rank: r.issue.Rank, HandedOver: true}},
					100, intake.DispatchConsumerPosition{})
				return err
			})
		}},
		{"reconcile-owed", true, func(r *flowDeliveryRig, w *workflowRuntime) {
			w.issueReconcileOwed.issues = map[string]bool{r.issue.Key: true}
		}},
		{"listed-write-owed", false, func(r *flowDeliveryRig, w *workflowRuntime) {
			w.listedWritesOwed = map[string]listedWriteOwed{r.issue.Key: {seq: 20, inWorkflow: true}}
		}},
		{"own-write-pending", false, func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, _, err := r.records.RecordOwnWriteAsker(ctx, tx, record.OwnWriteAsker{Issue: r.issue.Key, ReadingSeq: 20,
					Status: "backlog", Requester: claim.RoleController, Operation: "flow-own-write"})
				return err
			})
		}},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			r := newFlowDelivery(t, phase.Implementing)
			w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: r.issue.Project}
			baseRepo := r.issue.Repo
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				for i, repo := range []string{baseRepo, otherRepo} {
					key := []string{"FLOW-31", "FLOW-32"}[i]
					open := runningRoot(key, phase.Admitted)
					open.Status, open.Repo, open.GitHubRepo = "todo", repo, repo
					if err := recordtest.WriteIssue(ctx, tx, r.records, open); err != nil {
						return err
					}
				}
				return nil
			})
			tc.mark(r, w)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				got, err := w.flowReadingReasons(ctx, tx, r.now)
				if err != nil {
					return err
				}
				if !slices.Equal(got[baseRepo], []string{tc.reason}) || slices.Contains(got[otherRepo], tc.reason) != tc.all {
					t.Errorf("flow reasons: got %v, want %q on %s and on %s=%t", got, tc.reason, baseRepo, otherRepo, tc.all)
				}
				return nil
			})
		})
	}
}

type flowBlockedListing struct {
	dispatch.Client
	started chan struct{}
	release chan struct{}
	finish  func()
}

func (d flowBlockedListing) ListIssues(ctx context.Context, _ string, _ []string) ([]dispatch.IssueSummary, error) {
	close(d.started)
	select {
	case <-d.release:
		if d.finish != nil {
			d.finish()
		}
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestFlowReadingStaysUnknownWhileRepositoryFollowIsReading(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	d := flowBlockedListing{started: make(chan struct{}), release: make(chan struct{})}
	w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: r.issue.Project, dispatch: d, log: quietLogger()}
	w.requestFollowOf(r.issue.Key)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.followRecorded(ctx)
	}()
	testwait.Receive(t, "the follow took the owed map and entered its listing", d.started)
	assertReasons := func(want ...string) {
		t.Helper()
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			got, err := w.flowReadingReasons(ctx, tx, r.now)
			if err == nil && !slices.Equal(got[r.issue.Repo], want) {
				t.Errorf("repository follow reading: got %v, want %v", got, want)
			}
			return err
		})
	}
	assertReasons("repository-unread")
	close(d.release)
	testwait.Receive(t, "the follow settled the listing", done)
	assertReasons()
}

func TestFlowReadingStaysKnownForUncountedRules(t *testing.T) {
	t.Parallel()
	link := record.PullRequestLink{Repo: "acme/linked", Number: 47}
	holdLink := func(refusal record.LinkRefusal) func(*flowDeliveryRig, *workflowRuntime) {
		return func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.ReplacePullRequestLinks(ctx, tx, r.issue.Key, []record.PullRequestLink{link}); err != nil {
					return err
				}
				if refusal != record.LinkRefusedNone {
					return r.records.SetPullRequestLinkRefused(ctx, tx, link.Repo, link.Number, refusal)
				}
				return r.engine.Enqueue(ctx, tx, r.issue.Key, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number})
			})
		}
	}
	closedRunMarker := func(confirm bool) func(*flowDeliveryRig, *workflowRuntime) {
		return func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				issue := runningRoot("FLOW-40", phase.Done)
				issue.Repo, issue.GitHubRepo = r.issue.Repo, r.issue.GitHubRepo
				if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by, ended_at, ended_by)
					values ($1, $2, $3, 'admission', $3, 'done')`, issue.Project, issue.Key, r.now); err != nil {
					return err
				}
				if confirm {
					return r.records.ConfirmNeverMerged(ctx, tx, issue.Key)
				}
				_, err := r.records.QueueMergeRead(ctx, tx, record.MergeRead{Issue: issue.Key, Generation: issue.Generation,
					Requester: record.RequesterPerson, Request: "new work", Person: "person-1"}, r.now)
				return err
			})
		}
	}
	for _, tc := range []struct {
		name string
		mark func(*flowDeliveryRig, *workflowRuntime)
	}{
		{"known repository without GitHub spelling", func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set github_repo='' where key=$1`, r.issue.Key)
				return err
			})
		}},
		{"unread repository of an unrecorded issue", func(r *flowDeliveryRig, w *workflowRuntime) {
			w.unread = map[string]string{r.issue.Repo: "GitHub did not answer"}
			w.silenced = map[string]map[string]bool{r.issue.Repo: {"FLOW-41": true}}
		}},
		{"closed run waiting on a merge read", closedRunMarker(false)},
		{"never-merged confirmation", closedRunMarker(true)},
		{"linked pull request waiting on its row", holdLink(record.LinkRefusedNone)},
		{"unserved link", holdLink(record.LinkRefusedUnserved)},
		{"unreadable link", holdLink(record.LinkRefusedUnreadable)},
		{"boot has not taken merge facts", func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.engine.AwaitBoot("daemon", "boot:FLOW:1")
		}},
		{"snapshot has no GitHub merge time", func(r *flowDeliveryRig, _ *workflowRuntime) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.records.PutMergeSnapshot(ctx, tx, r.issue.Key, record.Merge{
					Number: r.number, Repo: r.issue.Repo, Base: "main", Head: "head", SHA: "merged",
				})
				return err
			})
		}},
		{"boot catch-up hold", func(r *flowDeliveryRig, w *workflowRuntime) {
			w.admission = admit.New(r.records, r.engine, 4, r.issue.Project, quietLogger())
			w.admission.HoldForCatchUp(r.issue.Key)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFlowDelivery(t, phase.Implementing)
			w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: r.issue.Project}
			tc.mark(r, w)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				got, err := w.flowReadingReasons(ctx, tx, r.now)
				if err == nil && len(got) != 0 {
					t.Errorf("flow reading with %s: got %v, want no unknown reasons", tc.name, got)
				}
				return err
			})
		})
	}
}

func TestFlowUnknownReadingOfTheDaemonHoldsNothing(t *testing.T) {
	t.Parallel()
	const project, counted, waiting, old, next = "FP", "FP-1", "FP-2", "FP-3", "FP-4"
	const reason = "runs-before-record"
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {FlowTargetHours: map[string]*big.Rat{liveRepo: big.NewRat(24, 1)}}}
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: newWaveClock()}
	r.boot()
	r.setFlowHolds(false)
	r.move(1, "todo", 2)
	r.waitSlot(counted)
	r.move(3, "todo", 2)
	r.waitSlot(old)
	r.setFlowHolds(true)
	r.d.stop()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from admission_flow_entries where project=$1 and issue=$2`, project, old); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from flow_runs where project=$1 and issue=$2`, project, old); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from flow_boots where project=$1`, project)
		return err
	}); err != nil {
		t.Fatalf("make %s a run active before the first boot with the flow record: %v", old, err)
	}
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	readingOf := func(state api.State) (record.FlowReading, bool) {
		if flow := state.Admission.Flow; flow != nil {
			for _, reading := range flow.Repositories {
				if reading.Repo == liveRepo {
					return reading, true
				}
			}
		}
		return record.FlowReading{}, false
	}
	decided := func(key string) func(api.State) bool {
		return func(state api.State) bool {
			_, ok := flowEntryOf(state, key)
			return ok && (holdsSlot(state, key) || state.Issues[key].WaitingLine != nil)
		}
	}
	state, _ := settled(t, r.d, "give "+reason+" as the reason of the reading of "+liveRepo, func(state api.State) bool {
		reading, ok := readingOf(state)
		return ok && slices.Equal(reading.Reasons, []string{reason})
	})
	if reading, _ := readingOf(state); reading.InFlight != 1 || flowTargetValue(reading.Limit) != "1" || reading.Holding {
		t.Fatalf("%s's reading with %s unseeded: got %d in flight, limit %s, holding %t; want 1 in flight, limit 1, not holding",
			liveRepo, old, reading.InFlight, flowTargetValue(reading.Limit), reading.Holding)
	}
	r.move(2, "todo", 2)
	state, _ = settled(t, r.d, "decide on "+waiting, decided(waiting))
	if entry, _ := flowEntryOf(state, waiting); entry.Kind != "start" || !holdsSlot(state, waiting) {
		t.Fatalf("%s at flow limit 1 with %s's reading unknown by %s: got a %s decision (known %t, reasons %v, slot %t), want it started",
			waiting, liveRepo, reason, entry.Kind, entry.Known, entry.Reasons, holdsSlot(state, waiting))
	} else if entry.Known || !slices.Equal(entry.Reasons, []string{reason}) {
		t.Fatalf("%s's start: got known %t with reasons %v, want the reading unknown by %s", waiting, entry.Known, entry.Reasons, reason)
	}
	r.move(3, "backlog", 3)
	state, _ = settled(t, r.d, "clear "+reason+" once "+old+" leaves", func(state api.State) bool {
		reading, ok := readingOf(state)
		return ok && len(reading.Reasons) == 0
	})
	if reading, _ := readingOf(state); reading.InFlight != 2 || !reading.Holding {
		t.Fatalf("%s's reading after %s left: got %d in flight, holding %t; want 2 in flight, holding", liveRepo, old, reading.InFlight, reading.Holding)
	}
	r.move(4, "todo", 2)
	state, _ = settled(t, r.d, "decide on "+next, decided(next))
	if entry, _ := flowEntryOf(state, next); entry.Kind != "hold" || !entry.Known || entry.InFlight != 2 || holdsSlot(state, next) {
		t.Fatalf("%s once %s cleared: got a %s decision (known %t, reasons %v, %d in flight, slot %t), want it held at flow limit 1 with 2 in flight",
			next, reason, entry.Kind, entry.Known, entry.Reasons, entry.InFlight, holdsSlot(state, next))
	}
}

func flowEntryOf(state api.State, key string) (record.FlowEntry, bool) {
	if flow := state.Admission.Flow; flow != nil {
		for _, entry := range flow.Entries {
			if entry.Issue == key {
				return entry, true
			}
		}
	}
	return record.FlowEntry{}, false
}
