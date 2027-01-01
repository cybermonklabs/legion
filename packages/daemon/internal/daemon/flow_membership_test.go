package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestFlowMembershipThroughRunPaths(t *testing.T) {
	t.Parallel()
	url := workflowNATS(t)
	clock := &waveClock{now: time.Now().UTC().Add(-3 * time.Minute)}
	p := newFlowLive(t, url, "FP", "", clock)
	initial := make([]int64, 0, 6)
	for _, number := range []int{1, 2, 3, 4, 5, 6} {
		if number == 1 {
			p.tasks.refuseListings(true)
			p.tasks.hideFromListings(true)
			if _, err := p.js.Publish(t.Context(), "notifications.dispatch.issue.FP-900.issue.updated", []byte("{")); err != nil {
				t.Fatalf("publish an invalid notification: %v", err)
			}
			testwait.Eventually(t, "the issue reconcile's refused relist", func() bool {
				return strings.Contains(p.d.logs.String(), "the issue reconcile could not read Dispatch's listing")
			})
		}
		p.move(number, "todo")
		if number == 1 {
			time.Sleep(2 * time.Second)
			refused, reads := p.tasks.refuseListings(false)
			t.Logf("CONTROL: the front refused %d listings and served %d reads of FP-1 until 2s after FP-1's move; the daemon logged a refused reconcile listing: %t", refused, reads, strings.Contains(p.d.logs.String(), "the issue reconcile could not read Dispatch's listing"))
		}
		key := fmt.Sprintf("FP-%d", number)
		p.waitSlot(key)
		if number == 1 {
			t.Logf("CONTROL: FP-1 holds its slot; the front served %d listings without FP-1; the daemon logged that it reads an unlisted owed issue by key: %t", p.tasks.hideFromListings(false), strings.Contains(p.d.logs.String(), "listing holds no row of issues it owed a read"))
		}
		initial = append(initial, p.runID(key))
		p.seedPhase(key, phase.Implementing)
		p.pull(number, number, record.PullRequestOpen)
		p.merge(number, number)
		p.move(number, "done")
		p.waitStatus(key, "done")
	}
	p.wantInFlight("completed setup runs")
	p.wantDelivered("completed setup runs", initial...)
	clock.advance(time.Minute)
	for _, number := range []int{11, 12, 13, 14} {
		p.move(number, "todo")
	}
	for _, number := range []int{11, 12, 13, 14} {
		p.waitSlot(fmt.Sprintf("FP-%d", number))
	}
	r11, r12, r13, r14 := p.runID("FP-11"), p.runID("FP-12"), p.runID("FP-13"), p.runID("FP-14")
	p.wantInFlight("admission", r11, r12, r13, r14)
	p.wantDelivered("admission", initial...)
	p.wantSelectedPlan("admission", "FP-11", "FP-12", "FP-13", "FP-14")

	q := newFlowLive(t, url, "FQ", p.cfg.PostgresDSN, clock)
	q.move(1, "todo")
	q.waitSlot("FQ-1")
	q.wantInFlight("other project's admission", q.runID("FQ-1"))
	p.wantInFlight("other project's admission", r11, r12, r13, r14)
	p.wantDelivered("other project's admission", initial...)
	q.d.stop()

	p.seedPhase("FP-11", phase.Implementing)
	state, _ := settled(t, p.d, "FP-11 holds its slot before the link", func(state api.State) bool { return holdsSlot(state, "FP-11") })
	committed := *state.Issues["FP-11"].Slot
	slotWriter := func() string {
		t.Helper()
		var writer string
		if err := p.st.Pool().QueryRow(t.Context(), `select xmin::text from slots where issue = $1`, "FP-11").Scan(&writer); err != nil {
			t.Fatalf("read the grant transaction of FP-11: %v", err)
		}
		return writer
	}
	committedBy := slotWriter()
	keepsSlot := func(when string) {
		t.Helper()
		state, body := settled(t, p.d, "FP-11 "+when, func(api.State) bool { return true })
		slot := state.Issues["FP-11"].Slot
		if !holdsSlot(state, "FP-11") || slot.Index != committed.Index || !slot.AdmittedAt.Equal(committed.AdmittedAt) {
			t.Fatalf("FP-11 %s shows slot %+v, active = %v; want slot %d admitted at %s: a slot reserves capacity for its issue "+
				"through its waits\nstate %s", when, slot, state.Admission.Active, committed.Index, committed.AdmittedAt.Format(time.RFC3339Nano), body)
		}
		if got := slotWriter(); got != committedBy {
			t.Fatalf("FP-11's slot row was written again %s by transaction %s, want the original grant %s", when, got, committedBy)
		}
		if waits, listed := blockedOn(state, "FP-11"); listed {
			t.Fatalf("FP-11 %s holds its slot and the state lists it blocked by %v\nstate %s", when, waits, body)
		}
	}
	task := p.planTask("FP-11")
	started := p.workerStarts("FP-11")
	p.tasks.hold("FP-11", task)
	p.board.place("FP-99", "in_progress", "", false)
	linked := p.move(11, "in_progress", "FP-99")
	p.waitAcknowledged("the event that links FP-11 to FP-99", linked)
	shown := p.waitKeptBlockers("the daemon to keep Dispatch's answer that FP-11 waits on FP-99", "FP-11", func(kept record.VisibleBlockers) bool {
		return slices.Equal(kept.Keys, []string{"FP-99"})
	})
	keepsSlot("while it waits on FP-99")
	p.tasks.takesNothing("while FP-11 waits on FP-99")
	p.startsOnly("FP-11", started, "while it waits on FP-99")
	p.wantInFlight("slot kept through a wait", r11, r12, r13, r14)
	p.wantDelivered("slot kept through a wait", initial...)
	p.tasks.closedWithoutDelivery("FP-99")
	p.board.place("FP-99", record.DoneStatus, "", false)
	p.waitAcknowledged("the event after FP-99 closed without delivery evidence", p.move(11, "in_progress", "FP-99"))
	p.waitKeptBlockers("the daemon to keep Dispatch's newer answer that FP-11 still waits on FP-99, closed without delivery evidence", "FP-11",
		func(kept record.VisibleBlockers) bool {
			return kept.Revision > shown.Revision && slices.Equal(kept.Keys, []string{"FP-99"})
		})
	keepsSlot("after FP-99 closed without delivery evidence")
	p.tasks.takesNothing("after FP-99 closed without delivery evidence")
	p.startsOnly("FP-11", started, "after FP-99 closed without delivery evidence")
	p.tasks.deliver()
	p.waitAcknowledged("the event after FP-99's outcome qualified", p.move(11, "in_progress", "FP-99"))
	p.tasks.waitTaken("once FP-99's outcome qualified")
	resumed := append(slices.Clone(started), claim.Role(task.Role))
	p.waitStarts("FP-11", resumed, "once FP-99's outcome qualified")
	keepsSlot("after its " + task.Role + " started in the slot it kept")
	p.startsOnly("FP-11", resumed, "after its "+task.Role+" started")
	p.tasks.drop()
	p.tasks.tookOnce("after its " + task.Role + " started")
	unlinked := p.move(11, "in_progress")
	p.waitAcknowledged("the event that takes FP-11's link to FP-99 off", unlinked)
	keepsSlot("once its link is gone")
	p.wantInFlight("slot kept after a wait", r11, r12, r13, r14)
	p.wantDelivered("slot kept after a wait", initial...)

	p.pull(11, 11, record.PullRequestOpen)
	p.pull(12, 12, record.PullRequestOpen)

	p.d.stop()
	rebindHeldPorts(t, &p.cfg)
	p.move(11, "in_progress")
	fresh, _ := p.board.issueFacts("FP-11")
	type bootRead struct {
		kept   record.VisibleBlockers
		writer string
		err    error
	}
	read := make(chan bootRead, 1)
	p.boot(func(o *overrides) {
		// The boot's admission pass (admitAtBoot) ends before this hold, and no background read of Dispatch has
		// started yet, so what the hold reads is that pass's answer alone.
		o.holdCatchUp = func(ctx context.Context) {
			var got bootRead
			got.err = p.st.Pool().QueryRow(ctx, `select xmin::text from slots where issue = $1`, "FP-11").Scan(&got.writer)
			if errors.Is(got.err, pgx.ErrNoRows) {
				got.err = nil
			}
			if got.err == nil {
				var kept map[string]record.VisibleBlockers
				kept, got.err = store.ReadOnly(ctx, p.st.Pool(), "read the blockers the boot kept", func(ctx context.Context, tx pgx.Tx) (map[string]record.VisibleBlockers, error) {
					return record.NewStore().VisibleBlockers(ctx, tx, p.cfg.Project)
				})
				got.kept = kept["FP-11"]
			}
			select {
			case read <- got:
			default:
			}
		}
	})
	atHold := testwait.Receive(t, "the rebooted daemon to reach its catch-up after its admission pass", read)
	switch {
	case atHold.err != nil:
		t.Fatalf("read FP-11's slot and kept blockers at the end of the boot's admission pass: %v", atHold.err)
	case atHold.kept.Revision < fresh.seq || len(atHold.kept.Keys) != 0:
		t.Fatalf("at the end of the boot's admission pass FP-11's kept blockers are %+v; want revision %d or later with no "+
			"blockers: the boot's admission pass reads Dispatch's answer that FP-11 waits on nothing", atHold.kept, fresh.seq)
	case atHold.writer == "":
		t.Fatalf("at the end of the boot's admission pass, which read that FP-11's link is gone, FP-11 holds no slot; want "+
			"its original grant %s: a slot reserves capacity for its issue through its waits", committedBy)
	case atHold.writer != committedBy:
		t.Fatalf("at the end of the boot's admission pass, which read that FP-11's link is gone, FP-11's slot row is written by "+
			"transaction %s, want the original grant %s", atHold.writer, committedBy)
	}
	keepsSlot("after the reboot's admission pass read that its link is gone")
	p.wantInFlight("reboot", r11, r12, r13, r14)
	p.wantDelivered("reboot", initial...)

	p.pull(12, 12, record.PullRequestClosed)
	p.pull(12, 112, record.PullRequestOpen)
	p.wantInFlight("unmerged close and replacement", r11, r12, r13, r14)
	p.wantDelivered("unmerged close and replacement", initial...)

	first := clock.Now()
	p.merge(11, 11)
	withEleven := append(slices.Clone(initial), r11)
	p.wantInFlight("delivery while still running", r11, r12, r13, r14)
	p.wantDelivered("delivery while still running", withEleven...)
	p.move(11, "done")
	p.waitStatus("FP-11", "done")
	p.wantInFlight("done after delivery", r12, r13, r14)
	p.wantDelivered("done after delivery", withEleven...)

	p.move(13, "backlog")
	p.waitStatus("FP-13", "backlog")
	p.wantInFlight("backlog", r12, r14)
	p.wantDelivered("backlog", withEleven...)
	// Main published an unrelated merge (#42 on unrelated-work) and a merge from a fork's
	// legion/FP-14 here, and proved the GitHub consumer applied neither. The all-tree deleted that
	// consumer, its pull request facts and the engine handlers that judged them (4e533335), and
	// nothing else records a pull request, so no step of this run is left to refuse them.

	p.board.place("FP-98", "in_progress", "", false)
	p.move(15, "todo", "FP-98")
	var named api.State
	p.waitState("Legion names FP-98 as the blocker of FP-15, which waits in line", func(state api.State) bool {
		named = state
		waits, blocked := blockedOn(state, "FP-15")
		return slices.Contains(state.Admission.Active, "FP-15") ||
			slices.Contains(state.Admission.Waiting, "FP-15") && blocked && slices.Equal(waits, []string{"FP-98"})
	})
	if slices.Contains(named.Admission.Active, "FP-15") || named.Issues["FP-15"].Slot != nil {
		t.Fatalf("Legion granted FP-15 a slot while Dispatch shows it blocked by FP-98 before its admission: active = %v, slot %+v; "+
			"an issue blocked before its admission holds no slot", named.Admission.Active, named.Issues["FP-15"].Slot)
	}
	p.holdsNoSlot("FP-15", "while Dispatch shows it blocked by FP-98 before its admission")
	p.board.place("FP-98", record.DoneStatus, "", false)
	p.move(15, "todo", "FP-98")
	p.waitSlot("FP-15")
	r15 := p.runID("FP-15")
	p.wantInFlight("admission once the blocker closed", r12, r14, r15)
	p.wantDelivered("admission once the blocker closed", withEleven...)
	p.move(15, "backlog")
	p.waitStatus("FP-15", "backlog")
	p.wantInFlight("backlog of the issue admitted once its blocker closed", r12, r14)
	p.wantDelivered("backlog of the issue admitted once its blocker closed", withEleven...)

	clock.advance(time.Minute)
	p.seedPhase("FP-12", phase.Implementing)
	p.merge(12, 112)
	p.move(12, "done")
	p.waitStatus("FP-12", "done")
	withReplacement := append(slices.Clone(withEleven), r12)
	p.wantInFlight("the replacement's merge and done", r14)
	p.wantDelivered("the replacement's merge and done", withReplacement...)

	p.move(11, "todo")
	p.waitSlot("FP-11")
	r11b := p.runID("FP-11")
	if r11b == r11 {
		t.Fatalf("reopen of FP-11: got run %d, want a different identity", r11b)
	}
	p.wantInFlight("reopen", r14, r11b)
	p.wantDelivered("reopen", withReplacement...)

	clock.advanceTo(first.Add(24 * time.Hour))
	p.wantInFlight("age-out", r14, r11b)
	p.wantDelivered("age-out", r12)
}

