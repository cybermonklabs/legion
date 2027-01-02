package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestEveryNativeEntryPointLeavesLinksToTheOwnRowRead(t *testing.T) {
	cases := []struct {
		id  string
		run func(*testing.T)
	}{
		{"delivered-lifecycle", linkFromDeliveredLifecycle},
		{"tree-evidence", linkFromTreeEvidence},
		{"held-close", linkFromHeldClose},
		{"reload-missed-stop", linkFromMissedStop},
		{"own-write-catch-up", linkFromOwnWriteCatchUp},
		{"listed-todo-replay", linkFromListedTodo},
		{"child-fold", linkFromChildFold},
		{"unseen-listed-status", linkFromUnseenStatus},
	}
	want := []string{"child-fold", "delivered-lifecycle", "held-close", "listed-todo-replay", "own-write-catch-up", "reload-missed-stop", "tree-evidence", "unseen-listed-status"}
	ids := make([]string, 0, len(cases))
	for _, tc := range cases {
		ids = append(ids, tc.id)
	}
	slices.Sort(ids)
	if len(ids) != 8 || !slices.Equal(ids, want) {
		t.Fatalf("entry point registry = %v, want eight distinct cases %v", ids, want)
	}
	var completed []string
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			tc.run(t)
			if !t.Failed() {
				completed = append(completed, tc.id)
			}
		})
	}
	slices.Sort(completed)
	if !slices.Equal(completed, want) {
		t.Errorf("entry point fixture completed %v, want %v", completed, want)
	}
}

const entryHeldURL = "https://github.com/ACME/widgets/pull/81"

