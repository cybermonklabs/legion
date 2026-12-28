package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestBlockedIssuesAreNotStartedAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	baseURL, token := startScratchDispatchWithNATS(t, natsURL)

	cfg := workflowConfig(t, natsURL)
	cfg.Project = "B" + randomSuffix(t)[:9]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.AdmissionCap = 16
	cfg.ControllerWakeInterval = time.Hour
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.DispatchURL = baseURL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Blocked issues"}, nil)
	dispatchCall(t, baseURL, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]any{"repo": "acme/widgets"}, nil)

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = blockersGitHub(t)
	o.controllerFirstWake = time.Hour
	d := startDaemon(t, cfg, o)

	blocker := createBlockersIssue(t, baseURL, cfg.Project, "The blocker", "", nil)
	blocked := createBlockersIssue(t, baseURL, cfg.Project, "The blocked root", "", []string{blocker})
	free := createBlockersIssue(t, baseURL, cfg.Project, "The root behind it", "", nil)
	for _, key := range []string{blocker, blocked, free} {
		setDispatchStatus(t, baseURL, key, "todo")
	}

	state, body := settled(t, d, "admit the roots nothing blocks and take in the blocked root's todo", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, blocker) && slices.Contains(s.Admission.Active, free) &&
			(slices.Contains(s.Admission.Waiting, blocked) || slices.Contains(s.Admission.Active, blocked))
	})
	t.Logf("a blocked root passed over while a slot stood free:\n%s", body)
	if slices.Contains(state.Admission.Active, blocked) {
		t.Fatalf("Legion admitted %s although %s, the issue it waits on, is not done; active = %v\nstate %s",
			blocked, blocker, state.Admission.Active, body)
	}
	if !slices.Contains(state.Admission.Waiting, blocked) {
		t.Fatalf("Legion dropped %s out of the waiting line %v; a blocked root keeps its place\nstate %s",
			blocked, state.Admission.Waiting, body)
	}
	if waits, ok := blockedOn(state, blocked); !ok || !slices.Equal(waits, []string{blocker}) {
		t.Fatalf("the state's admission.blocked is %v; want %s named as waiting on %s\nstate %s",
			state.Admission.Blocked, blocked, blocker, body)
	}
	if len(state.Admission.Active) >= state.Admission.Cap {
		t.Fatalf("Legion took all %d slots with %v, so no slot stood free while %s was passed over\nstate %s",
			state.Admission.Cap, state.Admission.Active, blocked, body)
	}

	awaitDispatchStatus(t, baseURL, blocker, "in_progress")
	setDispatchStatus(t, baseURL, blocker, "backlog")
	state, body = settled(t, d, "release the slot of the blocker moved to backlog", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, blocker)
	})
	t.Logf("the blocker moved to backlog is not finished, so the root is still passed over:\n%s", body)
	if slices.Contains(state.Admission.Active, blocked) {
		t.Fatalf("Legion admitted %s when %s went to backlog; only done finishes a blocker\nstate %s", blocked, blocker, body)
	}
	if waits, ok := blockedOn(state, blocked); !ok || !slices.Equal(waits, []string{blocker}) {
		t.Fatalf("the state's admission.blocked is %v after %s went to backlog; want %s still waiting on it\nstate %s",
			state.Admission.Blocked, blocker, blocked, body)
	}

	setDispatchStatus(t, baseURL, blocker, "done")
	state, body = settled(t, d, "admit the blocked root once its blocker closed", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, blocked)
	})
	t.Logf("the blocker closed through Dispatch, so the root is admitted:\n%s", body)
	if waits, ok := blockedOn(state, blocked); ok {
		t.Fatalf("%s is admitted and the state still lists it blocked by %v\nstate %s", blocked, waits, body)
	}

	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", cfg.Project, err)
	}
	architect, err := claim.NewToken(project, free, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect claim token of %s: %v", free, err)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+free, func() bool {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
				return true
			}
		}
		return false
	})
	grant := architectGrants(t, d, lastLaunch(t, rt, architect), free)

	late := createBlockersIssue(t, baseURL, cfg.Project, "Prerequisite work in flight", "", nil)
	setDispatchStatus(t, baseURL, late, "todo")
	settled(t, d, "admit "+late+" into the slot left free", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, late)
	})
	awaitDispatchStatus(t, baseURL, late, "in_progress")
	awaitDispatchStatus(t, baseURL, free, "in_progress")
	pending := createUnhandedIssue(t, baseURL, cfg.Project, "Database index rollout")
	setDispatchStatus(t, baseURL, pending, "in_progress")
	var linked struct {
		BlockedBy []string `json:"blocked_by"`
		LastSeq   int64    `json:"last_seq"`
	}
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+free, map[string]any{"blocked_by": []string{pending}}, &linked)
	if !slices.Equal(linked.BlockedBy, []string{pending}) {
		t.Fatalf("Dispatch answered the link of %s to %s with blocked_by %v", free, pending, linked.BlockedBy)
	}
	raw, err := pgxpool.New(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
	var namedGateClosed []api.BlockedIssue
	judgeGateClosed := func(s api.State) {
		if _, ok := blockedOn(s, free); ok && namedGateClosed == nil {
			namedGateClosed = s.Admission.Blocked
		}
	}
	var mirrored []string
	var mirroredSeq int64
	settled(t, d, "consume the event of "+free+"'s link to "+pending, func(s api.State) bool {
		judgeGateClosed(s)
		if err := pool.QueryRow(t.Context(), `select blockers, dispatch_seq from dispatch_issues where key = $1`, free).
			Scan(&mirrored, &mirroredSeq); err != nil {
			t.Fatalf("read the daemon's mirror of %s: %v", free, err)
		}
		return mirroredSeq >= linked.LastSeq
	})
	state, body = settled(t, d, "answer its own state", func(api.State) bool { return true })
	judgeGateClosed(state)
	t.Logf("the daemon consumed the link of %s, in its slot, to %s, mirroring it at Dispatch's sequence %d as waiting on %v:\n%s",
		free, pending, mirroredSeq, mirrored, body)
	if !slices.Equal(mirrored, []string{pending}) {
		t.Fatalf("the daemon mirrors %s at Dispatch's sequence %d as waiting on %v; want %s, the link Dispatch made at sequence %d\nstate %s",
			free, mirroredSeq, mirrored, pending, linked.LastSeq, body)
	}
	if !slices.Contains(state.Admission.Active, free) || state.Issues[free].Phase != phase.Admitted {
		t.Fatalf("Legion shows %s at %s with active = %v once it consumed the link; want it in its slot at %s, its gate not yet "+
			"registered and its architect writing the design\nstate %s",
			free, state.Issues[free].Phase, state.Admission.Active, phase.Admitted, body)
	}
	if namedGateClosed != nil {
		t.Fatalf("Legion named %s in admission.blocked = %v while its design gate was closed; its architect holds that tree's "+
			"whole work, so the link holds nothing yet\nstate %s", free, namedGateClosed, body)
	}

	if status, answer := d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: free, ArtifactID: dispatchPrimaryArtifact(t, baseURL, free), Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect's design-gate registration on %s = %d; body %s", free, status, answer)
	}
	state, body = settled(t, d, "record the design gate of "+free+" open while it keeps its slot and waits", func(s api.State) bool {
		gate := s.Issues[free].DesignGate
		if gate == nil || gate.ApprovedVersion == nil {
			return false
		}
		_, named := blockedOn(s, free)
		return named && slices.Contains(s.Admission.Active, free)
	})
	t.Logf("the state once the design gate of %s, in its slot and linked to %s after its admission, opened:\n%s", free, pending, body)
	if got := state.Issues[free].Phase; got != phase.Admitted {
		t.Fatalf("Legion opened the design gate of %s and left it at %s; want it still at %s, waiting on %s with nothing of its "+
			"own first phase started\nstate %s", free, got, phase.Admitted, pending, body)
	}
	if !slices.Contains(state.Admission.Active, free) {
		t.Fatalf("Legion took %s out of active = %v once its gate opened; an issue admitted before it waited on another keeps its slot "+
			"through the wait (R58, record.MainRule.KeepsSlotIn)\nstate %s", free, state.Admission.Active, body)
	}
	if waits, ok := blockedOn(state, free); !ok || !slices.Equal(waits, []string{pending}) {
		t.Fatalf("the state's admission.blocked is %v once the gate of %s opened; want it named as waiting on %s\nstate %s",
			state.Admission.Blocked, free, pending, body)
	}

	setDispatchStatus(t, baseURL, pending, "done")
	state, body = settled(t, d, "give "+free+" its row back and start its planning once "+pending+" closed", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, free) && s.Issues[free].Phase == phase.Planning
	})
	t.Logf("the issue %s waited on closed through Dispatch, so it holds a row again and its planning started:\n%s", free, body)
	if waits, ok := blockedOn(state, free); ok {
		t.Fatalf("%s holds a row again and the state still lists it blocked by %v\nstate %s", free, waits, body)
	}

	child := createBlockersIssue(t, baseURL, cfg.Project, "The held child", free, []string{blocked})
	setDispatchStatus(t, baseURL, child, "todo")
	_, body = settled(t, d, "record the child "+child+" under "+free, func(s api.State) bool {
		recorded, ok := s.Issues[child]
		return ok && recorded.Phase == phase.Admitted
	})
	t.Logf("the child is recorded and held at %s before the release:\n%s", phase.Admitted, body)

	status, answer := d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: grant(), Issues: []string{child}}, false)
	if status != http.StatusOK {
		t.Fatalf("release_children of %s = %d; body %s", child, status, answer)
	}
	var released api.WaveReleaseResponse
	if err := json.Unmarshal(answer, &released); err != nil {
		t.Fatalf("decode the release of %s from %s: %v", child, answer, err)
	}
	want := api.WaveReleaseResponse{
		Released: []string{child}, Started: []string{},
		Held: []api.HeldChild{{Issue: child, BlockedBy: []string{blocked}}},
	}
	if !reflect.DeepEqual(released, want) {
		state, body = settled(t, d, "answer its own state", func(api.State) bool { return true })
		t.Fatalf("release_children answered %s; want %s held on %s and nothing started. The daemon's own state names that "+
			"same wait at the same moment, admission.blocked = %v\nstate %s", answer, child, blocked, state.Admission.Blocked, body)
	}

	stalled := createBlockersIssue(t, baseURL, cfg.Project, "Parked schema cleanup", free, []string{blocked})
	ready := createBlockersIssue(t, baseURL, cfg.Project, "Queued logging refactor", free, nil)
	for _, key := range []string{stalled, ready} {
		setDispatchStatus(t, baseURL, key, "backlog")
	}
	state, body = settled(t, d, "mirror "+stalled+" and "+ready+" in backlog", func(api.State) bool {
		for _, key := range []string{stalled, ready} {
			var status string
			if err := pool.QueryRow(t.Context(), `select status from dispatch_issues where key = $1`, key).Scan(&status); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return false
				}
				t.Fatalf("read the daemon's mirror of %s: %v", key, err)
			}
			if status != "backlog" {
				return false
			}
		}
		return true
	})
	for _, key := range []string{stalled, ready} {
		if recorded, ok := state.Issues[key]; ok {
			t.Fatalf("Legion keeps a record of %s at %s while Dispatch shows it in backlog; want none before its release\nstate %s",
				key, recorded.Phase, body)
		}
	}
	t.Logf("the daemon mirrors %s and %s in backlog and keeps no record of either before the release:\n%s", stalled, ready, body)

	ownWrites := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where source = 'api' and event_id like 'api:status/own-write:%'`).
			Scan(&count); err != nil {
			t.Fatalf("read the facts the API applied for its own status writes: %v", err)
		}
		return count
	}
	ownWritesBefore := ownWrites()
	status, answer = d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: grant(), Issues: []string{stalled, ready}}, false)
	appliedByRelease := ownWrites() - ownWritesBefore
	var recordedAtAnswer int
	if err := pool.QueryRow(t.Context(), `select count(*) from issues where key = any($1)`, []string{stalled, ready}).
		Scan(&recordedAtAnswer); err != nil {
		t.Fatalf("read the daemon's records of %s and %s as the release answered: %v", stalled, ready, err)
	}
	if status != http.StatusOK {
		t.Fatalf("release_children of %s and %s = %d; body %s", stalled, ready, status, answer)
	}
	if appliedByRelease != 2 || recordedAtAnswer != 2 {
		t.Fatalf("release_children of %s and %s out of backlog applied %d of its own todo writes and the daemon recorded %d of the two "+
			"as it answered; want both writes applied by the release itself and both children recorded, not left to their todo events "+
			"coming back through the Dispatch consumer", stalled, ready, appliedByRelease, recordedAtAnswer)
	}
	released = api.WaveReleaseResponse{}
	if err := json.Unmarshal(answer, &released); err != nil {
		t.Fatalf("decode the release of %s and %s from %s: %v", stalled, ready, answer, err)
	}
	t.Logf("release_children of %s and %s out of backlog answered %s", stalled, ready, answer)
	want = api.WaveReleaseResponse{
		Released: []string{stalled, ready}, Started: []string{},
		Held: []api.HeldChild{{Issue: stalled, BlockedBy: []string{blocked}}},
	}
	if slices.Equal(released.Started, []string{ready}) {
		want.Started = []string{ready}
	}
	if !reflect.DeepEqual(released, want) {
		t.Fatalf("release_children answered %s; want both released, %s held on %s, and at most %s started", answer, stalled, blocked, ready)
	}
	state, body = settled(t, d, "start the ready child after release and the rank read", func(s api.State) bool {
		return s.Issues[ready].Phase != "" && s.Issues[ready].Phase != phase.Admitted
	})
	t.Logf("the state once the release of %s and %s answered:\n%s", stalled, ready, body)
	if waits, ok := blockedOn(state, stalled); state.Issues[stalled].Phase != phase.Admitted || !ok || !slices.Equal(waits, []string{blocked}) {
		t.Fatalf("Legion took %s, answered held on %s, to %s with admission.blocked = %v; want it held at %s waiting on %s, "+
			"as the answer said\nstate %s", stalled, blocked, state.Issues[stalled].Phase, state.Admission.Blocked, phase.Admitted, blocked, body)
	}
	if got := state.Issues[ready].Phase; got != phase.Planning {
		t.Fatalf("the free child %s is at %s after its release; want its first phase, %s\nstate %s", ready, got, phase.Planning, body)
	}
	if waits, ok := blockedOn(state, ready); ok {
		t.Fatalf("%s started and the state lists it blocked by %v\nstate %s", ready, waits, body)
	}
	releasedRun := map[string]uint64{stalled: state.Issues[stalled].Generation, ready: state.Issues[ready].Generation}

	awaitDispatchStatus(t, baseURL, blocked, "in_progress")
	setDispatchStatus(t, baseURL, blocked, "done")
	state, body = settled(t, d, "start the held child once its blocker closed", func(s api.State) bool {
		recorded, ok := s.Issues[child]
		return ok && recorded.Phase != phase.Admitted
	})
	t.Logf("the released child started once its blocker closed:\n%s", body)
	if got := state.Issues[child].Phase; got != phase.Planning {
		t.Fatalf("the child %s left %s into %s; want its first phase, %s\nstate %s", child, phase.Admitted, got, phase.Planning, body)
	}
	notices := childStatusNotices(t, pool, child)
	t.Logf("the child-status notices the daemon queued on %s for its tree's architect: %q", child, notices)
	wantNotice := fmt.Sprintf("%s starts planning under %s: it no longer waits on %s: "+
		"each is done or has its required merges on the default branch", child, free, blocked) + childStartedOwnership
	if !slices.Equal(notices, []string{wantNotice}) {
		t.Fatalf("Legion started the held child %s once %s closed and queued its tree's architect the child-status notices %q; "+
			"want the one reading %q\nstate %s", child, blocked, notices, wantNotice, body)
	}

	state, body = settled(t, d, "start the held child "+stalled+" once its blocker closed", func(s api.State) bool {
		return s.Issues[stalled].Phase != phase.Admitted
	})
	if got := state.Issues[stalled].Phase; got != phase.Planning {
		t.Fatalf("the child %s left %s into %s once %s closed; want its first phase, %s\nstate %s",
			stalled, phase.Admitted, got, blocked, phase.Planning, body)
	}
	for key, run := range releasedRun {
		if got := state.Issues[key].Generation; got != run {
			t.Fatalf("the released child %s is in run %d once its todo event landed; want run %d, the one its release recorded\nstate %s",
				key, got, run, body)
		}
	}
	if got := state.Issues[ready].Phase; got != phase.Planning {
		t.Fatalf("the free child %s moved to %s once its todo event landed; want it still planning\nstate %s", ready, got, body)
	}
	for _, key := range []string{stalled, ready} {
		setDispatchStatus(t, baseURL, key, "done")
	}
	settled(t, d, "record "+stalled+" and "+ready+" done once a person closed them", func(s api.State) bool {
		return s.Issues[stalled].Phase == phase.Done && s.Issues[ready].Phase == phase.Done
	})

	returned := createBlockersIssue(t, baseURL, cfg.Project, "Taken off the board and back", "", []string{late})
	held := func(when string, state api.State, body string) {
		t.Helper()
		if slices.Contains(state.Admission.Active, returned) {
			t.Fatalf("Legion admitted %s %s, though %s, the issue it waits on, is not done and %s never held a slot or ran a "+
				"phase, which is all that would start it whatever its links say; active = %v\nstate %s",
				returned, when, late, returned, state.Admission.Active, body)
		}
		if !slices.Contains(state.Admission.Waiting, returned) {
			t.Fatalf("Legion left %s out of the waiting line %v %s; a blocked root keeps its place\nstate %s",
				returned, state.Admission.Waiting, when, body)
		}
		if waits, ok := blockedOn(state, returned); !ok || !slices.Equal(waits, []string{late}) {
			t.Fatalf("the state's admission.blocked is %v %s; want %s named as waiting on %s\nstate %s",
				state.Admission.Blocked, when, returned, late, body)
		}
		if len(state.Admission.Active) >= state.Admission.Cap {
			t.Fatalf("Legion took all %d slots with %v %s, so its blocker was not all that held %s\nstate %s",
				state.Admission.Cap, state.Admission.Active, when, returned, body)
		}
	}
	setDispatchStatus(t, baseURL, returned, "todo")
	state, body = settled(t, d, "take "+returned+" into its waiting line or a slot", func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, returned) || slices.Contains(s.Admission.Active, returned)
	})
	t.Logf("the state once %s, waiting on %s, was handed to Legion:\n%s", returned, late, body)
	held("when it was handed to Legion", state, body)

	setDispatchStatus(t, baseURL, returned, "backlog")
	state, body = settled(t, d, "take "+returned+" out of the waiting line once it went to backlog", func(s api.State) bool {
		return !slices.Contains(s.Admission.Waiting, returned)
	})
	t.Logf("the waiting root moved to backlog has left the line:\n%s", body)
	if slices.Contains(state.Admission.Active, returned) {
		t.Fatalf("Legion admitted %s when a person moved it to backlog; active = %v\nstate %s", returned, state.Admission.Active, body)
	}
	if waits, ok := blockedOn(state, returned); ok {
		t.Fatalf("%s left the waiting line for backlog and the state still lists it blocked by %v\nstate %s", returned, waits, body)
	}

	setDispatchStatus(t, baseURL, returned, "todo")
	state, body = settled(t, d, "take "+returned+" back once a person set it to todo again", func(s api.State) bool {
		_, named := blockedOn(s, returned)
		return slices.Contains(s.Admission.Active, returned) || (slices.Contains(s.Admission.Waiting, returned) && named)
	})
	t.Logf("the state once %s, taken off the board, was set back to todo while %s is unfinished:\n%s", returned, late, body)
	held("once a person set it back to todo", state, body)

	setDispatchStatus(t, baseURL, late, "done")
	state, body = settled(t, d, "admit "+returned+" once "+late+" closed", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, returned)
	})
	t.Logf("the late blocker closed through Dispatch, so the root taken off the board and back is admitted:\n%s", body)
	if waits, ok := blockedOn(state, returned); ok {
		t.Fatalf("%s is admitted and the state still lists it blocked by %v\nstate %s", returned, waits, body)
	}

	outside := createUnhandedIssue(t, baseURL, cfg.Project, "External library patch")
	setDispatchStatus(t, baseURL, outside, "in_progress")
	awaiting := createBlockersIssue(t, baseURL, cfg.Project, "Adopt newer dependency release", "", []string{outside})
	setDispatchStatus(t, baseURL, awaiting, "todo")
	state, body = settled(t, d, "take "+awaiting+" into its waiting line or a slot", func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, awaiting) || slices.Contains(s.Admission.Active, awaiting)
	})
	t.Logf("the state once %s, waiting on %s, which nobody handed to Legion, was handed to Legion:\n%s", awaiting, outside, body)
	if slices.Contains(state.Admission.Active, awaiting) {
		t.Fatalf("Legion admitted %s though %s, the issue it waits on, is in progress; active = %v\nstate %s",
			awaiting, outside, state.Admission.Active, body)
	}
	if waits, ok := blockedOn(state, awaiting); !ok || !slices.Equal(waits, []string{outside}) {
		t.Fatalf("the state's admission.blocked is %v; want %s named as waiting on %s\nstate %s",
			state.Admission.Blocked, awaiting, outside, body)
	}
	if len(state.Admission.Active) >= state.Admission.Cap {
		t.Fatalf("Legion took all %d slots with %v, so its blocker is not all that holds %s\nstate %s",
			state.Admission.Cap, state.Admission.Active, awaiting, body)
	}
	if _, recorded := state.Issues[outside]; recorded {
		t.Fatalf("Legion keeps a record of %s, which nobody handed to it\nstate %s", outside, body)
	}

	ticks := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where source = 'controller' and event_id like 'controller-tick:%'`).
			Scan(&n); err != nil {
			t.Fatalf("read the controller ticks the daemon applied: %v", err)
		}
		return n
	}
	ticked := ticks()
	closed := time.Now()
	setDispatchStatus(t, baseURL, outside, "done")
	state, body = settled(t, d, "admit "+awaiting+" once "+outside+", which Legion keeps no record of, closed", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, awaiting)
	})
	took := time.Since(closed)
	var mirroredStatus string
	if err := pool.QueryRow(t.Context(), `select status from dispatch_issues where key = $1`, outside).Scan(&mirroredStatus); err != nil {
		t.Fatalf("read the daemon's mirror of %s: %v", outside, err)
	}
	t.Logf("%s closed through Dispatch, mirrored %s, and %s was admitted %s after the close:\n%s",
		outside, mirroredStatus, awaiting, took, body)
	if now := ticks(); now != ticked {
		t.Fatalf("%d controller ticks were applied between the close of %s and the admission of %s, %s after it: the tick, not "+
			"the close, may have admitted it\nstate %s", now-ticked, outside, awaiting, took, body)
	}
	if waits, ok := blockedOn(state, awaiting); ok {
		t.Fatalf("%s is admitted and the state still lists it blocked by %v\nstate %s", awaiting, waits, body)
	}
	if _, recorded := state.Issues[outside]; recorded {
		t.Fatalf("Legion recorded %s on its close, though nobody handed it to Legion\nstate %s", outside, body)
	}

	elsewhere := createUnhandedIssue(t, baseURL, cfg.Project, "Vendor firmware upgrade")
	setDispatchStatus(t, baseURL, elsewhere, "in_progress")
	unlinked := createBlockersIssue(t, baseURL, cfg.Project, "Unlinked sibling task", free, []string{elsewhere})
	setDispatchStatus(t, baseURL, unlinked, "todo")
	settled(t, d, "record the child "+unlinked+" under "+free, func(s api.State) bool {
		recorded, ok := s.Issues[unlinked]
		return ok && recorded.Phase == phase.Admitted
	})
	status, answer = d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: grant(), Issues: []string{unlinked}}, false)
	if status != http.StatusOK {
		t.Fatalf("release_children of %s = %d; body %s", unlinked, status, answer)
	}
	released = api.WaveReleaseResponse{}
	if err := json.Unmarshal(answer, &released); err != nil {
		t.Fatalf("decode the release of %s from %s: %v", unlinked, answer, err)
	}
	want = api.WaveReleaseResponse{
		Released: []string{unlinked}, Started: []string{},
		Held: []api.HeldChild{{Issue: unlinked, BlockedBy: []string{elsewhere}}},
	}
	if !reflect.DeepEqual(released, want) {
		t.Fatalf("release_children answered %s; want %s held on %s and nothing started", answer, unlinked, elsewhere)
	}
	var unlinking struct {
		BlockedBy []string `json:"blocked_by"`
	}
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+unlinked, map[string]any{"blocked_by": []string{}}, &unlinking)
	if len(unlinking.BlockedBy) != 0 {
		t.Fatalf("Dispatch answered the removal of %s's links with blocked_by %v", unlinked, unlinking.BlockedBy)
	}
	state, body = settled(t, d, "start the held child "+unlinked+" once its links were taken off", func(s api.State) bool {
		recorded, ok := s.Issues[unlinked]
		return ok && recorded.Phase != phase.Admitted
	})
	t.Logf("the held child %s started once a person took its links off, %s still unfinished:\n%s", unlinked, elsewhere, body)
	if got := state.Issues[unlinked].Phase; got != phase.Planning {
		t.Fatalf("the child %s left %s into %s once its links were taken off; want its first phase, %s\nstate %s",
			unlinked, phase.Admitted, got, phase.Planning, body)
	}
	if waits, ok := blockedOn(state, unlinked); ok {
		t.Fatalf("%s started and the state still lists it blocked by %v\nstate %s", unlinked, waits, body)
	}
	notices = childStatusNotices(t, pool, unlinked)
	t.Logf("the child-status notices the daemon queued on %s for its tree's architect: %q", unlinked, notices)
	wantNotice = fmt.Sprintf("%s starts planning under %s: it reached the front of the waiting line and took an admission slot", unlinked, free) + childStartedOwnership
	if !slices.Equal(notices, []string{wantNotice}) {
		t.Fatalf("Legion started the held child %s once a person took its links off and queued its tree's architect the child-status "+
			"notices %q; want the one reading %q: a start nobody hears of is the silence the hold's report exists to remove\nstate %s",
			unlinked, notices, wantNotice, body)
	}

	for _, key := range []string{returned, awaiting} {
		awaitDispatchStatus(t, baseURL, key, "in_progress")
		setDispatchStatus(t, baseURL, key, "done")
	}
	state, body = settled(t, d, "release the slots of "+returned+" and "+awaiting+" once they closed", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, returned) && !slices.Contains(s.Admission.Active, awaiting)
	})
	t.Logf("the roots of steps 5 and 6 closed through Dispatch, leaving their slots free:\n%s", body)
	checked := func(issue, when string, state api.State, body string) {
		t.Helper()
		if slices.Contains(state.Admission.Active, issue) {
			t.Fatalf("Legion admitted %s %s, though %s, the issue it waits on, is not done: %s ran in its old tree's run, which is "+
				"that tree's work, and the root of its own it became has run nothing; active = %v\nstate %s",
				issue, when, elsewhere, issue, state.Admission.Active, body)
		}
		if !slices.Contains(state.Admission.Waiting, issue) {
			t.Fatalf("Legion left %s out of the waiting line %v %s; a blocked root keeps its place\nstate %s",
				issue, state.Admission.Waiting, when, body)
		}
		if waits, ok := blockedOn(state, issue); !ok || !slices.Equal(waits, []string{elsewhere}) {
			t.Fatalf("the state's admission.blocked is %v %s; want %s named as waiting on %s\nstate %s",
				state.Admission.Blocked, when, issue, elsewhere, body)
		}
		if len(state.Admission.Active) >= state.Admission.Cap {
			t.Fatalf("Legion took all %d slots with %v %s, so its blocker was not all that held %s\nstate %s",
				state.Admission.Cap, state.Admission.Active, when, issue, body)
		}
	}

	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleArchitect} {
		token, err := claim.NewToken(project, child, role)
		if err != nil {
			t.Fatalf("the %s claim token of %s: %v", role, child, err)
		}
		testwait.Eventually(t, "the daemon to launch the "+string(role)+" of "+child, func() bool {
			for _, call := range rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
					return true
				}
			}
			return false
		})
		registerLaunch(t, d, lastLaunch(t, rt, token))
	}

	ran := state.Issues[child].Generation
	setDispatchStatus(t, baseURL, child, "in_progress")
	var relinked struct {
		BlockedBy []string `json:"blocked_by"`
	}
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"blocked_by": []string{elsewhere}}, &relinked)
	if !slices.Equal(relinked.BlockedBy, []string{elsewhere}) {
		t.Fatalf("Dispatch answered the link of %s to %s with blocked_by %v", child, elsewhere, relinked.BlockedBy)
	}
	setDispatchStatus(t, baseURL, child, "todo")
	state, body = settled(t, d, "take "+child+" into a new run once a person set it back to todo", func(s api.State) bool {
		return s.Issues[child].Generation > ran
	})
	t.Logf("the state once %s, which ran planning, was set back to todo while it waits on %s:\n%s", child, elsewhere, body)
	if waits, ok := blockedOn(state, child); state.Issues[child].Phase != phase.Admitted || !ok || !slices.Equal(waits, []string{elsewhere}) {
		t.Fatalf("Legion took %s, which ran planning in generation %d, into generation %d at %s with admission.blocked = %v; "+
			"want its new run held at %s waiting on %s\nstate %s", child, ran, state.Issues[child].Generation,
			state.Issues[child].Phase, state.Admission.Blocked, phase.Admitted, elsewhere, body)
	}
	for _, key := range []string{unlinked, free} {
		dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"blocked_by": []string{elsewhere}}, &relinked)
		if !slices.Equal(relinked.BlockedBy, []string{elsewhere}) {
			t.Fatalf("Dispatch answered the link of %s to %s with blocked_by %v", key, elsewhere, relinked.BlockedBy)
		}
	}
	setDispatchStatus(t, baseURL, unlinked, "done")
	settled(t, d, "record "+unlinked+" done once a person closed it", func(s api.State) bool {
		return s.Issues[unlinked].Phase == phase.Done
	})

	setDispatchStatus(t, baseURL, free, "done")
	state, body = settled(t, d, "hand "+child+" over as a root of its own once "+free+" closed", func(s api.State) bool {
		return s.Issues[child].Tree == child
	})
	t.Logf("the state once %s closed and its tree finished, handing over %s, held in it on %s:\n%s", free, child, elsewhere, body)
	checked(child, "once its finished tree handed it over", state, body)

	setDispatchStatus(t, baseURL, unlinked, "backlog")
	setDispatchStatus(t, baseURL, unlinked, "todo")
	state, body = settled(t, d, "take "+unlinked+" into its waiting line or a slot", func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, unlinked) || slices.Contains(s.Admission.Active, unlinked)
	})
	t.Logf("the state once %s, closed in its finished tree, was set back to todo while it waits on %s:\n%s", unlinked, elsewhere, body)
	checked(unlinked, "once a person set it back to todo after its tree finished", state, body)

	var cleaned bool
	settled(t, d, "finish the cleanup of "+free+"'s tree, or leave it open for its open retros", func(api.State) bool {
		if err := pool.QueryRow(t.Context(), `select cleanup_confirmed_at is not null
			or (not cleanup_started and exists (select 1 from run_retros r where r.tree = $1 and r.opened_at is not null and r.ended_at is null))
			from tree_lifecycles where tree = $1`, free).
			Scan(&cleaned); err != nil {
			t.Fatalf("read the lifecycle of %s's tree: %v", free, err)
		}
		return cleaned
	})
	var namedTakenBack []api.BlockedIssue
	setDispatchStatus(t, baseURL, free, "backlog")
	setDispatchStatus(t, baseURL, free, "todo")
	state, body = settled(t, d, "take "+free+" back once a person set it to todo", func(s api.State) bool {
		_, named := blockedOn(s, free)
		if named && namedTakenBack == nil {
			namedTakenBack = s.Admission.Blocked
		}
		return slices.Contains(s.Admission.Active, free) || (slices.Contains(s.Admission.Waiting, free) && named)
	})
	t.Logf("the state once %s, a tree that ran, was taken back after its linger while it waits on %s:\n%s", free, elsewhere, body)
	if err := pool.QueryRow(t.Context(), `select blockers from dispatch_issues where key = $1`, free).Scan(&mirrored); err != nil {
		t.Fatalf("read the daemon's mirror of %s: %v", free, err)
	}
	if !slices.Equal(mirrored, []string{elsewhere}) {
		t.Fatalf("the daemon mirrors %s as waiting on %v; want %s, the link Dispatch made before the todo\nstate %s", free, mirrored, elsewhere, body)
	}
	if !slices.Contains(state.Admission.Active, free) || state.Issues[free].Slot == nil {
		t.Fatalf("Legion left %s out of a slot (active = %v, its slot %v) though it is a tree that ran, taken back after its linger, "+
			"which starts again whatever its links say: it checked the tree it takes back against %s\nstate %s",
			free, state.Admission.Active, state.Issues[free].Slot, elsewhere, body)
	}
	if namedTakenBack != nil {
		t.Fatalf("Legion named %s, a tree that ran and was taken back after its linger, in admission.blocked = %v\nstate %s",
			free, namedTakenBack, body)
	}
	for _, key := range []string{child, unlinked} {
		if waits, ok := blockedOn(state, key); !ok || !slices.Equal(waits, []string{elsewhere}) || slices.Contains(state.Admission.Active, key) {
			t.Fatalf("the state that admitted %s shows %s blocked by %v (named %t) and active = %v; want it still waiting on %s: only the "+
				"tree Legion takes back is exempt\nstate %s", free, key, waits, ok, state.Admission.Active, elsewhere, body)
		}
	}

	setDispatchStatus(t, baseURL, elsewhere, "done")
	state, body = settled(t, d, "admit "+child+" and "+unlinked+" once "+elsewhere+" closed", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, child) && slices.Contains(s.Admission.Active, unlinked)
	})
	t.Logf("%s closed through Dispatch, so the roots it held are admitted:\n%s", elsewhere, body)
	for _, key := range []string{child, unlinked} {
		if waits, ok := blockedOn(state, key); ok {
			t.Fatalf("%s is admitted and the state still lists it blocked by %v\nstate %s", key, waits, body)
		}
	}
}