type flowLive struct {
	liveProof
	clock *waveClock
	tasks *flowTaskFront
	rt    *fake.Runtime
}

// pull records pull request number of issue n in state where the all-tree reads a pull request: its
// pull_requests row. Main's daemon wrote the row from GitHub's pull request event. The all-tree
// deleted that consumer and its engine handlers (4e533335), and nothing else writes the row, so the
// test writes it in the seed's exclusive transaction (seedTransact).
func (r *flowLive) pull(n, number int, state record.PullRequestState) {
	r.t.Helper()
	if err := seedTransact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, r.pullRow(n, number, state))
	}); err != nil {
		r.t.Fatalf("record pull request #%d of %s-%d as %s: %v", number, r.cfg.Project, n, state, err)
	}
}

// pullRow is the row of pull request number on issue n's branch. A merge is dated on the later of
// the test's clock and the wall clock: the workflow attributes a merge to the run only when it is
// not dated before the run's start, and either clock may have stamped that start.
func (r *flowLive) pullRow(n, number int, state record.PullRequestState) record.PullRequest {
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	pr := record.PullRequest{State: state, Issue: key, Repo: liveRepo, Number: number, Branch: claim.IssueBranch(key),
		HeadSHA: fmt.Sprintf("%040x", number), Base: "main", Failing: []string{}}
	if state == record.PullRequestMerged {
		pr.MergeSHA, pr.MergedAt = fmt.Sprintf("%040x", 1000+number), r.clock.Now()
		if now := time.Now().UTC(); now.After(pr.MergedAt) {
			pr.MergedAt = now
		}
	}
	return pr
}

