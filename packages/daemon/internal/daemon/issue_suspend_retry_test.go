package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	suspensionProbeName        = "legion-legion-legion-209"
	suspensionProbeOriginal    = "retry-original-sandbox"
	suspensionProbeReplacement = "retry-replacement-sandbox"
	suspensionProbeFailure     = "injected hard failure after applying Sandbox suspension"
)

func TestIssueSuspensionRetryKeepsRowUntilOriginalSandboxIsGone(t *testing.T) {
	for _, tc := range []struct {
		name              string
		targetPod         bool
		patchReply        bool
		changeReceipt     bool
		changeGeneration  bool
		copyToReplacement bool
	}{
		{name: "workflow_pod_gone"},
		{name: "workflow_pod_still_present_after_patch", patchReply: true},
		{name: "explicit_pod_uid_resumes_cleanup", targetPod: true},
		{name: "other_rows_receipt", changeReceipt: true},
		{name: "other_sandbox_generation", changeGeneration: true},
		{name: "copied_receipt_on_a_replacement", copyToReplacement: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := newIssueSuspensionProbe(t, !tc.patchReply, tc.patchReply, false)
			value := record.IssueSuspend{Tree: custodyTestIssue, Generation: 1, TreeGeneration: 1}
			if tc.targetPod {
				value.PodUID = probe.pod
				value.TurnStart = new(probe.now)
			}
			probe.enqueue(t, value)
			first := probe.pass(t, "first pass", 0)
			if !first.pending || first.attempts != 1 || !strings.Contains(first.lastError, suspensionProbeFailure) ||
				first.uid != suspensionProbeOriginal || first.mode != "Suspended" || first.patches != 1 ||
				first.injectedErrors != 1 || len(first.deletes) != 0 || first.finishes != 0 {
				t.Fatalf("first pass must apply suspension and leave the exact row and original Sandbox after the injected error: %+v", first)
			}
			if tc.patchReply {
				if first.pod != probe.pod {
					t.Fatalf("the original terminal Pod must still be visible to the native scope read: %+v", first)
				}
			} else {
				if first.pod != "" {
					t.Fatalf("the original Pod must be gone before the cleanup GET fails: %+v", first)
				}
				probe.waitForPodReading(t, "")
			}
			if tc.changeReceipt || tc.changeGeneration || tc.copyToReplacement {
				probe.api.mu.Lock()
				object := kubeClone(probe.api.objects["sandboxes"][suspensionProbeName])
				meta := object["metadata"].(map[string]any)
				if tc.changeReceipt {
					annotations := meta["annotations"].(map[string]any)
					annotations["legion.dev/issue-suspension-receipt"] = "another/row/2"
				}
				if tc.changeGeneration {
					meta["generation"] = kubeGeneration(meta) + 1
				}
				if tc.copyToReplacement {
					probe.api.deleteLocked("sandboxes", suspensionProbeName)
					meta["uid"] = suspensionProbeReplacement
				}
				probe.api.putLocked("sandboxes", suspensionProbeName, object)
				probe.api.mu.Unlock()
			}

			probe.now = first.nextAt.Add(time.Second)
			retry := probe.pass(t, "retry", 1)
			if retry.patches != 1 || retry.injectedErrors != 1 {
				t.Fatalf("retry must use the already-applied suspension after the one injected error: %+v", retry)
			}
			if tc.changeReceipt || tc.changeGeneration || tc.copyToReplacement {
				uid := suspensionProbeOriginal
				if tc.copyToReplacement {
					uid = suspensionProbeReplacement
				}
				if retry.pending || retry.finishes != 1 || retry.uid != uid || retry.mode != "Suspended" || len(retry.deletes) != 0 {
					t.Fatalf("a suspension without the exact receipt must leave the Sandbox alone: %+v", retry)
				}
				return
			}
			if !retry.pending && retry.finishes == 1 && retry.uid == suspensionProbeOriginal {
				t.Fatalf("outbox acknowledged workflow suspension %d with value.PodUID=%q while the original Sandbox UID %q still exists in mode %q", probe.row, value.PodUID, retry.uid, retry.mode)
			}
			if !retry.pending {
				if retry.finishes != 1 || retry.uid != "" || len(retry.deletes) != 1 || retry.deletes[0].deleted != suspensionProbeOriginal {
					t.Errorf("a completed workflow retry must delete the original Sandbox through the Kubernetes API: %+v", retry)
				}
				return
			}
			if retry.attempts != 2 || retry.finishes != 0 {
				t.Fatalf("an unfinished retry must retain the same row with two recorded attempts: %+v", retry)
			}
			if tc.patchReply {
				probe.api.reconcile()
				probe.waitForPodReading(t, "")
				probe.now = retry.nextAt.Add(time.Second)
				settled := probe.pass(t, "retry after Pod removal", 2)
				if settled.pending || settled.finishes != 1 || settled.uid != "" || len(settled.deletes) != 1 || settled.deletes[0].deleted != suspensionProbeOriginal {
					t.Errorf("the outbox must delete the original Sandbox and acknowledge once its Pod is gone: %+v", settled)
				}
			} else {
				t.Errorf("the workflow retry did not finish cleanup after the original Pod was gone and the injected fault cleared: %+v", retry)
			}
		})
	}
}

