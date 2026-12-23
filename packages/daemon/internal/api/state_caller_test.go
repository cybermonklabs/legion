package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	statePodUID   = "7f0c2f9a-6a4b-4f2e-9a1c-2f0d5a3b7e11"
	statePodAddr  = "10.1.24.6"
	statePodIssue = "LEGION-208"
)

var contract45ClaimView = []string{"session", "state", "locator", "capabilities", "pluginContract"}

func stateServer(t *testing.T, state State, claims []supervise.Claim) http.Handler {
	t.Helper()
	return NewServer("127.0.0.1", 8437, stateOptions(state, claims)).Handler
}

func stateOptions(state State, claims []supervise.Claim) Options {
	return Options{
		Steps: config.DesignGateRootIssues.Steps(), OperatorToken: testOperatorToken,
		State: fakeSource{state: state, claims: claims}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		CallerPod: fixturePodOf,
	}
}

func asked(t *testing.T, handler http.Handler, remote, target string, contract int) *httptest.ResponseRecorder {
	t.Helper()
	request := operatorRead(target)
	request.RemoteAddr = remote
	if contract > 0 {
		request.Header.Set(pluginContractHeader, strconv.Itoa(contract))
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func stateAsked(t *testing.T, handler http.Handler, remote string) []byte {
	t.Helper()
	return stateStating(t, handler, remote, 0)
}

func stateFrom(t *testing.T, state State, remote string, claims []supervise.Claim) []byte {
	t.Helper()
	return stateAsked(t, stateServer(t, state, claims), remote)
}

func podClaims(contract int) []supervise.Claim {
	return []supervise.Claim{
		claimInPod("legion-legion-legion-208-planner", statePodUID, contract),
		claimInPod("legion-legion-legion-208-implementer", statePodUID, contract),
		claimInPod("legion-legion-legion-210-planner", "4b8e1d60-3c92-4f7a-ae15-8d0c2b5f6a34", DaemonAPIVersion()),
	}
}

func claimInPod(token claim.Token, pod string, contract int) supervise.Claim {
	return supervise.Claim{Token: token, State: supervise.StateReady, PluginContract: contract, Locator: &runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: pod + "/1",
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-legion-208", PodUID: pod, Container: "roles", Generation: 1},
	}}
}

func wakesServed(t *testing.T, body []byte) (wakes []map[string]any, carried bool) {
	t.Helper()
	var state struct {
		WakesWaiting json.RawMessage `json:"wakesWaiting"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	if state.WakesWaiting == nil {
		return nil, false
	}
	if err := json.Unmarshal(state.WakesWaiting, &wakes); err != nil {
		t.Fatalf("decode wakesWaiting %s: %v", state.WakesWaiting, err)
	}
	return wakes, true
}

func claimsToRefreshServed(t *testing.T, body []byte) (count int, carried bool) {
	t.Helper()
	var state map[string]json.RawMessage
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	raw, carried := state[ClaimsToRefreshField]
	if !carried {
		return 0, false
	}
	if err := json.Unmarshal(raw, &count); err != nil {
		t.Fatalf("decode %s %s: %v", ClaimsToRefreshField, raw, err)
	}
	return count, true
}

func claimViews(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	var state struct {
		Issues map[string]struct {
			Architect map[string]any `json:"architect"`
			Workers   map[string]struct {
				Claim map[string]any `json:"claim"`
			} `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	var views []map[string]any
	for _, issue := range state.Issues {
		if issue.Architect != nil {
			views = append(views, issue.Architect)
		}
		for _, worker := range issue.Workers {
			views = append(views, worker.Claim)
		}
	}
	return views
}

func withoutQuietKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		issue := issue.(map[string]any)
		delete(issue, TreeMovedAtField)
		delete(issue, QuietHoursField)
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its quiet times: %v", body, err)
	}
	return encoded
}

func withoutAssignmentKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		delete(issue.(map[string]any), "assignments")
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its assignments: %v", body, err)
	}
	return encoded
}

func withoutAssignmentPlanKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		rows, _ := issue.(map[string]any)["assignments"].([]any)
		for _, row := range rows {
			delete(row.(map[string]any), "plan")
		}
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its assignments' plan: %v", body, err)
	}
	return encoded
}

func withoutPriorityKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		stripPriority(issue.(map[string]any))
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its priorities: %v", body, err)
	}
	return encoded
}

func stripPriority(issue map[string]any) {
	delete(issue, "priority")
	if line, carried := issue["waitingLine"].(map[string]any); carried {
		delete(line, "priority")
	}
}

func stripRepositoryCorrection(issue map[string]any) {
	for _, key := range repositoryCorrectionKeys {
		delete(issue, key)
	}
}

func withoutMergeWaitKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		delete(issue.(map[string]any), MergeWaitField)
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its merge waits: %v", body, err)
	}
	return encoded
}

func withoutEntryTimeKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		issue := issue.(map[string]any)
		delete(issue, "entryQueuedAt")
		delete(issue, "entryConfirmedAt")
		delete(issue, "architectStalls")
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its entry times: %v", body, err)
	}
	return encoded
}

func withoutStateSeqKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	daemon := served["daemon"].(map[string]any)
	delete(daemon, "stateSeq")
	delete(daemon, "stateId")
	delete(daemon, "stateRun")
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its state sequence, store id and run: %v", body, err)
	}
	return encoded
}

func withoutPodHoldKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		delete(issue.(map[string]any), "podHold")
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its pod holds: %v", body, err)
	}
	return encoded
}

func withoutCorrectionKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		stripRepositoryCorrection(issue.(map[string]any))
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its repository corrections: %v", body, err)
	}
	return encoded
}

func withoutStartWaitsForPodKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		delete(issue.(map[string]any), "startWaitsForPod")
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without the starts that wait for their pod: %v", body, err)
	}
	return encoded
}

func stripCachesSources(served map[string]any) {
	for _, row := range served["capabilities"].([]any) {
		if row := row.(map[string]any); row["source"] == cachesSource {
			delete(row, "source")
		}
	}
}

func withoutCachesSources(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	stripCachesSources(served)
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its caches' source: %v", body, err)
	}
	return encoded
}

func stripRepositoryApps(state map[string]any) {
	repositories := state["repositories"].(map[string]any)
	for _, list := range []string{"mapped", "refused"} {
		for _, entry := range repositories[list].([]any) {
			delete(entry.(map[string]any), "apps")
		}
	}
}

func withoutRepositoryAppsKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	stripRepositoryApps(served)
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its repositories' apps: %v", body, err)
	}
	return encoded
}

func withoutProjectReleaseKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	delete(served, "projectRelease")
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its project release: %v", body, err)
	}
	return encoded
}

func withoutSlotsReadingBody(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	withoutSlotsReadingKeys(served)
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its slots reading: %v", body, err)
	}
	return encoded
}

func withoutHeldKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	delete(served["admission"].(map[string]any), "held")
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its held list: %v", body, err)
	}
	return encoded
}

func withoutDispatchCredentialKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	delete(served, "dispatchCredential")
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its Dispatch credential: %v", body, err)
	}
	return encoded
}

func withoutIntakeGiveUpsKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	delete(served, "intakeGiveUps")
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its give-ups: %v", body, err)
	}
	return encoded
}

func withoutEntryKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		issue := issue.(map[string]any)
		delete(issue, "phaseEntry")
		delete(issue, "givenEntry")
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its entry numbers: %v", body, err)
	}
	return encoded
}

func withoutEntryRoleKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		delete(issue.(map[string]any), "phaseEntryRole")
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its phaseEntryRole: %v", body, err)
	}
	return encoded
}

func withoutLeakCheckCauses(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		issue := issue.(map[string]any)
		for _, view := range decodedClaimViews(issue) {
			delete(view, "leakCheckCause")
		}
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its leak-check causes: %v", body, err)
	}
	return encoded
}

func stripAnswerKeys(issue map[string]any) {
	delete(issue, "why")
	if line, carried := issue["waitingLine"].(map[string]any); carried {
		for name := range line {
			if name != "place" && name != "length" {
				delete(line, name)
			}
		}
	}
}

func withoutAnswerKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		stripAnswerKeys(issue.(map[string]any))
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its answers: %v", body, err)
	}
	return encoded
}

func stripBasisKeys(issue map[string]any) {
	delete(issue, "treeRuns")
	steps, _ := issue["gatedSteps"].([]any)
	for _, step := range steps {
		switch step.(map[string]any)["status"] {
		case string(GatedStepOpenOnBasis), string(GatedStepPendingOnBasis):
			delete(issue, "gatedSteps")
			return
		}
	}
}

func withoutBasisKeys(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	for _, issue := range served["issues"].(map[string]any) {
		stripBasisKeys(issue.(map[string]any))
	}
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its basis: %v", body, err)
	}
	return encoded
}

func withRepositoriesAt152(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]json.RawMessage
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	var block RepositoriesView
	if err := json.Unmarshal(served["repositories"], &block); err != nil {
		t.Fatalf("decode the state's repositories %s: %v", served["repositories"], err)
	}
	block.narrowed = true
	narrowed, err := json.Marshal(block)
	if err != nil {
		t.Fatalf("encode the repositories %+v in contract 152's shape: %v", block, err)
	}
	served["repositories"] = narrowed
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s with its repositories in contract 152's shape: %v", body, err)
	}
	return encoded
}

func servedAt(t *testing.T, body []byte, contract int) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	if contract < shapedAnswersContract {
		for _, issue := range served["issues"].(map[string]any) {
			issue := issue.(map[string]any)
			for _, view := range decodedClaimViews(issue) {
				for _, key := range roundReportKeys {
					delete(view, key)
				}
			}
		}
	}
	servedShape(served, contract)
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s as contract %d is served it: %v", body, contract, err)
	}
	return encoded
}

