package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// idleRigIdleTeardown and idleRigIdleCancel are the two Info lines the idle release writes
// (outbox.releaseIssue, outbox.cancelRelease). Each says that the roles of the issue are coming
// back to the pod the release was about: the first that they resume in the same sessions at the
// next wake, the second that they go on in the same pod. Both are true of a release that
// suspended live claims and of no other, which is why the release of a pod no role can use
// writes neither: it suspended nothing, every claim of its issue is failed, retired or
// suspended, and the pod is gone for good.
const (
	idleRigIdleTeardown = "outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake"
	idleRigIdleCancel   = "outbox: the idle release of an issue's pod did not finish; its roles go on in the same pod"
)

// idleRigUnownedCancel is what the daemon logs when the release of a pod no role can use did not
// finish (outbox.cancelRelease): the pod stands with every claim of it as it was, since that
// release never touched one.
const idleRigUnownedCancel = "outbox: the release of an issue's pod that no role can use did not finish; the pod stands with every claim of it as it was"

// comingBackWords are the words of the idle release's two lines that say the issue's roles are
// coming back to the pod, read one by one rather than as whole sentences so that a reworded idle
// line borrowed by this rule is still caught: `resume` carries both the idle teardown's "resume
// in the same sessions" and the idle cancel's `resumed` attribute, and the other three carry
// what each of those lines says about the roles and the pod they return to.
var comingBackWords = []string{"resume", "its roles", "the same session", "the same pod"}

// watchedLog is a logger whose Info lines a test reads while the daemon writes them, as the
// cancel tests of idle_release_test.go read the line a release wrote.
func watchedLog() (*syncBuffer, *slog.Logger) {
	logs := &syncBuffer{}
	return logs, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

// releaseLogLines is every line of logs whose message is message, which is how one release's
// own line is read out of the whole log its lane wrote.
func releaseLogLines(logs *syncBuffer, message string) []string {
	var found []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			found = append(found, line)
		}
	}
	return found
}

// releaseLogLine is the one line of logs whose message is message. It fails where there is not
// exactly one: each of these lines ends one act of one release, and a test reading the first of
// two would miss a second release of the same pod writing the same words.
func releaseLogLine(t *testing.T, logs *syncBuffer, message string) string {
	t.Helper()
	found := releaseLogLines(logs, message)
	if len(found) != 1 {
		t.Fatalf("the log holds %d lines saying %q, want the one; it holds:\n%s", len(found), message, logs)
	}
	return found[0]
}

// saysNoRoleComesBack requires line to carry none of the words that say the issue's roles are
// coming back to the pod (comingBackWords), and the whole log to hold neither line the idle
// release writes: a release of a pod no role can use that borrowed either would tell an operator
// reading the log to wait for sessions that are failed, retired or suspended.
func saysNoRoleComesBack(t *testing.T, logs *syncBuffer, line, why string) {
	t.Helper()
	for _, word := range comingBackWords {
		if strings.Contains(line, word) {
			t.Errorf("%s says %q: %s\n%s", why, word, "no role of this pod is coming back to it", line)
		}
	}
	for _, idle := range []string{idleRigIdleTeardown, idleRigIdleCancel} {
		if strings.Contains(logs.String(), idle) {
			t.Errorf("the log holds the idle release's own line %q, which belongs to a release that suspended live claims:\n%s",
				idle, logs)
		}
	}
}

// startQueuedAt queues a start for a role of the issue at the outbox id row, due in an hour so
// that a drain runs the release's own rows and leaves this one standing. It is the shape of row
// the idle release's own cancel tests queue: the daemon's `start` request, written straight into
// the outbox at an id of the test's choosing, since what a release reads of it is where it sits
// against the release's rows and nothing else.
func (r *idleRig) startQueuedAt(t *testing.T, row int64, role claim.Role) {
	t.Helper()
	payload := fmt.Sprintf(`{"op":"start","tree":%q,"role":%q,"generation":1}`, r.issue.Tree, string(role))
	if _, err := r.pool.Exec(context.Background(), `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'supervise', $2, $3, 0, now() + interval '1 hour', '')`, row, r.issue.Key, payload); err != nil {
		t.Fatalf("queue the start of %s's %s at row %d: %v", r.issue.Key, role, row, err)
	}
}