func TestIssueSuspensionCleanupDoesNotDeleteReplacementSandbox(t *testing.T) {
	probe := newIssueSuspensionProbe(t, false, false, true)
	probe.enqueue(t, record.IssueSuspend{Tree: custodyTestIssue, Generation: 1, TreeGeneration: 1})
	got := probe.pass(t, "replace before the original DELETE is applied", 0)
	if got.patches != 1 || got.replaced != suspensionProbeOriginal || len(got.deletes) != 1 {
		t.Fatalf("the fake controller must replace the suspended original during cleanup: %+v", got)
	}
	first := got.deletes[0]
	if first.target != suspensionProbeOriginal || first.found != suspensionProbeReplacement || first.status != http.StatusConflict || first.deleted != "" {
		t.Errorf("the original DELETE must be rejected by the replacement's UID precondition: %+v", first)
	}
	for _, deletion := range got.deletes {
		if deletion.deleted != "" {
			t.Errorf("the daemon's close for original UID %q deleted Sandbox UID %q: %+v", suspensionProbeOriginal, deletion.deleted, deletion)
		}
	}
	if got.pending || got.finishes != 1 || got.uid != suspensionProbeReplacement || got.mode != "Running" {
		t.Errorf("replacement Sandbox %q must still be running: %+v", suspensionProbeReplacement, got)
	}
}

func TestIssueSuspensionRetryRechecksNewerStarts(t *testing.T) {
	probe := newIssueSuspensionProbe(t, true, false, false)
	probe.enqueue(t, record.IssueSuspend{Tree: custodyTestIssue, Generation: 1, TreeGeneration: 1})
	first := probe.pass(t, "interrupt cleanup of the suspended Sandbox", 0)
	if !first.pending || first.mode != "Suspended" || first.injectedErrors != 1 || len(first.deletes) != 0 {
		t.Fatalf("need the original Sandbox suspended with cleanup pending: %+v", first)
	}
	start := mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{
		Op: "start", Tree: custodyTestIssue, Role: claim.RoleImplementer, Generation: 1, CheckLook: 1,
	}, first.nextAt.Add(time.Hour))
	probe.kube.mu.Lock()
	probe.kube.beforePodRead = func(ctx context.Context) error {
		return store.Transact(ctx, probe.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return probe.runner.records.Enqueue(ctx, tx, start)
		})
	}
	probe.kube.mu.Unlock()
	probe.now = first.nextAt.Add(time.Second)
	got := probe.pass(t, "queue a newer check start while the retry verifies its Pod is gone", 1)
	var queued bool
	if err := probe.st.Pool().QueryRow(t.Context(), `select exists (select 1 from outbox
		where id > $1 and kind = 'supervise' and issue = $2 and payload->>'checkLook' = '1')`,
		probe.row, custodyTestIssue).Scan(&queued); err != nil || !queued {
		t.Fatalf("need the newer check start queued during cleanup, queued=%t, error=%v", queued, err)
	}
	if got.pending || got.finishes != 1 || got.uid != suspensionProbeOriginal || got.mode != "Suspended" || len(got.deletes) != 0 {
		t.Fatalf("the older suspension must leave the Sandbox for the newer check start: %+v", got)
	}
}

