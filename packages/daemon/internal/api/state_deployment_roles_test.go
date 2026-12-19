package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// servedRoles is what a state body serves of the roles a deployment defines: the issues by key, the
// admission's active issues, and the role of each stranded claim, waiting wake and pause stop by
// issue.
type servedRoles struct {
	Issues    map[string]map[string]any `json:"issues"`
	Admission struct {
		Active []string `json:"active"`
	} `json:"admission"`
	StrandedClaims []struct {
		Issue string `json:"issue"`
		Role  string `json:"role"`
	} `json:"strandedClaims"`
	WakesWaiting []struct {
		Issue string `json:"issue"`
		Role  string `json:"role"`
	} `json:"wakesWaiting"`
	Paused *struct {
		WaitsOn []struct {
			Issue string `json:"issue"`
			Role  string `json:"role"`
		} `json:"waitsOn"`
	} `json:"paused"`
}

// leftOutLine is one line the daemon writes for a claim a narrowing leaves out (leftAClaimOut).
type leftOutLine struct {
	Message        string `json:"msg"`
	PluginContract int    `json:"pluginContract"`
	Claim          string `json:"claim"`
}

// stateServedWithLog is GET /legion/v1/state asked by a caller that states contract in
// pluginContractHeader, the body decoded, the narrowing lines that call wrote and the lines of
// each claim left out. A pod's claims could not place a caller just below deploymentRolesContract:
// a pod's reckoning counts no claim at shapedAnswersContract or above (podContracts), since a
// build of that contract or later states its own.
func stateServedWithLog(t *testing.T, state State, contract int) (servedRoles, []narrowingLine, []leftOutLine) {
	t.Helper()
	var logged bytes.Buffer
	options := stateOptions(state, nil)
	options.Log = slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	body := stateStating(t, NewServer("127.0.0.1", 8437, options).Handler, "192.0.2.1:41000", contract)
	var served servedRoles
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	var narrowings []narrowingLine
	var left []leftOutLine
	for _, written := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if written == "" {
			continue
		}
		var line narrowingLine
		var out leftOutLine
		if err := json.Unmarshal([]byte(written), &line); err != nil {
			t.Fatalf("the daemon logged %q, which is not one JSON record: %v", written, err)
		}
		switch line.Message {
		case narrowedTheState:
			narrowings = append(narrowings, line)
		case leftAClaimOut:
			if err := json.Unmarshal([]byte(written), &out); err != nil {
				t.Fatal(err)
			}
			left = append(left, out)
		}
	}
	return served, narrowings, left
}

// deploymentRolesDropped is the `dropped` of the band of deploymentRolesContract's entry.
func deploymentRolesDropped() string {
	for _, row := range stateNarrowings() {
		if row.contract == entryNumber(deploymentRolesContract) {
			return row.dropped
		}
	}
	return ""
}

