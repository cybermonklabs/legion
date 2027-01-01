package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestScopedAwaitedOnlyRepositoryCorrectionOpensWhenTheDestinationCacheIsReady(t *testing.T) {
	t.Parallel()
	const role = claim.RoleArchitect
	rig := newPodUpdateRig(t, readyWorker(role))
	token := rig.tokens[role]
	keepPodUpdateCodexAdmission(t, rig.s, podUpdateIssue)
	setPodUpdateCodexIssues(t, rig.s, podUpdateIssue)
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	rig.refuseUntilReplaced(role)
	rig.diesRefused(role)
	rig.settleAll()
	stored, found, err := rig.st.ReadClaim(rig.ctx, token)
	if err != nil || !found || stored.Locator != nil || stored.AwaitsPod != nil || stored.WorkingRepository != nil {
		t.Fatalf("stored claim state=%s locator=%q awaited=%q repository=%v found=%t err=%v",
			stored.State, podOf(stored.Locator), podOf(stored.AwaitsPod), stored.WorkingRepository, found, err)
	}
	awaited, since := rig.machineOf(role).AwaitsPod()
	if podOf(awaited) != podUpdatePod || since.IsZero() {
		t.Fatalf("machine state=%s awaited=%q, want %q with a wait time", rig.claimOf(role).State, podOf(awaited), podUpdatePod)
	}
	name := sandbox.SandboxName(token)
	cluster := scopedReviewPodAPI(t, scopedRoundSandbox(name, podUpdateIssue, podUpdateStart.Add(-time.Minute)), podUpdatePod, podUpdateRepo)
	actual := scopedRoundDiskRuntime(t, rig.st, cluster, "1Gi")
	rt := &scopedAwaitedRepositoryRuntime{&scopedRoundCacheRuntime{scopedRoundReplacementRuntime: &scopedRoundReplacementRuntime{
		Runtime: rig.rt, issue: podUpdateIssue, target: token, actual: actual,
	}}}
	rig.s.runtime = rt
	if current, read := rt.IssuePod(podUpdateIssue); !read || current != podUpdatePod {
		t.Fatalf("the real Sandbox reports pod=%q read=%t, want the awaited pod %q", current, read, podUpdatePod)
	}
	known := runtime.Known{Claim: token, Locator: awaited}
	if repo, err := rt.PodRepository(rig.ctx, known); err != nil || repo != podUpdateRepo {
		t.Fatalf("the live awaited pod's checkout = %q, err=%v, want %s", repo, err, podUpdateRepo)
	}
	if drift, err := rt.PodDrift(rig.ctx, known); err != nil || len(drift) != 0 {
		t.Fatalf("the fixture has unrelated pod drift: %v, err=%v", drift, err)
	}
	to := ghrepo.MustParse(podUpdateCorrectedRepo)
	if err := actual.IssueRepositoryCacheWait(podUpdateIssue, to); err == nil || !strings.Contains(err.Error(), to.String()) {
		t.Fatalf("the destination cache must initially be cold, got %v", err)
	}
	disk := cluster.diskID(name)
	rig.sweepsSettled(1)
	if round := rig.storedRound(role); round != "" || !cluster.pod(name) || cluster.diskID(name) != disk || rt.err != nil || rt.due {
		t.Fatalf("the cold-cache sweep changed the pod or opened a round, round=%q replacement err=%v", round, rt.err)
	}

	cluster.run(t)
	if err := actual.EnsureRepositoryCache(rig.ctx, to); err != nil {
		t.Fatalf("prepare the destination repository cache: %v", err)
	}
	testwait.Eventually(t, "the destination cache to become ready", func() bool {
		return actual.IssueRepositoryCacheWait(podUpdateIssue, to) == nil
	})
	rig.sweepsSettled(1)
	stored, found, err = rig.st.ReadClaim(rig.ctx, token)
	if err != nil || !found || stored.UpdateRound != podUpdateRound || stored.UpdateReasons != podUpdateRepositoryReason {
		t.Fatalf("ready-cache sweep: round=%q reasons=%q found=%t err=%v, want %q for repository correction only",
			stored.UpdateRound, stored.UpdateReasons, found, err, podUpdateRound)
	}
	if stored.UpdateRepository.StringOrEmpty() != podUpdateRepo || rt.due || rt.err != nil || len(rig.replacements()) != 0 {
		t.Fatalf("round should name the original repository and wait for replacement, repository=%s due=%t err=%v",
			stored.UpdateRepository, rt.due, rt.err)
	}
	cluster.requireServed(t)
}

type scopedAwaitedRepositoryRuntime struct{ *scopedRoundCacheRuntime }

func (r *scopedAwaitedRepositoryRuntime) PodRepository(ctx context.Context, k runtime.Known) (string, error) {
	if k.Locator == nil {
		return r.actual.PodRepository(ctx, k)
	}
	loc := *k.Locator
	place := *loc.Sandbox
	place.Name = sandbox.SandboxName(k.Claim)
	loc.Sandbox = &place
	k.Locator = &loc
	return r.actual.PodRepository(ctx, k)
}

func scopedReviewPodAPI(t *testing.T, object map[string]any, uid, repository string) *issueSandboxAPI {
	t.Helper()
	meta := object["metadata"].(map[string]any)
	name := meta["name"].(string)
	template := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
	template["metadata"] = map[string]any{"labels": kubeClone(meta["labels"].(map[string]any))}
	if repository != "" {
		template["spec"].(map[string]any)["initContainers"] = []any{map[string]any{
			"name": "workspace-init", "image": "example.com/worker:1",
			"command": []any{"legion", "workspace-init", "--repo", repository},
		}}
	}
	cluster := newIssueSandboxAPI(object)
	cluster.mu.Lock()
	made := cluster.createPodLocked(name, object)
	if made != "" {
		pod := kubeClone(cluster.objects["pods"][name])
		pod["metadata"].(map[string]any)["uid"] = uid
		cluster.putLocked("pods", name, pod)
	}
	cluster.mu.Unlock()
	if made == "" {
		t.Fatal("fixture did not create its original pod")
	}
	return cluster
}

