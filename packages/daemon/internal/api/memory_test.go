package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func drawnAt(t *testing.T, experiment string) string {
	t.Helper()
	for _, row := range populatedState(t).Issues["LEGION-208"].Assignments {
		if row.Experiment == experiment && row.DrawnAt != nil {
			return row.DrawnAt.UTC().Format(time.RFC3339)
		}
	}
	t.Fatalf("the populated state's LEGION-208 holds no drawn %s answer; this test proves nothing", experiment)
	return ""
}

func issueViews(t *testing.T, body []byte) map[string]map[string]any {
	t.Helper()
	var state struct {
		Issues map[string]map[string]any `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	return state.Issues
}

// An issue's memory group is its tree's: the root that was drawn and every issue under it carry
// the group, the mode it was drawn under and the instant of the draw, and an issue of a tree no
// draw has reached carries none of the three, which `omitempty` leaves off the wire rather than
// writing as empty strings a strict reader would refuse.
func TestTheStateShowsEveryIssueItsTreesMemoryDraw(t *testing.T) {
	body := stateFrom(t, populatedState(t), "192.0.2.1:41000", podClaims(DaemonAPIVersion()))
	issues := issueViews(t, body)

	for _, key := range []string{"LEGION-208", "LEGION-209"} {
		view, shown := issues[key]
		if !shown {
			t.Fatalf("the state %s carries no issue %s", body, key)
		}
		want := map[string]any{
			"memoryGroup":    "memory",
			"memoryDrawMode": "random",
			"memoryDrawnAt":  drawnAt(t, "memory"),
		}
		for field, value := range want {
			if view[field] != value {
				t.Errorf("%s's %s = %v, want its tree's %v", key, field, view[field], value)
			}
		}
	}
	for _, field := range []string{"memoryGroup", "memoryDrawMode", "memoryDrawnAt"} {
		if value, carried := issues["LEGION-210"][field]; carried {
			t.Errorf("LEGION-210, which no draw reached, carries %s = %v", field, value)
		}
	}
}

var contract46Issue = []string{
	"key", "generation", "phase", "status", "repo", "defaultBranch", "holdReason", "architect",
	"workers", "pullRequest", "designGate", "slot", "waitingOn", "check",
}

var (
	recordFieldClaimKeys = []string{
		"servingGeneration", "updateReasons", "providerErrorRun", "pendingTask", "failure", "pendingCause",
	}
	recordFieldIssueKeys = []string{"heldFrom", "lingerUntil", "ancestry"}
	recordFieldKeys      = slices.Concat(recordFieldClaimKeys, recordFieldIssueKeys)
)

// A credential shapes no answer, so it knows a plugin by the pod the request came from: a pod
// whose claims record a contract below memoryContract is served issues with only the keys the last
// strict reader before it knows, and the rest of the body as it is, save that, being below
// deploymentRolesContract too, it is served an issue at step as implementing and no claim or wake
// of a role of the deployment. The downgrades this case walks
// compose, band by band, as the rows of the table below say, the line-kind value strip
// (withoutWaitingOnIssue) finding nothing to take here: each pod of this case records one
// contract, so a word of 85 is admitted or has left with its band, and the fixture stands no
// member of the kind 132 added (waiting_on_issue_test.go reads that word). A pod below 46 is served
// none of the keys a row of stateNarrowings strips, a pod in a band is served the keys of every row
// at or below that band's contract and none of a later row's — so a pod from 55 up is served the
// gated steps of every root but the two whose step stands on an ancestor's basis, which
// gateBasisContract's row takes — and a pod at this daemon's declared contract (DaemonAPIVersion),
// a pod whose claims record no contract and a caller in no pod — the operator's `legion state`,
// whose memory line reads the draws, whose experiment lines read the assignments, whose queue line
// reads the wakes, whose tool-call line reads the step records and whose merge-wait line reads the
// waits — are served all of them, the basis and every root's `treeRuns` with the rest.
func TestTheStateRouteServesAPodItsPluginContractsIssues(t *testing.T) {
	full := stateFrom(t, withGoldenProjectRelease(populatedState(t)), "192.0.2.1:41000", podClaims(memoryContract-1))
	fullWakes, fullCarried := wakesServed(t, full)
	fields := []string{"memoryGroup", "updateRound", "gatedSteps", "waitingLine", "leakCheckCause", TreeMovedAtField, QuietHoursField,
		"assignments", "apps", "treeRuns", "basis", string(GatedStepOpenOnBasis), string(GatedStepPendingOnBasis), "dispatchCredential",
		"phaseEntryRole", "projectRelease"}
	for _, field := range append(fields, recordFieldKeys...) {
		field := `"` + field + `"`
		if !strings.Contains(string(full), field) {
			t.Fatalf("the fixture's state %s carries no %s; this test proves nothing", full, field)
		}
	}
	fullCount, fullCounted := claimsToRefreshServed(t, full)
	if !fullCarried || len(fullWakes) == 0 {
		t.Fatalf("the fixture's state %s carries no waiting wake; this test proves nothing", full)
	}
	if !fullCounted || fullCount == 0 {
		t.Fatalf("the fixture's state %s says the refresh lane has nothing left; this test proves nothing", full)
	}
	for _, tc := range []struct {
		name       string
		remote     string
		claims     []supervise.Claim
		memory     bool
		trees      bool
		rounds     bool
		steps      bool
		wakes      bool
		retired    bool
		stall      bool
		line       bool
		moves      bool
		refresh    bool
		contract   int
		failure    bool
		assigned   bool
		answers    bool
		leak       bool
		entries    bool
		entryRole  bool
		held       bool
		quiet      bool
		wait       bool
		times      bool
		apps       bool
		credential bool
		repos      bool
		plans      bool
		release    bool
		correction bool
		priority   bool
		roles      bool
		seq        bool
		waits      bool
		caches     bool
		giveUps    bool
		basis      bool
	}{
		{name: "a pod whose plugin is a contract behind", remote: statePodAddr + ":41000", claims: podClaims(memoryContract - 1), rounds: true, contract: memoryContract - 1},
		{name: "a pod below PodUpdateContract, below every narrowing", remote: statePodAddr + ":41000", claims: podClaims(supervise.PodUpdateContract - 1), contract: supervise.PodUpdateContract - 1},
		{name: "the same pod asking over IPv6", remote: "[::ffff:" + statePodAddr + "]:41000", claims: podClaims(memoryContract - 1), rounds: true, contract: memoryContract - 1},
		{name: "a pod at memoryContract", remote: statePodAddr + ":41000", claims: podClaims(memoryContract), memory: true, rounds: true, contract: memoryContract},
		{name: "a pod at treeContract", remote: statePodAddr + ":41000", claims: podClaims(treeContract), memory: true, trees: true, rounds: true, contract: treeContract},
		{name: "a pod at wakesWaitingContract", remote: statePodAddr + ":41000", claims: podClaims(wakesWaitingContract), memory: true, trees: true, rounds: true, wakes: true, contract: wakesWaitingContract},
		{name: "a pod at gatedStepsContract", remote: statePodAddr + ":41000", claims: podClaims(gatedStepsContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, contract: gatedStepsContract},
		{name: "a pod at retiredStrandedContract", remote: statePodAddr + ":41000", claims: podClaims(retiredStrandedContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, contract: retiredStrandedContract},
		{name: "a pod at stallRecordContract", remote: statePodAddr + ":41000", claims: podClaims(stallRecordContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, contract: stallRecordContract},
		{name: "a pod at waitingLineContract", remote: statePodAddr + ":41000", claims: podClaims(waitingLineContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, contract: waitingLineContract},
		{name: "a pod at backwardMovesContract", remote: statePodAddr + ":41000", claims: podClaims(backwardMovesContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, contract: backwardMovesContract},
		{name: "a pod at claimsToRefreshContract", remote: statePodAddr + ":41000", claims: podClaims(claimsToRefreshContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, contract: claimsToRefreshContract},
		{name: "a pod at recordFieldsContract", remote: statePodAddr + ":41000", claims: podClaims(recordFieldsContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, contract: recordFieldsContract},
		{name: "a pod at whyAndLineFieldsContract", remote: statePodAddr + ":41000", claims: podClaims(whyAndLineFieldsContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, contract: whyAndLineFieldsContract},
		{name: "a pod at leakCheckCauseContract", remote: statePodAddr + ":41000", claims: podClaims(leakCheckCauseContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, contract: leakCheckCauseContract},
		{name: "a pod at phaseEntriesContract", remote: statePodAddr + ":41000", claims: podClaims(phaseEntriesContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, contract: phaseEntriesContract},
		{name: "a pod at heldContract", remote: statePodAddr + ":41000", claims: podClaims(heldContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, contract: heldContract},
		{name: "a pod at quietTimeContract", remote: statePodAddr + ":41000", claims: podClaims(quietTimeContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, contract: quietTimeContract},
		{name: "a pod at waitingOnIssueContract", remote: statePodAddr + ":41000", claims: podClaims(waitingOnIssueContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, contract: waitingOnIssueContract},
		{name: "a pod at mergeWaitContract", remote: statePodAddr + ":41000", claims: podClaims(mergeWaitContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: mergeWaitContract},
		{name: "a pod at assignmentsContract", remote: statePodAddr + ":41000", claims: podClaims(assignmentsContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, assigned: true, contract: assignmentsContract},
		{name: "a pod just below entryTimesContract", remote: statePodAddr + ":41000", claims: podClaims(entryTimesContract - 1), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, assigned: true, contract: entryTimesContract - 1},
		{name: "a pod at entryTimesContract", remote: statePodAddr + ":41000", claims: podClaims(entryTimesContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, assigned: true, times: true, contract: entryTimesContract},
		{name: "a pod just below repositoryAppsContract", remote: statePodAddr + ":41000", claims: podClaims(repositoryAppsContract - 1), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, assigned: true, times: true, contract: repositoryAppsContract - 1},
		{name: "a pod at repositoryAppsContract", remote: statePodAddr + ":41000", claims: podClaims(repositoryAppsContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, assigned: true, times: true, apps: true, contract: repositoryAppsContract},
		{name: "a pod just below pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract - 1), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, assigned: true, times: true, apps: true, contract: pauseContract - 1},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, assigned: true, times: true, apps: true, contract: pauseContract},
		{name: "a pod just below shapedAnswersContract", remote: statePodAddr + ":41000", claims: podClaims(shapedAnswersContract - 1), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, assigned: true, times: true, apps: true, contract: shapedAnswersContract - 1},
		{name: "a pod at this contract", remote: statePodAddr + ":41000", claims: podClaims(DaemonAPIVersion()), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, entryRole: true, held: true, quiet: true, wait: true, assigned: true, times: true, apps: true, repos: true, plans: true, correction: true, priority: true, roles: true, waits: true, seq: true, caches: true, giveUps: true, release: true, contract: DaemonAPIVersion(), basis: true, credential: true},
		{name: "a pod whose claims record no contract", remote: statePodAddr + ":41000", claims: podClaims(0), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, entryRole: true, held: true, quiet: true, wait: true, assigned: true, times: true, apps: true, repos: true, plans: true, correction: true, priority: true, roles: true, waits: true, seq: true, caches: true, giveUps: true, release: true, contract: DaemonAPIVersion(), basis: true, credential: true},
		{name: "a caller in no pod", remote: "192.0.2.1:41000", claims: podClaims(memoryContract - 1), memory: true, trees: true, rounds: true, wakes: true, steps: true, retired: true, stall: true, line: true, moves: true, refresh: true, failure: true, answers: true, leak: true, entries: true, entryRole: true, held: true, quiet: true, wait: true, assigned: true, times: true, apps: true, repos: true, plans: true, correction: true, priority: true, roles: true, waits: true, seq: true, caches: true, giveUps: true, release: true, contract: DaemonAPIVersion(), basis: true, credential: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := stateFrom(t, withGoldenProjectRelease(populatedState(t)), tc.remote, tc.claims)

			drawn := map[string]bool{"LEGION-208": true, "LEGION-209": true, "LEGION-220": true}
			gated := map[string]bool{"LEGION-207": true, "LEGION-208": true, "LEGION-210": true, "LEGION-211": true, "LEGION-212": true,
				"LEGION-214": true, "LEGION-215": true, "LEGION-216": true, "LEGION-218": true, "LEGION-219": true, "LEGION-240": true, "LEGION-241": true}
			onBasis := map[string]bool{"LEGION-207": true, "LEGION-214": true}
			lined := map[string]bool{"LEGION-211": true, "LEGION-212": true, "LEGION-216": true}
			measured := map[string]bool{"LEGION-208": true, "LEGION-209": true, "LEGION-210": true, "LEGION-211": true, "LEGION-212": true,
				"LEGION-215": true, "LEGION-216": true, "LEGION-218": true, "LEGION-219": true, "LEGION-220": true, "LEGION-240": true, "LEGION-241": true}
			assigned := map[string]bool{"LEGION-208": true, "LEGION-209": true, "LEGION-210": true, "LEGION-220": true}
			entried := map[string]bool{"LEGION-208": true, "LEGION-211": true, "LEGION-218": true, "LEGION-219": true, "LEGION-220": true, "LEGION-240": true}
			timed := map[string]bool{"LEGION-208": true}
			stalled := map[string]bool{"LEGION-210": true, "LEGION-219": true}
			waits := map[string]bool{"LEGION-218": true, "LEGION-219": true}
			for key, view := range issueViews(t, body) {
				carries := view["memoryGroup"] != nil || view["memoryDrawMode"] != nil || view["memoryDrawnAt"] != nil
				if want := tc.memory && drawn[key]; carries != want {
					t.Errorf("issue %s of %s carries a memory draw = %v, want %v", key, body, carries, want)
				}
				if carries, want := view["gatedSteps"] != nil, tc.steps && gated[key] && (tc.basis || !onBasis[key]); carries != want {
					t.Errorf("issue %s of %s carries gated steps = %v, want %v", key, body, carries, want)
				}
				if carries, want := view["treeRuns"] != nil, tc.basis && gated[key]; carries != want {
					t.Errorf("issue %s of %s carries treeRuns = %v, want %v", key, body, carries, want)
				}
				if carries, want := view["waitingLine"] != nil, tc.line && lined[key]; carries != want {
					t.Errorf("issue %s of %s carries a place in the waiting line = %v, want %v", key, body, carries, want)
				}
				if carries, want := view["assignments"] != nil, tc.assigned && assigned[key]; carries != want {
					t.Errorf("issue %s of %s carries its experiment assignments = %v, want %v", key, body, carries, want)
				}
				carriesEntries := view["phaseEntry"] != nil || view["givenEntry"] != nil
				if want := tc.entries && entried[key]; carriesEntries != want {
					t.Errorf("issue %s of %s carries the two phase entry numbers = %v, want %v", key, body, carriesEntries, want)
				}
				if carries, want := view[MergeWaitField] != nil, tc.wait && waits[key]; carries != want {
					t.Errorf("issue %s of %s carries what its round waits on from GitHub = %v, want %v", key, body, carries, want)
				}
				carriesQuiet := view[TreeMovedAtField] != nil || view[QuietHoursField] != nil
				if want := tc.quiet && measured[key]; carriesQuiet != want {
					t.Errorf("issue %s of %s carries its tree's quiet time = %v, want %v", key, body, carriesQuiet, want)
				}
				carriesTimes := view["entryQueuedAt"] != nil || view["entryConfirmedAt"] != nil
				if want := tc.times && timed[key]; carriesTimes != want {
					t.Errorf("issue %s of %s carries the two entry times = %v, want %v", key, body, carriesTimes, want)
				}
				if carries, want := view["architectStalls"] != nil, tc.times && stalled[key]; carries != want {
					t.Errorf("issue %s of %s carries the architect-stalled arms = %v, want %v", key, body, carries, want)
				}
				if tc.memory {
					continue
				}
				for field := range view {
					if !slices.Contains(contract46Issue, field) {
						t.Errorf("issue view %v carries %q, which the strict reader before memoryContract refuses", view, field)
					}
				}
			}
			if rounds := strings.Contains(string(body), `"updateRound"`); rounds != tc.rounds {
				t.Errorf("the state %s carries an update round = %v, want %v", body, rounds, tc.rounds)
			}
			if moves := strings.Contains(string(body), `"`+backwardMovesField+`"`); moves != tc.moves {
				t.Errorf("the state %s carries a worker's counts of the moves back = %v, want %v", body, moves, tc.moves)
			}
			if leak := strings.Contains(string(body), `"leakCheckCause"`); leak != tc.leak {
				t.Errorf("the state %s carries a claim view's leakCheckCause = %v, want %v", body, leak, tc.leak)
			}
			for _, key := range recordFieldKeys {
				if carries := strings.Contains(string(body), `"`+key+`"`); carries != tc.failure {
					t.Errorf("the state %s carries %q, one of the nine keys of the decided record, = %v, want %v",
						body, key, carries, tc.failure)
				}
			}
			wakes, carried := wakesServed(t, body)
			if carried != tc.wakes {
				t.Errorf("the state %s carries the `wakesWaiting` key = %v, want %v; the reader before wakesWaitingContract refuses it, empty as much as filled", body, carried, tc.wakes)
			}
			if tc.wakes && len(wakes) != len(fullWakes) {
				t.Errorf("the state %s names %d of the wakes the pacing holds, want the fixture's %d", body, len(wakes), len(fullWakes))
			}
			count, counted := claimsToRefreshServed(t, body)
			if counted != tc.refresh {
				t.Errorf("the state %s carries the `%s` key = %v, want %v; the reader before claimsToRefreshContract refuses it, 0 as much as a number", body, ClaimsToRefreshField, counted, tc.refresh)
			}
			if tc.refresh && count != fullCount {
				t.Errorf("the state %s says the lane has %d claims left, want the fixture's %d", body, count, fullCount)
			}
			if carries := strings.Contains(string(body), `"projectRelease"`); carries != tc.release {
				t.Errorf("the state %s carries the project's release = %v, want %v", body, carries, tc.release)
			}
			if _, carried := stateSeqServed(t, body); carried != tc.seq {
				t.Errorf("the state %s carries daemon.stateSeq = %v, want %v; the reader before entryNumber(stateSeqContract) refuses it", body, carried, tc.seq)
			}

			base := full
			if !tc.repos {
				base = withRepositoriesAt152(t, full)
			}
			var want, got map[string]any
			if err := json.Unmarshal(base, &want); err != nil {
				t.Fatal(err)
			}
			if !tc.roles {
				servedWithoutDeploymentRoles(want)
			}
			if !tc.wakes {
				delete(want, "wakesWaiting")
			}
			if !tc.refresh {
				delete(want, ClaimsToRefreshField)
			}
			if !tc.credential {
				delete(want, "dispatchCredential")
			}
			if !tc.giveUps {
				delete(want, "intakeGiveUps")
			}
			delete(want, "contract")
			if tc.contract < entryNumber(p0BoundContract) {
				admission := want["admission"].(map[string]any)
				delete(admission, "p0Holders")
				delete(admission, "p0Bound")
				if issues, carries := want["issues"].(map[string]any); carries {
					for _, issue := range issues {
						delete(issue.(map[string]any), "resolvedPriority")
						delete(issue.(map[string]any), "priorityFrom")
					}
				}
			}
			if !tc.release {
				delete(want, "projectRelease")
			}
			if !tc.caches {
				stripCachesSources(want)
			}
			if tc.contract < entryNumber(slotsReadingContract) {
				withoutSlotsReadingKeys(want)
			}
			if !tc.retired {
				want["strandedClaims"] = strandedWithoutRetired(t, want["strandedClaims"])
			}
			if !tc.trees {
				delete(want["admission"].(map[string]any), "trees")
			}
			if !tc.held {
				delete(want["admission"].(map[string]any), "held")
			}
			if !tc.seq {
				delete(want["daemon"].(map[string]any), "stateSeq")
				delete(want["daemon"].(map[string]any), "stateId")
				delete(want["daemon"].(map[string]any), "stateRun")
			}
			for _, issue := range want["issues"].(map[string]any) {
				issue := issue.(map[string]any)
				if !tc.memory {
					delete(issue, "memoryGroup")
					delete(issue, "memoryDrawMode")
					delete(issue, "memoryDrawnAt")
				}
				if !tc.trees {
					delete(issue, "tree")
				}
				if !tc.steps {
					delete(issue, "gatedSteps")
				}
				if !tc.line {
					delete(issue, "waitingLine")
				}
				if !tc.failure {
					for _, key := range recordFieldIssueKeys {
						delete(issue, key)
					}
				}
				if !tc.correction {
					stripRepositoryCorrection(issue)
				}
				if !tc.waits {
					delete(issue, "startWaitsForPod")
				}
				if !tc.assigned {
					delete(issue, "assignments")
				}
				if rows, carried := issue["assignments"].([]any); carried && !tc.plans {
					for _, row := range rows {
						delete(row.(map[string]any), "plan")
					}
				}
				if tc.contract < podHoldContract {
					delete(issue, "podHold")
				}
				if !tc.priority {
					stripPriority(issue)
				}
				if !tc.answers {
					stripAnswerKeys(issue)
				}
				if !tc.quiet {
					delete(issue, TreeMovedAtField)
					delete(issue, QuietHoursField)
				}
				if !tc.basis {
					stripBasisKeys(issue)
				}
				if !tc.entries {
					delete(issue, "phaseEntry")
					delete(issue, "givenEntry")
				}
				if !tc.entryRole {
					delete(issue, "phaseEntryRole")
				}
				if !tc.wait {
					delete(issue, MergeWaitField)
				}
				if !tc.times {
					delete(issue, "entryQueuedAt")
					delete(issue, "entryConfirmedAt")
					delete(issue, "architectStalls")
				}
				for _, worker := range issue["workers"].(map[string]any) {
					if !tc.moves {
						delete(worker.(map[string]any), backwardMovesField)
					}
				}
				for _, view := range decodedClaimViews(issue) {
					if !tc.rounds {
						delete(view, "updateRound")
						delete(view, "updateHead")
					}
					if !tc.stall {
						delete(view, "step")
					}
					if tc.contract < shapedAnswersContract {
						for _, key := range roundReportKeys {
							delete(view, key)
						}
					}
					if !tc.failure {
						for _, key := range recordFieldClaimKeys {
							delete(view, key)
						}
					}
					if !tc.leak {
						delete(view, "leakCheckCause")
					}
				}
			}
			servedShape(want, tc.contract)
			if !tc.apps {
				stripRepositoryApps(want)
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			delete(want, "lowestPluginContract")
			delete(got, "lowestPluginContract")
			if mark, carried := got["contract"]; carried != tc.failure {
				t.Errorf("the state %s carries the mark %v = %v, want %v: it rides under the contract of the decided record",
					body, mark, carried, tc.failure)
			}
			if credential, carried := got["dispatchCredential"]; carried != tc.credential {
				t.Errorf("the state %s carries the daemon's Dispatch credential %v = %v, want %v", body, credential, carried, tc.credential)
			}
			delete(got, "contract")
			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(got)
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("state = %s, want the full state without the stripped keys, %s", gotJSON, wantJSON)
			}
		})
	}
}

// The body a pod a contract behind is served is a copy: the next caller of the same daemon, at
// this contract, is served the state as the source answered it, memory draws and all.
func TestTheStateServedToAPodBeforeTheMemoryContractLeavesTheNextCallersStateWhole(t *testing.T) {
	handler := stateServer(t, populatedState(t), podClaims(memoryContract-1))

	behind := stateAsked(t, handler, statePodAddr+":41000")
	operator := stateAsked(t, handler, "192.0.2.1:41000")

	if strings.Contains(string(behind), `"memoryGroup"`) {
		t.Fatalf("the pod a contract behind was served %s, want no memoryGroup", behind)
	}
	if !strings.Contains(string(operator), `"memoryGroup"`) {
		t.Fatalf("the operator was served %s, want the memory draw the state carries", operator)
	}
}

// memoryContract is the contract whose entry in version.go added the three fields, and this
// daemon's own contract is never below it: a caller at this contract is served them.
func TestTheMemoryContractIsTheContractThatAddedTheFields(t *testing.T) {
	const addedMemory = 49
	if memoryContract != addedMemory {
		t.Fatalf("memoryContract = %d, want %d, the contract whose entry in version.go added the issues' memory group",
			memoryContract, addedMemory)
	}
	if memoryContract > DaemonAPIVersion() {
		t.Fatalf("memoryContract = %d, above DaemonAPIVersion %d: no caller could be served the fields",
			memoryContract, DaemonAPIVersion())
	}
}

// wakesWaitingContract is the contract whose entry in version.go added the key, and this daemon's
// own contract is never below it: a caller at this contract is served it. The bands this constant
// cuts with supervise.PodUpdateContract, memoryContract and treeContract are what the table above
// walks, so a constant that moves is a band that moves with it.
func TestTheWakesWaitingContractIsTheContractThatAddedTheKey(t *testing.T) {
	const addedWakesWaiting = 53
	if wakesWaitingContract != addedWakesWaiting {
		t.Fatalf("wakesWaitingContract = %d, want %d, the contract whose entry in version.go added `wakesWaiting`",
			wakesWaitingContract, addedWakesWaiting)
	}
	if wakesWaitingContract > DaemonAPIVersion() {
		t.Fatalf("wakesWaitingContract = %d, above DaemonAPIVersion %d: no caller could be served the key",
			wakesWaitingContract, DaemonAPIVersion())
	}
}
