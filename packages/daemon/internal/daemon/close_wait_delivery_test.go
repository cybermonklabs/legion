package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// leftVerifyingLine is the one line a close-wait notice writes when its delivery finds its issue
// out of verifying, and publishedLine the one line of a notice the listener took
// (noticePublished).
const (
	leftVerifyingLine = "outbox notice finished without publishing: its issue left verifying"
	publishedLine     = "outbox notice published"
)

// closeWaitNotices is a notice of each kind that tells the owning architect what LEGION-2 waits
// for in verifying, worded as the workflow words them (workflow's tellEachStanding and
// closeNoResultAtRead).
var closeWaitNotices = []record.Notice{
	{Kind: "close-wait-standing", Role: claim.RoleArchitect,
		Reason: "LEGION-2 still waits in verifying for its close. Each term that holds it:\n- check c-done has no pass\nRead the whole wait in close-wait.md."},
	{Kind: "close-wait-no-result", Role: claim.RoleArchitect,
		Reason: "The production check of LEGION-2 closed, and check c-done still has no result. LEGION-2 stays open in verifying. Read what its close waits for in close-wait.md."},
}

// closeWaitChild is LEGION-2's record standing in at with status, at its first generation.
func closeWaitChild(at phase.Phase, status string) record.Issue {
	root := "LEGION-1"
	return record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: root, Parent: &root, Title: "Child", Phase: at, Generation: 1, Status: status}
}

// onNextChange is LEGION-2 taken into its first next change: in implementing at generation 2, the
// change open.
func onNextChange() record.Issue {
	child := closeWaitChild(phase.Implementing, "in_progress")
	child.Generation, child.NextChange, child.NextChanges = 2, 2, 1
	return child
}

// leftVerifying is each record LEGION-2 can leave verifying for while its notice waits: done, its
// close made, and its first next change.
func leftVerifying() []record.Issue {
	return []record.Issue{closeWaitChild(phase.Done, "done"), onNextChange()}
}

// closeWaitRig is tree LEGION-1 as a notice of its child meets it: the root LEGION-1 in
// implementing, its architect's claim idle over a live process, and the child LEGION-2 in
// verifying with no architect of its own, so the child's notices reach the root's architect
// (record.OwningArchitect). The listener has no session on the root architect's topic yet. The
// runner drains on the caller's goroutine (RunOnce), reads the clock the test moves, and writes
// JSON lines into logged.
type closeWaitRig struct {
	t         *testing.T
	pool      *store.Pool
	records   record.Store
	trees     *store.Store
	architect *supervise.Machine
	publisher *holderPublisher
	runner    *outbox
	logged    bytes.Buffer
	clock     time.Time
}

func newCloseWaitRig(t *testing.T) *closeWaitRig {
	t.Helper()
	ctx := context.Background()
	root := "LEGION-1"
	r := &closeWaitRig{t: t, pool: isolatedOutboxPool(t), records: record.NewStore(), publisher: &holderPublisher{}, clock: time.Now()}
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	putOutboxIssue(t, r.pool, r.records, closeWaitChild(phase.Verifying, "testing"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, root, claim.RoleArchitect)
	locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleArchitect})
	if err != nil {
		t.Fatalf("mint the architect's locator: %v", err)
	}
	if r.architect, _, err = sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: root, Issue: root,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle, Locator: &locator,
		Session: "ses-architect", SessionFile: t.TempDir() + "/session.jsonl"}, ""); err != nil {
		t.Fatalf("create the root architect's claim: %v", err)
	}
	r.trees = outboxTreeStore(t, r.pool, root)
	r.publisher.setAbsent(architectTopic(t, root))
	r.runner = &outbox{log: slog.New(slog.NewJSONHandler(&r.logged, nil)), pool: r.pool, dispatchProject: "LEGION", records: r.records,
		notices: r.publisher, supervisor: sup, trees: r.trees, project: "legion", now: func() time.Time { return r.clock }}
	return r
}