func TestScopedAdmissionMismatchStillReportsAConfirmedGonePodsStorage(t *testing.T) {
	t.Parallel()
	const role = claim.RoleArchitect
	const waiting = "LEGION-485"
	const waitingPod = "2e7c9a41-6b0d-4f58-a3c2-91d4e8b07f63"
	for _, tc := range []struct {
		name        string
		kept        bool
		gone        bool
		failed      bool
		terminating bool
		unread      bool
		retryNotice bool
		foreign     bool
	}{
		{name: "newly listed with missing ephemeral pod", gone: true},
		{name: "removed with missing pod and retained disk", kept: true, gone: true},
		{name: "newly listed with terminal ephemeral pod", failed: true},
		{name: "removed with terminal pod and retained disk", kept: true, failed: true},
		{name: "removed with terminating pod and retained disk", kept: true, terminating: true},
		{name: "removed with original pod still live", kept: true},
		{name: "removed with unread pod", kept: true, unread: true},
		{name: "retry lost work report after enqueue fails", gone: true, retryNotice: true},
		{name: "retry retained work report after enqueue fails", kept: true, gone: true, retryNotice: true},
		{name: "foreign issue has no message writer", kept: true, gone: true, foreign: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unanswered := readyWorker(role)
			unanswered.round, unanswered.reasons = podUpdateRound, podUpdateDrift
			rig := newPodUpdateRig(t, unanswered).restart()
			token := rig.tokens[role]
			stored, found, err := rig.st.ReadClaim(rig.ctx, token)
			if err != nil || !found || stored.UpdateRound != podUpdateRound || stored.UpdateOpenedAt == nil || stored.UpdateSignalledAt != nil {
				t.Fatalf("restore the unanswered round: claim=%+v found=%t err=%v", stored, found, err)
			}
			name := sandbox.SandboxName(token)
			object := scopedRoundSandbox(name, podUpdateIssue, stored.UpdateOpenedAt.Add(-time.Minute))
			if !tc.kept {
				delete(object["spec"].(map[string]any), "volumeClaimTemplates")
			}
			cluster := scopedReviewPodAPI(t, object, podUpdatePod, "")
			if tc.gone && tc.kept {
				cluster.mu.Lock()
				cluster.deleteLocked("pods", name)
				cluster.mu.Unlock()
			} else if tc.gone {
				cluster.deleteEverySandbox()
			}
			if tc.failed {
				cluster.mu.Lock()
				pod := kubeClone(cluster.objects["pods"][name])
				pod["status"].(map[string]any)["phase"] = "Failed"
				cluster.putLocked("pods", name, pod)
				cluster.mu.Unlock()
				seen, found := cluster.controllerSandboxPodOf(name)
				if !found || seen.uid != podUpdatePod || string(seen.pod.Status.Phase) != "Failed" {
					t.Fatal("fixture must hold the original failed pod in the Sandbox API")
				}
			}
			if tc.terminating {
				cluster.mu.Lock()
				pod := kubeClone(cluster.objects["pods"][name])
				meta := pod["metadata"].(map[string]any)
				meta["deletionTimestamp"] = meta["creationTimestamp"]
				meta["finalizers"] = []any{"example.com/observe-termination"}
				cluster.putLocked("pods", name, pod)
				cluster.mu.Unlock()
				if seen, found := cluster.controllerSandboxPodOf(name); !found || seen.uid != podUpdatePod ||
					seen.pod.Status.Phase != corev1.PodRunning || seen.pod.DeletionTimestamp == nil || len(seen.pod.Finalizers) == 0 {
					t.Fatal("fixture must hold the original Running pod with deletion pending")
				}
			}
			if tc.kept {
				keepPodUpdateCodexAdmission(t, rig.s, podUpdateIssue)
				setPodUpdateCodexIssues(t, rig.s)
			} else {
				setPodUpdateCodexIssues(t, rig.s, podUpdateIssue)
			}
			var mismatch *codexAdmissionMismatch
			if _, err := rig.s.plan.codexIssues.admitted(rig.ctx, podUpdateIssue); !errors.As(err, &mismatch) {
				t.Fatalf("fixture should have the real admission conflict, got %v", err)
			}
			other := rig.driftingIssue(waiting, waitingPod)
			rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
			var kubeURL string
			var assertBound func()
			if tc.failed && !tc.kept {
				kubeURL, assertBound = scopedReviewBoundEphemeralClaim(t, cluster, name)
				assertBound()
			} else {
				kubeURL = cluster.serve(t)
			}
			actual := scopedRoundDiskRuntimeAt(t, rig.st, kubeURL, "1Gi")
			rt := &scopedRoundReplacementRuntime{Runtime: rig.rt, issue: podUpdateIssue, target: token, actual: actual}
			rig.s.runtime = rt
			if tc.unread {
				rig.s.runtime = &unreadScopedReviewPodRuntime{rt}
			}
			pod, read := actual.IssuePod(podUpdateIssue)
			if !read || tc.gone && pod != "" || !tc.gone && pod != podUpdatePod {
				t.Fatalf("fixture identity pod=%q read=%t absent=%t failed=%t terminating=%t", pod, read, tc.gone, tc.failed, tc.terminating)
			}
			_, groups := rig.sup.podUpdateGroups(rig.snapshot())
			if lost := roundWorkers(groups[podUpdateIssue], podUpdateRound); len(lost) != 1 || lost[0].Token != token {
				t.Fatalf("fixture has no role in the pod to report: %+v", lost)
			}
			if tc.foreign {
				rig.s.plan.enqueue = (&workflowRuntime{pool: rig.pool, records: rig.records, dispatchProject: "EXAMPLE", log: rig.log}).enqueueOutbox
			}
			if tc.retryNotice {
				rig.refuseFirstGonePodMessage()
				rig.sweepsSettled(1)
				var called bool
				var attempts int64
				if err := rig.pool.QueryRow(rig.ctx, `select last_value, is_called from refuse_first_gone_pod_message`).Scan(&attempts, &called); err != nil || !called || attempts != 1 {
					t.Fatalf("the first sweep must exercise one refused enqueue, called=%t attempts=%d err=%v", called, attempts, err)
				}
				if messages := rig.messages(); len(messages) != 0 {
					t.Fatalf("the refused enqueue left a message in the outbox: %q", messages)
				}
				held, found, err := rig.st.ReadClaim(rig.ctx, token)
				if err != nil || !found || held.UpdateRound != podUpdateRound || held.UpdateOpenedAt == nil || held.UpdateSignalledAt != nil {
					t.Errorf("the failed enqueue dropped the stored unanswered round: found=%t round=%q opened=%v answered=%v err=%v",
						found, held.UpdateRound, held.UpdateOpenedAt, held.UpdateSignalledAt, err)
				}
				_, groups := rig.sup.podUpdateGroups(rig.snapshot())
				lost := roundWorkers(groups[podUpdateIssue], podUpdateRound)
				if len(lost) != 1 || lost[0].Token != token {
					t.Errorf("the failed enqueue erased the role in the pod: %+v", lost)
				}
			}

			rig.sweepsSettled(1)
			if tc.unread {
				if round := rig.storedRound(role); round != podUpdateRound || len(rig.messages()) != 0 {
					t.Errorf("an unread original must leave the round and loss report undecided, round=%q messages=%q", round, rig.messages())
				}
				if rt.due || rt.err != nil || len(rig.replacements()) != 0 || rig.replacementRecords() != 0 {
					t.Fatal("the unread original triggered or recorded a replacement")
				}
				cluster.requireServed(t)
				return
			}
			if round := rig.storedRound(role); round != "" {
				t.Errorf("the conflicted issue still records update round %q", round)
			}
			messages := rig.messages()
			if tc.foreign {
				if len(messages) != 0 {
					t.Errorf("the foreign issue unexpectedly received a message: %q", messages)
				}
			} else if tc.failed && !tc.kept {
				if len(messages) != 1 {
					t.Fatalf("the terminal pod with a bound ephemeral claim must produce one durable report, got %q", messages)
				}
				text := strings.ToLower(messages[0])
				if !strings.Contains(messages[0], string(token)) || !strings.Contains(text, "disk") ||
					(!strings.Contains(text, "unknown") && !strings.Contains(text, "cannot confirm") && !strings.Contains(text, "cannot determine")) ||
					strings.Contains(text, "went with the pod") || strings.Contains(text, "disk was deleted") ||
					strings.Contains(text, "is lost") || strings.Contains(text, "are lost") {
					t.Errorf("the report should say the scratch disk's status is unverified: %s", messages[0])
				}
			} else if tc.gone || tc.failed || tc.terminating {
				wantDisk := "The pod's disk went with the pod. Work that these roles did not push is lost."
				if tc.kept {
					wantDisk = "The pod's disk is a kept volume, and the volume is still there."
				}
				if len(messages) != 1 || !strings.Contains(messages[0], wantDisk) || !strings.Contains(messages[0], string(token)) {
					t.Errorf("the confirmed gone pod's report should name its unanswered claim and %q, got %q", wantDisk, messages)
				}
				if tc.kept && len(messages) == 1 {
					text := strings.ToLower(messages[0])
					if !strings.Contains(text, "selection") || !strings.Contains(text, "restart") ||
						!strings.Contains(text, "until") || strings.Contains(text, "the daemon starts each role again") ||
						strings.Contains(text, "the next pod of this issue mounts the volume") {
						t.Errorf("the retained-disk report must explain the selection conflict that holds restart: %s", messages[0])
					}
				}
			} else if len(messages) != 0 || !cluster.pod(name) || !cluster.disk(name) {
				t.Errorf("the live-original conflict should only cancel, messages=%q pod=%t disk=%t", messages, cluster.pod(name), cluster.disk(name))
			}
			rig.tick()
			testwait.Eventually(t, "the waiting issue's round to be recorded after cancellation", func() bool {
				c, found, err := rig.st.ReadClaim(rig.ctx, other)
				return err == nil && found && c.UpdateRound == supervise.PodRound(waitingPod)
			})
			if tc.retryNotice {
				var attempts int64
				if err := rig.pool.QueryRow(rig.ctx, `select last_value from refuse_first_gone_pod_message`).Scan(&attempts); err != nil || attempts != 2 {
					t.Errorf("the failed enqueue should be retried exactly once, attempts=%d err=%v", attempts, err)
				}
				if messages := rig.messages(); len(messages) != 1 {
					t.Errorf("later sweeps should leave exactly one durable gone-pod report, got %q", messages)
				}
			}
			if rt.due || rt.err != nil || len(rig.replacements()) != 0 || rig.replacementRecords() != 0 {
				t.Fatal("the admission conflict attempted or recorded a replacement")
			}
			if tc.failed {
				seen, found := cluster.controllerSandboxPodOf(name)
				if !found || seen.uid != podUpdatePod || string(seen.pod.Status.Phase) != "Failed" {
					t.Fatal("reporting the terminal pod changed or replaced it")
				}
			}
			if tc.terminating {
				seen, found := cluster.controllerSandboxPodOf(name)
				if !found || seen.uid != podUpdatePod || seen.pod.DeletionTimestamp == nil ||
					seen.pod.Status.Phase != corev1.PodRunning || len(seen.pod.Finalizers) == 0 {
					t.Fatal("reporting the terminating pod changed or replaced it")
				}
			}
			if assertBound != nil {
				assertBound()
			}
			cluster.requireServed(t)
		})
	}
}