// INFRA-1341 R6 and R9: what the release of a pod no role can use leaves behind for a deployment
// to read — the record of the release, the mark the teardown reads, the line that ends the
// release and the line its pass writes — and, as much, what none of them says.
//
// Every reading here is of a release that suspended no role, which is the whole of this rule:
// the record names no role, the mark names the rule rather than a role, and both lines say that
// the pod went with nobody in it. The idle release's own two lines say the opposite — the roles
// resume in the same sessions, the roles go on in the same pod — and an operator reading one of
// them over this release would wait for sessions that are failed, retired or suspended, and for a
// pod that is gone.
func TestAReleaseOfAnIssueWithNoLiveClaimRecordsItself(t *testing.T) {
	t.Parallel()

	t.Run("the record, the mark and the line of the release that took the pod", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.stoppedImplementer(t, false)
		// A second claim, so the line the teardown writes has more than one state to name: the
		// architect an earlier release left `released` beside the implementer whose launch
		// budget ran out. Neither can take a turn, which is the case the line states.
		rig.releasedArchitect(t)
		logs, log := watchedLog()
		rig.runner.log = log
		began := time.Now().UTC()

		seedHistoricalUnownedRelease(t, rig.w, rig.issue.Key)

		// The mark stands while the teardown is queued, and it is what tells the teardown which
		// release it belongs to: the kind the rule wrote, naming no role at all. The check
		// constraint of issue_releases refuses an empty role under any other kind.
		// It is read as an error and not a fatal one, so that a mark of the wrong kind is
		// reported beside what the teardown then did with it rather than in place of it.
		if kind, role := rig.releaseMark(t); kind != "unowned" || role != "" {
			t.Errorf("the mark = kind %q for role %q, want the unowned kind naming no role", kind, role)
		}

		rig.drain(t)

		records := rig.records(t)
		if len(records.Releases) != 1 {
			t.Fatalf("releases recorded = %+v, want the one the teardown completed", records.Releases)
		}
		recorded := records.Releases[0]
		if recorded.Project != "legion" || recorded.Issue != rig.issue.Key || recorded.Generation != 1 {
			t.Errorf("the release = %+v, want %s at generation 1 of legion", recorded, rig.issue.Key)
		}
		if len(recorded.Roles) != 0 {
			t.Errorf("the release records the roles %v, want none: it suspended no claim, and the architect"+
				" it found released belongs to the release that suspended it", recorded.Roles)
		}
		if recorded.BundleBytes != 0 {
			t.Errorf("the release records a bundle of %d bytes, want none: no release saves one", recorded.BundleBytes)
		}
		if recorded.At.IsZero() || recorded.At.Before(began.Add(-time.Second)) ||
			recorded.At.After(time.Now().UTC().Add(time.Second)) {
			t.Errorf("the release was recorded at %s, want the moment the teardown finished, which is after %s",
				recorded.At, began)
		}
		if len(records.Holds) != 0 {
			t.Errorf("holds recorded = %+v, want none: the pod was released, not kept", records.Holds)
		}

		// The line that ends the release: the issue, the Sandbox it deleted, and the state of
		// every claim of the issue, which is the case for the release stated claim by claim.
		line := releaseLogLine(t, logs, idleRigUnownedTeardown)
		sandbox, present := rig.rt.IssueSandbox(rig.issue.Key)
		if !present || sandbox == "" {
			t.Fatalf("the rig's runtime holds no Sandbox name for %s, so the line has none to carry", rig.issue.Key)
		}
		states := store.ClaimStates{
			{Role: claim.RoleArchitect, State: supervise.StateSuspended},
			{Role: claim.RoleImplementer, State: supervise.StateFailed},
		}
		for _, want := range []string{"issue=" + rig.issue.Key, "sandbox=" + sandbox, states.String()} {
			if !strings.Contains(line, want) {
				t.Errorf("the line that ended the release does not name %q:\n%s", want, line)
			}
		}
		saysNoRoleComesBack(t, logs, line, "the line that ended the release")
	})

	t.Run("a start queued between the mark and the teardown cancels the release", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.stoppedImplementer(t, false)
		logs, log := watchedLog()
		rig.runner.log = log

		seedHistoricalUnownedRelease(t, rig.w, rig.issue.Key)
		// A start queued above the release's own row once its mark stood: the pod is the one
		// that must answer it, so the release goes rather than the pod. The teardown of this
		// release is its one row and so its last, which is what the start is read against.
		rig.startQueuedAt(t, rig.boundary(t)+10, claim.RoleTester)

		rig.drain(t)

		if _, suspended := rig.rt.reads(); suspended != 0 {
			t.Fatalf("Sandbox teardowns = %d, want none: the pod stands to answer the start", suspended)
		}
		if rig.marked(t) {
			t.Fatal("the cancelled release left its mark behind")
		}
		records := rig.records(t)
		if len(records.Releases) != 0 {
			t.Fatalf("releases recorded = %+v, want none: the release was cancelled", records.Releases)
		}
		if len(records.Holds) != 1 || records.Holds[0].Reason != workflow.IdleHoldOvertaken.String() {
			t.Fatalf("holds recorded = %+v, want the one %s", records.Holds, workflow.IdleHoldOvertaken)
		}
		line := releaseLogLine(t, logs, idleRigUnownedCancel)
		if !strings.Contains(line, "issue="+rig.issue.Key) ||
			!strings.Contains(line, "hold="+workflow.IdleHoldOvertaken.String()) {
			t.Errorf("the cancelled release's line does not name the issue and the hold that stopped it:\n%s", line)
		}
		// The pod stands, and not one role of it is running in it: every claim is where the
		// stop that ended it left it, so the line must not say the roles go on in the same pod.
		saysNoRoleComesBack(t, logs, line, "the cancelled release's line")
	})

	// The idle release's own cancel, cancelled before its first role stop, so that nothing of
	// the pod was ever suspended and the two cancels differ only in the release they belong to.
	// Its wording is unchanged by this rule: an idle release that stopped short leaves live
	// claims going on in the pod it kept, which is what its line has always said.
	t.Run("an ordinary idle release cancelled before its first role stop keeps its own wording", func(t *testing.T) {
		rig := newIdleRig(t)
		logs, log := watchedLog()
		rig.runner.log = log

		seedHistoricalIdleRelease(t, rig.w, rig.issue.Key)
		// A start queued above the release's own rows once its mark stood: the boundary, the
		// release's first role stop, reads it and cancels the release before that stop acts, so
		// no role of the pod was suspended.
		rig.startQueuedAt(t, rig.boundary(t)+10, claim.RoleTester)
		rig.drain(t)

		if _, suspended := rig.rt.reads(); suspended != 0 {
			t.Fatalf("Sandbox teardowns = %d, want none: the release stopped at its boundary", suspended)
		}
		if rig.marked(t) {
			t.Fatal("the cancelled release left its mark behind")
		}
		// The line and the attributes it has always carried: the hold that stopped the release
		// and the roles its cancel resumed, which is the empty set here because no role stop of
		// it had suspended anything. The release of a pod no role can use carries no such
		// attribute at all, since it suspends nothing there is to resume.
		line := releaseLogLine(t, logs, idleRigIdleCancel)
		for _, want := range []string{"issue=" + rig.issue.Key,
			"hold=" + workflow.IdleHoldOvertaken.String(), "resumed=[]"} {
			if !strings.Contains(line, want) {
				t.Errorf("the idle release's cancelled line does not carry %q:\n%s", want, line)
			}
		}
		if strings.Contains(logs.String(), idleRigUnownedCancel) {
			t.Errorf("the idle release's cancel wrote the line of a release that suspends no role:\n%s", logs)
		}
	})
}
