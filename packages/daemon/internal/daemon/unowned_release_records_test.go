package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	idleRigIdleTeardown = "outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake"
	idleRigIdleCancel   = "outbox: the idle release of an issue's pod did not finish; its roles go on in the same pod"
)

const idleRigUnownedCancel = "outbox: the release of an issue's pod that no role can use did not finish; the pod stands with every claim of it as it was"

const idleRigUnownedPass = "unowned release: decided every pod of the project no claim owns"

var comingBackWords = []string{"resume", "its roles", "the same session", "the same pod"}

func watchedLog() (*syncBuffer, *slog.Logger) {
	logs := &syncBuffer{}
	return logs, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func releaseLogLines(logs *syncBuffer, message string) []string {
	var found []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			found = append(found, line)
		}
	}
	return found
}

func releaseLogLine(t *testing.T, logs *syncBuffer, message string) string {
	t.Helper()
	found := releaseLogLines(logs, message)
	if len(found) != 1 {
		t.Fatalf("the log holds %d lines saying %q, want the one; it holds:\n%s", len(found), message, logs)
	}
	return found[0]
}

func heldOnce(hold workflow.IdleHold) string {
	return fmt.Sprintf("held=%q", hold.String()+"=1")
}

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
// the pod went with nobody in it.
func TestAReleaseOfAnIssueWithNoLiveClaimRecordsItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("the record, the mark and the line of the release that took the pod", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.stoppedImplementer(t, false)
		rig.queuedArchitect(t)
		logs, log := watchedLog()
		rig.runner.log = log
		began := time.Now().UTC()

		rig.w.releaseUnownedPods(ctx)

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
		var roles, claims string
		var bundleBytes int64
		if err := rig.pool.QueryRow(ctx, `select roles, claims, bundle_bytes from pod_releases where id = $1`, recorded.ID).Scan(&roles, &claims, &bundleBytes); err != nil {
			t.Fatal(err)
		}
		if roles != "" || claims != "" || bundleBytes != 0 {
			t.Errorf("the release records roles %q, claims %q and %d bundle bytes; want the rollback columns empty", roles, claims, bundleBytes)
		}
		if recorded.At.IsZero() || recorded.At.Before(began.Add(-time.Second)) ||
			recorded.At.After(time.Now().UTC().Add(time.Second)) {
			t.Errorf("the release was recorded at %s, want the moment the teardown finished, which is after %s",
				recorded.At, began)
		}
		if len(records.Holds) != 0 {
			t.Errorf("holds recorded = %+v, want none: the pod was released, not kept", records.Holds)
		}

		line := releaseLogLine(t, logs, idleRigUnownedTeardown)
		sandbox, present := rig.rt.IssueSandbox(rig.issue.Key)
		if !present || sandbox == "" {
			t.Fatalf("the rig's runtime holds no Sandbox name for %s, so the line has none to carry", rig.issue.Key)
		}
		states := store.ClaimStates{
			{Role: claim.RoleArchitect, State: supervise.StateQueued},
			{Role: claim.RoleImplementer, State: supervise.StateFailed},
		}
		for _, want := range []string{"issue=" + rig.issue.Key, "sandbox=" + sandbox, states.String()} {
			if !strings.Contains(line, want) {
				t.Errorf("the line that ended the release does not name %q:\n%s", want, line)
			}
		}
		saysNoRoleComesBack(t, logs, line, "the line that ended the release")
	})

	t.Run("the line the pass writes on a pass that released nothing", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.stoppedImplementer(t, true)
		logs, log := watchedLog()
		rig.w.log = log

		rig.w.releaseUnownedPods(ctx)

		line := releaseLogLine(t, logs, idleRigUnownedPass)
		for _, want := range []string{"decided=1", "released=0",
			heldOnce(workflow.IdleHoldUnownedClaimProcess)} {
			if !strings.Contains(line, want) {
				t.Errorf("the pass's line does not carry %q, which is what a reader counts this rule's work by:\n%s",
					want, line)
			}
		}
	})

	t.Run("one pass per hold the rule can reach", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			hold     workflow.IdleHold
			recorded bool
			seed     func(t *testing.T, rig *idleRig)
		}{
			{
				name: "a stopped claim still records a process in the pod",
				hold: workflow.IdleHoldUnownedClaimProcess, recorded: true,
				seed: func(t *testing.T, rig *idleRig) { rig.stoppedImplementer(t, true) },
			},
			{
				name: "a start waits for delivery to a role of the pod",
				hold: workflow.IdleHoldUnownedDelivery, recorded: true,
				seed: func(t *testing.T, rig *idleRig) {
					rig.stoppedImplementer(t, false)
					enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, rig.issue.Key,
						record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree,
							Role: claim.RoleImplementer, Generation: 1}, time.Now().UTC()))
				},
			},
			{
				name: "the runtime holds no Sandbox for the issue",
				hold: workflow.IdleHoldUnownedSandboxGone,
				seed: func(t *testing.T, rig *idleRig) {
					rig.stoppedImplementer(t, false)
					rig.rt.sandboxGone = true
				},
			},
			{
				name: "a release of the pod is already under way",
				hold: workflow.IdleHoldUnownedReleasing,
				seed: func(t *testing.T, rig *idleRig) {
					rig.stoppedImplementer(t, false)
					rig.w.releaseUnownedPods(ctx)
					if !rig.marked(t) {
						t.Fatal("the first pass left no release to be already under way")
					}
				},
			},
			{
				name: "the pod recorded something inside the quiet period",
				hold: workflow.IdleHoldUnownedNotIdle,
				seed: func(t *testing.T, rig *idleRig) {
					rig.stoppedImplementer(t, false)
					rig.wrote(t, rig.token, 2)
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rig := newIdleRig(t)
				tc.seed(t, rig)
				logs, log := watchedLog()
				rig.w.log = log

				rig.w.releaseUnownedPods(ctx)

				lines := releaseLogLines(logs, idleRigUnownedPass)
				if len(lines) != 1 || !strings.Contains(lines[0], "released=0") ||
					!strings.Contains(lines[0], heldOnce(tc.hold)) {
					t.Errorf("the pass wrote %v, want the one line holding the one pod under %s", lines, tc.hold)
				}
				holds := rig.records(t).Holds
				if !tc.recorded {
					if len(holds) != 0 {
						t.Fatalf("holds recorded = %+v, want none: %s is no pod standing idle with nobody in it",
							holds, tc.hold)
					}
					return
				}
				if len(holds) != 1 {
					t.Fatalf("holds recorded = %+v, want the one pass that kept the pod under %s", holds, tc.hold)
				}
				hold := holds[0]
				if hold.Project != "legion" || hold.Issue != rig.issue.Key || hold.Reason != tc.hold.String() {
					t.Fatalf("the hold = %+v, want %s kept under %s", hold, rig.issue.Key, tc.hold)
				}
				if hold.Detail != "" || hold.Passes != 1 {
					t.Fatalf("the hold = %+v, want the one pass and no detail beside the reason", hold)
				}
			})
		}
	})

	t.Run("a start queued between the mark and the teardown cancels the release", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.stoppedImplementer(t, false)
		logs, log := watchedLog()
		rig.runner.log = log

		rig.w.releaseUnownedPods(ctx)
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
		saysNoRoleComesBack(t, logs, line, "the cancelled release's line")
	})
}