// merge records pull request number of issue n merged and applies the merge through the door the
// all-tree keeps for one: workflow.Engine.TakeMerge, which carries the workflow core's take_merge
// effect and records the run's delivery. Both writes share one transaction, and the engine reads
// the test's clock, so the delivery is stamped on it as the daemon's own engine would stamp it.
func (r *flowLive) merge(n, number int) {
	r.t.Helper()
	cfg := engineConfig(r.cfg, "", nil)
	cfg.Clock = r.clock.Now
	engine := workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	if err := seedTransact(engine.OpenFact(r.t.Context()), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPullRequest(ctx, tx, r.pullRow(n, number, record.PullRequestMerged)); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		stored, err := r.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		task, _ := stored.MergingTask()
		return engine.TakeMerge(ctx, tx, *issue, task, liveRepo, number, true)
	}); err != nil {
		r.t.Fatalf("take the merge of pull request #%d for %s: %v", number, key, err)
	}
}

func newFlowLive(t *testing.T, natsURL, project, dsn string, clock *waveClock) *flowLive {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {}}
	if dsn != "" {
		cfg.PostgresDSN = dsn
	}
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: clock}
	r.board.storedPlansOnly = true
	if project == "FQ" {
		r.board.numbered = liveEventIDs + 1000
	}
	r.board.listing()
	r.tasks = newFlowTaskFront(t, r.board)
	r.cfg.DispatchURL = r.tasks.url
	r.boot()
	return r
}