// A caller older than deploymentRolesContract's entry sees an issue at step as at work: for a
// caller at each contract the daemon serves below it, LEGION-240, at step, is in `issues` with the
// phase implementing and in `admission.active`; LEGION-241, held from step, is held from
// implementing for a caller at recordFieldsContract or above and names no heldFrom below it, where
// withoutRecordFields already clears it, and is served no worker of its checker; neither names a
// stepRole; no stranded claim names the checker; and one line names the row. At the contract,
// LEGION-240 is at step, both name the checker, LEGION-241's checker is served as its worker, and
// the checker's stranded claim, which the populated state's report names, is served.
func TestAnOlderCallerSeesAStepIssueAsAtWork(t *testing.T) {
	t.Parallel()
	var contracts []int
	for _, row := range stateNarrowings() {
		if below := row.contract - 1; below >= supervise.PodUpdateContract-1 && !slices.Contains(contracts, below) {
			contracts = append(contracts, below)
		}
	}
	added := entryNumber(deploymentRolesContract)
	contracts = append(contracts, added)
	for _, contract := range contracts {
		t.Run(fmt.Sprint(contract), func(t *testing.T) {
			served, narrowings, _ := stateServedWithLog(t, populatedState(t), contract)
			older := contract < added
			step, held := served.Issues["LEGION-240"], served.Issues["LEGION-241"]
			if step == nil || held == nil {
				t.Fatalf("the issues served = %v, want LEGION-240 and LEGION-241 among them", slices.Sorted(maps.Keys(served.Issues)))
			}
			if !slices.Contains(served.Admission.Active, "LEGION-240") {
				t.Fatalf("admission.active = %v, want LEGION-240 in it", served.Admission.Active)
			}
			wantPhase, wantRole := "step", "checker"
			if older {
				wantPhase, wantRole = "implementing", ""
			}
			if step["phase"] != wantPhase {
				t.Errorf("LEGION-240 is served at %v, want %s", step["phase"], wantPhase)
			}
			for key, issue := range map[string]map[string]any{"LEGION-240": step, "LEGION-241": held} {
				if role, _ := issue["stepRole"].(string); role != wantRole {
					t.Errorf("%s is served the stepRole %q, want %q", key, role, wantRole)
				}
			}
			heldFrom, named := held["heldFrom"]
			switch {
			case contract < recordFieldsContract && named:
				t.Errorf("LEGION-241 names heldFrom %v below recordFieldsContract, want none", heldFrom)
			case contract >= recordFieldsContract && heldFrom != map[bool]string{true: "implementing", false: "step"}[older]:
				t.Errorf("LEGION-241 is served heldFrom %v, want %s", heldFrom, map[bool]string{true: "implementing", false: "step"}[older])
			}
			if workers, _ := held["workers"].(map[string]any); (workers["checker"] != nil) == older {
				t.Errorf("LEGION-241 is served the workers %v, want its checker's among them: %t", held["workers"], !older)
			}
			checkers := 0
			for _, c := range served.StrandedClaims {
				if c.Role == "checker" {
					checkers++
				}
			}
			if want := map[bool]int{true: 0, false: 1}[older]; checkers != want {
				t.Errorf("the stranded claims served name the checker %d times, want %d", checkers, want)
			}
			lines := 0
			for _, line := range narrowings {
				if line.Dropped == deploymentRolesDropped() {
					lines++
				}
			}
			if want := map[bool]int{true: 1, false: 0}[older]; lines != want {
				t.Errorf("the daemon wrote %d lines naming the row of deploymentRolesContract, want %d", lines, want)
			}
		})
	}
}

// A caller older than deploymentRolesContract's entry reads a pending task's phase as a strict list
// without step, so the architect's task, queued while LEGION-240 stands at step, is served queued
// for implementing below the contract and for step at it. The task is the architect's because no
// worker of a role of the deployment, whose task a step queues, reaches such a caller at all
// (TestAnOlderCallerIsServedNoWorkerOfARoleOfTheDeployment).
func TestAnOlderCallerSeesATaskPendingAtStepAsAtImplementing(t *testing.T) {
	t.Parallel()
	state := populatedState(t)
	issues := maps.Clone(state.Issues)
	atStep := issues["LEGION-240"]
	atStep.Architect = &ClaimView{Session: "ses_architect_240", State: "working",
		PendingTask: &PendingTaskView{Phase: phase.Step, QueuedAt: time.Date(2026, 9, 22, 9, 16, 2, 0, time.UTC)}}
	issues["LEGION-240"] = atStep
	state.Issues = issues
	added := entryNumber(deploymentRolesContract)
	for _, contract := range []int{added - 1, added} {
		served, _, _ := stateServedWithLog(t, state, contract)
		want := map[bool]string{true: "implementing", false: "step"}[contract < added]
		architect, _ := served.Issues["LEGION-240"]["architect"].(map[string]any)
		task, _ := architect["pendingTask"].(map[string]any)
		if task["phase"] != want {
			t.Errorf("at contract %d the architect's pending task is served %v, want it at %s", contract, task, want)
		}
	}
}