func entryLinkFields(tag int) []dispatch.IssueLink {
	return []dispatch.IssueLink{{URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", tag)}, {URL: entryHeldURL}}
}

type linkEntryWitness struct {
	w         *workflowRuntime
	issue     string
	holder    string
	before    string
	holderSeq int64
	mu        sync.Mutex
	applied   []linkEntryApplication
}

type linkEntryApplication struct {
	source string
	id     string
	fact   intake.DispatchIssue
	judged bool
}

func watchLinkEntry(t *testing.T, w *workflowRuntime, issue, holder string) *linkEntryWitness {
	t.Helper()
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := recordtest.SeedPullRequestLinks(ctx, tx, issue, record.PullRequestLink{Repo: "acme/widgets", Number: 80}); err != nil {
			return err
		}
		if err := recordtest.SeedPullRequestLinks(ctx, tx, holder, record.PullRequestLink{Repo: "acme/widgets", Number: 81}, record.PullRequestLink{Repo: "acme/widgets", Number: 82}); err != nil {
			return err
		}
		told := catchUpClock()
		if err := records.SetPullRequestLinkTold(ctx, tx, "acme/widgets", 81, &told); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set links_seq = 1, links_owed_seq = 0 where key in ($1, $2)`, issue, holder)
		return err
	})
	x := &linkEntryWitness{w: w, issue: issue, holder: holder, holderSeq: readIssue(t, w.pool, holder).LastDispatchSeq}
	x.before = x.linkRows(t)
	t.Cleanup(intake.UseTestHooks(intake.TestHooks{Applied: func(ctx context.Context, source, id string, fact intake.Fact) {
		if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == x.issue {
			x.mu.Lock()
			x.applied = append(x.applied, linkEntryApplication{source, id, issue, intake.HeldCloseJudged(ctx, issue.Key, issue.Seq)})
			x.mu.Unlock()
		}
	}}))
	return x
}

func (x *linkEntryWitness) linkRows(t *testing.T) string {
	t.Helper()
	var result string
	if err := x.w.pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(l) order by issue, lower(repo), number), '[]'::jsonb)::text
		from pull_request_links l`).Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func (x *linkEntryWitness) require(t *testing.T, source, id string, revision int64, tag int, judged bool) *record.Issue {
	t.Helper()
	x.mu.Lock()
	applied := slices.Clone(x.applied)
	x.mu.Unlock()
	matches := 0
	for _, a := range applied {
		f := a.fact
		if a.source != source || a.id != id || f.Seq != revision {
			continue
		}
		var numbers []int
		for _, link := range f.Links {
			if !strings.EqualFold(link.Repo, "acme/widgets") {
				t.Fatalf("tagged %s/%s carries repository %q, want acme/widgets", source, id, link.Repo)
			}
			numbers = append(numbers, link.Number)
		}
		slices.Sort(numbers)
		if !f.LinksKnown || !slices.Equal(numbers, []int{81, tag}) || a.judged != judged {
			t.Fatalf("tagged %s/%s payload = %v, known = %t, held rejudgment = %t, want numbers [81 %d] and rejudgment %t", source, id, numbers, f.LinksKnown, a.judged, tag, judged)
		}
		matches++
	}
	if matches != 1 {
		t.Fatalf("tagged fact %s/%s at revision %d applied %d times, want one", source, id, revision, matches)
	}
	receipts, err := intake.Applied(t.Context(), x.w.pool, source, []string{id})
	if err != nil || !receipts[id] {
		t.Fatalf("tagged fact %s/%s did not commit its receipt: %v", source, id, err)
	}
	if got := x.linkRows(t); got != x.before {
		t.Fatalf("the tagged native fact changed link ownership or the own link set: before %s, after %s", x.before, got)
	}
	issue, holder := readIssue(t, x.w.pool, x.issue), readIssue(t, x.w.pool, x.holder)
	if issue == nil || issue.LinksSeq != 1 || issue.LinksOwedSeq != revision {
		t.Fatalf("the tagged native fact did not leave debt at %d and links at 1: %+v", revision, issue)
	}
	if holder == nil || holder.LinksSeq != 1 || holder.LinksOwedSeq != 0 || holder.LastDispatchSeq != x.holderSeq {
		t.Fatalf("the tagged native fact changed the other owner %s: %+v", x.holder, holder)
	}
	return issue
}

func showEntryLinkFields(rig *issueReconcileRig, tag int) {
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	if rig.client.links == nil {
		rig.client.links = map[string][]dispatch.IssueLink{}
	}
	rig.client.links[reconcileRunning] = entryLinkFields(tag)
}

func deliverEntryHint(t *testing.T, w *workflowRuntime, hint intake.IssueHint) {
	t.Helper()
	acked := make(chan error, 1)
	if !w.taskIssues.offer(t.Context(), hint, func(err error) { acked <- err }) {
		t.Fatalf("the native queue refused %+v", hint)
	}
	if err := testwait.Receive(t, "the native hint acknowledgment", acked); err != nil {
		t.Fatalf("take native hint %+v: %v", hint, err)
	}
}

func linkFromDeliveredLifecycle(t *testing.T) {
	checkEntryPark(t, false, 101)
}

func linkFromMissedStop(t *testing.T) {
	checkEntryPark(t, true, 104)
}

func checkEntryPark(t *testing.T, reload bool, tag int) {
	t.Helper()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	x := watchLinkEntry(t, rig.w, reconcileRunning, reconcileWaiting)
	showEntryLinkFields(rig, tag)
	park := rig.client.move(t, reconcileRunning, "status", func(s *dispatch.IssueSummary) { s.Status = "backlog" })
	hint := nativeLifecycleHint(park.Key, park.Seq)
	if reload {
		hint.Kind, hint.Event, hint.Lifecycle, hint.Reload = "", 0, false, true
	}
	deliverEntryHint(t, rig.w, hint)
	issue := x.require(t, "dispatch", intake.DispatchEventID(1000+park.Seq), park.Seq, tag, false)
	if issue.StopSeq != park.Seq || issue.StoppedBy != issue.Key || issue.DispatchStatus != "backlog" {
		t.Fatalf("the tagged park did not stop the run at its own revision: %+v", issue)
	}
	var actor string
	if err := rig.w.pool.QueryRow(t.Context(), `select stop_actor from issues where key = $1`, park.Key).Scan(&actor); err != nil || actor != "user:a-person" {
		t.Fatalf("the tagged park did not retain its actor: got %q, error %v, want user:a-person", actor, err)
	}
	if reload {
		rig.client.mu.Lock()
		rig.client.links[park.Key] = []dispatch.IssueLink{{URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", tag)}}
		rig.client.mu.Unlock()
		rig.w.payLinkDebt(t.Context(), true)
		linked(t, rig, park.Key, "one owed pass after replaying the missed park", linkedPull{Repo: "acme/widgets", Number: tag})
		assertLinkDebt(t, rig, park.Key, park.Seq, park.Seq)
	}
}

func linkFromTreeEvidence(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	x := watchLinkEntry(t, rig.w, reconcileRunning, reconcileWaiting)
	showEntryLinkFields(rig, 102)
	parent := rig.client.move(t, reconcileRunning, "parent", func(s *dispatch.IssueSummary) { s.Parent = new(reconcileWaiting) })
	deliverEntryHint(t, rig.w, intake.IssueHint{Issue: parent.Key, Event: 1000 + parent.Seq, Revision: parent.Seq, Kind: "issue.updated", ParentChanged: true})
	issue := x.require(t, "dispatch", intake.DispatchEventID(1000+parent.Seq), parent.Seq, 102, false)
	if issue.Parent == nil || *issue.Parent != reconcileWaiting {
		t.Fatalf("the parent fact did not bind the recorded issue to %s: %+v", reconcileWaiting, issue)
	}
}

type linkEntrySnapshot struct {
	dispatch.TaskIssueClient
	snapshot dispatch.WorkflowSnapshot
}

func (b *linkEntrySnapshot) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if key == b.snapshot.Issue {
		return b.snapshot, nil
	}
	return b.TaskIssueClient.WorkflowSnapshot(ctx, key)
}

func linkFromHeldClose(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	const key = reconcileRunning
	issue := *readIssue(t, rig.w.pool, key)
	issue.Status, issue.DispatchStatus, issue.Phase = "testing", "testing", phase.Verifying
	putOutboxIssue(t, rig.w.pool, rig.w.records, issue)
	x := watchLinkEntry(t, rig.w, key, reconcileWaiting)
	at := catchUpClock()
	head := "9999999999999999999999999999999999999999"
	seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		_, err := tx.Exec(ctx, `insert into defects (issue, generation, kind, text, head, reported_at, carried_by, merged_at)
			values ($1, $2, 'unmerged_head', 'carried head', $3, $4, $2, $4)`, key, int64(issue.Generation), head, at)
		return err
	})
	actor := dispatch.Actor{Kind: "session", ID: "ses-architect"}
	rig.client.logs = map[string][]json.RawMessage{key: {issueEvent(key, 2, "issue.closed", actor, map[string]any{
		"key": key, "title": key, "status": record.DoneStatus, "rank": "A", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": "acme/widgets", "closed_at": at, "changed": []string{"status", "closed_at"}, "external_links": entryLinkFields(103),
	})}}
	board := &linkEntrySnapshot{TaskIssueClient: rig.w.taskIssues.client, snapshot: dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE",
		Status: record.DoneStatus, Labeled: true, Revision: 2, People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
			Value: record.DoneStatus, IssueRevision: 2, Changed: &dispatch.WorkflowPeopleSource{EventID: 1002, Sequence: 2, At: at, Actor: actor},
		}},
	}}
	rig.w.taskIssues.client = board
	deliverEntryHint(t, rig.w, intake.IssueHint{Issue: key, Kind: "issue.closed", Event: 1002, Revision: 2})
	if got := readIssue(t, rig.w.pool, key); got.Phase != phase.Verifying || got.LastDispatchSeq != 2 {
		t.Fatalf("the first close was not held in verifying at revision 2: %+v", got)
	}
	board.snapshot.Revision = 3
	board.snapshot.People.Status.IssueRevision = 3
	board.snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 7, Head: head, State: "merged", Protected: true}}
	deliverEntryHint(t, rig.w, intake.IssueHint{Issue: key, Kind: "pull_request.finalized", Revision: 3, Reload: true})
	got := x.require(t, "dispatch", "held-close:"+key+":2:3", 2, 103, true)
	if got.Phase == phase.Verifying || got.Status != record.DoneStatus {
		t.Fatalf("the rejudged close did not end the run: %+v", got)
	}
}

