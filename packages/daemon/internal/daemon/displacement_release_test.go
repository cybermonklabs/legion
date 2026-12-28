package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestAReleaseThatLeavesASandboxOverAnActItCannotSettleKeepsTheActsItLeftInItsStoredResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   runtime.ActState
		left    []string
		deleted bool
	}{
		{name: "an act the runtime cannot settle", state: runtime.ActUncertain, left: []string{"op-standing", "op-made"}},
		{name: "an act on a suspended Sandbox", state: runtime.ActSuspended, left: []string{"op-standing", "op-made"}},
		{name: "every act settled", state: runtime.ActNotMade, deleted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateReady,
				Locator: workingPane(token), ActivityAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			standing := store.PodReplacement{Operation: "op-standing", Issue: "LEGION-208", PodUID: "uid-208", Act: runtime.VolumeAct("uid-sandbox-208")}
			made := store.PodReplacement{Operation: "op-made", Issue: "LEGION-208", PodUID: "uid-208", Act: runtime.VolumeAct("uid-made-208")}
			elsewhere := store.PodReplacement{Operation: "op-elsewhere", Issue: "LEGION-209", PodUID: "uid-209", Act: runtime.VolumeAct("uid-sandbox-209")}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
				stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
					Session: "ses_implementer", State: supervise.StateReady}},
				replacements: []store.PodReplacement{standing, made, elsewhere}}
			pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
				Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}},
				acts: map[runtime.RecordedAct]runtime.ActState{standing.Act: tc.state, made.Act: runtime.ActMade, elsewhere.Act: runtime.ActUncertain}}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if _, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, false); err != nil || !started {
				t.Fatalf("Start = started %v, %v; want the release started", started, err)
			}
			var raw json.RawMessage
			select {
			case raw = <-records.finished:
			case <-time.After(time.Minute):
				t.Fatal("the release did not record its finish")
			}
			var stored struct {
				LeftOver []string `json:"leftOver"`
			}
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			view, err := api.ProjectReleaseResponseOf(store.ProjectRelease{ID: 1, Result: raw})
			if err != nil {
				t.Fatal(err)
			}
			line := releaseLine(t, view, "legion-legion-legion-208")
			if line.Deleted() != tc.deleted {
				t.Fatalf("the pod's line is %s, want it deleted %t", lineJSON(line), tc.deleted)
			}
			if !slices.Equal(stored.LeftOver, tc.left) {
				t.Fatalf("the release's stored result keeps the acts %v as the acts it left the Sandbox over, want %v", stored.LeftOver, tc.left)
			}
			shown, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(shown), "leftOver") {
				t.Fatalf("the operator's view of the release shows the acts it left: %s", shown)
			}
		})
	}
}

func (r *podUpdateRig) releasedOver(ops ...string) {
	r.t.Helper()
	release, _, err := r.st.StartProjectRelease(r.ctx, "LEGION", r.clock.Now, time.Hour)
	if err != nil {
		r.t.Fatalf("record the project release: %v", err)
	}
	result, err := json.Marshal(map[string]any{"sandboxes": []any{}, "claims": []any{}, "leftOver": ops})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.FinishProjectRelease(r.ctx, release.ID, result, r.clock.Now()); err != nil {
		r.t.Fatalf("finish the project release: %v", err)
	}
}

func (r *podUpdateRig) releasedOverAll() {
	r.t.Helper()
	release, _, err := r.st.StartProjectRelease(r.ctx, "LEGION", r.clock.Now, time.Hour)
	if err != nil {
		r.t.Fatalf("record the project release: %v", err)
	}
	result, err := json.Marshal(map[string]any{"sandboxes": []any{}, "claims": []any{}, "leftOverAll": true})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.FinishProjectRelease(r.ctx, release.ID, result, r.clock.Now()); err != nil {
		r.t.Fatalf("finish the project release: %v", err)
	}
}