func scopedReviewBoundEphemeralClaim(t *testing.T, cluster *issueSandboxAPI, name string) (string, func()) {
	t.Helper()
	const volume = "issue"
	cluster.mu.Lock()
	pod := kubeClone(cluster.objects["pods"][name])
	spec := pod["spec"].(map[string]any)
	volumes, _ := spec["volumes"].([]any)
	spec["volumes"] = append(volumes, map[string]any{
		"name": volume,
		"ephemeral": map[string]any{"volumeClaimTemplate": map[string]any{"spec": map[string]any{
			"accessModes": []any{"ReadWriteOnce"},
			"resources":   map[string]any{"requests": map[string]any{"storage": "1Gi"}},
		}}},
	})
	cluster.putLocked("pods", name, pod)
	cluster.mu.Unlock()

	original, found := cluster.controllerSandboxPodOf(name)
	if !found || original.uid != podUpdatePod || original.pod.Status.Phase != corev1.PodFailed {
		t.Fatal("the Bound claim fixture must refer to the original failed pod")
	}
	claim := corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: name + "-" + volume, Namespace: sandboxNamespace, UID: "ephemeral-issue-pvc",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "v1", Kind: "Pod", Name: name, UID: original.pod.UID, Controller: new(true),
			}},
		},
		Spec:   corev1.PersistentVolumeClaimSpec{VolumeName: cluster.diskID(name)},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
	path := "/api/v1/namespaces/" + sandboxNamespace + "/persistentvolumeclaims/" + claim.Name
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != path {
			cluster.ServeHTTP(w, r)
			return
		}
		if !cluster.pod(name) || cluster.diskID(name) != claim.Spec.VolumeName {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(claim)
	}))
	t.Cleanup(server.Close)
	return server.URL, func() {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var got corev1.PersistentVolumeClaim
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&got) != nil {
			t.Fatalf("read the pod-owned claim from the fixture API: HTTP %d", resp.StatusCode)
		}
		owner := metav1.GetControllerOf(&got)
		if owner == nil || owner.Kind != "Pod" || owner.UID != original.pod.UID ||
			got.UID != claim.UID || got.Status.Phase != corev1.ClaimBound ||
			got.Spec.VolumeName == "" || got.Spec.VolumeName != claim.Spec.VolumeName {
			t.Fatalf("the original pod's ephemeral claim is no longer bound: %+v", got)
		}
	}
}

func (r *podUpdateRig) refuseFirstGonePodMessage() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `
		create sequence refuse_first_gone_pod_message;
		create function refuse_first_gone_pod_message() returns trigger language plpgsql as $$
		begin
			if nextval('refuse_first_gone_pod_message') = 1 then
				raise exception 'test refuses the first gone-pod report';
			end if;
			return new;
		end $$;
		create trigger refuse_first_gone_pod_message before insert on outbox for each row
			when (new.issue = '`+podUpdateIssue+`' and new.kind = '`+string(record.OutboxKindDispatchMessage)+`'
				and (new.payload::jsonb)->>'body' like 'The pod that ran this issue''s roles is gone.%')
			execute function refuse_first_gone_pod_message();
	`); err != nil {
		r.t.Fatalf("install the one-shot gone-pod outbox refusal: %v", err)
	}
}

func TestScopedControllerChecksTheRecordedPodWhenTheRestoredRoundHasNoLocators(t *testing.T) {
	t.Parallel()
	const role = claim.RoleArchitect
	for _, tc := range []struct {
		name         string
		size         string
		unread, gone bool
		split        bool
		incompatible bool
	}{
		{name: "incompatible live original", size: "2Gi", incompatible: true},
		{name: "compatible live original", size: "1Gi"},
		{name: "unread original", size: "2Gi", unread: true},
		{name: "confirmed gone original", size: "2Gi", gone: true},
		{name: "split claims", size: "2Gi", split: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := readyWorker(role)
			member.round, member.reasons = podUpdateRound, podUpdateDrift
			member.inPod = tc.split
			roles := []podUpdateRole{member}
			if tc.split {
				other := readyWorker(claim.RoleTester)
				other.pod = podUpdateReplacementPod
				roles = append(roles, other)
			}
			otherRound := supervise.PodRound(podUpdateReplacementPod)
			if tc.incompatible {
				other := readyWorker(claim.RoleTester)
				other.inPod = false
				other.round, other.reasons = otherRound, podUpdateDrift
				roles = append(roles, other)
			}
			rig := newPodUpdateRig(t, roles...).restart()
			token := rig.tokens[role]
			keepPodUpdateCodexAdmission(t, rig.s, podUpdateIssue)
			setPodUpdateCodexIssues(t, rig.s, podUpdateIssue)
			claims := rig.snapshot()
			claimPod, split := groupPod(claims)
			if openPodRound(claims) != podUpdateRound || split != tc.split || !tc.split && claimPod != "" {
				t.Fatalf("fixture must have the original persisted round, split=%t pod=%q claims=%+v", split, claimPod, claims)
			}
			name := sandbox.SandboxName(token)
			object := scopedRoundSandbox(name, podUpdateIssue, podUpdateStart.Add(-time.Minute))
			cluster := scopedReviewPodAPI(t, object, podUpdatePod, "")
			if tc.gone {
				cluster.mu.Lock()
				cluster.deleteLocked("pods", name)
				cluster.mu.Unlock()
			}
			actual := scopedRoundDiskRuntime(t, rig.st, cluster, tc.size)
			rt := &scopedRoundReplacementRuntime{Runtime: rig.rt, issue: podUpdateIssue, target: token, actual: actual}
			rig.s.runtime = rt
			if tc.unread {
				rig.s.runtime = &unreadScopedReviewPodRuntime{rt}
			}
			if current, read := rt.IssuePod(podUpdateIssue); !read || tc.gone && current != "" || !tc.gone && current != podUpdatePod {
				t.Fatalf("actual Sandbox pod = %q read=%t, gone=%t", current, read, tc.gone)
			}
			disk := cluster.diskID(name)
			route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)
			if tc.incompatible {
				route.refused(podUpdateIssue, http.StatusConflict, "POD_UPDATE_DISK_INCOMPATIBLE")
			} else {
				route.answered(podUpdateIssue, api.PodUpdateResponse{Round: podUpdateRound, Reasons: podUpdateDrift})
			}
			rig.settleAll()
			if round := rig.storedRound(role); tc.incompatible && round != "" || !tc.incompatible && round != podUpdateRound {
				t.Errorf("the controller left round %q, incompatible=%t", round, tc.incompatible)
			}
			if tc.incompatible && rig.storedRound(claim.RoleTester) != otherRound {
				t.Errorf("the controller also canceled a different recorded round, want %s untouched", otherRound)
			}
			if opened, pending := charged(rig.s); !opened.IsZero() || len(pending) != 0 {
				t.Errorf("the request charged a new round at %v, pending=%v", opened, pending)
			}
			if cluster.diskID(name) != disk || cluster.pod(name) == tc.gone || rig.replacementRecords() != 0 || rt.due || rt.err != nil {
				t.Fatal("the controller changed the disk or pod, or attempted a replacement")
			}
			cluster.requireServed(t)
		})
	}
}

type unreadScopedReviewPodRuntime struct{ *scopedRoundReplacementRuntime }

var _ runtime.IssuePodReader = (*unreadScopedReviewPodRuntime)(nil)
var _ issuePodProcessReader = (*unreadScopedReviewPodRuntime)(nil)

func (*unreadScopedReviewPodRuntime) IssuePod(string) (string, bool) { return "", false }

func (*unreadScopedReviewPodRuntime) IssuePodProcess(string, string) runtime.IssuePodProcessState {
	return runtime.IssuePodProcessUnread
}

func TestScopedPodUpdateReportsVolumeRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size string
		gone bool
	}{
		{name: "compatible", size: "1Gi"},
		{name: "destroyed", size: "2Gi", gone: true},
		{name: "blocked", size: "2Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := readyWorker(claim.RoleArchitect)
			role.state, role.inPod = supervise.StateLaunching, false
			role.round, role.reasons = podUpdateRound, podUpdateDrift
			rig := newPodUpdateRig(t, role)
			token := rig.tokens[role.role]
			stored, found, err := rig.st.ReadClaim(rig.ctx, token)
			if err != nil || !found {
				t.Fatalf("read persisted claim %s: found=%t, err=%v", token, found, err)
			}
			if stored.UpdateRound != podUpdateRound || stored.UpdateOpenedAt == nil || stored.UpdateTaskedAt == nil || stored.UpdateSignalledAt != nil {
				t.Fatalf("fixture must hold an unanswered persisted round: round=%s, opened=%v, asked=%v, answered=%v",
					stored.UpdateRound, stored.UpdateOpenedAt, stored.UpdateTaskedAt, stored.UpdateSignalledAt)
			}
			rig.s.cfg.CodexIssues = []string{podUpdateIssue}
			if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := rig.records.MarkProcessed(ctx, tx, CodexAdmissionSource(rig.s.cfg.Project), podUpdateIssue)
				return err
			}); err != nil {
				t.Fatalf("seed the recorded scoped admission: %v", err)
			}
			policy, err := readCodexIssuePolicy(rig.ctx, rig.s.cfg, rig.pool)
			if err != nil {
				t.Fatal(err)
			}
			rig.s.plan.codexIssues = policy

			name := sandbox.SandboxName(token)
			object := keptIssueSandbox(name, "sandbox-with-retained-volume", podUpdateIssue, podUpdateIssue, "Running")
			object["metadata"].(map[string]any)["creationTimestamp"] = stored.UpdateOpenedAt.Add(-time.Minute).Format(time.RFC3339)
			templates := object["spec"].(map[string]any)["volumeClaimTemplates"].([]any)
			labels := templates[0].(map[string]any)["metadata"].(map[string]any)["labels"].(map[string]any)
			labels["legion.dev/scoped-issue-volume"] = "true"
			cluster := newIssueSandboxAPI(object)
			originalDisk := cluster.diskID(name)
			if originalDisk == "" || !cluster.disk(name) {
				t.Fatal("fixture did not hold the original retained disk")
			}
			if tc.gone {
				cluster.deleteEverySandbox()
				if cluster.sandbox(name) != nil || cluster.disk(name) {
					t.Fatal("destroyed control still holds its Sandbox or disk")
				}
			}
			opts := issueSandboxOptions(t, rig.st, rig.log)
			opts.IssueVolume = resource.MustParse(tc.size)
			opts.Sandbox = sandbox.SandboxConfig{
				Type: sandbox.SandboxMicroVM,
				MicroVM: &sandbox.MicroVM{
					ComputeClass: "example-microvm", StorageClass: "example-microvm-rwo",
					RuntimeClass: "microvm", DefaultMemory: 256,
				},
			}
			rt, err := sandbox.New(t.Context(), sandboxRESTConfig(cluster.serve(t)), opts)
			if err != nil {
				t.Fatal(err)
			}
			if pod, read := rt.IssuePod(podUpdateIssue); !read || pod != "" {
				t.Fatalf("fixture issue pod: uid=%q, read=%t, want a confirmed missing pod", pod, read)
			}
			rig.s.runtime = rt
			rig.tick()
			cluster.requireServed(t)
			if tc.gone {
				if cluster.disk(name) {
					t.Fatal("the sweep created a disk in the destroyed control")
				}
			} else if !cluster.disk(name) || cluster.diskID(name) != originalDisk || cluster.pod(name) {
				t.Fatal("the sweep changed the retained disk or created a pod")
			}

			messages := rig.messages()
			if len(messages) != 1 {
				t.Fatalf("update sweep queued %d issue messages, want one about the gone pod: %q\n%s", len(messages), messages, rig.logs.String())
			}
			message := messages[0]
			if !strings.Contains(message, podUpdateRound) || !strings.Contains(message, string(token)) {
				t.Fatalf("update report does not name the round and its unanswered claim: %s", message)
			}
			switch tc.name {
			case "compatible":
				const keptVolumeStays = "The pod's disk is a kept volume, and the volume is still there. " +
					"Work that these roles did not push is on that volume. The next pod of this issue mounts the volume."
				if !strings.Contains(message, keptVolumeStays) || !strings.Contains(message, "The daemon starts each role again") {
					t.Errorf("compatible retained disk: want the existing reuse report, got %s", message)
				}
			case "destroyed":
				if !strings.Contains(message, "The pod's disk went with the pod. Work that these roles did not push is lost.") {
					t.Errorf("destroyed disk: want the existing loss report, got %s", message)
				}
			case "blocked":
				text := strings.ToLower(message)
				if !strings.Contains(text, "blocked") || !strings.Contains(text, "volume") || !strings.Contains(text, "size") ||
					strings.Contains(text, "is lost") || strings.Contains(text, "went with the pod") ||
					strings.Contains(text, "mounts the volume") || strings.Contains(text, "daemon starts each role again") {
					t.Errorf("retained disk %s with incompatible size: want a blocked recovery report for the volume, got %s", originalDisk, message)
				}
				if lines := loggedLines(t, rig.logs.String(), podWentLostLine); len(lines) != 0 {
					t.Errorf("the daemon logged lost work for retained disk %s: %+v", originalDisk, lines)
				}
			}
		})
	}
}

type scopedRoundFleet struct {
	*fleetRig
	cluster *issueSandboxAPI
	name    string
	uid     string
	disk    string
}

func newScopedRoundFleet(t *testing.T, adapt ...func(*fleetIssue)) scopedRoundFleet {
	t.Helper()
	const selected = fleetIssueA
	const role = claim.RoleArchitect
	token := mustClaimToken(t, selected, role)
	name := sandbox.SandboxName(token)
	object := scopedRoundSandbox(name, selected, fleetStart.Add(-time.Hour))
	template := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
	template["metadata"] = map[string]any{"labels": kubeClone(object["metadata"].(map[string]any)["labels"].(map[string]any))}
	cluster := newIssueSandboxAPI(object)
	cluster.mu.Lock()
	uid := cluster.createPodLocked(name, object)
	cluster.mu.Unlock()
	disk := cluster.diskID(name)
	if uid == "" || disk == "" {
		t.Fatal("fixture must hold both a live pod and its retained volume")
	}

	a := limitIssue(1, selected)
	a.pod = uid
	for _, edit := range adapt {
		edit(&a)
	}
	rig := newFleetRig(t, a, limitIssue(2, fleetIssueB))
	rig.drifts(selected, limitDrift)
	rig.drifts(fleetIssueB, limitDrift)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	keepPodUpdateCodexAdmission(t, rig.s, selected)
	setPodUpdateCodexIssues(t, rig.s, selected)
	return scopedRoundFleet{fleetRig: rig, cluster: cluster, name: name, uid: uid, disk: disk}
}

func (r scopedRoundFleet) drain(issue string) {
	r.t.Helper()
	done := make(chan struct{})
	r.sup.drained(r.token(issue, claim.RoleArchitect), done)
	testwait.ReceiveWithin(r.t, 10*time.Second, "the sweep to settle "+issue, "the supervisor's inbox must drain", done)
}

func (r scopedRoundFleet) keptPodAndDisk() {
	r.t.Helper()
	pod, found := r.cluster.controllerSandboxPodOf(r.name)
	held := r.cluster.sandbox(r.name)
	if held == nil || held["spec"].(map[string]any)["operatingMode"] != "Running" ||
		!found || pod.uid != r.uid || r.cluster.diskID(r.name) != r.disk {
		r.t.Fatal("the original Sandbox, pod or retained disk changed during the refusal")
	}
	r.cluster.requireServed(r.t)
}

func TestScopedPodUpdateIncompatibleDiskFreesTheRoundWithoutTakingThePod(t *testing.T) {
	t.Parallel()
	const selected, waiting = fleetIssueA, fleetIssueB
	const role = claim.RoleArchitect
	rig := newScopedRoundFleet(t)
	token := rig.token(selected, role)
	rig.tick()
	rig.awaitRounds("the first sweep under a cap of one open round", selected)
	rig.drain(selected)
	if got := rig.storedRound(selected)[role]; got != rig.round(selected) {
		t.Fatalf("stored update round = %q, want %q", got, rig.round(selected))
	}
	rig.answer(selected)

	actual := scopedRoundDiskRuntime(t, rig.sup.store, rig.cluster, "2Gi")
	reader := &scopedRoundReplacementRuntime{
		Runtime: rig.rt, issue: selected, target: token, actual: actual,
		cached: scopedRoundDiskRuntime(t, rig.sup.store, rig.cluster, "1Gi"),
	}
	rig.s.runtime = reader
	if live, read := actual.IssuePod(selected); !read || live != rig.uid {
		t.Fatalf("runtime reads pod %q, readable=%t, want the original live pod %s", live, read, rig.uid)
	}
	rig.tick()
	rig.drain(selected)
	if !errors.Is(reader.err, runtime.ErrScopedVolumeIncompatible) {
		t.Fatalf("the sweep did not reach the real replacement hook's incompatible disk refusal: %v", reader.err)
	}
	if reader.due {
		t.Error("the Sandbox asked to proceed with a replacement it cannot perform")
	}
	if got := rig.storedRound(selected)[role]; got != "" {
		t.Errorf("incompatible disk left persisted round %q holding the only slot", got)
	}
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(standing) != 0 {
		t.Errorf("a replacement that took nothing left act records %+v, err=%v", standing, err)
	}

	rig.tick()
	rig.drain(waiting)
	if got := rig.storedRound(waiting)[role]; got != rig.round(waiting) {
		t.Errorf("the other issue could not use the released round slot, got %q, want %q", got, rig.round(waiting))
	}
	rig.keptPodAndDisk()
	if t.Failed() {
		return
	}

	rig.answer(waiting)
	rig.sweepUntilReplaced(waiting)
	rig.awaitRoundEnded(waiting)
	rig.drifts(waiting)
	rig.tick()
	rig.drain(selected)
	if got := rig.storedRound(selected)[role]; got != "" {
		t.Fatalf("the incompatible disk reopened round %q once the slot was free", got)
	}

	reader.actual = scopedRoundDiskRuntime(t, rig.sup.store, rig.cluster, "1Gi")
	rig.sweepUntilRounds("a compatible disk configuration was restored", selected)
	rig.drain(selected)
	if got := rig.storedRound(selected)[role]; got != rig.round(selected) {
		t.Fatalf("the compatible disk did not become eligible again, stored round = %q, want %q", got, rig.round(selected))
	}
	rig.keptPodAndDisk()
}