func TestIssueSuspensionRetryKeepsItsDeleteTargetAfterConflict(t *testing.T) {
	probe := newIssueSuspensionProbe(t, false, false, true)
	probe.kube.mu.Lock()
	probe.kube.failConflictRead = true
	probe.kube.mu.Unlock()
	// A workflow close can have no native launch in its current claim generation.
	if _, err := probe.st.Pool().Exec(t.Context(), "update claims set generation = generation + 1 where issue = $1", custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	launches, err := probe.st.NativeIssueTaskScopes(t.Context(), "legion", custodyTestIssue)
	if err != nil || len(launches) != 0 {
		t.Fatalf("need no current-generation native scope, got %v, error %v", launches, err)
	}
	probe.enqueue(t, record.IssueSuspend{Tree: custodyTestIssue, Generation: 1, TreeGeneration: 1})
	first := probe.pass(t, "replace the Sandbox and interrupt the conflict reread", 0)
	if !first.pending || first.uid != suspensionProbeReplacement || first.mode != "Running" || first.injectedErrors != 1 ||
		len(first.deletes) != 1 || first.deletes[0].target != suspensionProbeOriginal || first.deletes[0].status != http.StatusConflict {
		t.Fatalf("need a conflicted delete for the original Sandbox and a failed reread: %+v", first)
	}
	probe.now = first.nextAt.Add(time.Second)
	got := probe.pass(t, "retry with a running replacement present", 1)
	if got.pending || got.finishes != 1 || got.uid != suspensionProbeReplacement || got.mode != "Running" ||
		got.patches != 1 || len(got.deletes) != 1 {
		t.Fatalf("the retry must preserve the replacement without suspending it or asking to delete it: %+v", got)
	}
}

func TestIssueSuspensionFinishesWithNativeScopesInGonePods(t *testing.T) {
	for _, tc := range []struct {
		name           string
		withCurrentPod bool
	}{
		{name: "implementer_in_old_pod_and_tester_in_current_pod", withCurrentPod: true},
		{name: "no_current_pod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := newIssueSuspensionProbe(t, false, false, false)
			name := suspensionProbeName
			uid, currentPod := suspensionProbeOriginal, ""
			probe.api.mu.Lock()
			oldPod := kubeClone(probe.api.objects["pods"][name])
			probe.api.deleteLocked("pods", name)
			if tc.withCurrentPod {
				uid = suspensionProbeReplacement
				object := kubeClone(probe.api.objects["sandboxes"][name])
				object["metadata"].(map[string]any)["uid"] = uid
				probe.api.putLocked("sandboxes", name, object)
				currentPod = probe.api.createPodLocked(name, object)
				terminal := kubeClone(probe.api.objects["pods"][name])
				terminal["status"] = oldPod["status"]
				probe.api.putLocked("pods", name, terminal)
			}
			probe.api.mu.Unlock()
			if tc.withCurrentPod {
				if currentPod == "" || currentPod == probe.pod {
					t.Fatalf("need a different current Pod, got %q", currentPod)
				}
				const testerAttempt = "b73401a7-e801-46bd-b838-598b80b0cae1"
				attempt := seedSuspensionProbeTask(t, probe.st, currentPod, claim.RoleTester, "verify", testerAttempt)
				probe.snapshot.snapshot.Attempts = append(probe.snapshot.snapshot.Attempts, attempt)
			}
			probe.waitForPodReading(t, currentPod)
			launches, err := probe.st.NativeIssueTaskScopes(t.Context(), "legion", custodyTestIssue)
			if err != nil || len(launches) != len(probe.snapshot.snapshot.Attempts) || launches[0].ProcessLocator.Sandbox.PodUID != probe.pod ||
				tc.withCurrentPod && launches[1].ProcessLocator.Sandbox.PodUID != currentPod {
				t.Fatalf("wrong native scope census for old Pod %q and current Pod %q: %v, %v", probe.pod, currentPod, launches, err)
			}
			probe.enqueue(t, record.IssueSuspend{Tree: custodyTestIssue, Generation: 1, TreeGeneration: 1})
			if err := probe.runner.RunOnce(t.Context()); err != nil {
				t.Fatalf("run the workflow-close outbox row: %v", err)
			}
			var remaining int
			var lastError string
			if err := probe.st.Pool().QueryRow(t.Context(), `select count(*), coalesce(max(last_error), '') from outbox where id = $1`,
				probe.row).Scan(&remaining, &lastError); err != nil {
				t.Fatal(err)
			}
			probe.kube.mu.Lock()
			deletes := append([]suspensionProbeDelete(nil), probe.kube.deletes...)
			probe.kube.mu.Unlock()
			t.Logf("old Pod %q, current Pod %q, Sandbox %q, pending rows %d, last error %q, deletes %+v",
				probe.pod, currentPod, uid, remaining, lastError, deletes)
			if got := probe.api.uid(name); remaining != 0 || len(probe.finished) != 1 || got != "" ||
				len(deletes) != 1 || deletes[0].deleted != uid {
				t.Fatalf("workflow close must delete Sandbox %q before acknowledging: current=%q, pending=%d, error=%q, deletes=%+v",
					uid, got, remaining, lastError, deletes)
			}
		})
	}
}