// A caller older than deploymentRolesContract's entry is served no worker of a role of the
// deployment: a plugin below memoryContract reads `workers` with a key enumeration of Legion's six
// and refuses the whole state for any other key. So LEGION-241's checker is served as its worker
// to no caller below the entry, neither in the state, where the daemon logs the worker it left out,
// nor in the issue's record, which the same band shapes; LEGION-208's implementer, a role of the
// six, is served, so the band takes the role of the deployment alone. At the entry the checker is
// served in both, and no line names it.
func TestAnOlderCallerIsServedNoWorkerOfARoleOfTheDeployment(t *testing.T) {
	t.Parallel()
	state := populatedState(t)
	if _, held := state.Issues["LEGION-241"].Workers["checker"]; !held {
		t.Fatal("the populated state holds no checker among LEGION-241's workers; this proves nothing")
	}
	handler := stateServer(t, state, nil)
	added := entryNumber(deploymentRolesContract)
	for _, contract := range []int{added - 1, added} {
		older := contract < added
		served, _, left := stateServedWithLog(t, state, contract)
		recorded := asked(t, handler, "192.0.2.1:41000", "/legion/v1/issues/LEGION-241/record", contract)
		if recorded.Code != http.StatusOK {
			t.Fatalf("the record of LEGION-241 at %d = %d, want 200; body %s", contract, recorded.Code, recorded.Body)
		}
		var record struct {
			Workers map[string]json.RawMessage `json:"workers"`
		}
		if err := json.Unmarshal(recorded.Body.Bytes(), &record); err != nil {
			t.Fatalf("decode the record %s: %v", recorded.Body, err)
		}
		stateWorkers, _ := served.Issues["LEGION-241"]["workers"].(map[string]any)
		for place, carries := range map[string]bool{
			"the state": stateWorkers["checker"] != nil, "the record": record.Workers["checker"] != nil,
		} {
			if carries == older {
				t.Errorf("at %d %s serves LEGION-241's checker as its worker: %t, want %t", contract, place, carries, !older)
			}
		}
		if workers, _ := served.Issues["LEGION-208"]["workers"].(map[string]any); workers["implementer"] == nil {
			t.Errorf("at %d the state serves LEGION-208 the workers %v, want its implementer among them", contract, workers)
		}
		lines := 0
		for _, line := range left {
			if line.Claim == "worker checker of LEGION-241" {
				lines++
			}
		}
		if want := map[bool]int{true: 1, false: 0}[older]; lines != want {
			t.Errorf("at %d the daemon wrote %d lines naming LEGION-241's checker left out, want %d", contract, lines, want)
		}
	}
}

// withCheckerClaims is state with LEGION-241's checker, whose stranded claim and worker the
// populated and paused states hold, waiting on a wake too, added after the wakes state holds, and,
// where state carries an open pause, the pause waiting on its stop, added after the stops it waits
// on. No golden holds either. The lists and the pause are copied, so the state handed in is left as
// it was.
func withCheckerClaims(state State) State {
	const checker = "legion-legion-legion-241-checker"
	state.WakesWaiting = append(slices.Clone(state.WakesWaiting), WakeWaiting{Claim: checker, Issue: "LEGION-241",
		Role: "checker", Kind: "launch", DueAt: time.Date(2026, 9, 22, 9, 18, 20, 0, time.UTC)})
	if state.Paused != nil {
		paused := *state.Paused
		paused.WaitsOn = append(slices.Clone(paused.WaitsOn), PauseStopView{Claim: checker, Issue: "LEGION-241",
			Role: "checker", AskedAt: time.Date(2026, 9, 22, 9, 18, 30, 0, time.UTC)})
		state.Paused = &paused
	}
	return state
}

// Each claim the row leaves out for an older caller is logged, one line each, naming the caller's
// plugin contract and the claim with the list it left: the checker's stranded claim on LEGION-241,
// its waiting wake, the open pause's wait on its stop and its worker of LEGION-241 are four lines,
// and none of the four is served. The pause is the paused state's (pausedState), since the
// populated state holds none, and the stranded claim and the worker are that state's too; the wake
// and the pause's wait are added to it here (withCheckerClaims).
func TestEachClaimLeftOutForAnOlderCallerIsLogged(t *testing.T) {
	t.Parallel()
	state := withCheckerClaims(pausedState(t))
	contract := entryNumber(deploymentRolesContract) - 1

	served, _, left := stateServedWithLog(t, state, contract)

	want := []leftOutLine{
		{Message: leftAClaimOut, PluginContract: contract, Claim: "stranded checker of LEGION-241"},
		{Message: leftAClaimOut, PluginContract: contract, Claim: "wake of checker of LEGION-241"},
		{Message: leftAClaimOut, PluginContract: contract, Claim: "pause stop of checker of LEGION-241"},
		{Message: leftAClaimOut, PluginContract: contract, Claim: "worker checker of LEGION-241"},
	}
	if !slices.Equal(left, want) {
		t.Fatalf("the left-out lines = %+v, want %+v", left, want)
	}
	if workers, _ := served.Issues["LEGION-241"]["workers"].(map[string]any); workers["checker"] != nil {
		t.Fatalf("LEGION-241 is served the workers %v, want no checker for a caller below the contract", workers)
	}
	for _, wake := range served.WakesWaiting {
		if wake.Role == "checker" {
			t.Fatalf("the waiting wakes served name the checker on %s, want none for a caller below the contract", wake.Issue)
		}
	}
	if served.Paused == nil {
		t.Fatal("the state served carries no `paused`, want the open pause for a caller above pauseContract")
	}
	for _, stop := range served.Paused.WaitsOn {
		if stop.Role == "checker" {
			t.Fatalf("the open pause served waits on the checker's stop on %s, want none for a caller below the contract", stop.Issue)
		}
	}
}