func (r *flowLive) boot(edits ...func(*overrides)) {
	r.t.Helper()
	rt := fake.NewRuntime()
	rt.InPod = true
	r.rt = rt
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(r.t)
	o.clock = r.clock
	for _, edit := range edits {
		edit(&o)
	}
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
}

func (r *flowLive) move(n int, status string, blockers ...string) uint64 {
	r.t.Helper()
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	before, held := r.board.issueFacts(key)
	if blockers == nil {
		blockers = []string{}
	}
	moved := !held || before.status != status
	changed := []string{}
	if moved {
		changed = append(changed, "status")
	}
	if (held && before.status == record.DoneStatus) != (status == record.DoneStatus) {
		changed = append(changed, "closed_at")
	}
	if !held || !before.handed {
		changed = append(changed, "labels")
	}
	if !slices.Equal(before.blockedBy, blockers) {
		changed = append(changed, "blocked_by")
	}
	r.board.place(key, status, "", true)
	if !r.board.feeds(key) {
		r.board.feed(key, 0)
	}
	r.board.block(key, blockers)
	at := r.clock.Now().UTC().Format(time.RFC3339Nano)
	kind := "issue.updated"
	if moved && status == record.DoneStatus {
		kind = "issue.closed"
	}
	actor := map[string]string{"kind": "user", "id": "human"}
	_, stored, eventID := r.board.storeIssueUpdateNext(key, 0, nil, func(seq int64, _ map[string]any) map[string]any {
		payload := map[string]any{
			"key": key, "title": key, "number": n, "project": r.cfg.Project, "ancestors": []string{},
			"status": status, "changed": changed, "rank": "U", "labels": liveDispatchLabels(true),
			"claim": nil, "blocked_by": blockers, "last_seq": seq, "resolved_repo": liveRepo,
			"created_at": at, "updated_at": at, "resolved_priority": nil, "priority_from": nil,
		}
		if kind == "issue.closed" {
			payload["closed_at"] = at
			payload["close"] = map[string]any{"disposition": "ordinary", "request_id": nil, "actor": actor}
		}
		return map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": kind,
			"actor": actor, "notify": true, "created_at": at, "payload": payload,
		}
	})
	subject := "notifications.dispatch.issue." + key + "." + kind
	r.publishEnvelope(subject, "dispatch", eventID, string(stored))
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatalf("read the notification stream: %v", err)
	}
	message, err := stream.GetLastMsgForSubject(r.t.Context(), subject)
	if err != nil {
		r.t.Fatalf("read the envelope of %s on %s: %v", key, subject, err)
	}
	return message.Sequence
}