func TestIssueSuspensionLeavesAPodReplacedAfterTheScopeCheck(t *testing.T) {
	probe := newIssueSuspensionProbe(t, false, false, false)
	var replacement string
	probe.kube.mu.Lock()
	probe.kube.podReadsBeforeHook = 2
	probe.kube.afterPodRead = func() {
		probe.api.mu.Lock()
		defer probe.api.mu.Unlock()
		probe.api.deleteLocked("pods", suspensionProbeName)
		replacement = probe.api.createPodLocked(suspensionProbeName, probe.api.objects["sandboxes"][suspensionProbeName])
	}
	probe.kube.mu.Unlock()
	probe.enqueue(t, record.IssueSuspend{Tree: custodyTestIssue, Generation: 1, TreeGeneration: 1})
	got := probe.pass(t, "replace only the Pod as the scope probe returns the old Pod", 0)
	probe.api.mu.Lock()
	replacementUID := replacement
	probe.api.mu.Unlock()
	if replacementUID == "" || replacementUID == probe.pod {
		t.Fatalf("need a distinct replacement Pod after checking %q, got %q", probe.pod, replacementUID)
	}
	if got.pending || got.finishes != 1 || got.pod != replacementUID ||
		got.uid != suspensionProbeOriginal || got.mode != "Running" || got.patches != 0 || len(got.deletes) != 0 {
		t.Fatalf("the close must leave the replacement Pod and its Sandbox running: %+v", got)
	}
}

func TestIssueSuspensionKeepsThePodOfARunningNativeProcess(t *testing.T) {
	probe := newIssueSuspensionProbe(t, false, false, false)
	const worker = claim.Token("legion-legion-legion-209-implementer")
	const generation = 2
	loc := runtime.Locator{Claim: worker, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation(probe.pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: suspensionProbeName, PodUID: probe.pod, Container: runtime.IssuePodContainer, Generation: generation}}
	if _, err := probe.st.Pool().Exec(t.Context(), `update claims
		set state = 'working', generation = $2, locator = $3, process_ended_at = null
		where token = $1`, worker, generation, loc); err != nil {
		t.Fatal(err)
	}
	probe.api.mu.Lock()
	pod := kubeClone(probe.api.objects["pods"][suspensionProbeName])
	pod["status"] = map[string]any{"phase": "Running"}
	probe.api.putLocked("pods", suspensionProbeName, pod)
	probe.api.mu.Unlock()
	value := record.IssueSuspend{Tree: custodyTestIssue, Generation: 1, TreeGeneration: 1}
	probe.enqueue(t, value)
	if err := probe.runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	var reason string
	err := probe.st.Pool().QueryRow(t.Context(), "select last_error from outbox where id = $1", probe.row).Scan(&reason)
	if err != nil || !strings.HasSuffix(reason, "process recorded as running") ||
		probe.api.podUIDOf(suspensionProbeName) != probe.pod || probe.api.mode(suspensionProbeName) != "Running" {
		t.Fatalf("the current Pod must remain running while the process does: Pod %q, mode %q, wait %q, error %v",
			probe.api.podUIDOf(suspensionProbeName), probe.api.mode(suspensionProbeName), reason, err)
	}
}