// servedWithoutDeploymentRoles changes want, a state body as decoded JSON, to what the band of
// deploymentRolesContract serves a caller below it (withoutDeploymentRoles and
// withoutDeploymentRoleClaims): each phase, heldFrom and pending task's phase of step served as
// implementing, no stepRole, and no stranded claim, waiting wake, pause stop or worker of a role
// outside Legion's six. The tests that build a narrowed body from the full one apply it as they
// take out the keys of every other row.
func servedWithoutDeploymentRoles(want map[string]any) {
	issues, _ := want["issues"].(map[string]any)
	for _, issue := range issues {
		issue := issue.(map[string]any)
		if issue["phase"] == "step" {
			issue["phase"] = "implementing"
		}
		if issue["heldFrom"] == "step" {
			issue["heldFrom"] = "implementing"
		}
		delete(issue, "stepRole")
		views := []any{issue["architect"]}
		if workers, ok := issue["workers"].(map[string]any); ok {
			for role, worker := range workers {
				if !claim.IsBuiltin(claim.Role(role)) {
					delete(workers, role)
					continue
				}
				if worker, ok := worker.(map[string]any); ok {
					views = append(views, worker["claim"])
				}
			}
		}
		for _, view := range views {
			if view, ok := view.(map[string]any); ok {
				if task, ok := view["pendingTask"].(map[string]any); ok && task["phase"] == "step" {
					task["phase"] = "implementing"
				}
			}
		}
	}
	keepBuiltin := func(entries []any) []any {
		kept := []any{}
		for _, entry := range entries {
			if role, _ := entry.(map[string]any)["role"].(string); claim.IsBuiltin(claim.Role(role)) {
				kept = append(kept, entry)
			}
		}
		return kept
	}
	for _, key := range []string{"strandedClaims", "wakesWaiting"} {
		if entries, ok := want[key].([]any); ok {
			want[key] = keepBuiltin(entries)
		}
	}
	if paused, ok := want["paused"].(map[string]any); ok {
		if stops, ok := paused["waitsOn"].([]any); ok {
			paused["waitsOn"] = keepBuiltin(stops)
		}
	}
}

// withoutDeploymentRoleKeys is body, a state body, as the band of deploymentRolesContract serves
// it (servedWithoutDeploymentRoles), written back as JSON.
func withoutDeploymentRoleKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var state map[string]any
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	servedWithoutDeploymentRoles(state)
	out, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The four rows of a claim's role that deploymentRolesContract's entry opens (its openedFields),