func linkFromOwnWriteCatchUp(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	const key = reconcileRunning
	x := watchLinkEntry(t, rig.w, key, reconcileWaiting)
	recordOwnWriteIn(t, rig.w.pool, record.OwnWriteAsker{Issue: key, ReadingSeq: 2, Status: record.DoneStatus,
		Requester: claim.RoleController, Operation: "legion:set_status:" + key + ":entry-fixture"})
	rig.client.linkPullRequest(t, key, "https://github.com/acme/widgets/pull/43")
	lagging := delayIssueDetail(t, rig, key)
	showEntryLinkFields(rig, 105)
	own := rig.client.moveWith(t, key, "status", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, nil,
		func(s *dispatch.IssueSummary) { s.Status = record.DoneStatus })
	rig.client.mu.Lock()
	rig.client.logs[key][1] = issueEvent(key, own.Seq, "issue.closed", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, map[string]any{
		"key": key, "title": key, "status": record.DoneStatus, "rank": "A", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": "acme/widgets", "closed_at": catchUpClock(), "external_links": entryLinkFields(105), "changed": []string{"status", "closed_at"},
	})
	rig.client.mu.Unlock()
	hideAloneLinks(rig, key)
	later := rig.client.move(t, key, "title", func(*dispatch.IssueSummary) {})
	later.LinksKnown = false
	if err := rig.w.taskIssues.applyTaskCloseFactFrom(t.Context(), "dispatch", 1000+later.Seq, later); err != nil {
		t.Fatalf("catch up own close before a later fact: %v", err)
	}
	got := x.require(t, catchUpSource, ownWriteCatchUpID(key, own.Seq), own.Seq, 105, false)
	if got.Status != record.DoneStatus {
		t.Fatalf("the catch-up did not apply the stored own close: %+v", got)
	}
	var pending int
	if err := rig.w.pool.QueryRow(t.Context(), `select count(*) from own_write_askers where issue = $1 and landed_seq = 0`, key).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("the tagged own-write catch-up left %d unresolved askers: %v", pending, err)
	}
	pass := rig.w.payLinkDebt(t.Context(), true)
	if pass.behind != 1 || pass.stale != 0 || lagging.calls.Load() != 1 {
		t.Errorf("own-write catch-up did not fence the lagging detail before the write: pass %+v, detail reads %d", pass, lagging.calls.Load())
	}
	linked(t, rig, key, "the lagging detail must leave the original link set", linkedPull{Repo: "acme/widgets", Number: 80})
	assertLinkDebt(t, rig, key, 1, own.Seq)
	rig.client.mu.Lock()
	rig.client.listed[0].LastSeq = own.Seq
	rig.client.links[key] = []dispatch.IssueLink{entryLinkFields(105)[0]}
	rig.client.mu.Unlock()
	lagging.ready.Store(true)
	rig.w.payLinkDebt(t.Context(), true)
	linked(t, rig, key, "the new detail after own-write catch-up", linkedPull{Repo: "acme/widgets", Number: 105})
	assertLinkDebt(t, rig, key, own.Seq, own.Seq)
}