func TestIssueSuspensionFinishesAfterTheRolesContainerRestarts(t *testing.T) {
	probe := newIssueSuspensionProbe(t, false, false, false)
	ctx := t.Context()
	const worker = claim.Token("legion-legion-legion-209-implementer")
	const launcherToken = "fixture-restarted-launcher"
	started := probe.now.Add(-time.Minute).Truncate(time.Second)
	if _, err := probe.st.Pool().Exec(ctx, `insert into processed_events (source, event_id, processed_at)
		values ($1, $2, $3)`, terminalSource, launchEventID(worker, 1), started); err != nil {
		t.Fatal(err)
	}
	if _, err := probe.st.Pool().Exec(ctx, `update issues set status = 'backlog' where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	probe.snapshot.snapshot.Status = "backlog"
	secret := suspensionProbeName + "-implementer-boot"
	probe.api.mu.Lock()
	probe.api.putLocked("secrets", secret, map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": secret, "namespace": "legion",
			"annotations":     map[string]any{"legion.dev/issue": custodyTestIssue, "legion.dev/launcher-pod-uid": probe.pod},
			"ownerReferences": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": suspensionProbeName, "uid": suspensionProbeOriginal}}},
		"data": map[string]any{"LAUNCHER_TOKEN": []byte(launcherToken)},
	})
	probe.api.mu.Unlock()
	restart := func(at time.Time, count int, id string) {
		t.Helper()
		probe.api.mu.Lock()
		pod := kubeClone(probe.api.objects["pods"][suspensionProbeName])
		pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{map[string]any{
			"name": runtime.IssuePodContainer, "image": "fixture", "restartCount": count,
			"state": map[string]any{"running": map[string]any{"startedAt": at.Format(time.RFC3339)}},
			"lastState": map[string]any{"terminated": map[string]any{
				"exitCode": 128, "reason": "OOMKilled", "finishedAt": at.Add(-time.Second).Format(time.RFC3339),
			}},
		}}}
		probe.api.putLocked("pods", suspensionProbeName, pod)
		probe.api.mu.Unlock()
		hello := shimwire.LauncherHello{Role: "implementer", Sandbox: suspensionProbeName,
			PodUID: probe.pod, LauncherID: id, Token: launcherToken}
		handler, _, declined := probe.rt.LauncherResolver()(hello)
		if declined != "" {
			t.Fatalf("the launcher %s was refused: %s", id, declined)
		}
		server, peer := net.Pipe()
		t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
		go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		writer := shimwire.NewWriter(peer)
		for range 2 {
			if err := writer.WriteFrame(shimwire.LauncherState{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	try := func(wantAttempts int) bool {
		t.Helper()
		if err := probe.runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var attempts int
		var nextAt time.Time
		var reason string
		err := probe.st.Pool().QueryRow(ctx, "select attempts, next_at, last_error from outbox where id = $1", probe.row).
			Scan(&attempts, &nextAt, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			if len(probe.finished) != 1 || probe.finished[0].ID != probe.row ||
				probe.api.podUIDOf(suspensionProbeName) != "" || probe.api.mode(suspensionProbeName) != "deleted" {
				t.Fatalf("suspension %d vanished without acknowledging its row and removing its Pod and Sandbox", probe.row)
			}
			t.Logf("suspension %d removed the Pod and acknowledged on attempt %d", probe.row, wantAttempts)
			return true
		}
		if err != nil || attempts != wantAttempts || !nextAt.After(probe.now) ||
			!strings.Contains(reason, "waits for native task scope") || probe.api.podUIDOf(suspensionProbeName) != probe.pod ||
			probe.api.mode(suspensionProbeName) != "Running" {
			t.Fatalf("suspension %d after attempt %d: attempts=%d next=%v wait=%q Pod=%q Sandbox=%s error=%v",
				probe.row, wantAttempts, attempts, nextAt, reason, probe.api.podUIDOf(suspensionProbeName),
				probe.api.mode(suspensionProbeName), err)
		}
		t.Logf("suspension %d still pending after attempt %d on Pod %s: %s", probe.row, attempts, probe.pod, reason)
		probe.now = nextAt.Add(time.Second)
		return false
	}

	restart(started.Add(-time.Minute), 1, "launcher-before-task-launch")
	probe.enqueue(t, record.IssueSuspend{Tree: custodyTestIssue, Generation: 1, TreeGeneration: 1})
	if try(1) {
		t.Fatal("a restart before this task launch must not establish the end of its scope")
	}
	restart(started.Add(30*time.Second), 2, "launcher-after-task-launch")
	for attempt := 2; attempt <= 4; attempt++ {
		if try(attempt) {
			if attempt != 2 {
				t.Fatalf("the suspension retried after the restart proof was available for attempt 2, settled at %d", attempt)
			}
			return
		}
	}
	t.Fatal("suspension retried three more times after the roles container restarted and reported empty launcher state")
}

type issueSuspensionProbe struct {
	st          *store.Store
	api         *issueSandboxAPI
	rt          *sandbox.Runtime
	kube        *suspensionProbeAPI
	snapshot    *suspensionProbeSnapshot
	runner      *outbox
	now         time.Time
	pod         string
	row         int64
	body        string
	initialBody string
	picked      []record.OutboxRow
	finished    []record.OutboxRow
}

func newIssueSuspensionProbe(t *testing.T, failCleanup, failPatchReply, replaceBeforeDelete bool) *issueSuspensionProbe {
	t.Helper()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN must name the test PostgreSQL server")
	}
	st := taskCustodyTestStore(t)
	object := keptIssueSandbox(suspensionProbeName, suspensionProbeOriginal, custodyTestIssue, custodyTestIssue, "Running")
	template := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
	template["metadata"] = map[string]any{"labels": map[string]any{"legion.dev/project": "legion"}}
	template["spec"].(map[string]any)["containers"] = []any{map[string]any{"name": runtime.IssuePodContainer, "image": "fixture"}}
	api := newIssueSandboxAPI(object)
	api.mu.Lock()
	pod := api.createPodLocked(suspensionProbeName, object)
	if pod != "" {
		terminal := kubeClone(api.objects["pods"][suspensionProbeName])
		terminal["status"] = map[string]any{"phase": "Succeeded", "containerStatuses": []any{map[string]any{
			"name": runtime.IssuePodContainer, "image": "fixture", "state": map[string]any{
				"terminated": map[string]any{"exitCode": 0, "reason": "Completed"},
			},
		}}}
		api.putLocked("pods", suspensionProbeName, terminal)
	}
	api.mu.Unlock()
	if pod == "" {
		t.Fatal("seed the original Sandbox's terminal Pod")
	}
	snapshot := seedSuspensionProbeLaunch(t, st, pod)
	kube := &suspensionProbeAPI{api: api, failCleanup: failCleanup, failPatchReply: failPatchReply, replaceBeforeDelete: replaceBeforeDelete}
	server := httptest.NewServer(kube)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	rt, err := sandbox.New(ctx, sandboxRESTConfig(server.URL), issueSandboxOptions(t, st, quietLogger()))
	if err != nil {
		t.Fatalf("boot the Sandbox runtime against the fixture API: %v", err)
	}
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store, rig.sup.deps.Runtime = st, st, rt
	t.Cleanup(func() { rig.sup.deps.Runtime = rig.rt })
	probe := &issueSuspensionProbe{st: st, api: api, rt: rt, kube: kube, pod: pod, snapshot: snapshot,
		now: time.Now().UTC().Truncate(time.Microsecond)}
	probe.runner = &outbox{
		pool: st.Pool(), records: record.NewStore(), trees: st, supervisor: rig.sup, project: "legion", dispatchProject: "LEGION",
		dispatch: snapshot, log: quietLogger(), now: func() time.Time { return probe.now },
		hold: func(row record.OutboxRow) bool {
			probe.picked = append(probe.picked, row)
			return false
		},
		failFinish: func(row record.OutboxRow) error {
			probe.finished = append(probe.finished, row)
			return nil
		},
		runs: func(lane record.OutboxLane) bool { return lane == record.LaneOf(record.OutboxKindIssueSuspend) },
	}
	probe.waitForPodReading(t, pod)
	if api.uid(suspensionProbeName) != suspensionProbeOriginal || api.mode(suspensionProbeName) != "Running" {
		t.Fatal("fixture must start with the exact original Sandbox in Running mode")
	}
	return probe
}

func seedSuspensionProbeLaunch(t *testing.T, st *store.Store, pod string) *suspensionProbeSnapshot {
	t.Helper()
	attempt := seedSuspensionProbeTask(t, st, pod, claim.RoleImplementer, "build", custodyTestAttempt)
	if _, err := st.Pool().Exec(t.Context(), `update issues set phase = 'done', status = 'done', linger_until = now() + interval '1 hour'
		where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	return &suspensionProbeSnapshot{snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Status: "done",
		Attempts: []dispatch.WorkflowAttempt{attempt}}}
}