// one subtest each: the role of a stranded claim, of a registration, of a waiting wake and of a
// pause stop. Below the entry each row's domain is Legion's six, and a caller there is served the
// field's role of the six and no role of the deployment: the checker is held back (the state's
// band drops the entry, the registration is refused), while a role of the six is still served,
// which is the control that the field reaches that caller at all. At the entry the row is open
// from its number, the record of that number holds no domain of the field, and the checker is
// served there.
func TestEachRoleRowIsTheSixBelowTheEntryAndOpenFromIt(t *testing.T) {
	t.Parallel()
	added := entryNumber(deploymentRolesContract)
	records := recordsByKey(shapeRecordsOfBuild(t, packageEntryFixtures))
	six := []string{"architect", "implementer", "merger", "planner", "reviewer", "tester"}
	// The paused state (pausedState) carries the checker's stranded claim on LEGION-241 beside
	// claims of the six in each of the three lists, and the open pause; the checker's waiting wake
	// and the pause's wait on its stop are added here (withCheckerClaims).
	state := withCheckerClaims(pausedState(t))
	for _, tc := range []struct {
		answer  AnswerID
		keyPath string
		// served is each role a caller at contract is served at the field.
		served func(t *testing.T, contract int) []string
	}{
		{AnswerState, "strandedClaims.*.role", func(t *testing.T, contract int) []string {
			served, _, _ := stateServedWithLog(t, state, contract)
			var roles []string
			for _, c := range served.StrandedClaims {
				roles = append(roles, c.Role)
			}
			return roles
		}},
		{AnswerRegister, "role", registeredRoles},
		{AnswerState, "wakesWaiting.*.role", func(t *testing.T, contract int) []string {
			served, _, _ := stateServedWithLog(t, state, contract)
			var roles []string
			for _, wake := range served.WakesWaiting {
				roles = append(roles, wake.Role)
			}
			return roles
		}},
		{AnswerState, "paused.waitsOn.*.role", func(t *testing.T, contract int) []string {
			served, _, _ := stateServedWithLog(t, state, contract)
			if served.Paused == nil {
				t.Fatalf("the state served at %d carries no `paused`, want the open pause", contract)
			}
			var roles []string
			for _, stop := range served.Paused.WaitsOn {
				roles = append(roles, stop.Role)
			}
			return roles
		}},
	} {
		t.Run(string(tc.answer)+" "+tc.keyPath, func(t *testing.T) {
			field, held := fieldAt(EnumeratedFields(), tc.answer, tc.keyPath)
			if !held || field.OpenFrom != added {
				t.Errorf("`%s` of the %s answer is open from %d (held: %t), want from the entry's number %d",
					tc.keyPath, tc.answer, field.OpenFrom, held, added)
			}
			values := make([]string, len(field.Values))
			for i, value := range field.Values {
				values[i] = value.Value
			}
			if !slices.Equal(values, six) {
				t.Errorf("`%s` of the %s answer holds %v, want Legion's six %v",
					tc.keyPath, tc.answer, values, six)
			}
			below := records[shapeKey{contract: added - 1, answer: tc.answer}]
			if !slices.Equal(below.Domains[tc.keyPath], six) {
				t.Errorf("the record of the %s answer at %d admits %v at `%s`, want Legion's six %v",
					tc.answer, added-1, below.Domains[tc.keyPath], tc.keyPath, six)
			}
			at, recorded := records[shapeKey{contract: added, answer: tc.answer}]
			if !recorded {
				t.Fatalf("no record holds the %s answer at the entry's number %d", tc.answer, added)
			}
			if domain, held := at.Domains[tc.keyPath]; held {
				t.Errorf("the record of the %s answer at the entry's number %d holds the domain %v at "+
					"`%s`, want none: the row is open there", tc.answer, added, domain, tc.keyPath)
			}
			builtin := func(role string) bool { return claim.IsBuiltin(claim.Role(role)) }
			servedBelow := tc.served(t, added-1)
			if slices.Contains(servedBelow, "checker") || !slices.ContainsFunc(servedBelow, builtin) {
				t.Errorf("a caller at %d is served the roles %v at `%s` of the %s answer, want a role of "+
					"the six and not the checker", added-1, servedBelow, tc.keyPath, tc.answer)
			}
			if servedAt := tc.served(t, added); !slices.Contains(servedAt, "checker") {
				t.Errorf("a caller at the entry's number %d is served the roles %v at `%s` of the %s "+
					"answer, want the checker among them", added, servedAt, tc.keyPath, tc.answer)
			}
		})
	}
}

// registeredRoles is the role each registration answers a plugin of contract that registers a
// claim of the implementer and a claim of the checker, each on an issue of its own, under a
// deployment that defines the checker and a daemon that can relaunch no process onto another
// plugin: there a stale registration stands (supervise's staleRegistration), which is the one way
// a plugin below this daemon's contract is answered a registration at all. A registration refused
// is no role served: the checker's below deploymentRolesContract's entry is refused with the
// sentence that names both numbers and the remedy, before its machine records it, so the stored
// claim holds no session and no capability; any other refusal fails the test.
func registeredRoles(t *testing.T, contract int) []string {
	t.Helper()
	h := newHarnessIn(t, false, checkerDeployment())
	var roles []string
	for i, role := range []claim.Role{claim.RoleImplementer, "checker"} {
		issue := fmt.Sprintf("LEGION-%d", 208+i)
		token, boot := h.launch(issue, role)
		session := fmt.Sprintf("ses_%s_%d", role, 208+i)
		answer := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: boot, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
			AgentID: "agent-" + session, PluginContract: contract,
		}, nil)
		if added := entryNumber(deploymentRolesContract); role == "checker" && contract < added {
			wantRoleContractRefusal(t, answer, "checker", contract, added,
				"runtime.kubernetes.plugins")
			if stored := h.stored(token); stored.Session != "" || len(stored.CapabilityHash) > 0 {
				t.Errorf("the refused registration of the checker at contract %d left the claim the session "+
					"%q and a capability of %d bytes, want neither: it is refused before its machine records it",
					contract, stored.Session, len(stored.CapabilityHash))
			}
			continue
		}
		if answer.Code != http.StatusOK {
			t.Fatalf("the %s's registration at contract %d = %d, want 200; body %s",
				role, contract, answer.Code, answer.Body)
		}
		var registered claim.RegisterResponse
		decodeInto(t, answer, &registered)
		roles = append(roles, string(registered.Role))
	}
	return roles
}

