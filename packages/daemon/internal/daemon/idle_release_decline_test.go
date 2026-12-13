package daemon

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// idleRigUnpushed is what the rig's shim reads in a workspace that holds one commit no branch or
// tag on origin holds: the working copy sits on it and holds no change of its own.
var idleRigUnpushed = runtime.WorkspaceWork{Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Count: 1,
	Commits: []string{"9b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c"}}

// idleRigPasses is how many idle passes a test runs where it asserts that a pass did nothing: each
// one a pass of the rule over the pod and a drain of the outbox after it, as the daemon's own idle
// tick and outbox runner make them.
const idleRigPasses = 6

// sequenceValue is the last id the sequence of table's id column handed out: an insert into that
// table takes the next one, so a value that does not move is a table nothing was inserted into,
// rows written and deleted again included.
func (r *idleRig) sequenceValue(t *testing.T, table string) int64 {
	t.Helper()
	var last *int64
	if err := r.pool.QueryRow(context.Background(), `select pg_sequence_last_value(pg_get_serial_sequence($1, 'id')::regclass)`,
		table).Scan(&last); err != nil {
		t.Fatalf("read the id sequence of %s: %v", table, err)
	}
	if last == nil {
		return 0
	}
	return *last
}

// roleMessages is every message the outbox published to the topic of the rig's role.
func roleMessages(publisher *outboxPublisher, token string) []string {
	var messages []string
	for _, published := range publisher.publishes() {
		if published.topic == notify.RoleTopicPrefix+token {
			messages = append(messages, published.message)
		}
	}
	return messages
}

// R5 of the release that keeps no saved workspace, its first test: a workspace with one commit
// that origin does not hold keeps its pod. The release's check reads the commit and declines
// before any role stops, so the pod, its disk and the workspace on it stay as they were: the
// runtime takes no pod down and stops no process, the claim keeps the process it was running in
// that pod, and the next turn of the role is a turn in that same pod, whose workspace still holds
// the commit. The role is told which commit holds the release.
func TestAnIdleReleaseDeclinesAWorkspaceWithOneUnpushedCommitAndKeepsThePod(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	publisher := &outboxPublisher{}
	rig.runner.notices = publisher
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
	before := rig.machine.Claim()
	if before.Locator == nil {
		t.Fatal("the rig's implementer runs no process to keep")
	}
	sandbox, present := rig.rt.IssueSandbox(rig.issue.Key)
	if !present {
		t.Fatal("the rig's runtime holds no Sandbox for the issue")
	}
	launches := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume"))

	seedHistoricalIdleRelease(t, rig.w, rig.issue.Key)
	rig.drain(t)

	if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("teardowns asked = %v, want none: the pod holds a commit origin does not", asked)
	}
	if stops := rig.rt.CallsOf("Release"); len(stops) != 0 {
		t.Fatalf("the runtime stopped %d role processes, want none: the check declines before any role stops", len(stops))
	}
	if read, _ := rig.rt.reads(); len(read) != 1 {
		t.Fatalf("the workspace was read %d times, want once", len(read))
	}
	after := rig.machine.Claim()
	if after.State == supervise.StateSuspended {
		t.Fatalf("the claim = %s by %s, want it live in the pod it was in", after.State, after.SuspendedBy)
	}
	if after.Locator == nil || !reflect.DeepEqual(*after.Locator, *before.Locator) {
		t.Fatalf("the claim's process = %+v, want the %+v it had before the release: the role's next turn is in the same pod",
			after.Locator, before.Locator)
	}
	if now, present := rig.rt.IssueSandbox(rig.issue.Key); !present || now != sandbox {
		t.Fatalf("the issue's Sandbox = %q (present %t), want the %q it had: the pod and its disk stay", now, present, sandbox)
	}
	if relaunched := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); relaunched != launches {
		t.Fatalf("launches = %d, want the %d before the release: the role's process was never stopped, so nothing is launched again",
			relaunched, launches)
	}
	if records := rig.records(t); len(records.Releases) != 0 {
		t.Fatalf("releases recorded = %+v, want none", records.Releases)
	}
	messages := roleMessages(publisher, string(rig.token))
	if len(messages) != 1 || !strings.Contains(messages[0], idleRigUnpushed.Commits[0]) || !strings.Contains(messages[0], "legion/"+rig.issue.Key) {
		t.Fatalf("messages to %s = %q, want one naming the commit %s and the issue's branch", rig.token, messages, idleRigUnpushed.Commits[0])
	}
}