func TestAStartAfterAReleaseLeftItsSandboxOverItsOwnActWaitsUntilTheActSettles(t *testing.T) {
	t.Parallel()
	this := supervise.StartWork{Generation: 7, PlanTask: "the-task-of-this-start"}
	identity := runtime.StartIdentity{Generation: 7, PlanTask: "the-task-of-this-start"}
	for _, tc := range []struct {
		name     string
		start    supervise.StartWork
		recorded *runtime.StartIdentity
		bare     bool
		released bool
		unread   bool
		holds    bool
	}{
		{name: "the same start over the act its stopped try recorded, which the release left the Sandbox over",
			start: this, recorded: &identity, released: true, holds: true},
		{name: "the same start over the act its stopped try recorded, where the release could not read the records of the issue it left",
			start: this, recorded: &identity, unread: true, holds: true},
		{name: "a launch with no stored start over the act of its stopped try, which had no Locator, left by the release",
			released: true, holds: true},
		{name: "the same start over a record of the claim with no start and no generation", start: this, bare: true, holds: true},
		{name: "a launch with no stored start over a record of the claim with no start and no generation", bare: true, holds: true},
		{name: "control: the same start over its own act with no release that left the Sandbox over it", start: this, recorded: &identity},
		{name: "control: a launch with no stored start over its stopped try's act with no release that left the Sandbox over it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
			token := rig.tokens[claim.RoleImplementer]
			var op string
			if tc.bare {
				op = rig.recordRaw(podUpdateIssue, `{"claim":"`+string(token)+`","why":"the driver's forced replacement","at":"2026-10-29T09:00:00Z"}`,
					runtime.VolumeAct("uid-sandbox"))
			} else {
				op = rig.recordStartAct(podUpdateIssue, token, rig.claimOf(claim.RoleImplementer).Generation, tc.recorded, runtime.VolumeAct("uid-sandbox"))
			}
			if tc.released {
				rig.releasedOver(op)
			}
			if tc.unread {
				rig.releasedOverAll()
			}
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
			m := rig.heldMachine(claim.RoleImplementer)
			err := m.Handle(rig.ctx, supervise.RequestSpawn{Claim: token, Start: tc.start})
			testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start answered %v, want it made or held as a wait", err)
			}
			calls := append(rig.rt.CallsOf("Spawn"), rig.rt.CallsOf("Resume")...)
			if want := tc.start.Generation != 0; len(calls) == 0 || (calls[0].Spec.Start == identity) != want {
				t.Fatalf("the start launched %+v, want it to carry the start %+v: %t", calls, identity, want)
			}
			if !tc.holds {
				launch.want(t, "over its own act", 1, 1)
				return
			}
			launch.want(t, "over the act", 1, 0)
			if err := launch.lastAnswer(); !displacementWaits(err) {
				t.Fatalf("the daemon answered %v, want a wait", err)
			}
			rig.wantPending(claim.RoleImplementer, "over the act")
			if !rig.actStands(op) {
				t.Fatal("the act's record is gone, want it kept while the act cannot be settled")
			}
			launch.set(func(l *displacementLaunch) { l.state = runtime.ActNotMade })
			rig.retry(claim.RoleImplementer)
			launch.want(t, "once the act settled", 2, 1)
		})
	}
}