func TestScopedOpenPodUpdateChecksVolumeCompatibilityBeforeARepositoryWait(t *testing.T) {
	t.Parallel()
	const selected, waiting = fleetIssueA, fleetIssueB
	const role = claim.RoleArchitect
	for _, tc := range []struct {
		name         string
		size         string
		unread       bool
		incompatible bool
	}{
		{name: "compatible cold cache", size: "1Gi"},
		{name: "compatible unread repository", size: "1Gi", unread: true},
		{name: "incompatible cold cache", size: "2Gi", incompatible: true},
		{name: "incompatible unread repository", size: "2Gi", unread: true, incompatible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newScopedRoundFleet(t)
			rig.tick()
			rig.awaitRounds("opening the round before the repository cache is checked", selected)
			rig.drain(selected)
			rig.answer(selected)

			reader := &scopedRoundCacheRuntime{scopedRoundReplacementRuntime: &scopedRoundReplacementRuntime{
				Runtime: rig.rt, issue: selected, target: rig.token(selected, role),
				actual: scopedRoundDiskRuntime(t, rig.sup.store, rig.cluster, tc.size),
			}}
			repo := ghrepo.MustParse("acme/widgets")
			if err := reader.actual.IssueRepositoryCacheWait(selected, repo); err == nil || !strings.Contains(err.Error(), "repository cache") {
				t.Fatalf("fixture must have a failing real repository cache check, got %v", err)
			}
			if recovery := reader.IssueVolumeRecovery(selected, rig.clock.Now()); !recovery.Kept || (recovery.BlockedBy != "") != tc.incompatible {
				t.Fatalf("fixture volume status = %+v, incompatible=%t", recovery, tc.incompatible)
			}
			repoReads := 0
			rig.s.plan.recordedRepository = func(_ context.Context, issue string) (string, error) {
				if issue == selected {
					repoReads++
					if tc.unread {
						return "", errors.New("repository record could not be read")
					}
					return repo.String(), nil
				}
				return "", nil
			}
			rig.s.runtime = reader

			rig.tick()
			rig.drain(selected)
			if reader.due {
				t.Fatal("the cache or disk refusal authorized a pod replacement")
			}
			standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
			if err != nil || len(standing) != 0 {
				t.Errorf("no replacement took anything, standing records = %v, err=%v", standing, err)
			}
			if tc.incompatible {
				if got := rig.storedRound(selected)[role]; got != "" {
					t.Errorf("the incompatible disk left round %q open while its repository was unavailable", got)
				}
				rig.tick()
				rig.drain(waiting)
				if got := rig.storedRound(waiting)[role]; got != rig.round(waiting) {
					t.Errorf("the incompatible disk kept the other issue from opening its round, got %q", got)
				}
			} else {
				if repoReads == 0 || (!tc.unread && reader.cacheReads == 0) {
					t.Fatal("the compatible control did not reach its repository or cache wait")
				}
				if got := rig.storedRound(selected)[role]; got != rig.round(selected) {
					t.Errorf("an ordinary repository wait cleared a compatible round, got %q", got)
				}
				if got := rig.storedRound(waiting)[role]; got != "" {
					t.Errorf("the compatible round lost its slot during the repository wait, other round %q", got)
				}
			}
			rig.keptPodAndDisk()
		})
	}
}

type scopedRoundCacheRuntime struct {
	*scopedRoundReplacementRuntime
	cacheReads int
}

func (r *scopedRoundCacheRuntime) IssueRepositoryCacheWait(issue string, repo ghrepo.Repository) error {
	if issue != r.issue {
		return nil
	}
	r.cacheReads++
	return r.actual.IssueRepositoryCacheWait(issue, repo)
}

func (r *scopedRoundCacheRuntime) CheckIssueRepositoryCache(ctx context.Context, issue string, repo ghrepo.Repository) error {
	if issue != r.issue {
		return nil
	}
	return r.actual.CheckIssueRepositoryCache(ctx, issue, repo)
}

func TestScopedControllerPodUpdateDoesNotHoldCapacityWhileItsDiskCannotBeReused(t *testing.T) {
	t.Parallel()
	t.Run("known incompatible", func(t *testing.T) { testScopedControllerPodUpdateCapacity(t, false) })
	t.Run("disk changed after posting", func(t *testing.T) { testScopedControllerPodUpdateCapacity(t, true) })
}

func TestScopedControllerPodUpdateChecksTheDiskOfARestoredRound(t *testing.T) {
	t.Parallel()
	const selected = fleetIssueA
	const role = claim.RoleArchitect
	for _, tc := range []struct {
		name string
		size string
	}{
		{name: "compatible", size: "1Gi"},
		{name: "incompatible", size: "2Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newScopedRoundFleet(t)
			rig.tick()
			rig.awaitRounds("the selected issue opened a round", selected)
			rig.drain(selected)

			rig.fleetRig = rig.restart()
			setPodUpdateCodexIssues(t, rig.s, selected)
			round := rig.round(selected)
			if got := rig.storedRound(selected)[role]; got != round {
				t.Fatalf("the restored claim records %q, want the existing round %q", got, round)
			}
			actual := scopedRoundDiskRuntime(t, rig.sup.store, rig.cluster, tc.size)
			rt := &scopedRoundReplacementRuntime{Runtime: rig.rt, issue: selected, target: rig.token(selected, role), actual: actual}
			rig.s.runtime = rt
			if live, read := actual.IssuePod(selected); !read || live != rig.uid {
				t.Fatalf("the restored round's current pod is %q, read=%t, want %q", live, read, rig.uid)
			}
			incompatible := tc.name == "incompatible"
			if recovery := actual.IssueVolumeRecovery(selected, rig.clock.Now()); !recovery.Kept || (recovery.BlockedBy != "") != incompatible {
				t.Fatalf("the scoped volume fixture has recovery %+v, incompatible=%t", recovery, incompatible)
			}

			response, asked, err := rig.s.postRequestedPodUpdate(rig.ctx, selected)
			rig.drain(selected)
			if incompatible {
				var refusal *api.PodUpdateRefused
				if !errors.As(err, &refusal) || refusal.Refusal != api.PodUpdateDiskIncompatible ||
					response != (api.PodUpdateResponse{}) || len(asked) != 0 {
					t.Errorf("the incompatible restored round should return the disk conflict without posting: response=%+v, asked=%v, err=%v", response, asked, err)
				}
				if got := rig.storedRound(selected)[role]; got != "" {
					t.Errorf("the incompatible restored round %q remained open", got)
				}
			} else {
				if err != nil || response.Round != round || response.Opened || len(asked) != 0 {
					t.Errorf("the compatible request should return the existing round without posting: response=%+v, asked=%v, err=%v", response, asked, err)
				}
				if got := rig.storedRound(selected)[role]; got != round {
					t.Errorf("the compatible request changed the existing round from %q to %q", round, got)
				}
			}
			if opened, pending := charged(rig.s); !opened.IsZero() || len(pending) != 0 {
				t.Errorf("the request charged another opening at %v, in flight=%v", opened, pending)
			}
			standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
			if err != nil || len(standing) != 0 || rt.due || rt.err != nil || len(rig.replacements()) != 0 {
				t.Errorf("the request attempted a replacement: records=%v, due=%t, runtime err=%v, store err=%v", standing, rt.due, rt.err, err)
			}
			rig.keptPodAndDisk()
		})
	}
}