// checkerRegistered is the answer to a registration of a claim of the checker on LEGION-209,
// launched on h, from a plugin of contract, and the claim's token.
func checkerRegistered(t *testing.T, h *harness, contract int) (claim.Token, *httptest.ResponseRecorder) {
	t.Helper()
	token, boot := h.launch("LEGION-209", "checker")
	const session = "ses_checker_209"
	return token, h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent-" + session, PluginContract: contract,
	}, nil)
}

// A claim of a role of the deployment whose launch installs no plugin, whose plugin is its pod
// image's own, registering from a plugin below deploymentRolesContract's entry, is refused before
// its machine records anything, and the refusal names the pod image as the remedy: no relaunch of
// this daemon moves that plugin, whether the daemon can relaunch onto a plugin or not. On a daemon
// that relaunches onto no plugin both of the refusal's reasons hold, and the launch's is the one
// named, as the machine reads it first too (supervise's staleRegistration).
func TestACheckerWhoseLaunchInstallsNoPluginIsRefusedNamingAPodImage(t *testing.T) {
	t.Parallel()
	added := entryNumber(deploymentRolesContract)
	contract := added - 1
	for _, relaunchable := range []bool{true, false} {
		t.Run(fmt.Sprintf("relaunchable %t", relaunchable), func(t *testing.T) {
			h := newCheckerHarnessInstallingNothing(t, relaunchable,
				func(_ context.Context, c supervise.Claim) (bool, error) { return c.Role == "checker", nil })
			token, answer := checkerRegistered(t, h, contract)
			wantRoleContractRefusal(t, answer, "checker", contract, added, "pod image")
			if stored := h.stored(token); stored.Session != "" || len(stored.CapabilityHash) > 0 || stored.PluginContract != 0 {
				t.Errorf("the refused registration left the claim the session %q, a capability of %d bytes and the "+
					"contract %d, want none: it is refused before its machine records it",
					stored.Session, len(stored.CapabilityHash), stored.PluginContract)
			}
		})
	}
}

// A claim of a role of the deployment registering from a plugin below deploymentRolesContract's
// entry, on a daemon that can relaunch it onto the current plugin, is left to its machine: the
// refusal of a role of the deployment does not answer it. The machine records the registration,
// relaunches the process onto the current plugin, which reads the role, and refuses it with the
// stale-plugin sentence (supervise's staleRegistration).
func TestARelaunchableCheckerOnAnOlderPluginIsAnsweredByItsMachine(t *testing.T) {
	t.Parallel()
	contract := entryNumber(deploymentRolesContract) - 1
	h := newHarnessIn(t, true, checkerDeployment())
	token, answer := checkerRegistered(t, h, contract)
	wantRefusal(t, answer, http.StatusConflict, claim.StalePluginContract(contract, DaemonAPIVersion()).Message)
	if stored := h.stored(token); stored.PluginContract != contract {
		t.Errorf("the claim records the plugin contract %d, want %d: its machine records the registration "+
			"before it refuses it", stored.PluginContract, contract)
	}
}

// The compatibility refusal must preserve the response shape and identify the role, both
// contract numbers and the applicable remedy, without pinning its explanatory prose.
func wantRoleContractRefusal(t *testing.T, answer *httptest.ResponseRecorder, role string, got, required int, remedy string) {
	t.Helper()
	if answer.Code != http.StatusConflict {
		t.Fatalf("the registration = %d %s, want 409", answer.Code, answer.Body)
	}
	var body map[string]string
	decodeInto(t, answer, &body)
	if len(body) != 1 || body["error"] == "" {
		t.Fatalf("the compatibility refusal = %s, want only its error sentence", answer.Body)
	}
	for _, value := range []string{role, fmt.Sprint(got), fmt.Sprint(required), remedy} {
		if !strings.Contains(body["error"], value) {
			t.Errorf("the refusal %q does not identify %q", body["error"], value)
		}
	}
}
