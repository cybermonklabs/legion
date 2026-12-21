package daemon

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon runs against its real store, outbox, HTTP routes and a Git-backed
// GitHub stand-in. B's tester reads A at a commit on a separate branch; B's
// reviewer approves B's original head. C joins A and B, so its first head does
// not contain the tester's commit. No ancestry response is supplied by the test.
func TestTheMergeGateRejoinsWhenARealReadLacksAnAttestationHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		holds    bool
		conflict bool
	}{
		{name: "missing head"},
		{name: "missing head conflicts", conflict: true},
		{name: "head held", holds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTasksRig(t, false)
			r.giveTasksPlan(tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"b": {"a"}, "c": {"a", "b"}},
				steps: map[string]string{"a": "implementer", "b": "tester reviewer", "c": "tester"}})
			r.openGate(phase.Implementing)

			a, step := r.nextStep("A's implementation")
			if step.task != "a" || step.phase != string(phase.Implementing) {
				t.Fatalf("first step = %+v, want A's implementation", step)
			}
			r.workStep(a, step)

			b, tested := r.nextStep("B's tester")
			if tested.task != "b" || tested.phase != string(phase.Testing) {
				t.Fatalf("next step = %+v, want B's tester", tested)
			}
			original := r.repo.Head(t, tested.branch)
			if err := os.WriteFile(filepath.Join(r.local(r.key, tested.dir), "tester-read.txt"), []byte("B's test record\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			r.inPod(tested.dir, "add", "tester-read.txt")
			r.inPod(tested.dir, "commit", "--quiet", "-m", "Record B's test read")
			readHead := r.inPod(tested.dir, "rev-parse", "HEAD")
			r.inPod(tested.dir, "push", "--quiet", "origin", "HEAD:refs/heads/attester-read")
			if readHead == original || !r.ancestor(original, readHead) {
				t.Fatalf("B's test head %s does not extend its original head %s", readHead, original)
			}
			r.test(b, tested)
			var recorded string
			if err := r.st.Pool().QueryRow(context.Background(), `select read_head from task_attestations
				where issue = $1 and generation = 1 and task = 'a' and attester = 'b' and position = 1 and verdict = 'pass'`, r.key).Scan(&recorded); err != nil || recorded != readHead {
				t.Fatalf("B's persisted test read = %q, %v; want %s", recorded, err, readHead)
			}
			reviewer, review := r.nextStep("B's reviewer")
			if review.task != "b" || review.phase != string(phase.Reviewing) || r.repo.Head(t, review.branch) != original {
				t.Fatalf("B's reviewer = %+v at %s, want B's original head %s", review, r.repo.Head(t, review.branch), original)
			}
			r.workStep(reviewer, review)

			c, test := r.nextStep("C's first tester")
			if test.task != "c" || test.phase != string(phase.Testing) {
				t.Fatalf("next step = %+v, want C's tester", test)
			}
			if tc.holds {
				mergeGateIncludeRead(r, test, readHead)
			}
			if tc.conflict {
				if err := os.WriteFile(filepath.Join(r.local(r.key, test.dir), "tester-read.txt"), []byte("C's conflicting work\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				r.inPod(test.dir, "add", "tester-read.txt")
				r.inPod(test.dir, "commit", "--quiet", "-m", "Record C's conflicting work")
				r.inPod(test.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+test.branch)
			}
			cHead := r.repo.Head(t, test.branch)
			if got := r.ancestor(readHead, cHead); got != tc.holds {
				t.Fatalf("C's head %s contains B's test head %s = %t, want %t", cHead, readHead, got, tc.holds)
			}
			before := mergeGateSnapshotOf(r)
			// The hold exposes the real read's result and any next join row before
			// the worker consumes that row. It does not answer the GitHub read.
			r.heldOutbox.hold(r.key, record.OutboxKindTaskBranch)
			defer r.heldOutbox.releaseKind(r.key, record.OutboxKindTaskBranch)
			r.test(c, test)
			after := mergeGateAwaitRealRead(r, cHead)
			key := "attestation:a:b:1"
			if got := after.inputs[key]; tc.holds && got != readHead || !tc.holds && got != "" {
				t.Fatalf("real ancestry read returned %s=%q, want head present=%t (%s)", key, got, tc.holds, readHead)
			}
			if tc.holds {
				if after.pass != before.pass || after.attempt != before.attempt {
					t.Fatalf("the read that holds %s rejoined C: before %+v, after %+v", readHead, before, after)
				}
				r.heldOutbox.releaseKind(r.key, record.OutboxKindTaskBranch)
				mergeGateReachMerging(r)
				return
			}
			if after.state != string(record.TaskRunning) || after.wait != string(record.StepWaitJoin) ||
				after.pass != before.pass+1 || after.attempt != before.attempt+1 {
				t.Fatalf("C's real ancestry read lacks B's attested head %s, but the gate did not rejoin: before %+v, after %+v", readHead, before, after)
			}
			var queued bool
			if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox where issue = $1 and kind = $2
				and payload->>'task' = 'c' and coalesce((payload->>'readAttestations')::boolean, false) = false
				and (payload->>'attempt')::integer = $3)`, r.key, string(record.OutboxKindTaskBranch), after.attempt).Scan(&queued); err != nil || !queued {
				t.Fatalf("C's new join attempt %d was not queued: %v", after.attempt, err)
			}
			r.heldOutbox.releaseKind(r.key, record.OutboxKindTaskBranch)
			rejoined, retry := r.nextStep("C's tester after its new join")
			if retry.task != "c" || retry.phase != string(phase.Testing) || retry.place != 1 {
				t.Fatalf("after C's queued join got %+v, want its first tester", retry)
			}
			if tc.conflict {
				if !strings.Contains(retry.text, key+"="+readHead) || !strings.Contains(retry.text, "GitHub could not merge the join branch") {
					t.Fatalf("C's rejoined tester was not told the conflict and %s=%s: %s", key, readHead, retry.text)
				}
				r.heldOutbox.hold(r.key, record.OutboxKindNotice)
				defer r.heldOutbox.releaseKind(r.key, record.OutboxKindNotice)
				mergeGateCompleteAndReplay(r, rejoined, retry)
				mergeGateAwaitNotice(r, key, readHead)
				if stopped := mergeGateSnapshotOf(r); stopped.pass != after.pass || stopped.attempt != after.attempt {
					t.Fatalf("a new completion at the unchanged head rejoined C twice: after first join %+v, after completion %+v", after, stopped)
				}
				return
			}
			rejoinedHead := r.repo.Head(t, retry.branch)
			if !r.ancestor(readHead, rejoinedHead) {
				t.Fatalf("C's queued rejoin ended at %s without the attestation head %s", rejoinedHead, readHead)
			}
			// This is a new completion at the join's unchanged head, not a replay.
			r.test(rejoined, retry)
			mergeGateReachMerging(r)
			if finished := mergeGateSnapshotOf(r); finished.pass != after.pass || finished.attempt != after.attempt {
				t.Fatalf("C rejoined twice for the same inputs: after first join %+v, after completion %+v", after, finished)
			}
		})
	}
}

type mergeGateSnapshot struct {
	state, wait   string
	pass, attempt int
	inputs        map[string]string
}

func mergeGateSnapshotOf(r *tasksRig) mergeGateSnapshot {
	r.t.Helper()
	var s mergeGateSnapshot
	if err := r.st.Pool().QueryRow(context.Background(), `select state, step_wait, pass, join_attempt, joined_inputs
		from plan_tasks where issue = $1 and generation = 1 and task = 'c'`, r.key).Scan(&s.state, &s.wait, &s.pass, &s.attempt, &s.inputs); err != nil {
		r.t.Fatalf("read C's gate state: %v", err)
	}
	return s
}

// Let every held ancestry read run, but hold joins. The reader itself compares
// the actual commits and records the covered heads in joined_inputs.
func mergeGateAwaitRealRead(r *tasksRig, head string) mergeGateSnapshot {
	r.t.Helper()
	var got mergeGateSnapshot
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, "C's real ancestry read", func() bool {
		rows, err := r.st.Pool().Query(context.Background(), `select id from outbox where issue = $1 and kind = $2
			and coalesce((payload->>'readAttestations')::boolean, false)`, r.key, string(record.OutboxKindTaskBranch))
		if err != nil {
			r.t.Fatalf("read the queued ancestry reads: %v", err)
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				r.t.Fatal(err)
			}
			r.heldOutbox.releaseRow(id)
		}
		if err := rows.Err(); err != nil {
			r.t.Fatal(err)
		}
		rows.Close()
		got = mergeGateSnapshotOf(r)
		return got.inputs[record.HeadReadKey("c")] == head && got.inputs[record.ReadInputsKey("c")] != ""
	})
	return got
}

// Complete the new tester entry at its unchanged head, then replay that exact
// HTTP completion. The replay is not a second tester entry.
func mergeGateCompleteAndReplay(r *tasksRig, c *stepClaimant, step taskStep) {
	r.t.Helper()
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	if current := r.repo.Head(r.t, step.branch); head != current {
		r.t.Fatalf("tester completed at %s, not its unchanged branch head %s", head, current)
	}
	req := api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass", Commit: head}
	req.Report = r.report(c.session, "test")
	if status, body := r.complete(c, req); status != http.StatusOK {
		r.t.Fatalf("the new tester entry's completion = %d %s, want 200", status, body)
	}
	if status, body := r.complete(c, req); status != http.StatusConflict || !strings.Contains(body, "HANDOFF_ALREADY_RECORDED") {
		r.t.Fatalf("replaying that same completion = %d %s, want HANDOFF_ALREADY_RECORDED", status, body)
	}
	c.endTurn()
}

func mergeGateAwaitNotice(r *tasksRig, key, head string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, "the architect's missing-head notice", func() bool {
		var count int
		var reason string
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*), coalesce(max(payload->>'reason'), '') from outbox
			where issue = $1 and kind = 'notice' and payload->>'kind' = $2 and payload->>'role' = 'architect'`,
			r.key, string(record.TaskJoinFailedNotice)).Scan(&count, &reason); err != nil {
			r.t.Fatalf("read the architect's notice: %v", err)
		}
		if count > 1 {
			r.t.Fatalf("the same missing head produced %d architect notices", count)
		}
		if count == 1 && (!strings.Contains(reason, key) || !strings.Contains(reason, head)) {
			r.t.Fatalf("the architect's notice %q does not name %s=%s", reason, key, head)
		}
		return count == 1
	})
}

func mergeGateIncludeRead(r *tasksRig, step taskStep, readHead string) {
	r.t.Helper()
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--no-edit", readHead)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	if head := r.repo.Head(r.t, step.branch); !r.ancestor(readHead, head) {
		r.t.Fatalf("C's branch at %s still lacks the attested head %s", head, readHead)
	}
}

func mergeGateReachMerging(r *tasksRig) {
	r.t.Helper()
	for range 3 {
		c, step := r.nextStep("C's retro or merge")
		if step.task != "c" {
			r.t.Fatalf("got task %s in %s, want C's retro or merge", step.task, step.phase)
		}
		switch phase.Phase(step.phase) {
		case phase.Retro:
			r.workStep(c, step)
		case phase.Merging:
			r.t.Logf("C reached merging at %s", r.repo.Head(r.t, step.branch))
			return
		default:
			r.t.Fatalf("got C's %s, want its retro or merge", step.phase)
		}
	}
	r.t.Fatal("C did not reach its merge after its retro")
}