func linkFromListedTodo(t *testing.T) {
	session := dispatch.Actor{Kind: "session", ID: "ses_entry_todo"}
	parent := writeRoot
	child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", LastDispatchSeq: 1, HandedOver: true, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	todo := nativeStatusMove(writeChild, 3, session, "todo", map[string]any{
		"parent": writeRoot, "rank": "B", "external_links": entryLinkFields(106),
	})
	rig := newListedProofRig(t, []json.RawMessage{
		listedProofMove(1, listedProofPerson, "in_progress", true, "title"),
		listedProofMove(2, session, "backlog", true), todo,
	}, child, liveProofRoot())
	w := rig.w
	w.engine.UseNativeLinks(workflow.NativeLinks{Owns: w.nativeLinkIssue, Owed: w.wakeLinkDebt})
	w.handlers = rig.queue.lifecycleHandlers
	rig.snaps.mu.Lock()
	rig.snaps.snapshot.Status, rig.snaps.snapshot.Revision, rig.snaps.snapshot.Labeled = "backlog", 2, true
	rig.snaps.mu.Unlock()
	deliverEntryHint(t, w, nativeLifecycleHint(writeChild, 2))
	if hold := backlogStopHoldOf(t, w.pool, writeChild); hold.by != writeChild || hold.actor != "session:ses_entry_todo" || hold.seq != 2 {
		t.Fatalf("the child's delivered park left %+v, want its session's stop at 2", hold)
	}
	x := watchLinkEntry(t, w, writeChild, writeRoot)
	rig.snaps.mu.Lock()
	rig.snaps.snapshot.Status = "todo"
	rig.snaps.mu.Unlock()
	rig.listing(3, true)
	got := x.require(t, "dispatch", intake.DispatchEventID(1003), 3, 106, false)
	if got.StoppedBy != "" || got.LastDispatchSeq != 3 || got.Generation != 2 || !record.InWorkflow(*got) {
		t.Fatalf("the native listing did not replay the session's Todo and resume the child: %+v", got)
	}
}