func testScopedControllerPodUpdateCapacity(t *testing.T, posted bool) {
	t.Helper()
	const selected, waiting = fleetIssueA, fleetIssueB
	const role = claim.RoleArchitect
	rig := newScopedRoundFleet(t, func(a *fleetIssue) {
		a.roles = []claim.Role{claim.RoleArchitect, claim.RoleImplementer}
		a.unregistered = []claim.Role{claim.RoleImplementer}
	})
	token := rig.token(selected, role)
	loc := *rig.claimOf(selected, role).Locator
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, selected, rig.uid)})
	entered, release := make(chan struct{}), make(chan struct{})
	releaseMachine := sync.OnceFunc(func() { close(release) })
	defer releaseMachine()
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		close(entered)
		<-release
	})
	machine := rig.machineOf(selected, role)
	resumed := make(chan error, 1)
	go func() {
		resumed <- machine.Handle(rig.ctx, supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, Detail: "the process ended"},
		})
	}()
	testwait.ReceiveWithin(t, 10*time.Second, "the selected role's held Resume", "the controller's round must have no claim yet able to record it", entered)

	actual := scopedRoundDiskRuntime(t, rig.sup.store, rig.cluster, "2Gi")
	reader := &scopedRoundReplacementRuntime{Runtime: rig.rt, issue: selected, target: token, actual: actual}
	if posted {
		reader.actual = scopedRoundDiskRuntime(t, rig.sup.store, rig.cluster, "1Gi")
	}
	rig.s.runtime = reader
	response, asked, err := rig.s.postRequestedPodUpdate(rig.ctx, selected)
	opened, inFlight := charged(rig.s)
	if posted {
		if err != nil || !response.Opened || response.Round != rig.round(selected) || len(asked) == 0 ||
			inFlight[selected].round != response.Round {
			t.Fatalf("controller did not post and charge its request with compatible storage: %+v, in flight=%v, err=%v", response, inFlight, err)
		}
		reader.actual = actual
	} else {
		var refusal *api.PodUpdateRefused
		if !errors.As(err, &refusal) || refusal.Refusal != api.PodUpdateDiskIncompatible ||
			response != (api.PodUpdateResponse{}) || len(asked) != 0 || len(inFlight) != 0 || !opened.IsZero() {
			t.Errorf("incompatible request must refuse before posting and charging: %+v, asked=%v, in flight=%v, err=%v",
				response, asked, inFlight, err)
		}
	}
	for holder, got := range rig.storedRound(selected) {
		if got != "" {
			t.Fatalf("the selected issue's %s recorded %q before the held Resume returned", holder, got)
		}
	}
	rig.tick()
	rig.drain(waiting)
	if got := rig.storedRound(waiting)[role]; got != rig.round(waiting) {
		_, pending := charged(rig.s)
		t.Errorf("the incompatible controller opening blocked the sibling, sibling round=%q charged=%v", got, pending)
	}
	if _, pending := charged(rig.s); pending[selected].round != "" {
		t.Errorf("the incompatible request's charge remains after the sweep: %v", pending)
	}
	releaseMachine()
	if err := testwait.ReceiveWithin(t, 10*time.Second, "the held Resume to return", "the durable assertions follow the machine's write attempt", resumed); err != nil {
		t.Logf("the held Resume returned %v before the independent store read", err)
	}
	rig.drain(selected)
	if posted {
		rig.tick()
		rig.drain(selected)
	}
	for holder, got := range rig.storedRound(selected) {
		if got != "" {
			t.Errorf("the selected issue's %s still records the incompatible round %q", holder, got)
		}
	}
	if !posted {
		fresh, err := testpg.OpenStore(t.Context(), rig.pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		defer fresh.Close()
		waitingToken := rig.token(waiting, role)
		testwait.Eventually(t, "a fresh database connection to read the sibling's posted round and the selected issue without a round", func() bool {
			a, foundA, errA := fresh.ReadClaim(t.Context(), token)
			b, foundB, errB := fresh.ReadClaim(t.Context(), waitingToken)
			return errA == nil && foundA && a.UpdateRound == "" && a.UpdateOpenedAt == nil &&
				errB == nil && foundB && b.UpdateRound == rig.round(waiting) && b.UpdateOpenedAt != nil
		})
		if _, pending := charged(rig.s); pending[selected].round != "" {
			t.Errorf("the refused request left a pending opening after the durable claim reads: %v", pending)
		}
	}
	rig.keptPodAndDisk()
}

type scopedRoundReplacementRuntime struct {
	*fake.Runtime
	issue  string
	target claim.Token
	actual *sandbox.Runtime
	cached *sandbox.Runtime
	err    error
	due    bool
}

func (r *scopedRoundReplacementRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Claim != r.target {
		return r.Runtime.ReplacePod(ctx, k, due)
	}
	loc := *k.Locator
	sandboxLoc := *loc.Sandbox
	sandboxLoc.Name = sandbox.SandboxName(k.Claim)
	loc.Sandbox = &sandboxLoc
	k.Locator = &loc
	r.cached = nil
	r.err = r.actual.ReplacePod(ctx, k, func(ctx context.Context) error {
		r.due = true
		return due(ctx)
	})
	return r.err
}

func (r *scopedRoundReplacementRuntime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if issue == r.issue {
		return r.actual.ReadAct(ctx, issue, act, decide)
	}
	return r.Runtime.ReadAct(ctx, issue, act, decide)
}

func (r *scopedRoundReplacementRuntime) IssuePod(issue string) (string, bool) {
	if issue == r.issue {
		return r.actual.IssuePod(issue)
	}
	return r.Runtime.IssuePod(issue)
}

func (r *scopedRoundReplacementRuntime) IssuePodProcess(issue, uid string) runtime.IssuePodProcessState {
	if issue == r.issue {
		return r.actual.IssuePodProcess(issue, uid)
	}
	return readAdmissionRoundPod(r.Runtime, issue, uid)
}

func (r *scopedRoundReplacementRuntime) IssueVolumeRecovery(issue string, since time.Time) runtime.IssueVolumeRecovery {
	if issue == r.issue {
		if r.cached != nil {
			return r.cached.IssueVolumeRecovery(issue, since)
		}
		return r.actual.IssueVolumeRecovery(issue, since)
	}
	return runtime.IssueVolumeRecovery{Kept: r.Runtime.IssueKeepsVolume(issue, since)}
}

func TestScopedPodUpdateReplaysARecordedReplacementWithATruthfulVolumeReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size string
		gone bool
	}{
		{name: "compatible", size: "1Gi"},
		{name: "destroyed", size: "2Gi", gone: true},
		{name: "blocked", size: "2Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := readyWorker(claim.RoleArchitect)
			role.state, role.inPod = supervise.StateLaunching, false
			role.round, role.reasons = podUpdateRound, podUpdateDrift
			rig := newPodUpdateRig(t, role)
			claims := rig.snapshot()
			opened := roundOpenedAt(claims, podUpdateRound)
			if opened == nil {
				t.Fatal("fixture needs a persisted update round")
			}
			name := sandbox.SandboxName(rig.tokens[role.role])
			object := scopedRoundSandbox(name, podUpdateIssue, opened.Add(-time.Minute))
			cluster := newIssueSandboxAPI(object)
			if tc.gone {
				cluster.deleteEverySandbox()
			}
			disk := cluster.diskID(name)
			actual := scopedRoundDiskRuntime(t, rig.st, cluster, tc.size)
			rig.s.runtime = actual
			recovery := actual.IssueVolumeRecovery(podUpdateIssue, *opened)
			if recovery.Kept == tc.gone || (recovery.BlockedBy != "") != (tc.name == "blocked") {
				t.Fatalf("runtime must read the fixture's actual volume outcome: %+v", recovery)
			}
			if _, ok := rig.s.recordRoundReplacement(rig.ctx, podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: podUpdateDrift, by: viaIssue, openedAt: opened}); !ok {
				t.Fatal("record the replacement")
			}
			if before := rig.replacementRecords(); before != 1 {
				t.Fatalf("the replay must start with one persisted replacement, got %d", before)
			}
			if _, err := rig.s.finishReplacements(rig.ctx, claims); err != nil {
				t.Fatal(err)
			}
			if after := rig.replacementRecords(); after != 0 {
				t.Fatalf("the replay left %d replacement records", after)
			}
			line := scopedReplacementOutcome(t, rig)
			if line["round"] != podUpdateRound {
				t.Fatalf("the replay did not report its recorded round: %+v", line)
			}
			want := map[string]string{"compatible": "kept", "destroyed": "gone", "blocked": "blocked"}[tc.name]
			if line["diskRecovery"] != want || (line["keptVolume"] == true) != !tc.gone {
				t.Errorf("recorded replacement recovery = %+v, want %s", line, want)
			}
			if tc.name == "blocked" && !strings.Contains(fmt.Sprint(line["recoveryBlocked"]), "size") {
				t.Errorf("blocked replacement did not identify the incompatible size: %+v", line)
			}
			if cluster.disk(name) == tc.gone || cluster.diskID(name) != disk || cluster.pod(name) {
				t.Fatal("the replay changed the disk or made a pod")
			}
			cluster.requireServed(t)
		})
	}
}

