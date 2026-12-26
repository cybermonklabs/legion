package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
				_, err := rig.records.MarkProcessed(ctx, tx, codexAdmissionSource(rig.s.cfg.Project), podUpdateIssue)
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
				if !strings.Contains(message, podUpdateKeptVolumeStays) {
					t.Errorf("compatible retained disk: want the existing reuse report, got %s", message)
				}
			case "destroyed":
				if !strings.Contains(message, podUpdateDiskLost) {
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
	go func() {
		_ = machine.Handle(rig.ctx, supervise.RuntimeObservation{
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
			rig.recordRoundOverAFailedRead()
			if before := rig.replacementRecords(); before != 1 {
				t.Fatalf("the replay must start with one persisted replacement, got %d", before)
			}
			if _, err := rig.s.finishReplacements(rig.ctx, claims); err != nil {
				t.Fatal(err)
			}
			if after := rig.replacementRecords(); after != 0 {
				t.Fatalf("the replay left %d replacement records", after)
			}
			told := rig.architectNotices(record.WorkspaceTakenNotice)
			if len(told) != 1 {
				t.Fatalf("want one notice from the replayed act, got %+v", told)
			}
			text := strings.ToLower(told[0].Reason)
			if !strings.Contains(text, strings.ToLower(podUpdateRound)) || !strings.Contains(text, strings.ToLower(errRoundRead.Error())) {
				t.Fatalf("the replay notice does not describe its recorded round and workspace read: %s", told[0].Reason)
			}
			switch tc.name {
			case "compatible":
				if !strings.Contains(text, "the volume is still there") || strings.Contains(text, "blocked") {
					t.Errorf("the compatible disk report should say the volume remains usable: %s", told[0].Reason)
				}
			case "destroyed":
				if !strings.Contains(text, "pod and its disk are gone") || !strings.Contains(text, "is lost") {
					t.Errorf("the destroyed disk report should say the disk and its work are gone: %s", told[0].Reason)
				}
			case "blocked":
				if !strings.Contains(text, "volume") || !strings.Contains(text, "blocked") || !strings.Contains(text, "size") ||
					strings.Contains(text, "is lost") || strings.Contains(text, "pod and its disk are gone") ||
					strings.Contains(text, "mounts the volume") {
					t.Errorf("the blocked report should identify the surviving disk and the reason it cannot be reused: %s", told[0].Reason)
				}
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
			readAt := opened.Add(2 * time.Minute)
			read := workspaceRead{round: podUpdateRound, by: viaIssue, err: errRoundRead, at: readAt}
			if !tc.legacy {
				read.openedAt = opened
			}
			recorded, ok := rig.s.recordRoundReplacement(rig.ctx, podUpdateIssue, podUpdateRound, podUpdatePod, roundBreakingDrift, read)
			var saved replacementRecord
			if !ok || json.Unmarshal(recorded.Record, &saved) != nil || !saved.At.Equal(readAt) {
				t.Fatal("fixture needs an exact old-pod replacement record with a pre-act workspace-read time")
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
			if byRead := actual.IssueVolumeRecovery(podUpdateIssue, readAt); !byRead.Kept || byRead.BlockedBy == "" {
				t.Fatalf("the pre-act read time must see the current blocked disk in this fixture: %+v", byRead)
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
			told := rig.architectNotices(record.WorkspaceTakenNotice)
			if len(told) != 1 || rig.replacementRecords() != 0 {
				t.Fatalf("the ActMade replay must finish and queue one notice, got %+v", told)
			}
			text := strings.ToLower(told[0].Reason)
			lost := strings.Contains(text, "is lost") || strings.Contains(text, "pod and its disk are gone")
			kept := strings.Contains(text, "the volume is still there") || strings.Contains(text, "is on that volume")
			switch {
			case tc.legacy:
				if kept || lost || !strings.Contains(text, "cannot determine whether its disk survived") {
					t.Errorf("the replay must report an unknown disk without the original opening time: %s", told[0].Reason)
				}
			case tc.newer:
				if kept || !lost {
					t.Errorf("the replay must not attribute the newer disk to the original pod: %s", told[0].Reason)
				}
			default:
				if !kept || lost || !strings.Contains(text, "blocked") || !strings.Contains(text, "size") {
					t.Errorf("the replay must report the original disk as kept but blocked: %s", told[0].Reason)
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
	opts := issueSandboxOptions(t, st, quietLogger())
	opts.IssueVolume = resource.MustParse(size)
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
	return rt
}