func releaseOverStanding(t *testing.T, edit func(*releaseRecord, *releasePods), configure ...func(*projectReleaser)) ([]string, bool) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateReady,
		Locator: workingPane(token), ActivityAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	standing := store.PodReplacement{Operation: "op-standing", Issue: "LEGION-208", PodUID: "uid-208", Act: runtime.VolumeAct("uid-sandbox-208")}
	made := store.PodReplacement{Operation: "op-made", Issue: "LEGION-208", PodUID: "uid-208", Act: runtime.VolumeAct("uid-made-208")}
	elsewhere := store.PodReplacement{Operation: "op-elsewhere", Issue: "LEGION-209", PodUID: "uid-209", Act: runtime.VolumeAct("uid-sandbox-209")}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
			Session: "ses_implementer", State: supervise.StateReady}},
		replacements: []store.PodReplacement{standing, made, elsewhere}}
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
		Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}},
		acts: map[runtime.RecordedAct]runtime.ActState{standing.Act: runtime.ActMade, made.Act: runtime.ActMade, elsewhere.Act: runtime.ActUncertain}}
	edit(records, pods)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := testReleaser(ctx, &projectRelease{}, records, sup, pods)
	for _, c := range configure {
		c(r)
	}
	if _, started, err := r.Start(ctx, time.Second, false); err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	var raw json.RawMessage
	select {
	case raw = <-records.finished:
	case <-time.After(time.Minute):
		t.Fatal("the release did not record its finish")
	}
	var stored struct {
		LeftOver    []string `json:"leftOver"`
		LeftOverAll bool     `json:"leftOverAll"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	return stored.LeftOver, stored.LeftOverAll
}

func TestEveryReleaseThatLeavesASandboxKeepsTheActsOfItsIssueInItsStoredResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		edit      func(*releaseRecord, *releasePods)
		configure []func(*projectReleaser)
		left      []string
		all       bool
	}{
		{name: "the records of the acts cannot be read", edit: func(records *releaseRecord, _ *releasePods) {
			records.replacementsErr = errors.New("the store refused the read of the records")
		}, all: true},
		{name: "the delete fails", edit: func(_ *releaseRecord, pods *releasePods) {
			pods.deleteErr = errors.New("the API server refused the delete")
		}, left: []string{"op-standing", "op-made"}},
		{name: "control: the release deletes the Sandbox", edit: func(*releaseRecord, *releasePods) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if left, all := releaseOverStanding(t, tc.edit, tc.configure...); !slices.Equal(left, tc.left) || all != tc.all {
				t.Fatalf("the release's stored result keeps the acts %v and every act %t as the acts it left the Sandbox over, want %v and %t", left, all, tc.left, tc.all)
			}
		})
	}
}

func TestANewerReleaseKeepsTheActsAnOlderReleaseLeftThatStillStand(t *testing.T) {
	t.Parallel()
	older := store.PodReplacement{Operation: "op-older", Issue: "LEGION-210", PodUID: "uid-210", Act: runtime.VolumeAct("uid-sandbox-210")}
	for _, tc := range []struct {
		name     string
		previous string
		left     []string
	}{
		{name: "the older release's list", previous: `{"sandboxes":[],"claims":[],"leftOver":["op-older","op-gone"]}`, left: []string{"op-older"}},
		{name: "the older release kept every act standing at its end", previous: `{"sandboxes":[],"claims":[],"leftOverAll":true}`,
			left: []string{"op-standing", "op-made", "op-elsewhere", "op-older"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			left, all := releaseOverStanding(t, func(records *releaseRecord, _ *releasePods) {
				records.previous = json.RawMessage(tc.previous)
				records.replacements = append(records.replacements, older)
			})
			if !slices.Equal(left, tc.left) || all {
				t.Fatalf("the newer release keeps the acts %v and every act %t as the acts a release left a Sandbox over, want %v and false: the older release's acts that still stand, by their operations, and none whose record is gone",
					left, all, tc.left)
			}
		})
	}
}

func TestATrysOwnTakeUnderAReleaseThatKeptEveryActIsReadAndTheStartGoesOnOnceTheActSettles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state runtime.ActState
		goes  bool
	}{
		{name: "the try's own act reads not made", state: runtime.ActNotMade, goes: true},
		{name: "the try's own act reads made", state: runtime.ActMade, goes: true},
		{name: "the try's own act cannot be settled", state: runtime.ActUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
			rig.releasedOverAll()
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
			launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
			launch.set(func(l *displacementLaunch) {
				l.takes = true
				l.state = tc.state
			})
			err := launch.ask(rig.ctx)
			launch.mu.Lock()
			read := slices.Clone(launch.read)
			launch.mu.Unlock()
			if len(read) != 1 {
				t.Fatalf("the daemon read the acts %v, want the try's own act read once: a release that kept every act leaves no record a start's own, this try's take among them", read)
			}
			if tc.goes && err != nil {
				t.Fatalf("the daemon answered %v over the try's own settled act, want the start let go: the release's flag costs a read, not the start", err)
			}
			if !tc.goes && !displacementWaits(err) {
				t.Fatalf("the daemon answered %v over the try's own act that cannot be settled, want a wait", err)
			}
		})
	}
}

type stoppedRelease struct {
	*releaseRecord
	replacementsRead func()
	claimRead        func(supervise.Claim)
	recorded         json.RawMessage
}

func (s *stoppedRelease) PodReplacements(ctx context.Context, project string) ([]store.PodReplacement, error) {
	if s.replacementsRead != nil {
		s.replacementsRead()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.releaseRecord.PodReplacements(ctx, project)
}

func (s *stoppedRelease) RecordProjectRelease(ctx context.Context, _ int64, result json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recorded = result
	return nil
}

func (s *stoppedRelease) storedResult() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recorded
}

func (s *stoppedRelease) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	c, ok, err := s.releaseRecord.ReadClaim(ctx, token)
	if s.claimRead != nil {
		s.claimRead(c)
	}
	return c, ok, err
}

func releaseTheDaemonStops(t *testing.T, op string, stops func(*stoppedRelease, func()), unread bool) *stoppedRelease {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateReady}); err != nil {
		t.Fatal(err)
	}
	left := store.PodReplacement{Operation: op, Issue: "LEGION-208", PodUID: "uid-208", Act: runtime.VolumeAct("uid-sandbox-208")}
	elsewhere := store.PodReplacement{Operation: "op-elsewhere", Issue: "LEGION-209", PodUID: "uid-209", Act: runtime.VolumeAct("uid-sandbox-209")}
	records := &stoppedRelease{releaseRecord: &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
			Session: "ses_implementer", State: supervise.StateReady}},
		replacements: []store.PodReplacement{left, elsewhere}}}
	if unread {
		records.replacementsErr = errors.New("the store refused the read of the records")
	}
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
		Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}},
		acts: map[runtime.RecordedAct]runtime.ActState{left.Act: runtime.ActMade, elsewhere.Act: runtime.ActUncertain}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stops(records, cancel)
	if _, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, false); err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	return records
}

func TestADaemonStopDuringAReleaseKeepsTheActsItLeftAndTheStoppedStartWaitsForItsAct(t *testing.T) {
	t.Parallel()
	this := supervise.StartWork{Generation: 7, PlanTask: "the-task-of-this-start"}
	identity := runtime.StartIdentity{Generation: 7, PlanTask: "the-task-of-this-start"}
	asTheClaimsStop := func(records *stoppedRelease, stop func()) {
		records.claimRead = func(c supervise.Claim) {
			if stopSettled(c) {
				stop()
			}
		}
	}
	for _, tc := range []struct {
		name   string
		stops  func(*stoppedRelease, func())
		unread bool
	}{
		{name: "the daemon stops as the release reads the records of the acts on the Sandbox it deletes",
			stops: func(records *stoppedRelease, stop func()) { records.replacementsRead = stop }},
		{name: "the daemon stops as the claims of the Sandbox are stored stopped", stops: asTheClaimsStop},
		{name: "the daemon stops as the claims of the Sandbox are stored stopped, where the records of the acts cannot be read",
			stops: asTheClaimsStop, unread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
			token := rig.tokens[claim.RoleImplementer]
			op := rig.recordStartAct(podUpdateIssue, token, rig.claimOf(claim.RoleImplementer).Generation, &identity, runtime.VolumeAct("uid-sandbox"))
			records := releaseTheDaemonStops(t, op, tc.stops, tc.unread)
			want := []string{op}
			if tc.unread {
				want = nil
			}
			var raw json.RawMessage
			var stored struct {
				LeftOver    []string `json:"leftOver"`
				LeftOverAll bool     `json:"leftOverAll"`
			}
			if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
				raw = records.storedResult()
				stored.LeftOver, stored.LeftOverAll = nil, false
				return len(raw) > 0 && json.Unmarshal(raw, &stored) == nil && slices.Equal(stored.LeftOver, want) && stored.LeftOverAll == tc.unread
			}) {
				t.Fatalf("the release the daemon stopped stores %s, want it to keep the acts %v and every act %t as the acts it left the Sandbox over",
					raw, want, tc.unread)
			}
			result, _, err := rig.st.StartProjectRelease(rig.ctx, "LEGION", rig.clock.Now, time.Hour)
			if err != nil {
				t.Fatalf("record the project release: %v", err)
			}
			if err := rig.st.FinishProjectRelease(rig.ctx, result.ID, raw, rig.clock.Now()); err != nil {
				t.Fatalf("finish the project release with the result the stopped release stored: %v", err)
			}
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
			m := rig.heldMachine(claim.RoleImplementer)
			err = m.Handle(rig.ctx, supervise.RequestSpawn{Claim: token, Start: this})
			testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start answered %v, want it held as a wait", err)
			}
			launch.want(t, "over the act of its stopped try, which the stopped release left the Sandbox over", 1, 0)
			if err := launch.lastAnswer(); !displacementWaits(err) {
				t.Fatalf("the daemon answered %v, want a wait", err)
			}
		})
	}
}

func TestALaunchOverASandboxWithNoOwnedPodGoesOverItsOwnTakeUnderAReleaseThatKeptEveryAct(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
	rig.releasedOverAll()
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
	launch.set(func(l *displacementLaunch) {
		l.takes = true
		l.readsRT = true
	})
	err := launch.ask(rig.ctx)
	launch.mu.Lock()
	read := slices.Clone(launch.read)
	launch.mu.Unlock()
	if err != nil || len(read) != 0 {
		t.Fatalf("the daemon answered %v and read the acts %v, want the launch let go with no read: its own take is an operation it wrote, which no release left, and the runtime cannot settle a volume act on a Sandbox with no owned pod",
			err, read)
	}
}

type continuedRelease struct {
	*releaseRecord
	active json.RawMessage
}

func (s *continuedRelease) StartProjectRelease(ctx context.Context, dispatchProject string, now func() time.Time, bound time.Duration) (store.ProjectRelease, []store.ProjectReleaseClaim, error) {
	release, _, err := s.releaseRecord.StartProjectRelease(ctx, dispatchProject, now, bound)
	if err != nil {
		return store.ProjectRelease{}, nil, err
	}
	release.Result = s.active
	return store.ProjectRelease{}, nil, &store.ProjectReleasingError{Release: release}
}

func TestAReleaseContinuedAfterARestartKeepsTheActsItStoredAndTheStoppedStartWaitsForItsAct(t *testing.T) {
	t.Parallel()
	this := supervise.StartWork{Generation: 7, PlanTask: "the-task-of-this-start"}
	identity := runtime.StartIdentity{Generation: 7, PlanTask: "the-task-of-this-start"}
	for _, tc := range []struct {
		name string
		all  bool
	}{
		{name: "the release stored the acts it left a Sandbox over"},
		{name: "the release stored that it kept every act standing", all: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
			token := rig.tokens[claim.RoleImplementer]
			op := rig.recordStartAct(podUpdateIssue, token, rig.claimOf(claim.RoleImplementer).Generation, &identity, runtime.VolumeAct("uid-sandbox"))
			want := []string{op}
			before := map[string]any{"sandboxes": []any{}, "claims": []any{}, "leftOver": want}
			if tc.all {
				want, before = nil, map[string]any{"sandboxes": []any{}, "claims": []any{}, "leftOverAll": true}
			}
			stored, err := json.Marshal(before)
			if err != nil {
				t.Fatal(err)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			records := &continuedRelease{releaseRecord: &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
				previous: stored, replacements: []store.PodReplacement{{Operation: op, Issue: podUpdateIssue, PodUID: "uid-208", Act: runtime.VolumeAct("uid-sandbox-208")}}},
				active: stored}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if _, started, err := testReleaser(ctx, &projectRelease{}, records, sup, &releasePods{}).Start(ctx, time.Second, false); err != nil || started {
				t.Fatalf("Start = started %v, %v; want the stored release continued", started, err)
			}
			var raw json.RawMessage
			select {
			case raw = <-records.finished:
			case <-time.After(time.Minute):
				t.Fatal("the continued release did not record its finish")
			}
			var kept struct {
				LeftOver    []string `json:"leftOver"`
				LeftOverAll bool     `json:"leftOverAll"`
			}
			if err := json.Unmarshal(raw, &kept); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(kept.LeftOver, want) || kept.LeftOverAll != tc.all {
				t.Fatalf("the release continued after a restart stores %s, want it to keep the acts %v and every act %t that it stored before the restart",
					raw, want, tc.all)
			}
			result, _, err := rig.st.StartProjectRelease(rig.ctx, "LEGION", rig.clock.Now, time.Hour)
			if err != nil {
				t.Fatalf("record the project release: %v", err)
			}
			if err := rig.st.FinishProjectRelease(rig.ctx, result.ID, raw, rig.clock.Now()); err != nil {
				t.Fatalf("finish the project release with the result the continued release stored: %v", err)
			}
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
			m := rig.heldMachine(claim.RoleImplementer)
			err = m.Handle(rig.ctx, supervise.RequestSpawn{Claim: token, Start: this})
			testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start answered %v, want it held as a wait", err)
			}
			launch.want(t, "over the act of its stopped try, which the continued release kept", 1, 0)
			if err := launch.lastAnswer(); !displacementWaits(err) {
				t.Fatalf("the daemon answered %v, want a wait", err)
			}
		})
	}
}