func TestScopedPodUpdateReplaysAfterTheClaimClearsItsOpeningTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		newer  bool
		legacy bool
	}{
		{name: "original blocked disk with persisted cutoff"},
		{name: "newer disk fails the persisted cutoff", newer: true},
		{name: "legacy record cannot identify the original disk", legacy: true},
		{name: "legacy record cannot attribute the newer disk", newer: true, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := readyWorker(claim.RoleArchitect)
			role.state, role.inPod = supervise.StateLaunching, false
			role.round, role.reasons = podUpdateRound, podUpdateDrift
			rig := newPodUpdateRig(t, role)
			claims := rig.snapshot()
			opened := roundOpenedAt(claims, podUpdateRound)
			if opened == nil {
				t.Fatal("fixture needs an opening time in the persisted claim")
			}
			name := sandbox.SandboxName(rig.tokens[role.role])
			object := scopedRoundSandbox(name, podUpdateIssue, opened.Add(-time.Minute))
			cluster := newIssueSandboxAPI(object)
			originalDisk := cluster.diskID(name)
			afterNewDisk := opened.Add(2 * time.Minute)
			replace := podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: roundBreakingDrift, by: viaIssue}
			if !tc.legacy {
				replace.openedAt = opened
			}
			recorded, ok := rig.s.recordRoundReplacement(rig.ctx, replace)
			var saved replacementRecord
			if !ok || json.Unmarshal(recorded.Record, &saved) != nil || recorded.PodUID != podUpdatePod {
				t.Fatal("fixture needs a replacement record for the exact old pod")
			}
			if tc.legacy && saved.OpenedAt != nil || !tc.legacy && (saved.OpenedAt == nil || !saved.OpenedAt.Equal(*opened)) {
				t.Fatalf("record stores opening time %v, legacy=%t, true opening time=%v", saved.OpenedAt, tc.legacy, opened)
			}
			if tc.newer {
				cluster.deleteEverySandbox()
				replacement := scopedRoundSandbox(name, podUpdateIssue, opened.Add(time.Minute))
				replacement["metadata"].(map[string]any)["uid"] = "sandbox-with-new-volume"
				cluster.mu.Lock()
				cluster.putLocked("sandboxes", name, replacement)
				cluster.newDiskLocked(name)
				cluster.mu.Unlock()
				if disk := cluster.diskID(name); disk == "" || disk == originalDisk {
					t.Fatal("fixture must hold a different disk for the same issue")
				}
			}
			actual := scopedRoundDiskRuntime(t, rig.st, cluster, "2Gi")
			rig.s.runtime = actual
			if byRead := actual.IssueVolumeRecovery(podUpdateIssue, afterNewDisk); !byRead.Kept || byRead.BlockedBy == "" {
				t.Fatalf("the later cutoff must see the current blocked disk in this fixture: %+v", byRead)
			}
			if byOpening := actual.IssueVolumeRecovery(podUpdateIssue, *opened); byOpening.Kept == tc.newer {
				t.Fatalf("the real opening time must distinguish old and new volume: %+v, newer=%t", byOpening, tc.newer)
			}

			rig.s.endPodUpdates(podUpdateIssue, claims, podUpdateRound)
			done := make(chan struct{})
			rig.sup.drained(rig.tokens[role.role], done)
			testwait.ReceiveWithin(t, 10*time.Second, "the stored claim to take the round end", "the replacement must outlive the claim's opening time", done)
			claims = rig.snapshot()
			if roundOpenedAt(claims, podUpdateRound) != nil || openPodRound(claims) != "" || rig.replacementRecords() != 1 {
				t.Fatal("fixture must hold the replacement after the claim's update round and opening time clear")
			}
			if _, err := rig.s.finishReplacements(rig.ctx, claims); err != nil {
				t.Fatal(err)
			}
			line := scopedReplacementOutcome(t, rig)
			if rig.replacementRecords() != 0 {
				t.Fatal("the confirmed replacement was not finished")
			}
			switch {
			case tc.legacy:
				if line["diskRecovery"] != "unknown" || line["keptVolume"] == true {
					t.Errorf("without the original opening time the disk outcome must be unknown: %+v", line)
				}
			case tc.newer:
				if line["diskRecovery"] != "gone" || line["keptVolume"] == true {
					t.Errorf("the replay must not attribute the newer disk to the original pod: %+v", line)
				}
			default:
				if line["diskRecovery"] != "blocked" || line["keptVolume"] != true || !strings.Contains(fmt.Sprint(line["recoveryBlocked"]), "size") {
					t.Errorf("the original disk must be reported as kept but blocked: %+v", line)
				}
			}
			cluster.requireServed(t)
		})
	}
}

func scopedRoundSandbox(name, issue string, created time.Time) map[string]any {
	object := keptIssueSandbox(name, "sandbox-with-retained-volume", issue, issue, "Running")
	object["metadata"].(map[string]any)["creationTimestamp"] = created.Format(time.RFC3339)
	templates := object["spec"].(map[string]any)["volumeClaimTemplates"].([]any)
	labels := templates[0].(map[string]any)["metadata"].(map[string]any)["labels"].(map[string]any)
	labels["legion.dev/scoped-issue-volume"] = "true"
	return object
}

func scopedRoundDiskRuntime(t *testing.T, st sandbox.Store, cluster *issueSandboxAPI, size string) *sandbox.Runtime {
	t.Helper()
	return scopedRoundDiskRuntimeAt(t, st, cluster.serve(t), size)
}