func (r *flowLive) waitAcknowledged(what string, seq uint64) {
	r.t.Helper()
	name := "legion-go-" + r.cfg.Project + "-dispatch"
	testwait.Eventually(r.t, "the daemon's Dispatch consumer "+name+" to acknowledge "+what, func() bool {
		consumer, err := r.js.Consumer(r.t.Context(), "ENVOY_NOTIFICATIONS", name)
		if err != nil {
			return false
		}
		info, err := consumer.Info(r.t.Context())
		return err == nil && info.AckFloor.Stream >= seq
	})
}

func (r *flowLive) seedPhase(key string, at phase.Phase) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s before seeding its phase: %v", key, err)
		}
		if _, err := seedIssueAt(ctx, tx, r.records, *issue, at); err != nil {
			return err
		}
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: "spec-" + key,
			Step: record.DesignStepSpec, LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	}); err != nil {
		r.t.Fatal(err)
	}
	r.board.approve("spec-"+key, 1, 1)
}

func (r *flowLive) waitState(what string, holds func(api.State) bool) {
	r.t.Helper()
	testwait.Eventually(r.t, what, r.d.stateMeets(holds))
}

func (r *flowLive) waitStatus(key, status string) {
	r.t.Helper()
	r.waitState(key+" reaches status "+status, func(state api.State) bool {
		return state.Issues[key].Status == status
	})
}

func (r *flowLive) waitSlot(key string) {
	r.t.Helper()
	r.waitState(key+" holds an admission slot", func(state api.State) bool {
		return holdsSlot(state, key)
	})
}