func TestAtEqualRankAnEligibleActiveRootTakesTheSlotBeforeATodoOneAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	r.boot()
	project := r.cfg.Project
	occupant := createBlockersIssue(t, r.baseURL, project, "Occupant holds the one slot", "", nil)
	r.admit(occupant)
	todo := createBlockersIssue(t, r.baseURL, project, "Index rebuild waiting in todo", "", nil)
	active := createBlockersIssue(t, r.baseURL, project, "Metrics export already in progress", "", nil)
	dependent := createBlockersIssue(t, r.baseURL, project, "Release that needs both", "", []string{todo, active})
	dispatchCall(t, r.baseURL, http.MethodPatch, "/api/v1/issues/"+dependent, map[string]any{"rank": map[string]any{"before": occupant}}, nil)
	setDispatchStatus(t, r.baseURL, todo, "todo")
	setDispatchStatus(t, r.baseURL, active, "in_progress")
	setDispatchStatus(t, r.baseURL, dependent, "todo")
	var order struct {
		Keys []string `json:"keys"`
	}
	dispatchCall(t, r.baseURL, http.MethodGet, "/api/v2/projects/"+project+"/rank-order", nil, &order)
	before := func(keys []string, first, second string) bool {
		a, b := slices.Index(keys, first), slices.Index(keys, second)
		return a >= 0 && b >= 0 && a < b
	}
	if !before(order.Keys, dependent, todo) || !before(order.Keys, todo, occupant) || !before(order.Keys, active, todo) {
		t.Fatalf("Dispatch's committed order of %s = %v, want %s (in_progress, eligible) before %s (todo), both at the rank they "+
			"inherit from %s, which stands before %s: the premise of this rig", project, order.Keys, active, todo, dependent, occupant)
	}
	var body []byte
	if !testwait.Holds(2*time.Minute, 50*time.Millisecond, func() bool {
		var state api.State
		var status int
		status, body = r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
		return status == http.StatusOK && json.Unmarshal(body, &state) == nil && before(state.Admission.Waiting, active, todo)
	}) {
		t.Fatalf("within 2m Legion's line did not hold %s, a legion root a person started directly, before %s in todo: the owner's "+
			"ruling of 2026-12-27 17:55:41Z makes a person's direct in_progress with legion an authorized active entry, and at equal "+
			"rank an eligible active issue comes before todo (R48)\nstate %s", active, todo, body)
	}
	launches := func() int {
		n := 0
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == r.architectToken(active) {
				n++
			}
		}
		return n
	}
	if n := launches(); n != 0 {
		t.Fatalf("%s's architect launched %d times while every slot is held, want none: its status write reserves nothing and starts "+
			"nothing (the owner's ruling of 2026-12-27 17:55:41Z)", active, n)
	}
	inProgress := func() int {
		moves := 0
		for _, event := range scratchEventsOf(t, r.baseURL, active) {
			var payload struct {
				Status  string   `json:"status"`
				Changed []string `json:"changed"`
			}
			if json.Unmarshal(event.Payload, &payload) == nil && payload.Status == "in_progress" && slices.Contains(payload.Changed, "status") {
				moves++
			}
		}
		return moves
	}
	moved := inProgress()

	setDispatchStatus(t, r.baseURL, occupant, "done")
	state, shown := settled(t, r.d, "give the freed slot to "+active+" or "+todo, func(s api.State) bool {
		return slices.Contains(s.Admission.Active, active) || slices.Contains(s.Admission.Active, todo)
	})
	if !slices.Equal(state.Admission.Active, []string{active}) {
		t.Fatalf("the freed slot went to %v; want %s, the eligible active root, before %s in todo at their equal rank (R48)\nstate %s",
			state.Admission.Active, active, todo, shown)
	}
	if again := inProgress(); again != moved {
		t.Fatalf("%s moved to in_progress again on its admission (%d moves, then %d); an active issue reserves a slot without "+
			"moving status again (R48)", active, moved, again)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+active, func() bool { return launches() > 0 })
	if n := launches(); n != 1 {
		t.Fatalf("%s's architect launched %d times on release, want its first turn exactly once (the owner's ruling of 2026-12-27 17:55:41Z)", active, n)
	}
}