func scopedRoundDiskRuntimeAt(t *testing.T, st sandbox.Store, url, size string) *sandbox.Runtime {
	t.Helper()
	opts := issueSandboxOptions(t, st, quietLogger())
	opts.IssueVolume = resource.MustParse(size)
	opts.Sandbox = sandbox.SandboxConfig{
		Type: sandbox.SandboxMicroVM,
		MicroVM: &sandbox.MicroVM{
			ComputeClass: "example-microvm", StorageClass: "example-microvm-rwo",
			RuntimeClass: "microvm", DefaultMemory: 256,
		},
	}
	rt, err := sandbox.New(t.Context(), sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestScopedUnavailableRoundReportsStorageAndOriginalCheckoutBeforeSettling(t *testing.T) {
	t.Parallel()
	const role = claim.RoleArchitect
	for _, tc := range []struct {
		name       string
		terminates bool
		request    bool
		selection  bool
		refuseOnce bool
		unread     bool
	}{
		{name: "storage sweep failed original retries enqueue", refuseOnce: true},
		{name: "storage request terminating original", terminates: true, request: true},
		{name: "storage sweep unread original stays open", unread: true},
		{name: "selection sweep failed original", selection: true},
		{name: "selection request terminating original", selection: true, terminates: true, request: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unanswered := readyWorker(role)
			unanswered.round, unanswered.reasons, unanswered.repository = podUpdateRound, podUpdateDrift, podUpdateRepo
			// In the unread case the machine takes no round post until the sweep has decided, so no
			// decision of the machine's own holds the pod: the sweep's own reading must keep it.
			held := newHeldRoundPost(mustClaimToken(t, podUpdateIssue, role))
			var opts podUpdateRigOptions
			if tc.unread {
				opts.beforeDecision = held.before
			}
			rig := newPodUpdateRigWith(t, opts, unanswered).restart()
			t.Cleanup(held.let)
			token := rig.tokens[role]
			keepPodUpdateCodexAdmission(t, rig.s, podUpdateIssue)
			setPodUpdateCodexIssues(t, rig.s, podUpdateIssue)
			if tc.selection {
				setPodUpdateCodexIssues(t, rig.s)
			}
			rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
			before, found, err := rig.st.ReadClaim(rig.ctx, token)
			if err != nil || !found || before.UpdateOpenedAt == nil || before.UpdateSignalledAt != nil || before.UpdateRound != podUpdateRound || before.UpdateRepository.StringOrEmpty() != podUpdateRepo {
				t.Fatalf("fixture needs an unanswered round recording repository %s, found=%t round=%q repository=%s err=%v", podUpdateRepo, found, before.UpdateRound, before.UpdateRepository, err)
			}
			name := sandbox.SandboxName(token)
			object := scopedRoundSandbox(name, podUpdateIssue, before.UpdateOpenedAt.Add(-time.Minute))
			cluster := scopedReviewPodAPI(t, object, podUpdatePod, podUpdateRepo)
			cluster.mu.Lock()
			original := kubeClone(cluster.objects["pods"][name])
			if tc.terminates {
				meta := original["metadata"].(map[string]any)
				meta["deletionTimestamp"] = meta["creationTimestamp"]
				meta["finalizers"] = []any{"example.com/hold-terminating-pod"}
			} else {
				original["status"].(map[string]any)["phase"] = "Failed"
			}
			cluster.putLocked("pods", name, original)
			cluster.mu.Unlock()
			disk := cluster.diskID(name)
			size := "2Gi"
			if tc.selection {
				size = "1Gi"
			}
			actual := scopedRoundDiskRuntime(t, rig.st, cluster, size)
			rt := &scopedRoundReplacementRuntime{Runtime: rig.rt, issue: podUpdateIssue, target: token, actual: actual}
			rig.s.runtime = rt
			if tc.unread {
				rig.s.runtime = &unreadScopedReviewPodRuntime{rt}
			}
			if uid, read := actual.IssuePod(podUpdateIssue); !read || uid != podUpdatePod || actual.IssuePodProcess(podUpdateIssue, uid) != runtime.IssuePodProcessUnavailable {
				t.Fatalf("fixture needs the exact original API Pod to be present but unavailable: UID=%q read=%t", uid, read)
			}
			volume := actual.IssueVolumeRecovery(podUpdateIssue, *before.UpdateOpenedAt)
			if !volume.Kept || (volume.BlockedBy != "") == tc.selection {
				t.Fatalf("fixture volume recovery does not match its conflict: %+v", volume)
			}
			if tc.refuseOnce {
				if _, err := rig.pool.Exec(rig.ctx, `
					create sequence scoped_recovery_report_attempt;
					create function refuse_first_scoped_recovery_report() returns trigger language plpgsql as $$
					begin
						if nextval('scoped_recovery_report_attempt') = 1 then
							raise exception 'test refuses the first scoped recovery report';
						end if;
						return new;
					end $$;
					create trigger refuse_first_scoped_recovery_report before insert on outbox for each row
						when (new.issue = '`+podUpdateIssue+`' and new.kind = '`+string(record.OutboxKindDispatchMessage)+`')
						execute function refuse_first_scoped_recovery_report();
				`); err != nil {
					t.Fatal(err)
				}
			}
			if tc.request {
				wantCode := "POD_UPDATE_DISK_INCOMPATIBLE"
				if tc.selection {
					wantCode = "POD_UPDATE_ADMISSION_CONFLICT"
				}
				newPodUpdateRoute(t, rig.s, rig.sup, rig.log).refused(podUpdateIssue, http.StatusConflict, wantCode)
				rig.settleAll()
			} else if tc.unread {
				rig.tick()
				held.let()
				rig.awaitPostedOf(token, "the machine of "+string(token))
			} else {
				rig.sweepsSettled(1)
			}
			if tc.refuseOnce || tc.unread {
				held, found, err := rig.st.ReadClaim(rig.ctx, token)
				if err != nil || !found || held.UpdateRound != before.UpdateRound || held.UpdateOpenedAt == nil || !held.UpdateOpenedAt.Equal(*before.UpdateOpenedAt) ||
					held.UpdateRepository != before.UpdateRepository || held.UpdateSignalledAt != nil || len(rig.messages()) != 0 {
					t.Errorf("an unread pod or refused enqueue must preserve the original round and its repository/opening, got round=%q repository=%s opened=%v messages=%q found=%t err=%v",
						held.UpdateRound, held.UpdateRepository, held.UpdateOpenedAt, rig.messages(), found, err)
				}
			}
			if tc.refuseOnce {
				var attempts int64
				var called bool
				if err := rig.pool.QueryRow(rig.ctx, `select last_value, is_called from scoped_recovery_report_attempt`).Scan(&attempts, &called); err != nil || !called || attempts != 1 {
					t.Errorf("the first sweep must reach the actual refused enqueue: attempts=%d called=%t err=%v", attempts, called, err)
				}
				rig.sweepsSettled(1)
				if err := rig.pool.QueryRow(rig.ctx, `select last_value from scoped_recovery_report_attempt`).Scan(&attempts); err != nil || attempts != 2 {
					t.Errorf("the next sweep must retry the report exactly once: attempts=%d err=%v", attempts, err)
				}
			}
			if !tc.unread {
				rig.sweepsSettled(1)
				messages := rig.messages()
				if len(messages) != 1 {
					t.Errorf("want one durable report before ending the unavailable round, got %q", messages)
				} else {
					assertScopedOriginalCheckoutFacts(t, messages[0])
					assertNoticeFacts(t, messages[0], "unavailable", before.UpdateRound, string(token), podUpdateOldWorkspace)
					if !tc.selection {
						assertNoticeFacts(t, messages[0], volume.BlockedBy)
					}
				}
				if got := rig.storedRound(role); got != "" {
					t.Errorf("the reported round is still open: %q", got)
				}
			}
			seen, found := cluster.controllerSandboxPodOf(name)
			if !found || seen.uid != podUpdatePod || cluster.diskID(name) != disk || rt.due || rt.err != nil || len(rig.replacements()) != 0 || rig.replacementRecords() != 0 {
				t.Fatalf("the recovery reconciliation affected the original pod or disk, or attempted a replacement: pod found=%t uid=%q (want %q), disk %q (want %q), replacement due=%t error=%v, fake replacements=%d, replacement records=%d",
					found, seen.uid, podUpdatePod, cluster.diskID(name), disk, rt.due, rt.err, len(rig.replacements()), rig.replacementRecords())
			}
			cluster.requireServed(t)
		})
	}
}

func TestScopedBlockedReplacementReplayNamesTheOriginalCheckoutAfterRepositoryCorrection(t *testing.T) {
	t.Parallel()
	const role = claim.RoleArchitect
	member := readyWorker(role)
	member.state, member.inPod = supervise.StateLaunching, false
	member.round, member.reasons, member.repository = podUpdateRound, podUpdateDrift, podUpdateRepo
	rig := newPodUpdateRig(t, member)
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	claims := rig.snapshot()
	opened := roundOpenedAt(claims, podUpdateRound)
	if opened == nil {
		t.Fatal("fixture needs the original round cutoff")
	}
	name := sandbox.SandboxName(rig.tokens[role])
	cluster := newIssueSandboxAPI(scopedRoundSandbox(name, podUpdateIssue, opened.Add(-time.Minute)))
	disk := cluster.diskID(name)
	actual := scopedRoundDiskRuntime(t, rig.st, cluster, "2Gi")
	volume := actual.IssueVolumeRecovery(podUpdateIssue, *opened)
	if disk == "" || !volume.Kept || volume.BlockedBy == "" {
		t.Fatalf("fixture needs an original retained disk that blocks recovery: disk=%q recovery=%+v", disk, volume)
	}
	rig.s.runtime = actual
	if _, ok := rig.s.recordRoundReplacement(rig.ctx, podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: roundBreakingDrift,
		by: viaIssue, openedAt: opened, repository: ghrepo.MustParse(podUpdateRepo)}); !ok {
		t.Fatal("record the actual replacement")
	}
	if _, err := rig.s.finishReplacements(rig.ctx, claims); err != nil {
		t.Fatal(err)
	}
	line := scopedReplacementOutcome(t, rig)
	if rig.replacementRecords() != 0 || line["repository"] != podUpdateRepo || line["diskRecovery"] != "blocked" {
		t.Fatalf("the replacement replay did not report the blocked original checkout: %+v", line)
	}
	assertScopedOriginalCheckoutFacts(t, fmt.Sprint(line["recoveryGuidance"]))
	if line["pod"] != podUpdatePod || line["round"] != podUpdateRound || line["recoveryBlocked"] != volume.BlockedBy {
		t.Errorf("replay found the wrong pod, round or block: %+v, want %s, %s and %q", line, podUpdatePod, podUpdateRound, volume.BlockedBy)
	}
	if _, reported := line["workspaceReadError"]; reported {
		t.Errorf("the replay reported a workspace read it did not need: %+v", line)
	}
	if got := cluster.diskID(name); got != disk || len(rig.replacements()) != 0 {
		t.Fatalf("blocked replay changed the disk or attempted replacement: disk=%q, want %q, calls=%+v", got, disk, rig.replacements())
	}
	cluster.requireServed(t)
}

func scopedReplacementOutcome(t *testing.T, rig *podUpdateRig) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, message := range []string{podUpdateReplacedLine, "supervise: the record of this update round's replacement is finished, and the round was over already"} {
		found = append(found, loggedLines(t, rig.logs.String(), message)...)
	}
	if len(found) != 1 {
		t.Fatalf("want one replacement outcome, got %+v", found)
	}
	return found[0]
}

func assertScopedOriginalCheckoutFacts(t *testing.T, message string) {
	t.Helper()
	assertNoticeFacts(t, message, "`"+podUpdateRepo+"`", podUpdateOldWorkspace, "When you can access the retained volume",
		"read that work at `"+podUpdateOldWorkspace+"`", "separate checkout and a new recovery branch",
		"repository, full ref and exact commit", "assigned branch from the repository `"+podUpdateRepo+"`",
		"Fetch any recovery ref separately", "`"+podUpdateCorrectedRepo+"`")
	for _, falsePromise := range []string{"The daemon starts each role again", "The next pod of this issue mounts the volume"} {
		if strings.Contains(message, falsePromise) {
			t.Errorf("the blocked recovery report promises %q: %s", falsePromise, message)
		}
	}
}