func seedSuspensionProbeTask(t *testing.T, st *store.Store, pod string, role claim.Role, task, attempt string) dispatch.WorkflowAttempt {
	t.Helper()
	ctx := t.Context()
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	worker := claim.Token("legion-legion-legion-209-" + string(role))
	const generation = 1
	loc := runtime.Locator{Claim: worker, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation(pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: suspensionProbeName, PodUID: pod, Container: runtime.IssuePodContainer, Generation: generation}}
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: worker, Project: "legion", Issue: custodyTestIssue, Tree: custodyTestIssue,
		TreeEpoch: 1, Role: role, State: supervise.StateQueued, Generation: generation}); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: attempt, Launch: 1}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcessAt(ctx, launch, loc); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, "retry-"+task+"-session"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update claims set process_ended_at = now(), process_ended_generation = $2,
		process_ended_incarnation = $3 where token = $1`, worker, generation, loc.Incarnation); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskProcessExit(ctx, launch); err != nil {
		t.Fatal(err)
	}
	current, found, err := st.ReadClaim(ctx, worker)
	if err != nil || !found || current.State != supervise.StateQueued || current.Generation != generation || current.Locator != nil {
		t.Fatalf("need the exact queued claim with no current locator for parent authorization: %+v, found=%t, error=%v", current, found, err)
	}
	saved, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, attempt)
	if err != nil || !found || saved.Claim != worker || saved.BindingID != launch.BindingID || saved.TeamRun != take.TeamRun ||
		saved.EndedAt == nil || saved.ProcessGeneration != generation || saved.ProcessLocator == nil ||
		saved.ProcessLocator.Incarnation != loc.Incarnation || saved.ProcessLocator.Sandbox == nil || saved.ProcessLocator.Sandbox.PodUID != pod {
		t.Fatalf("need the exact started and ended native launch with its original Pod locator: %+v, found=%t, error=%v", saved, found, err)
	}
	t.Logf("native launch binding=%s claim=%s generation=%d current_locator=%v saved_locator=%+v saved_pod_uid=%q ended_at=%v",
		saved.BindingID, saved.Claim, saved.ProcessGeneration, current.Locator, *saved.ProcessLocator, pod, saved.EndedAt)
	return dispatch.WorkflowAttempt{ID: attempt, TaskKey: task, TeamRun: take.TeamRun, PassStands: true}
}

func (p *issueSuspensionProbe) waitForPodReading(t *testing.T, want string) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the runtime to read Pod UID %q for the issue", want), func() bool {
		got, read := p.rt.IssuePod(custodyTestIssue)
		return read && got == want
	})
}

func (p *issueSuspensionProbe) enqueue(t *testing.T, value record.IssueSuspend) {
	t.Helper()
	row := mustOutboxRow(t, custodyTestIssue, value, p.now)
	enqueueOutbox(t, p.st.Pool(), p.runner.records, row)
	var issue, kind string
	if err := p.st.Pool().QueryRow(t.Context(), `select id, issue, kind, payload::text from outbox where issue = $1 and kind = $2`,
		custodyTestIssue, row.Kind).Scan(&p.row, &issue, &kind, &p.body); err != nil {
		t.Fatalf("read the exact queued suspension row: %v", err)
	}
	p.initialBody = p.body
	var saved record.IssueSuspend
	if err := json.Unmarshal([]byte(p.body), &saved); err != nil || saved.PodUID != value.PodUID || saved.Tree != value.Tree ||
		saved.Generation != value.Generation || saved.TreeGeneration != value.TreeGeneration {
		t.Fatalf("queued suspension %d has body %s, want %+v, decode error %v", p.row, p.body, value, err)
	}
	t.Logf("queued row=%d issue=%s kind=%s value.PodUID=%q payload=%s original_sandbox_uid=%q original_pod_uid=%q",
		p.row, issue, kind, saved.PodUID, p.body, suspensionProbeOriginal, p.pod)
}

type suspensionProbeObservation struct {
	pending                                    bool
	attempts, patches, injectedErrors          int
	finishes, snapshotReads                    int
	nextAt                                     time.Time
	lastError, lease, uid, mode, pod, replaced string
	deletes                                    []suspensionProbeDelete
}

func (p *issueSuspensionProbe) pass(t *testing.T, label string, wantAttempt int) suspensionProbeObservation {
	t.Helper()
	before := len(p.picked)
	if err := p.runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("%s: run the PostgreSQL outbox: %v", label, err)
	}
	if len(p.picked) != before+1 {
		t.Fatalf("%s: expected one due outbox row, picked %+v", label, p.picked[before:])
	}
	picked := p.picked[before]
	if picked.ID != p.row || picked.Kind != record.OutboxKindIssueSuspend || picked.Issue != custodyTestIssue ||
		picked.Attempts != wantAttempt || string(picked.Payload) != p.body {
		t.Fatalf("%s: outbox picked row %d issue=%s kind=%s attempt=%d body=%s, want row %d attempt=%d body=%s",
			label, picked.ID, picked.Issue, picked.Kind, picked.Attempts, picked.Payload, p.row, wantAttempt, p.body)
	}
	got := suspensionProbeObservation{finishes: len(p.finished), snapshotReads: p.snapshot.reads,
		uid: p.api.uid(suspensionProbeName), mode: p.api.mode(suspensionProbeName), pod: p.api.podUIDOf(suspensionProbeName)}
	var body, initialBody, boundUID string
	var boundGeneration int64
	err := p.st.Pool().QueryRow(t.Context(), `select attempts, next_at, last_error, lease_token, payload::text,
		(payload - 'sandboxUid' - 'sandboxGeneration')::text, payload->>'sandboxUid', (payload->>'sandboxGeneration')::bigint
		from outbox where id = $1`, p.row).
		Scan(&got.attempts, &got.nextAt, &got.lastError, &got.lease, &body, &initialBody, &boundUID, &boundGeneration)
	switch {
	case err == nil:
		got.pending = true
		if initialBody != p.initialBody || boundUID != suspensionProbeOriginal || boundGeneration != 1 ||
			got.lease != "" || !got.nextAt.After(p.now) {
			t.Fatalf("%s: retained row body=%s lease=%q next_at=%v, want original request %s bound to Sandbox %s generation 1 with backoff",
				label, body, got.lease, got.nextAt, p.initialBody, suspensionProbeOriginal)
		}
		p.body = body
	case !errors.Is(err, pgx.ErrNoRows):
		t.Fatalf("%s: read outbox row %d: %v", label, p.row, err)
	}
	if got.finishes != 0 {
		finished := p.finished[got.finishes-1]
		if finished.ID != p.row || finished.LeaseToken == "" || finished.Attempts != wantAttempt || string(finished.Payload) != p.body {
			t.Fatalf("%s: finish called for an unexpected row, attempt or body: %+v", label, finished)
		}
	}
	p.kube.mu.Lock()
	got.patches, got.injectedErrors, got.replaced = p.kube.patches, p.kube.injectedErrors, p.kube.replaced
	got.deletes = append(got.deletes, p.kube.deletes...)
	patchBody := p.kube.patchBody
	p.kube.mu.Unlock()
	t.Logf("%s: row=%d attempt=%d outbox_body=%s pending=%t acknowledged=%t Sandbox_UID=%q mode=%q Pod_UID=%q recorded_attempts=%d last_error=%q scope_snapshot_reads=%d suspension_patch=%s injected_errors=%d replaced_by_fixture=%q delete_attempts=%+v",
		label, p.row, wantAttempt, p.body, got.pending, !got.pending && got.finishes != 0, got.uid, got.mode, got.pod,
		got.attempts, got.lastError, got.snapshotReads, patchBody, got.injectedErrors, got.replaced, got.deletes)
	return got
}

type suspensionProbeSnapshot struct {
	dispatch.Client
	snapshot dispatch.WorkflowSnapshot
	reads    int
}

func (s *suspensionProbeSnapshot) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != s.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("read task assignment for wrong issue %q", issue)
	}
	s.reads++
	return s.snapshot, nil
}

type suspensionProbeDelete struct {
	target, found, deleted string
	status                 int
}

type suspensionProbeAPI struct {
	api                                              *issueSandboxAPI
	failCleanup, failPatchReply, replaceBeforeDelete bool
	failConflictRead                                 bool
	beforePodRead                                    func(context.Context) error
	afterPodRead                                     func()
	podReadsBeforeHook                               int
	mu                                               sync.Mutex
	patches, injectedErrors                          int
	patchBody, replaced                              string
	deletes                                          []suspensionProbeDelete
}

func (s *suspensionProbeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	resource, name, ok := kubePath(r.URL.Path)
	if ok && resource == "pods" && name == suspensionProbeName && r.Method == http.MethodGet {
		s.mu.Lock()
		beforeRead := s.beforePodRead
		s.beforePodRead = nil
		var afterRead func()
		if s.afterPodRead != nil {
			s.podReadsBeforeHook--
			if s.podReadsBeforeHook == 0 {
				afterRead = s.afterPodRead
				s.afterPodRead = nil
			}
		}
		s.mu.Unlock()
		if beforeRead != nil {
			if err := beforeRead(r.Context()); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if afterRead != nil {
			response := httptest.NewRecorder()
			s.api.ServeHTTP(response, r)
			afterRead()
			copySuspensionProbeResponse(w, response)
			return
		}
	}
	if !ok || resource != "sandboxes" || name != suspensionProbeName || r.URL.Query().Get("watch") == "true" {
		s.api.ServeHTTP(w, r)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		if s.failConflictRead && s.injectedErrors == 0 && len(s.deletes) == 1 && s.deletes[0].status == http.StatusConflict {
			s.injectedErrors++
			writeSuspensionProbeFailure(w)
			return
		}
		if s.failCleanup && s.injectedErrors == 0 && s.patches == 1 && s.api.mode(name) == "Suspended" && s.api.podUIDOf(name) == "" {
			s.injectedErrors++
			writeSuspensionProbeFailure(w)
			return
		}
	case http.MethodPatch:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		response := httptest.NewRecorder()
		wasRunning := s.api.mode(name) == "Running"
		s.api.ServeHTTP(response, r)
		if wasRunning && response.Code == http.StatusOK && s.api.mode(name) == "Suspended" {
			s.patches++
			s.patchBody = string(body)
			if s.failPatchReply && s.injectedErrors == 0 {
				s.injectedErrors++
				writeSuspensionProbeFailure(w)
				return
			}
			s.api.reconcile()
		}
		copySuspensionProbeResponse(w, response)
		return
	case http.MethodDelete:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var options metav1.DeleteOptions
		if err := json.Unmarshal(body, &options); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		seen := suspensionProbeDelete{}
		if options.Preconditions != nil && options.Preconditions.UID != nil {
			seen.target = string(*options.Preconditions.UID)
		}
		if s.replaceBeforeDelete && len(s.deletes) == 0 && s.api.mode(name) == "Suspended" && s.api.podUIDOf(name) == "" && s.api.uid(name) == suspensionProbeOriginal {
			s.api.mu.Lock()
			s.api.deleteLocked("sandboxes", name)
			s.api.putLocked("sandboxes", name, keptIssueSandbox(name, suspensionProbeReplacement, custodyTestIssue, custodyTestIssue, "Running"))
			s.api.mu.Unlock()
			s.replaced = suspensionProbeOriginal
		}
		seen.found = s.api.uid(name)
		response := httptest.NewRecorder()
		s.api.ServeHTTP(response, r)
		seen.status = response.Code
		if response.Code == http.StatusOK && s.api.uid(name) == "" {
			seen.deleted = seen.found
		}
		s.deletes = append(s.deletes, seen)
		copySuspensionProbeResponse(w, response)
		return
	}
	s.api.ServeHTTP(w, r)
}

func writeSuspensionProbeFailure(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden, Message: suspensionProbeFailure})
}

func copySuspensionProbeResponse(w http.ResponseWriter, response *httptest.ResponseRecorder) {
	for key, values := range response.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(response.Code)
	_, _ = response.Body.WriteTo(w)
}