// A plugin below supervise.PodUpdateContract reads the state with a schema that knows no
// `updateRound` or `updateHead` and refuses the whole body for either, which is every legion
// tool call of a worker the update round is still serving (read_record, handoff_complete). A
// credential shapes no answer, so it knows that plugin by the pod the request came from: a pod
// whose claims record a contract below supervise.PodUpdateContract is served claim views with
// only the keys contract 45 knows, and the rest of the body as it is — the trees, the wakes the
// pacing holds, the count of claims the refresh lane has left, the gated steps, the claim
// views' step record, the places in the admission line, the workers' counts of the moves back,
// each issue's two entry numbers and its `phaseEntryRole`, the issues the record holds in the
// workflow, each issue's tree quiet time, what each reviewing issue's round waits on from GitHub,
// each issue's experiment assignments, the two times of each issue's entry task, each
// repository's `apps`, the project's pause, each root's `treeRuns`, the gated steps of a root on an
// ancestor's basis, the four keys of a correction of an issue's repository, the daemon block's
// `stateSeq`, the repository caches' word for the source of their capability row and the intake's
// give-ups among the keys it is served without, its repositories block in the shape contract 152
// gave it, and each issue at step served as implementing with no claim of a role of the
// deployment, since such a pod is below every row of stateNarrowings and of valueStrips. The
// measure of a tree that has stopped is read in finer grain by quiet_time_test.go, the two times
// by architect_handshake_test.go and the sequence by state_seq_test.go. A pod at this contract, and a
// caller in no pod — the operator's `legion state`, whose open-rounds line reads both fields,
// whose queue line reads those wakes and whose tool-call line reads the step records — are served
// everything. The claims are the state snapshot's own, so there is no readable state whose
// caller's contract is unknown: a snapshot without them is no state, and the route refuses it.
func TestTheStateRouteServesAPodItsPluginContractsClaimViews(t *testing.T) {
	full := stateFrom(t, withGoldenProjectRelease(populatedState(t)), "192.0.2.1:41000", podClaims(supervise.PodUpdateContract-1))
	fullWakes, fullCarried := wakesServed(t, full)
	fullCalls, _ := stepsServed(t, full)
	fullCount, fullCounted := claimsToRefreshServed(t, full)
	if !strings.Contains(string(full), `"updateRound"`) || !strings.Contains(string(full), `"updateHead"`) ||
		len(fullCalls) == 0 || !fullCarried || len(fullWakes) == 0 || !fullCounted || fullCount == 0 {
		t.Fatalf("the fixture's state %s carries no update round, no step record, no waiting wake or no claim left to refresh; this test proves nothing", full)
	}

	for _, tc := range []struct {
		name       string
		remote     string
		claims     []supervise.Claim
		rounds     bool
		wakes      bool
		stall      bool
		refresh    bool
		answers    bool
		leak       bool
		entries    bool
		entryRole  bool
		held       bool
		quiet      bool
		wait       bool
		contract   int
		assigned   bool
		times      bool
		apps       bool
		credential bool
		repos      bool
		plans      bool
		correction bool
		priority   bool
		release    bool
		roles      bool
		seq        bool
		waits      bool
		caches     bool
		giveUps    bool
		basis      bool
	}{
		{name: "a pod whose plugin is a contract behind", remote: statePodAddr + ":41000", claims: podClaims(supervise.PodUpdateContract - 1)},
		{name: "the same pod asking over IPv6", remote: "[::ffff:" + statePodAddr + "]:41000", claims: podClaims(supervise.PodUpdateContract - 1)},
		{name: "a pod at recordFieldsContract", remote: statePodAddr + ":41000", claims: podClaims(recordFieldsContract), rounds: true, wakes: true, stall: true, refresh: true, contract: recordFieldsContract},
		{name: "a pod at whyAndLineFieldsContract", remote: statePodAddr + ":41000", claims: podClaims(whyAndLineFieldsContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, contract: whyAndLineFieldsContract},
		{name: "a pod at leakCheckCauseContract", remote: statePodAddr + ":41000", claims: podClaims(leakCheckCauseContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, contract: leakCheckCauseContract},
		{name: "a pod at phaseEntriesContract", remote: statePodAddr + ":41000", claims: podClaims(phaseEntriesContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, contract: phaseEntriesContract},
		{name: "a pod at heldContract", remote: statePodAddr + ":41000", claims: podClaims(heldContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, contract: heldContract},
		{name: "a pod at quietTimeContract", remote: statePodAddr + ":41000", claims: podClaims(quietTimeContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, contract: quietTimeContract},
		{name: "a pod at mergeWaitContract", remote: statePodAddr + ":41000", claims: podClaims(mergeWaitContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: mergeWaitContract},
		{name: "a pod at assignmentsContract", remote: statePodAddr + ":41000", claims: podClaims(assignmentsContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: assignmentsContract, assigned: true},
		{name: "a pod just below entryTimesContract", remote: statePodAddr + ":41000", claims: podClaims(entryTimesContract - 1), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: entryTimesContract - 1, assigned: true},
		{name: "a pod at entryTimesContract", remote: statePodAddr + ":41000", claims: podClaims(entryTimesContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: entryTimesContract, assigned: true, times: true},
		{name: "a pod just below repositoryAppsContract", remote: statePodAddr + ":41000", claims: podClaims(repositoryAppsContract - 1), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: repositoryAppsContract - 1, assigned: true, times: true},
		{name: "a pod at repositoryAppsContract", remote: statePodAddr + ":41000", claims: podClaims(repositoryAppsContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: repositoryAppsContract, assigned: true, times: true, apps: true},
		{name: "a pod just below pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract - 1), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: pauseContract - 1, assigned: true, times: true, apps: true},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, held: true, quiet: true, wait: true, contract: pauseContract, assigned: true, times: true, apps: true},
		{name: "a pod at the first contract whose builds state it", remote: statePodAddr + ":41000", claims: podClaims(shapedAnswersContract), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, entryRole: true, held: true, quiet: true, wait: true, contract: DaemonAPIVersion(), assigned: true, times: true, apps: true, repos: true, plans: true, correction: true, priority: true, roles: true, waits: true, seq: true, caches: true, giveUps: true, release: true, basis: true, credential: true},
		{name: "a pod at the project release entry's contract", remote: statePodAddr + ":41000", claims: podClaims(entryNumber(projectReleaseContract)), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, entryRole: true, held: true, quiet: true, wait: true, contract: DaemonAPIVersion(), assigned: true, times: true, apps: true, repos: true, plans: true, correction: true, priority: true, roles: true, waits: true, seq: true, caches: true, giveUps: true, release: true, basis: true, credential: true},
		{name: "a pod whose claims record no contract", remote: statePodAddr + ":41000", claims: podClaims(0), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, entryRole: true, held: true, quiet: true, wait: true, contract: DaemonAPIVersion(), assigned: true, times: true, apps: true, repos: true, plans: true, correction: true, priority: true, roles: true, waits: true, seq: true, caches: true, giveUps: true, release: true, basis: true, credential: true},
		{name: "a caller in no pod", remote: "192.0.2.1:41000", claims: podClaims(supervise.PodUpdateContract - 1), rounds: true, wakes: true, stall: true, refresh: true, answers: true, leak: true, entries: true, entryRole: true, held: true, quiet: true, wait: true, contract: DaemonAPIVersion(), assigned: true, times: true, apps: true, repos: true, plans: true, correction: true, priority: true, roles: true, waits: true, seq: true, caches: true, giveUps: true, release: true, basis: true, credential: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := stateFrom(t, withGoldenProjectRelease(populatedState(t)), tc.remote, tc.claims)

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
			if tc.rounds && tc.stall {
				want := full
				if !tc.answers {
					want = withoutAnswerKeys(t, want)
				}
				if !tc.leak {
					want = withoutLeakCheckCauses(t, want)
				}
				if !tc.entries {
					want = withoutEntryKeys(t, want)
				}
				if !tc.held {
					want = withoutHeldKey(t, want)
				}
				if !tc.quiet {
					want = withoutQuietKeys(t, want)
				}
				if !tc.wait {
					want = withoutMergeWaitKey(t, want)
				}
				if !tc.assigned {
					want = withoutAssignmentKeys(t, want)
				}
				if !tc.times {
					want = withoutEntryTimeKeys(t, want)
				}
				if !tc.repos {
					want = withRepositoriesAt152(t, want)
				}
				if !tc.apps {
					want = withoutRepositoryAppsKey(t, want)
				}
				if !tc.credential {
					want = withoutDispatchCredentialKey(t, want)
				}
				if !tc.plans {
					want = withoutAssignmentPlanKeys(t, want)
				}
				if !tc.correction {
					want = withoutCorrectionKeys(t, want)
				}
				if !tc.priority {
					want = withoutPriorityKeys(t, want)
				}
				if tc.contract < podHoldContract {
					want = withoutPodHoldKey(t, want)
				}
				if !tc.release {
					want = withoutProjectReleaseKey(t, want)
				}
				if !tc.roles {
					want = withoutDeploymentRoleKeys(t, want)
				}
				if !tc.seq {
					want = withoutStateSeqKey(t, want)
				}
				if !tc.waits {
					want = withoutStartWaitsForPodKey(t, want)
				}
				if !tc.entryRole {
					want = withoutEntryRoleKey(t, want)
				}
				if !tc.caches {
					want = withoutCachesSources(t, want)
				}
				if tc.contract < entryNumber(slotsReadingContract) {
					want = withoutSlotsReadingBody(t, want)
				}
				if !tc.giveUps {
					want = withoutIntakeGiveUpsKey(t, want)
				}
				if !tc.basis {
					want = withoutBasisKeys(t, want)
				}
				want = servedAt(t, want, tc.contract)
				if withoutLowestContract(t, body) != withoutLowestContract(t, want) {
					t.Fatalf("state = %s, want the state as this row's contract is served it, %s", body, want)
				}
				return
			}
			if !tc.rounds {
				for _, view := range claimViews(t, body) {
					for key := range view {
						if !slices.Contains(contract45ClaimView, key) {
							t.Errorf("claim view %v carries %q, which contract 45's strict reader refuses", view, key)
						}
					}
				}
			}
			var want, got map[string]any
			if err := json.Unmarshal(withRepositoriesAt152(t, full), &want); err != nil {
				t.Fatal(err)
			}
			if !tc.roles {
				servedWithoutDeploymentRoles(want)
			}
			stripCachesSources(want)
			if !tc.wakes {
				delete(want, "wakesWaiting")
			}
			if !tc.refresh {
				delete(want, ClaimsToRefreshField)
			}
			delete(want, "intakeGiveUps")
			delete(want, "contract")
			delete(want, "dispatchCredential")
			if !tc.release {
				delete(want, "projectRelease")
			}
			delete(want["daemon"].(map[string]any), "stateSeq")
			delete(want["daemon"].(map[string]any), "stateId")
			delete(want["daemon"].(map[string]any), "stateRun")
			withoutSlotsReadingKeys(want)
			if !tc.rounds {
				delete(want["admission"].(map[string]any), "trees")
				want["strandedClaims"] = strandedWithoutRetired(t, want["strandedClaims"])
			}
			if !tc.held {
				delete(want["admission"].(map[string]any), "held")
			}
			for _, issue := range want["issues"].(map[string]any) {
				issue := issue.(map[string]any)
				for _, key := range []string{"heldFrom", "lingerUntil", "ancestry"} {
					delete(issue, key)
				}
				delete(issue, "phaseEntry")
				delete(issue, "givenEntry")
				delete(issue, "phaseEntryRole")
				delete(issue, "entryQueuedAt")
				delete(issue, "entryConfirmedAt")
				delete(issue, "architectStalls")
				delete(issue, TreeMovedAtField)
				delete(issue, QuietHoursField)
				delete(issue, "podHold")
				delete(issue, "treeRuns")
				stripPriority(issue)
				stripRepositoryCorrection(issue)
				delete(issue, "startWaitsForPod")
				for _, worker := range issue["workers"].(map[string]any) {
					if !tc.rounds {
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
					for _, key := range roundReportKeys {
						delete(view, key)
					}
					delete(view, "leakCheckCause")
					for _, key := range recordFieldClaimKeys {
						delete(view, key)
					}
				}
				if tc.rounds {
					continue
				}
				delete(issue, "memoryGroup")
				delete(issue, "memoryDrawMode")
				delete(issue, "memoryDrawnAt")
				delete(issue, "tree")
				delete(issue, "gatedSteps")
				delete(issue, "waitingLine")
				delete(issue, "assignments")
				delete(issue, "why")
				delete(issue, MergeWaitField)
			}
			stripRepositoryApps(want)
			servedShape(want, supervise.PodUpdateContract-1)
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			delete(want, "lowestPluginContract")
			delete(got, "lowestPluginContract")
			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(got)
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("state = %s, want the full state without those keys, %s", gotJSON, wantJSON)
			}
		})
	}
}

func strandedWithoutRetired(t *testing.T, stranded any) []any {
	t.Helper()
	rows, ok := stranded.([]any)
	if !ok {
		t.Fatalf("the state's strandedClaims is %T, want the array the route always writes", stranded)
	}
	kept := []any{}
	for _, row := range rows {
		if row.(map[string]any)["state"] == string(supervise.StateRetired) {
			continue
		}
		kept = append(kept, row)
	}
	return kept
}

func withoutLowestContract(t *testing.T, body []byte) string {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	delete(decoded, "lowestPluginContract")
	delete(decoded, "contract")
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("encode the state: %v", err)
	}
	return string(encoded)
}

func servedShape(want map[string]any, contract int) {
	settings := want["settings"].(map[string]any)
	if contract < entryNumber(p0BoundContract) {
		if admission, carries := want["admission"].(map[string]any); carries {
			delete(admission, "p0Holders")
			delete(admission, "p0Bound")
		}
		if issues, carries := want["issues"].(map[string]any); carries {
			for _, issue := range issues {
				delete(issue.(map[string]any), "resolvedPriority")
				delete(issue.(map[string]any), "priorityFrom")
			}
		}
	}
	if contract < entryNumber(productionChecksContract) {
		for _, issue := range want["issues"].(map[string]any) {
			issue := issue.(map[string]any)
			delete(issue, "productionChecks")
			if wait, waits := issue["closeWait"].(map[string]any); waits {
				delete(wait, "productionChecks")
			}
		}
	}
	if contract < entryNumber(deliveryRankContract) {
		if admission, carries := want["admission"].(map[string]any); carries {
			delete(admission, "rank")
		}
	}
	if contract < fixAttemptsContract {
		settings["max_fix_attempts"] = float64(3)
	}
	belowNoRoundCount := contract < entryNumber(noRoundCountContract)
	if belowNoRoundCount {
		settings["review_round_cap"] = float64(reviewRoundCapStandIn)
	}
	for _, issue := range want["issues"].(map[string]any) {
		issue := issue.(map[string]any)
		if contract < entryNumber(claimIdentitiesContract) {
			delete(issue, "claims")
		}
		if belowNoRoundCount {
			workers, _ := issue["workers"].(map[string]any)
			for _, worker := range workers {
				worker.(map[string]any)["rounds"] = float64(roundsStandIn)
			}
			tasks, _ := issue["tasks"].([]any)
			for _, task := range tasks {
				if counts, ok := task.(map[string]any)["counts"].(map[string]any); ok {
					counts["rounds"] = float64(roundsStandIn)
				}
			}
		}
		if contract < entryNumber(tasksContract) {
			delete(issue, "tasks")
		}
		if contract < entryNumber(deliveryRankContract) {
			if line, ok := issue["waitingLine"].(map[string]any); ok && line["rootKey"] == issue["key"] && line["ownRank"] != nil {
				line["rootRank"] = line["ownRank"]
			}
		}
		if pull, carries := issue["pullRequest"].(map[string]any); carries {
			if contract < fixAttemptsContract {
				pull["fixAttempts"] = float64(0)
			}
			if contract < stateMachineContract {
				delete(pull, "mergeState")
			}
		}
		if contract < entryNumber(pullRequestsContract) {
			delete(issue, "pullRequests")
		}
		if check, carries := issue["check"].(map[string]any); carries && contract < checkRoleContract {
			delete(check, "role")
		}
		views := decodedClaimViews(issue)
		for _, view := range views {
			if contract < causeTimesContract {
				delete(view, "lastDeathAt")
				delete(view, "lastStartFailureAt")
			}
			if contract < stateMachineContract {
				deleteTurnRecord(view)
			}
			if contract < entryNumber(launchProfileContract) {
				delete(view, "launchProfile")
			}
		}
		if contract >= stateMachineContract {
			continue
		}
		workers, _ := issue["workers"].(map[string]any)
		for _, worker := range workers {
			delete(worker.(map[string]any), "pass")
		}
	}
}

func deleteTurnRecord(view map[string]any) {
	for _, key := range []string{"lastTurnStart", "lastTurnEnd", "lastDeathCause", "lastStartFailure", "lastReady"} {
		delete(view, key)
	}
}

func decodedClaimViews(issue map[string]any) []map[string]any {
	var views []map[string]any
	if architect, carries := issue["architect"].(map[string]any); carries {
		views = append(views, architect)
	}
	workers, _ := issue["workers"].(map[string]any)
	for _, worker := range workers {
		if worker, ok := worker.(map[string]any); ok {
			if view, held := worker["claim"].(map[string]any); held {
				views = append(views, view)
			}
		}
	}
	return views
}

func strandedServed(t *testing.T, body []byte) (stranded []map[string]string, carried bool) {
	t.Helper()
	var state map[string]json.RawMessage
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	raw, carried := state["strandedClaims"]
	if !carried {
		return nil, false
	}
	if err := json.Unmarshal(raw, &stranded); err != nil {
		t.Fatalf("decode strandedClaims %s: %v", raw, err)
	}
	return stranded, stranded != nil
}

// A credential shapes no answer, so it knows a plugin by the pod the request came from: a pod
// whose claims record a contract below retiredStrandedContract is served the report of claims
// nothing will wake without its retired entries, since that pod's plugin parses
// `strandedClaims[].state` with a strict enum of `suspended` and `failed` and refuses the whole
// state body for a third value; every entry of Legion's roles whose state it knows stays, in the
// order the report named it, since such a pod is below deploymentRolesContract too. A pod at this
// contract, a pod whose claims record no contract at all, and a caller the daemon cannot place in a
// pod —
// the operator's `legion state`, which names a retired claim under the workflow start it needs —
// are served every entry. The populated state's report names LEGION-241's failed checker, a claim
// of a role of the deployment, so a pod below deploymentRolesContract is served no entry of it.
func TestTheStateRouteServesAPodItsPluginContractsStrandedClaims(t *testing.T) {
	full := stateFrom(t, populatedState(t), "192.0.2.1:41000", podClaims(retiredStrandedContract-1))
	every, carried := strandedServed(t, full)
	var kept []map[string]string
	for _, entry := range every {
		if entry["state"] != string(supervise.StateRetired) && claim.IsBuiltin(claim.Role(entry["role"])) {
			kept = append(kept, entry)
		}
	}
	if !carried || len(kept) == len(every) || len(kept) == 0 {
		t.Fatalf("the fixture's state %s names no retired claim nothing will wake beside claims in other states; this test proves nothing", full)
	}

	for _, tc := range []struct {
		name    string
		remote  string
		claims  []supervise.Claim
		retired bool
	}{
		{name: "a pod whose plugin is the contract before this one", remote: statePodAddr + ":41000", claims: podClaims(retiredStrandedContract - 1)},
		{name: "a pod below PodUpdateContract, below every one of them", remote: statePodAddr + ":41000", claims: podClaims(supervise.PodUpdateContract - 1)},
		{name: "the same pod asking over IPv6", remote: "[::ffff:" + statePodAddr + "]:41000", claims: podClaims(retiredStrandedContract - 1)},
		{name: "a pod at this contract", remote: statePodAddr + ":41000", claims: podClaims(DaemonAPIVersion()), retired: true},
		{name: "a pod whose claims record no contract", remote: statePodAddr + ":41000", claims: podClaims(0), retired: true},
		{name: "a caller in no pod", remote: "192.0.2.1:41000", claims: podClaims(retiredStrandedContract - 1), retired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := stateFrom(t, populatedState(t), tc.remote, tc.claims)
			stranded, carried := strandedServed(t, body)

			want := kept
			if tc.retired {
				want = every
			}
			if !carried {
				t.Fatalf("the state %s carries no strandedClaims; the key is never absent and never null", body)
			}
			if !reflect.DeepEqual(stranded, want) {
				t.Fatalf("the claims nothing will wake = %v, want %v", stranded, want)
			}
		})
	}
}

// retiredStrandedContract is the contract whose entry in version.go added `retired` to the states
// a stranded claim may be in, and this daemon's own contract is never below it: a caller at this
// contract is served the retired entries.
func TestTheRetiredStrandedContractIsTheContractThatAddedTheState(t *testing.T) {
	const addedRetiredStranded = 56
	if retiredStrandedContract != addedRetiredStranded {
		t.Fatalf("retiredStrandedContract = %d, want %d, the contract whose entry in version.go added `retired` to a stranded claim's state",
			retiredStrandedContract, addedRetiredStranded)
	}
	if retiredStrandedContract > DaemonAPIVersion() {
		t.Fatalf("retiredStrandedContract = %d, above DaemonAPIVersion %d: no caller could be served a retired claim",
			retiredStrandedContract, DaemonAPIVersion())
	}
}

// The body a pod a contract behind is served is a copy: the next caller of the same daemon, at
// this contract, is served the state as the source answered it, update rounds and all.
func TestTheStateServedToAPodAContractBehindLeavesTheNextCallersStateWhole(t *testing.T) {
	handler := stateServer(t, populatedState(t), podClaims(supervise.PodUpdateContract-1))

	behind := stateAsked(t, handler, statePodAddr+":41000")
	operator := stateAsked(t, handler, "192.0.2.1:41000")

	if strings.Contains(string(behind), `"updateRound"`) {
		t.Fatalf("the pod a contract behind was served %s, want no updateRound", behind)
	}
	if !strings.Contains(string(operator), `"updateRound"`) || !strings.Contains(string(operator), `"updateHead"`) {
		t.Fatalf("the operator after it was served %s, want the update rounds the source answered", operator)
	}
}

func repositoriesServed(t *testing.T, body []byte) ([]string, json.RawMessage) {
	t.Helper()
	block := keysOf(t, body)["repositories"]
	return slices.Sorted(maps.Keys(keysOf(t, block))), block
}

func sameJSON(t *testing.T, got []byte, want any) bool {
	t.Helper()
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("encode %+v: %v", want, err)
	}
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("decode %s: %v", got, err)
	}
	if err := json.Unmarshal(encoded, &wantValue); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return reflect.DeepEqual(gotValue, wantValue)
}

func populatedRepositoriesAt152(t *testing.T) repositoriesAt152 {
	t.Helper()
	block := populatedState(t).Repositories
	entry := func(repo string) LiveRepositoryView {
		for _, live := range block.Live {
			if live.Repo == repo {
				return live
			}
		}
		t.Fatalf("the fixture's repositories %+v name no %s; this test proves nothing", block.Live, repo)
		return LiveRepositoryView{}
	}
	both := AppInstallationsView{Implement: true, Review: true}
	return repositoriesAt152{
		Owners: []string{"acme", "cybermonklabs", "zeta"},
		Mapped: []servedRepositoryAt152{
			{Repo: "acme/widgets", Apps: &both, Cache: entry("acme/widgets").Cache},
			{Repo: "cybermonklabs/legion", Apps: &both},
			{Repo: "zeta/tools", Apps: &both, Cache: entry("zeta/tools").Cache},
		},
		Refused: []refusedRepositoryAt152{
			{Repo: "acme/gadgets", Reason: "the review App is not installed on acme/gadgets", Apps: &AppInstallationsView{Implement: true}},
			{Repo: "zeta/archive", Reason: entry("zeta/archive").ReadError},
		},
		WithoutWebhookApp: block.WithoutWebhookApp,
		Caches:            block.Caches,
	}
}

// A caller whose plugin is below repositoriesLiveContract is served the repositories block in the
// shape contract 152 gave it, since that plugin reads the block with a schema that requires
// `owners`, `mapped`, `refused` and `withoutWebhookApp` and knows no `live`, and would refuse the
// whole state for the block this contract writes. The daemon places the caller as it places every
// caller of the state (contractsFor): by the contract its `Legion-Plugin-Contract` header states,
// which every plugin from shapedAnswersContract on sends, else by the claims of its pod, which
// place a plugin below shapedAnswersContract. That block is written from the same entries
// (populatedRepositoriesAt152 says where each goes), with no `apps` on any entry for a caller below
// repositoryAppsContract, as that contract's band has it. A pod at this contract, a pod whose
// claims record no contract at all, and a caller that states nothing from no pod — the operator's
// `legion state` and `legion controller start` — are served `live`, `caches` and
// `withoutWebhookApp`, the entries as the source answered them, the last in contract 152's shape
// and the same list a caller below the contract is served, since a `legion state` of 152 reads its
// webhook App lines from it and states no contract the daemon could narrow the body by.
//
// The control is the property put back: with repositoriesLiveContract's row taken out of
// stateNarrowings, each row of a caller below the contract fails here, served `live` and none of
// `owners`, `mapped` and `refused`, which its reader requires; and with `withoutWebhookApp` not
// written on this contract's block, each row of a caller served it fails here.
func TestTheRepositoriesBlockIsNarrowedBelowItsContract(t *testing.T) {
	full := populatedState(t).Repositories
	if len(full.Live) == 0 || len(full.Caches) == 0 {
		t.Fatalf("the fixture's repositories %+v name no live repository or no cache; this test proves nothing", full)
	}
	narrowed := populatedRepositoriesAt152(t)
	if len(narrowed.Mapped) == 0 || len(narrowed.Refused) == 0 || len(narrowed.WithoutWebhookApp) == 0 {
		t.Fatalf("the fixture's repositories %+v leave one of contract 152's lists empty; this test proves nothing", full)
	}
	encoded, err := json.Marshal(narrowed)
	if err != nil {
		t.Fatalf("encode %+v: %v", narrowed, err)
	}
	var narrowedWithoutApps map[string]any
	if err := json.Unmarshal(encoded, &narrowedWithoutApps); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	stripRepositoryApps(map[string]any{"repositories": narrowedWithoutApps})

	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
		stated int
		live   bool
		apps   bool
	}{
		{name: "a pod whose plugin is the contract before this one", remote: statePodAddr + ":41000", claims: podClaims(repositoriesLiveContract - 1), stated: repositoriesLiveContract - 1, apps: true},
		{name: "a caller in no pod stating the contract before this one", remote: "192.0.2.1:41000", claims: podClaims(DaemonAPIVersion()), stated: repositoriesLiveContract - 1, apps: true},
		{name: "a pod at contract 152, whose schema of the block this one replaced", remote: statePodAddr + ":41000", claims: podClaims(152), apps: true},
		{name: "a pod below PodUpdateContract, below every one of them", remote: statePodAddr + ":41000", claims: podClaims(supervise.PodUpdateContract - 1)},
		{name: "the same pod at 152 asking over IPv6", remote: "[::ffff:" + statePodAddr + "]:41000", claims: podClaims(152), apps: true},
		{name: "a pod at this contract", remote: statePodAddr + ":41000", claims: podClaims(repositoriesLiveContract), stated: repositoriesLiveContract, live: true},
		{name: "a pod whose claims record no contract", remote: statePodAddr + ":41000", claims: podClaims(0), live: true},
		{name: "a caller in no pod", remote: "192.0.2.1:41000", claims: podClaims(repositoriesLiveContract - 1), live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys, block := repositoriesServed(t, stateStating(t, stateServer(t, populatedState(t), tc.claims), tc.remote, tc.stated))
			if !tc.live {
				if want := []string{"caches", "mapped", "owners", "refused", "withoutWebhookApp"}; !slices.Equal(keys, want) {
					t.Fatalf("the repositories block %s carries the keys %q, want contract 152's %q", block, keys, want)
				}
				want := any(narrowed)
				if !tc.apps {
					want = narrowedWithoutApps
				}
				if !sameJSON(t, block, want) {
					t.Fatalf("the repositories block %s, want contract 152's shape of the fixture's entries, %+v", block, want)
				}
				return
			}
			if want := []string{"caches", "live", "withoutWebhookApp"}; !slices.Equal(keys, want) {
				t.Fatalf("the repositories block %s carries the keys %q, want %q", block, keys, want)
			}
			if !sameJSON(t, block, full) {
				t.Fatalf("the repositories block %s, want the fixture's %+v", block, full)
			}
		})
	}

	t.Run("each refused entry says why, and an entry both Apps are installed on is mapped", func(t *testing.T) {
		state := populatedState(t)
		state.Repositories = RepositoriesView{Live: []LiveRepositoryView{
			{Repo: "acme/fresh"},
			{Repo: "acme/stale", ReadError: "the name and default branch of acme/stale could not be read: GitHub answered 502", Apps: &AppInstallationsView{Implement: true, Review: true}},
			{Repo: "sjawhar/moved", ServedAs: "cybermonklabs/moved", Apps: &AppInstallationsView{}},
			{Repo: "zeta/gone", ReadError: "GitHub answered 404 for zeta/gone", Apps: &AppInstallationsView{Review: true}},
		}}
		server := stateServer(t, state, podClaims(repositoriesLiveContract-1))
		_, block := repositoriesServed(t, stateStating(t, server, statePodAddr+":41000", repositoriesLiveContract-1))
		want := repositoriesAt152{
			Owners: []string{"acme"},
			Mapped: []servedRepositoryAt152{{Repo: "acme/stale", Apps: &AppInstallationsView{Implement: true, Review: true}}},
			Refused: []refusedRepositoryAt152{
				{Repo: "acme/fresh", Reason: "GitHub has not answered for it yet"},
				{Repo: "sjawhar/moved", Reason: "the implement and review Apps are not installed on cybermonklabs/moved", Apps: &AppInstallationsView{}},
				{Repo: "zeta/gone", Reason: "GitHub answered 404 for zeta/gone", Apps: &AppInstallationsView{Review: true}},
			},
			WithoutWebhookApp: []WebhookAppGapView{},
			Caches:            []CacheView{},
		}
		if !sameJSON(t, block, want) {
			t.Fatalf("the repositories block %s, want %+v", block, want)
		}
	})
}

// The body a caller before the contract is served is a copy: the next caller of the same daemon,
// at this contract, is served the repositories block as the source answered it, `live` and all.
//
// The control is a narrowing that marks the source's own block rather than the copy it serves (the
// block held by pointer, say): the operator after the caller is then served contract 152's shape,
// and this fails.
func TestTheStateServedToAPodBeforeTheRepositoriesContractLeavesTheNextCallersStateWhole(t *testing.T) {
	handler := stateServer(t, populatedState(t), podClaims(repositoriesLiveContract-1))

	behind := stateStating(t, handler, statePodAddr+":41000", repositoriesLiveContract-1)
	operator := stateAsked(t, handler, "192.0.2.1:41000")

	if keys, block := repositoriesServed(t, behind); slices.Contains(keys, "live") {
		t.Fatalf("the pod before the contract was served the repositories %s, want contract 152's shape", block)
	}
	if keys, block := repositoriesServed(t, operator); !slices.Equal(keys, []string{"caches", "live", "withoutWebhookApp"}) || !sameJSON(t, block, populatedState(t).Repositories) {
		t.Fatalf("the operator after it was served the repositories %s, want the entries the source answered", block)
	}
}

// repositoriesLiveContract is the contract whose entry in version.go changed the block, and this
// daemon's own contract is never below it: a caller at this contract is served `live`. The control
// is either number moved: a constant left at 152, or renumbered without its entry, fails the
// first check, and a DaemonAPIVersion renumbered below it fails the second.
func TestTheRepositoriesContractIsTheContractThatChangedTheBlock(t *testing.T) {
	const changedTheBlock = 202
	if repositoriesLiveContract != changedTheBlock {
		t.Fatalf("repositoriesLiveContract = %d, want %d, the contract whose entry in version.go made the block `live`, `caches` and `withoutWebhookApp`",
			repositoriesLiveContract, changedTheBlock)
	}
	if repositoriesLiveContract > DaemonAPIVersion() {
		t.Fatalf("repositoriesLiveContract = %d, above DaemonAPIVersion %d: no caller could be served `live`",
			repositoriesLiveContract, DaemonAPIVersion())
	}
}