// enqueue queues notice on issue, due before the rig's clock, and returns its row's id.
func (r *closeWaitRig) enqueue(issue string, notice record.Notice) int64 {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue, notice, r.clock.Add(-time.Minute)))
	var id int64
	if err := r.pool.QueryRow(context.Background(), `select id from outbox where kind = 'notice' and issue = $1`, issue).Scan(&id); err != nil {
		r.t.Fatalf("read the id of %s's notice row: %v", issue, err)
	}
	return id
}

// attempt runs the rows due at the rig's clock and returns that moment, then moves the clock two
// minutes on, past the backoff of a row that waited.
func (r *closeWaitRig) attempt() time.Time {
	r.t.Helper()
	at := r.clock
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("run the outbox at %s: %v", at, err)
	}
	r.clock = r.clock.Add(2 * time.Minute)
	return at
}

// queueWaiting queues notice on LEGION-2 in verifying and runs its first attempt, which waits: the
// root architect's claim holds its role and no session holds its topic, the listener's no-holder
// answer. It fails the test unless that attempt tried one publish, delivered nothing and left the
// row, and returns the row's id.
func (r *closeWaitRig) queueWaiting(notice record.Notice) int64 {
	r.t.Helper()
	id := r.enqueue("LEGION-2", notice)
	r.attempt()
	if attempts, delivered := r.publisher.snapshot(); attempts != 1 || len(delivered) != 0 || outboxRows(r.t, r.pool) != 1 {
		r.t.Fatalf("the first attempt tried %d publishes, delivered %v and left %d rows; want one publish refused and the row waiting for its architect",
			attempts, deliveredKinds(r.t, delivered), outboxRows(r.t, r.pool))
	}
	return id
}

// release suspends the root architect's claim as an idle release's role stop leaves it, its
// session kept and its process gone (supervise.SuspendedByReleased), and records the claim's row
// in the store the runner's delivery wake takes its resume against (recordedReleasedClaim says
// why). Only a wake brings it back.
func (r *closeWaitRig) release() {
	r.t.Helper()
	ctx := context.Background()
	if err := r.architect.Handle(ctx, supervise.RequestSuspend{Claim: r.architect.Claim().Token, Reason: "the issue's pod is released",
		By: supervise.SuspendedByReleased}); err != nil {
		r.t.Fatalf("release the root architect's claim: %v", err)
	}
	r.architect.Wait()
	held := r.architect.Claim()
	if !held.Released() {
		r.t.Fatalf("the root architect after the release = %s by %q, want it released", held.State, held.SuspendedBy)
	}
	if err := r.trees.PutClaim(ctx, held); err != nil {
		r.t.Fatalf("record the released architect's claim: %v", err)
	}
}

// loggedNotice is one line of the runner's log about a notice row, with the fields these tests
// read: Phase and PhaseReadAt are empty where the line names none. It prints as the line.
type loggedNotice struct {
	text        string
	Msg         string          `json:"msg"`
	Row         int64           `json:"row"`
	Kind        string          `json:"kind"`
	Issue       string          `json:"issue"`
	Phase       json.RawMessage `json:"phase"`
	PhaseReadAt json.RawMessage `json:"phase_read_at"`
}

func (l loggedNotice) String() string { return l.text }