// A clean read is the daemon's newest word of the workspace, and the work a decline on record
// named is gone from it: the check deletes that decline before it goes on (store.ForgetIdleDecline).
// Kept, the decline would hold the pod for work that is no longer there, through the release of a
// pod no claim owns or a later close, once its roles have stopped. Each subtest stands a decline
// that no longer holds the pod — a turn of the live role after its last check — so the pass asks
// the workspace again, the read is clean, and after the drain no decline of the issue remains.
//
// idle_release: the idle release's check reads the workspace and the release goes on.
//
// left_pod: the close of a parked child whose planner an operator's resume brought back reads the
// workspace through the planner, and the close goes on.
func TestACleanReadForgetsTheDecline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// endedDecline records a decline of the rig's issue for one commit, read two hours ago in a pod
	// the runtime could not name, and a turn of the rig's role an hour ago, after that read.
	endedDecline := func(t *testing.T, rig *idleRig, role claim.Role) {
		t.Helper()
		if _, err := rig.pool.Exec(ctx, `insert into idle_release_declines
			(project, issue, declined_at, checked_at, role, reason, head, commits, changed, started_row, pod_uid)
			values ('legion', $1, now() - interval '2 hours', now() - interval '2 hours', $2, $3, $4, 1, false, 0, '')`,
			rig.issue.Key, string(role), pods.DeclineUnpushedWork, idleRigUnpushed.Head); err != nil {
			t.Fatalf("record the decline: %v", err)
		}
		if _, err := rig.pool.Exec(ctx, `update claims set last_turn_start = now() - interval '1 hour' where token = $1`,
			string(rig.token)); err != nil {
			t.Fatalf("record the role's turn after the decline: %v", err)
		}
	}

	t.Run("idle_release", func(t *testing.T) {
		rig := newIdleRig(t)
		endedDecline(t, rig, claim.RoleImplementer)
		seedHistoricalIdleRelease(t, rig.w, rig.issue.Key)
		rig.drain(t)
		if read, suspended := rig.rt.reads(); len(read) != 1 || suspended != 1 {
			t.Fatalf("the pass read the workspace %d times and took %d pods, want one clean read and the release", len(read), suspended)
		}
		if rig.declined(t) {
			t.Fatal("the decline stands after a read that found nothing origin does not hold")
		}
	})

	t.Run("left_pod", func(t *testing.T) {
		rig := newLeftPodRig(t, false)
		parkChild(t, rig)
		rig.drain(t)
		leftPodGone(rig)
		resumeAsOperator(t, rig)
		endedDecline(t, rig, claim.RolePlanner)
		lifecyclePass(rig)
		rig.drain(t)
		if read, _ := rig.rt.reads(); !slices.Equal(read, []claim.Role{claim.RolePlanner}) {
			t.Fatalf("the workspace was read through %v, want one clean read through the planner", read)
		}
		if got := rig.machine.Claim(); got.State != supervise.StateSuspended {
			t.Fatalf("the planner after the clean read = %s, want it stopped by the close", got.State)
		}
		if rig.declined(t) {
			t.Fatal("the decline stands after a read that found nothing origin does not hold")
		}
	})
}

// readClockRuntime is the idle rig's runtime with a hook run as the workspace read begins, before
// the fake answers it.
type readClockRuntime struct {
	*releaseRuntime
	reading func()
}

func (r *readClockRuntime) WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	r.reading()
	return r.releaseRuntime.WorkspaceWork(ctx, issue, token, mergedHeads)
}

// A decline is stamped with the moment its read began, not the moment the read answered: a turn
// that started while the read ran may have pushed the work the read found, and it is a turn after
// the decline, which ends it, only where the decline's moment is the read's start
// (pods.IdleDecline.Stands). The runner's clock reads t1 until the read begins and t2, ten
// seconds later, from then on; the decline reads t1.
func TestADeclineIsStampedWithTheMomentItsReadBegan(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
	t1 := time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond)
	t2 := t1.Add(10 * time.Second)
	var mu sync.Mutex
	began := false
	rig.runner.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		if began {
			return t2
		}
		return t1
	}
	rig.sup.deps.Runtime = &readClockRuntime{releaseRuntime: rig.rt, reading: func() {
		mu.Lock()
		defer mu.Unlock()
		began = true
	}}

	seedHistoricalIdleRelease(t, rig.w, rig.issue.Key)
	rig.drain(t)

	var declined, checked time.Time
	if err := rig.pool.QueryRow(context.Background(), `select declined_at, checked_at from idle_release_declines where issue = $1`,
		rig.issue.Key).Scan(&declined, &checked); err != nil {
		t.Fatalf("read the decline: %v", err)
	}
	if !declined.Equal(t1) || !checked.Equal(t1) {
		t.Fatalf("the decline reads declined at %s and checked at %s, want both at %s, when the read began (it answered at %s)",
			declined.UTC(), checked.UTC(), t1, t2)
	}
}