func settled(t *testing.T, d *daemon, what string, want func(api.State) bool) (api.State, string) {
	t.Helper()
	var state api.State
	var body []byte
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		status, read := d.request(http.MethodGet, "/legion/v1/state", nil, true)
		body = read
		if status == http.StatusServiceUnavailable && bytes.Equal(bytes.TrimSpace(read), []byte(`{"error":"state changed while reading"}`)) {
			return false
		}
		if status != http.StatusOK {
			t.Fatalf("GET the state = %d; body %s", status, body)
		}
		state = api.State{}
		if err := json.Unmarshal(body, &state); err != nil {
			t.Fatalf("decode the state %s: %v", body, err)
		}
		return want(state)
	}) {
		t.Fatalf("Legion did not %s; its state is %s", what, body)
	}
	return state, string(body)
}

func blockedOn(state api.State, issue string) ([]string, bool) {
	for _, row := range state.Admission.Blocked {
		if row.Issue == issue {
			return row.BlockedBy, true
		}
	}
	return nil, false
}

const childStartedOwnership = ". Its own architect starts with it and owns it while that architect holds its role: its " +
	"decomposition, its children and its acceptance. You hear its child-status and child-closed notices, a worker-died or " +
	"worker-stalled of its architect, and its other notices while its architect does not hold its role, which the daemon's " +
	"holdsRole decides"