// lines is each line of the runner's log whose message is msg, in order.
func (r *closeWaitRig) lines(msg string) []loggedNotice {
	r.t.Helper()
	var found []loggedNotice
	decoder := json.NewDecoder(bytes.NewReader(r.logged.Bytes()))
	for decoder.More() {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			r.t.Fatalf("read the runner's log: %v", err)
		}
		var head struct {
			Msg string `json:"msg"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			r.t.Fatalf("read the log line %s: %v", raw, err)
		}
		if head.Msg != msg {
			continue
		}
		line := loggedNotice{text: string(raw)}
		if err := json.Unmarshal(raw, &line); err != nil {
			r.t.Fatalf("read the log line %s: %v", raw, err)
		}
		found = append(found, line)
	}
	return found
}

// wantLine fails the test unless the log holds one line of msg, of row id with kind and issue,
// that names phase at and, as phase_read_at, readAt as a time in UTC. An empty at wants a line
// that names neither.
func (r *closeWaitRig) wantLine(msg string, id int64, kind record.NoticeKind, issue string, at phase.Phase, readAt time.Time) {
	r.t.Helper()
	lines := r.lines(msg)
	if len(lines) != 1 {
		r.t.Errorf("%q lines = %v, want one", msg, lines)
		return
	}
	line := lines[0]
	if line.Row != id || line.Kind != string(kind) || line.Issue != issue {
		r.t.Errorf("the line %v, want row %d, kind %s and issue %s", line, id, kind, issue)
	}
	if at == "" {
		if line.Phase != nil || line.PhaseReadAt != nil {
			r.t.Errorf("the line %v, want it to name no phase and no phase_read_at", line)
		}
		return
	}
	var named phase.Phase
	if err := json.Unmarshal(line.Phase, &named); err != nil || named != at {
		r.t.Errorf("the line %v, want phase %s", line, at)
	}
	var read time.Time
	err := json.Unmarshal(line.PhaseReadAt, &read)
	if _, offset := read.Zone(); err != nil || !read.Equal(readAt) || offset != 0 {
		r.t.Errorf("the line %v, want phase_read_at %s, the runner's clock at that attempt, in UTC", line, readAt.UTC().Format(time.RFC3339Nano))
	}
}

// dropped fails the test unless the attempt at at, after LEGION-2 left verifying for left,
// finished row id of kind and published nothing: no publish tried after the first attempt's, no
// published line, and the one drop line naming left as read at at.
func (r *closeWaitRig) dropped(id int64, kind record.NoticeKind, left phase.Phase, at time.Time) {
	r.t.Helper()
	attempts, delivered := r.publisher.snapshot()
	if rows := outboxRows(r.t, r.pool); attempts != 1 || len(delivered) != 0 || rows != 0 {
		r.t.Errorf("after LEGION-2 left verifying for %s: %d publishes tried, delivered %v, %d rows left; want no publish after the first attempt's and the row finished",
			left, attempts, deliveredKinds(r.t, delivered), rows)
	}
	if published := r.lines(publishedLine); len(published) != 0 {
		r.t.Errorf("published lines = %v, want none", published)
	}
	r.wantLine(leftVerifyingLine, id, kind, "LEGION-2", left, at)
}

// A close-wait notice tells the owning architect what an issue in verifying still waits for, so
// it is true only while the issue stands there. Its row can wait for its architect while the issue
// leaves verifying, closed or taken into a next change. Its next attempt reads the issue's phase in
// the read that routes it and, finding the issue out of verifying, publishes nothing, even to an
// architect whose session holds its role again: the row finishes with one line that names the
// phase it read and the runner's clock at that read, and no published line.
func TestACloseWaitNoticeWhoseIssueLeftVerifyingIsDropped(t *testing.T) {
	t.Parallel()
	for _, notice := range closeWaitNotices {
		for _, child := range leftVerifying() {
			t.Run(string(notice.Kind)+" to "+string(child.Phase), func(t *testing.T) {
				t.Parallel()
				r := newCloseWaitRig(t)
				id := r.queueWaiting(notice)
				putOutboxIssue(t, r.pool, r.records, child)
				r.publisher.setAbsent()
				r.dropped(id, notice.Kind, child.Phase, r.attempt())
			})
		}
	}
}

// The drop comes before the wake. A delivery to an architect whose pod was released wakes that pod
// for the notice (wakeForDelivery), and the root's pod is wakeable here whichever way its child
// left verifying, since the root stays in the workflow. A close-wait notice whose issue left
// verifying is no delivery, so its row finishes as above, with no resume recorded and the claim
// left released: a wake for it would bring a pod back for a notice it never publishes.
func TestACloseWaitNoticeWhoseIssueLeftVerifyingWakesNoReleasedArchitect(t *testing.T) {
	t.Parallel()
	for _, notice := range closeWaitNotices {
		for _, child := range leftVerifying() {
			t.Run(string(notice.Kind)+" to "+string(child.Phase), func(t *testing.T) {
				t.Parallel()
				r := newCloseWaitRig(t)
				id := r.queueWaiting(notice)
				r.release()
				putOutboxIssue(t, r.pool, r.records, child)
				r.dropped(id, notice.Kind, child.Phase, r.attempt())
				if resumes := podResumes(t, r.pool, "LEGION-1"); resumes != 0 {
					t.Errorf("recorded resumes of LEGION-1 = %d, want none: the dropped notice wakes nobody", resumes)
				}
				if held := r.architect.Claim(); !held.Released() {
					t.Errorf("the root architect is %s by %q, want it left released", held.State, held.SuspendedBy)
				}
			})
		}
	}
}

// A close-wait notice whose issue stands in verifying when it publishes is told as it always was,
// once, to the root's architect, and its published line names the phase its delivery read and the
// runner's clock at that read: the log shows the notice was true when it went out. The phase is
// the one the publishing attempt reads, not the one the row was queued in, so an issue that left
// verifying for a next change and came back to it before that attempt is in verifying there, and
// its notice publishes.
func TestACloseWaitNoticeWhoseIssueStandsInVerifyingIsPublished(t *testing.T) {
	t.Parallel()
	back := closeWaitChild(phase.Verifying, "testing")
	back.Generation, back.NextChanges = 2, 1
	for _, notice := range closeWaitNotices {
		for _, tc := range []struct {
			name  string
			moves []record.Issue
		}{
			{name: "still in verifying"},
			{name: "back in verifying after a next change", moves: []record.Issue{onNextChange(), back}},
		} {
			t.Run(string(notice.Kind)+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				r := newCloseWaitRig(t)
				id := r.queueWaiting(notice)
				for _, child := range tc.moves {
					putOutboxIssue(t, r.pool, r.records, child)
				}
				r.publisher.setAbsent()
				at := r.attempt()
				_, delivered := r.publisher.snapshot()
				if rows := outboxRows(t, r.pool); len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-1") || rows != 0 {
					t.Fatalf("delivered %v with %d rows left, want the notice published once to LEGION-1's architect and the row finished",
						deliveredKinds(t, delivered), rows)
				}
				if got := delivered[0].payload.(record.Notice); got.Kind != notice.Kind || got.Reason != notice.Reason {
					t.Errorf("delivered %s %q, want %s %q", got.Kind, got.Reason, notice.Kind, notice.Reason)
				}
				if drops := r.lines(leftVerifyingLine); len(drops) != 0 {
					t.Errorf("drop lines = %v, want none", drops)
				}
				r.wantLine(publishedLine, id, notice.Kind, "LEGION-2", phase.Verifying, at)
			})
		}
	}
}

// A notice of any other kind is published as it is, and its published line names no phase and no
// phase_read_at: the phase read is close-wait-standing's and close-wait-no-result's alone. The
// notice is the close-waits the workflow queues on the architect's own issue when it sets back
// that architect's done on a merged child (workflow's architectsDoneSetBack), here on the root in
// implementing. It holds that nothing else changes, so it passes whether or not the phase read
// exists.
func TestANoticeOfAnotherKindPublishesWithNoPhaseRead(t *testing.T) {
	t.Parallel()
	r := newCloseWaitRig(t)
	r.publisher.setAbsent()
	notice := record.Notice{Kind: "close-waits", Role: claim.RoleArchitect,
		Reason: "The daemon set your done on LEGION-2 back. Its pull request merged, so its checks or a person close it. Read what its close waits for in close-wait.md."}
	id := r.enqueue("LEGION-1", notice)
	r.attempt()
	_, delivered := r.publisher.snapshot()
	if rows := outboxRows(t, r.pool); len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-1") || rows != 0 {
		t.Fatalf("delivered %v with %d rows left, want the close-waits published once to LEGION-1's architect and the row finished",
			deliveredKinds(t, delivered), rows)
	}
	r.wantLine(publishedLine, id, notice.Kind, "LEGION-1", "", time.Time{})
}