func linkFromChildFold(t *testing.T) {
	completed := 0
	t.Run("terminal-history", func(t *testing.T) {
		park := foldEffectsMove(5, "backlog", nil)
		rig := newFoldEffectsRig(t, 5, "backlog", true, park)
		w := rig.queue.work
		w.taskIssues = rig.queue
		w.admission = admit.New(w.records, w.engine, 1, w.dispatchProject, w.log)
		w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
		rig.queue.lifecycleHandlers = w.handlers
		w.engine.UseNativeLinks(workflow.NativeLinks{Owns: w.nativeLinkIssue, Owed: w.wakeLinkDebt})
		board := w.dispatch.(*nativeRecoveryBoard)
		closedAt := catchUpClock()
		close := issueEvent(foldEffectsChild, 2, "issue.closed", foldEffectsPerson(), map[string]any{
			"key": foldEffectsChild, "parent": foldEffectsRoot, "status": record.DoneStatus, "closed_at": closedAt,
			"title": foldEffectsChild, "rank": "V", "labels": []string{dispatch.LegionLabel},
			"close":         map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
			"resolved_repo": "acme/widgets", "external_links": entryLinkFields(107),
		})
		board.log[foldEffectsChild][1], board.events[1002] = close, close
		if _, err := w.pool.Exec(t.Context(), `update issues set last_dispatch_seq = 1, phase = 'implementing',
			status = 'in_progress', dispatch_status = 'in_progress', closed_on_checks_at = null where key = $1`, foldEffectsChild); err != nil {
			t.Fatal(err)
		}
		x := watchLinkEntry(t, w, foldEffectsChild, foldEffectsRoot)
		matched, resumed, err := rig.queue.foldTaskChildTodo(t.Context(), *rig.snapshot, true)
		if err != nil || !matched || resumed {
			t.Fatalf("the bound child's history did not select a terminal fold: matched=%t resumed=%t error=%v", matched, resumed, err)
		}
		got := x.require(t, "dispatch", intake.DispatchEventID(1002), 2, 107, false)
		if got.LastDispatchSeq != 2 || got.Status != record.DoneStatus || got.ClosedOnChecksAt == nil || !got.ClosedOnChecksAt.Equal(closedAt) {
			t.Fatalf("the terminal fold did not settle the stored close: %+v", got)
		}
		completed++
	})
	t.Run("committed-row", func(t *testing.T) {
		events := []json.RawMessage{commentEvent(2), committedFoldEvent(), editEvent(4, "person", record.DoneStatus)}
		w, client, _ := writeBoard(t, record.DoneStatus, 4, events, nil)
		w.taskIssues = &taskIssueQueue{work: w}
		w.engine.UseNativeLinks(workflow.NativeLinks{Owns: w.nativeLinkIssue, Owed: w.wakeLinkDebt})
		client.issues = map[string]dispatch.Issue{}
		for _, summary := range client.listed {
			row := summary.Issue()
			if row.Key == writeChild {
				row.Links, row.LinksKnown = entryLinkFields(117), true
			}
			client.issues[row.Key] = row
		}
		check, task, defect := seedChildAwaitingFold(t, w, record.DoneStatus)
		x := watchLinkEntry(t, w, writeChild, writeRoot)
		if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
			t.Fatal(err)
		}
		x.require(t, "dispatch", "fold-close:"+writeChild+":4", 4, 117, false)
		requireFoldedChild(t, w, 4, check, task, defect)
		if !t.Failed() {
			completed++
		}
	})
	if completed != 2 {
		t.Errorf("child fold completed %d arms, want terminal history and committed row", completed)
	}
}

func linkFromUnseenStatus(t *testing.T) {
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	const key = reconcileRunning
	x := watchLinkEntry(t, rig.w, key, reconcileWaiting)
	showEntryLinkFields(rig, 108)
	event := rig.client.move(t, key, "status", func(s *dispatch.IssueSummary) { s.Status = record.DoneStatus })
	rig.w.wakeIssueRelist()
	rig.w.reconcileOwed(t.Context())
	got := x.require(t, taskStatusReadSource, fmt.Sprintf("status:%s:%d", key, event.Seq), event.Seq, 108, false)
	if got.Status != record.DoneStatus || got.LastDispatchSeq != event.Seq {
		t.Fatalf("the unseen listed close did not end the run: %+v", got)
	}
}