func (r *flowLive) slotWriter(key string) string {
	r.t.Helper()
	var writer string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select xmin::text from slots where issue = $1`, key).Scan(&writer); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read the slots row of %s: %v", key, err)
	}
	return writer
}

func (r *flowLive) holdsNoSlot(key, when string) {
	r.t.Helper()
	var state api.State
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		state = r.d.state()
		return slices.Contains(state.Admission.Active, key) || state.Issues[key].Slot != nil || r.slotWriter(key) != ""
	}) {
		r.t.Fatalf("Legion granted %s a slot %s: active = %v, slot %+v; an issue Dispatch shows blocked before its admission "+
			"holds no slot", key, when, state.Admission.Active, state.Issues[key].Slot)
	}
	if len(state.Admission.Active) >= state.Admission.Cap {
		r.t.Fatalf("Legion holds %v in its %d slots %s, so no slot stood free and %s's holding none shows nothing",
			state.Admission.Active, state.Admission.Cap, when, key)
	}
}

func (r *flowLive) planTask(key string) dispatch.WorkflowTask {
	r.t.Helper()
	plan, kept := r.board.selectedPlanOf(key)
	at := slices.IndexFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.ID != "" && task.Role != "" && task.Role != string(claim.RoleArchitect)
	})
	if !kept || at < 0 {
		r.t.Fatalf("the board holds plan %+v for %s (selected %t), with no task of a role other than the architect's", plan, key, kept)
	}
	return plan.Tasks[at]
}

func (r *flowLive) workerStarts(key string) []claim.Role {
	var roles []claim.Role
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == key && call.Spec.Role != claim.RoleArchitect {
			roles = append(roles, call.Spec.Role)
		}
	}
	return roles
}

func (r *flowLive) startsOnly(key string, want []claim.Role, when string) {
	r.t.Helper()
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool { return !slices.Equal(r.workerStarts(key), want) }) {
		r.t.Fatalf("Legion started the workers %v on %s %s; want %v", r.workerStarts(key), key, when, want)
	}
	r.t.Logf("Legion started the workers %v on %s %s", want, key, when)
}

func (r *flowLive) waitStarts(key string, want []claim.Role, when string) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("Legion to start the workers %v on %s %s", want, key, when), func() bool {
		return len(r.workerStarts(key)) >= len(want)
	})
	if got := r.workerStarts(key); !slices.Equal(got, want) {
		r.t.Fatalf("Legion started the workers %v on %s %s; want %v", got, key, when, want)
	}
}

type flowTaskFront struct {
	t         *testing.T
	board     *liveDispatch
	url       string
	mu        sync.Mutex
	issue     string
	task      dispatch.WorkflowTask
	slot      *dispatch.WorkflowTaskSlot
	attempt   *dispatch.WorkflowAttempt
	blockedBy []string
	shown     int
	takes     []dispatch.TaskTake
	dropped   *dispatch.WorkflowTaskSlot
	taking    sync.WaitGroup
	refusing  bool
	listings  int
	refused   int
	reads     int
	hiding    bool
	hidden    int
}

func newFlowTaskFront(t *testing.T, board *liveDispatch) *flowTaskFront {
	t.Helper()
	f := &flowTaskFront{t: t, board: board}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

func (f *flowTaskFront) hold(issue string, task dispatch.WorkflowTask) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issue, f.task, f.attempt, f.blockedBy, f.shown, f.takes = issue, task, nil, nil, 0, nil
	f.slot = &dispatch.WorkflowTaskSlot{ID: task.ID, Key: task.ID, Role: task.Role, ReadinessRevision: 1}
}

func (f *flowTaskFront) closedWithoutDelivery(blocker string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blockedBy, f.shown = []string{blocker}, 0
}

func (f *flowTaskFront) deliver() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blockedBy, f.shown = nil, 0
	f.slot.Ready, f.slot.ReadinessRevision = true, 2
}

func (f *flowTaskFront) drop() {
	f.mu.Lock()
	f.slot, f.dropped = nil, f.slot
	f.mu.Unlock()
	f.taking.Wait()
}

func (f *flowTaskFront) seen() (dispatch.WorkflowTaskSlot, int, []dispatch.TaskTake) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *cmp.Or(f.slot, f.dropped), f.shown, slices.Clone(f.takes)
}

func (f *flowTaskFront) takesNothing(when string) {
	f.t.Helper()
	testwait.Eventually(f.t, "the daemon to read "+f.issue+"'s workflow with its held task "+when, func() bool {
		_, shown, _ := f.seen()
		return shown > 0
	})
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		_, _, takes := f.seen()
		return len(takes) != 0
	}) {
		slot, _, takes := f.seen()
		f.t.Fatalf("Legion took %s's task %s %s, with the takes %+v; want the task held until the link is met", f.issue, slot.Key, when, takes)
	}
	slot, shown, _ := f.seen()
	f.t.Logf("the daemon read %s's workflow %d times showing its task %s held and took nothing %s", f.issue, shown, slot.Key, when)
}

func (f *flowTaskFront) waitTaken(when string) {
	f.t.Helper()
	testwait.Eventually(f.t, "the daemon to take "+f.issue+"'s ready task "+when, func() bool {
		_, _, takes := f.seen()
		return len(takes) != 0
	})
	f.tookOnce(when)
}

func (f *flowTaskFront) tookOnce(when string) {
	f.t.Helper()
	slot, shown, takes := f.seen()
	if len(takes) == 0 || slices.ContainsFunc(takes, func(take dispatch.TaskTake) bool {
		id, err := uuid.Parse(take.RequestID)
		return err != nil || id == uuid.Nil || take.RequestID != takes[0].RequestID || take.ReadinessRevision != slot.ReadinessRevision
	}) {
		f.t.Fatalf("Legion took %s's task %s with %+v %s; want one request, with a nonzero UUID, at readiness %d", f.issue, slot.Key, takes, when, slot.ReadinessRevision)
	}
	f.t.Logf("the daemon read %s's workflow %d times and took its task %s %s: %+v", f.issue, shown, slot.Key, when, takes)
}

func (f *flowTaskFront) refuses(req *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/FP-1" {
		f.reads++
	}
	if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues" || !req.URL.Query().Has("project") {
		return false
	}
	f.listings++
	if f.refusing && f.listings > 0 {
		f.refused++
		return true
	}
	return false
}

func (f *flowTaskFront) refuseListings(on bool) (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusing = on
	return f.refused, f.reads
}

func (f *flowTaskFront) hideFromListings(on bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hiding = on
	return f.hidden
}

func (f *flowTaskFront) hides(req *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.hiding || req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues" || !req.URL.Query().Has("project") {
		return false
	}
	f.hidden++
	return true
}

func (f *flowTaskFront) listWithout(w http.ResponseWriter, req *http.Request, key string) {
	answer := httptest.NewRecorder()
	f.board.ServeHTTP(answer, req)
	var page map[string]any
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &page) != nil {
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		return
	}
	items, _ := page["items"].([]any)
	items = slices.DeleteFunc(items, func(item any) bool {
		row, _ := item.(map[string]any)
		return row["key"] == key
	})
	page["items"], page["total"] = items, len(items)
	writeOutsideTaskTestJSON(f.t, w, page)
}

func (f *flowTaskFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if f.refuses(req) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if f.hides(req) {
		f.listWithout(w, req, "FP-1")
		return
	}
	f.mu.Lock()
	issue, held, run := f.issue, f.slot != nil, ""
	var slot dispatch.WorkflowTaskSlot
	if held {
		slot = *f.slot
	}
	taking := held && req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+issue+"/tasks/"+slot.Key+"/take"
	if taking {
		f.taking.Add(1)
	}
	if f.attempt != nil {
		run = "/api/v2/issues/" + issue + "/runs/" + f.attempt.ID + "/launches/"
	}
	f.mu.Unlock()
	path, execution := strings.CutSuffix(req.URL.Path, "/execution")
	number, launch := strings.CutPrefix(path, run)
	launch = launch && run != "" && number != "" && strings.Trim(number, "0123456789") == ""
	switch {
	case held && req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+issue+"/workflow":
		f.showTask(w, req, issue)
	case taking:
		defer f.taking.Done()
		f.grant(w, req, issue, slot)
	case launch && execution && req.Method == http.MethodPut:
		w.WriteHeader(http.StatusNoContent)
	case launch && !execution && req.Method == http.MethodGet:
		writeOutsideTaskTestJSON(f.t, w, map[string]any{"eligible": true})
	case launch && !execution && req.Method == http.MethodPut:
		f.confirm(w, req, issue)
	default:
		f.board.ServeHTTP(w, req)
	}
}

func (f *flowTaskFront) showTask(w http.ResponseWriter, req *http.Request, issue string) {
	answer := httptest.NewRecorder()
	f.board.ServeHTTP(answer, req)
	var snapshot map[string]any
	f.mu.Lock()
	held := f.slot != nil
	var slot dispatch.WorkflowTaskSlot
	if held {
		slot = *f.slot
	}
	attempt, blockedBy := f.attempt, slices.Clone(f.blockedBy)
	f.mu.Unlock()
	if !held || answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &snapshot) != nil {
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		return
	}
	task, err := flowJSONObject(slot)
	if err == nil && attempt != nil {
		var row map[string]any
		row, err = flowJSONObject(*attempt)
		attempts, _ := snapshot["attempts"].([]any)
		snapshot["attempts"] = append(attempts, row)
	}
	if err != nil {
		f.t.Errorf("encode the task %+v of %s: %v", slot, issue, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	snapshot["tasks"] = []any{task}
	if blockedBy != nil {
		admission, _ := snapshot["admission"].(map[string]any)
		if admission == nil {
			admission = map[string]any{}
		}
		admission["blocked_by"], admission["eligible"] = blockedBy, false
		snapshot["admission"] = admission
	}
	f.mu.Lock()
	f.shown++
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(snapshot); err != nil && !clientGone(req, err) {
		f.t.Errorf("write the workflow of %s with its task: %v", issue, err)
	}
}

func flowJSONObject(value any) (map[string]any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	return object, json.Unmarshal(encoded, &object)
}

func (f *flowTaskFront) grant(w http.ResponseWriter, req *http.Request, issue string, slot dispatch.WorkflowTaskSlot) {
	var take dispatch.TaskTake
	if err := json.NewDecoder(req.Body).Decode(&take); err != nil {
		f.t.Errorf("decode the take of %s's task %s: %v", issue, slot.Key, err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	plan, _ := f.board.selectedPlanOf(issue)
	f.mu.Lock()
	f.takes = append(f.takes, take)
	if f.attempt == nil {
		f.attempt = &dispatch.WorkflowAttempt{ID: uuid.NewString(), Task: slot.Key, TaskKey: slot.Key, TeamRun: take.TeamRun,
			TeamProject: f.board.project, PlanID: plan.ID, Definition: f.task, Inputs: []dispatch.WorkflowInput{},
			Launches: []dispatch.WorkflowLaunch{}, Current: true}
		if f.slot != nil {
			f.slot.Ready, f.slot.Attempt, f.slot.TeamRun, f.slot.LaunchReady = false, f.attempt.ID, take.TeamRun, true
		}
	}
	granted := dispatch.TaskGrant{Task: slot.Key, Attempt: f.attempt.ID, TeamRun: f.attempt.TeamRun}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(granted); err != nil && !clientGone(req, err) {
		f.t.Errorf("write the grant of %s's task %s: %v", issue, slot.Key, err)
	}
}

func (f *flowTaskFront) confirm(w http.ResponseWriter, req *http.Request, issue string) {
	var binding report.Binding
	if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
		f.t.Errorf("decode the launch binding of %s: %v", issue, err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeOutsideTaskTestJSON(f.t, w, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
		Workspace: "issue", PlaceKey: issue, Repository: liveRepo, Revision: "0123456789abcdef0123456789abcdef01234567",
	}})
}

func (r *flowLive) waitKeptBlockers(what, key string, want func(record.VisibleBlockers) bool) record.VisibleBlockers {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (record.VisibleBlockers, bool) {
		kept := keptBlockers(r.t, r.st.Pool(), r.cfg.Project)[key]
		return kept, want(kept)
	})
}

func (r *flowLive) wantSelectedPlan(step string, keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		testwait.Eventually(r.t, step+": the board holds the task plan the daemon wrote for "+key+", each task with a role", func() bool {
			plan, kept := r.board.selectedPlanOf(key)
			return kept && len(plan.Tasks) > 0 && !slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.Role == "" })
		})
	}
}

func (r *flowLive) runID(key string) int64 {
	r.t.Helper()
	var id int64
	if err := r.st.Pool().QueryRow(r.t.Context(), `select id from flow_runs where project=$1 and issue=$2 and ended_at is null`, r.cfg.Project, key).Scan(&id); err != nil {
		r.t.Fatalf("open run identity of %s: got no row (%v), want a durable identity", key, err)
	}
	return id
}

func (r *flowLive) wantDelivered(step string, want ...int64) {
	r.t.Helper()
	now := r.clock.Now()
	r.wantRuns(step, "delivered", want, `select id from flow_runs where project=$1 and delivery_repo=$2
		and delivered_at > $3 and delivered_at <= $4 order by id`, r.cfg.Project, liveRepo, now.Add(-24*time.Hour), now)
}

func (r *flowLive) wantInFlight(step string, want ...int64) {
	r.t.Helper()
	r.wantRuns(step, "in-flight", want, `select r.id from flow_runs r join issues i on i.key=r.issue and i.project=r.project
		where r.project=$1 and i.repo=$2 and r.ended_at is null order by r.id`, r.cfg.Project, liveRepo)
}

func (r *flowLive) wantRuns(step, what string, want []int64, sql string, args ...any) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), sql, args...)
	if err != nil {
		r.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.t.Fatalf("%s: %s run identities: got %v, want %v", step, what, got, want)
	}
}