func childStatusNotices(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'reason' from outbox
		where kind = 'notice' and issue = $1 and payload->>'kind' = 'child-status' order by id`, issue)
	if err != nil {
		t.Fatalf("read the child-status notices queued on %s: %v", issue, err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the child-status notices queued on %s: %v", issue, err)
	}
	return reasons
}

func architectGrants(t *testing.T, d *daemon, launch runtime.SpawnSpec, tree string) func() string {
	t.Helper()
	session, secret := registerLaunch(t, d, launch)
	return sessionGrants(t, d, session, secret, tree)
}

func sessionGrants(t *testing.T, d *daemon, session, secret, tree string) func() string {
	t.Helper()
	return func() string {
		t.Helper()
		status, body := d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
			SessionID: session, Secret: secret, Tree: tree, Issue: tree,
		}, false)
		if status != http.StatusOK {
			t.Fatalf("the architect's grant on %s = %d; body %s", tree, status, body)
		}
		var minted api.GrantResponse
		if err := json.Unmarshal(body, &minted); err != nil {
			t.Fatalf("decode the architect's grant %s: %v", body, err)
		}
		return minted.GrantID
	}
}

func registerLaunch(t *testing.T, d *daemon, launch runtime.SpawnSpec) (string, string) {
	t.Helper()
	session := "ses_" + string(launch.Claim)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the session of %s = %d; body %s", launch.Claim, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s from %s: %v", launch.Claim, body, err)
	}
	return session, registered.Secret
}

func blockersDatabase(t *testing.T) string {
	t.Helper()
	return testpg.Clone(t, "legion_blockers_test")
}

func blockersGitHub(t *testing.T) string {
	t.Helper()
	const head = "c0ffee0123456789abcdef0123456789abcdef01"
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/", 3)
		if !isRepository || len(parts) < 2 {
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		owner, name := parts[0], parts[1]
		tail := ""
		if len(parts) == 3 {
			tail = parts[2]
		}
		switch {
		case r.Method == http.MethodGet && tail == "":
			_, _ = io.WriteString(w, `{"full_name":"`+owner+"/"+name+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && tail == "git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+head+`","type":"commit"}}`)
		case r.Method == http.MethodGet && tail == "git/trees/"+head:
			_, _ = io.WriteString(w, `{"sha":"`+head+`","tree":[],"truncated":false}`)
		case r.Method == http.MethodPost && tail == "git/refs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"ref":"refs/heads/legion","object":{"sha":"`+head+`"}}`)
		default:
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}})
}

var scratchDispatchClient = http.DefaultClient

func dispatchCall(t *testing.T, baseURL, method, path string, body, into any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, baseURL+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "smoke")
	response, err := scratchDispatchClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusCreated {
		t.Fatalf("%s %s = %s: %s", method, path, response.Status, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			t.Fatalf("decode the answer to %s %s from %s: %v", method, path, answer, err)
		}
	}
}

func createBlockersIssue(t *testing.T, baseURL, project, title, parent string, waits []string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "labels": []string{"legion"}}
	identity := asSession
	if parent != "" {
		body["parent"] = parent
		identity = asPerson
	}
	if len(waits) > 0 {
		body["blocked_by"] = waits
	}
	return createDispatchIssue(t, baseURL, title, body, identity)
}

func createUnhandedIssue(t *testing.T, baseURL, project, title string) string {
	t.Helper()
	return createDispatchIssue(t, baseURL, title, map[string]any{"project": project, "title": title}, asPerson)
}

func createDispatchIssue(t *testing.T, baseURL, title string, body map[string]any, identity scratchIdentity) string {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	dispatchCallAs(t, baseURL, http.MethodPost, "/api/v1/issues", body, &created, identity)
	if created.Key == "" {
		t.Fatalf("Dispatch created %q without a key", title)
	}
	return created.Key
}

func setDispatchStatus(t *testing.T, baseURL, key, status string) {
	t.Helper()
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}, nil)
}

func awaitDispatchStatus(t *testing.T, baseURL, key, status string) {
	t.Helper()
	var last string
	testwait.Eventually(t, "Dispatch to show "+key+" "+status, func() bool {
		var read struct {
			Status string `json:"status"`
		}
		dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
		last = read.Status
		return read.Status == status
	})
	if last != status {
		t.Fatalf("Dispatch shows %s %s, want %s", key, last, status)
	}
}

func dispatchPrimaryArtifact(t *testing.T, baseURL, key string) string {
	t.Helper()
	var read struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
	if read.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch shows no primary document for %s", key)
	}
	return read.PrimaryArtifactID
}
