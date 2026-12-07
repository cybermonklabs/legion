package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The completion-phase entry's rows of this package's test tables (entryTestRows). The entry adds
// each issue's `completionPhase`, which only the record route writes, for the claim its caller
// names, and which no golden carries. So the entry adds one state body whose issues carry the key
// with each of its eight words (completionPhaseStates), the bodies the records of the state and of
// the issue record are taken from, and writes the key on one issue of narrowingState (carry), so
// its band finds something to take there and writes its own line. The shape gate asks the record
// route naming askingClaim, and the state server answers that claim's run with the phase the
// state's own issue carries (stateOptions, runPhases), so the record of the issue record holds the
// key the route writes for a caller that names its claim.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  completionPhaseContract,
		states: func(*testing.T) []State { return []State{completionPhaseStates()} },
		carry: func(state State) State {
			// The first issue of the golden, in key order, is read for a claim whose run is of
			// testing, so the band of this entry finds a completionPhase to take there.
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) > 0 {
				issue := issues[keys[0]]
				issue.CompletionPhase = phase.Testing
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

// completionPhaseStates is the state body this entry adds to the shape gate's bodies: one issue
// for each word of completionPhases, each carrying that word as the phase of the run of the claim
// its record's caller names. Each stands in implementing, as an issue whose plan runs several
// tasks stands while one of them is at its implementer's step, and the claim's run is of another
// task's place, which is what the key tells a caller that the issue's phase does not.
func completionPhaseStates() State {
	at := time.Date(2026, 12, 7, 10, 55, 49, 0, time.UTC)
	issues := make(map[string]Issue, len(completionPhases))
	for i, value := range completionPhases {
		key := "COMPLETE-" + strconv.Itoa(i+1)
		issues[key] = Issue{
			Key: key, Generation: 1, Phase: phase.Implementing, Status: "in_progress", Tree: key,
			Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
			CompletionPhase: phase.Phase(value.Value),
		}
	}
	return State{
		Daemon: DaemonInfo{Project: "complete", SchemaVersion: 1, Boots: 1, FirstBootAt: at, StartedAt: at},
		Issues: issues,
	}
}

// recordNaming is GET /legion/v1/issues/{key}/record on handler, asked from remote naming the
// claim token (`?claim=`, none where it is empty), stating contract where it is positive, decoded:
// the record must be a 200.
func recordNaming(t *testing.T, handler http.Handler, remote, key string, token claim.Token, contract int) map[string]json.RawMessage {
	t.Helper()
	target := "/legion/v1/issues/" + key + "/record"
	if token != "" {
		target += "?claim=" + url.QueryEscape(string(token))
	}
	recorded := asked(t, handler, remote, target, contract)
	if recorded.Code != http.StatusOK {
		t.Fatalf("the record of %s = %d, want 200; body %s", key, recorded.Code, recorded.Body)
	}
	var issue map[string]json.RawMessage
	if err := json.Unmarshal(recorded.Body.Bytes(), &issue); err != nil {
		t.Fatalf("decode the record %s: %v", recorded.Body, err)
	}
	return issue
}

// The record route serves a caller that names its claim the phase of the run that claim runs, or
// last ran, at the issue's generation (record.Store.RunPhase): the tester of LEGION-208, whose run
// is of testing, reads `completionPhase: testing` on the record of LEGION-208, at the entry's
// contract and stating none from no pod, which is served this daemon's own body. The key is
// absent where the caller names no claim, where it names a claim that runs no run of the issue,
// from the whole-project body, which names no claim, and from the record served a caller below the
// entry, stating its contract or placed by its pod's claims (withoutCompletionPhase), since a
// reader of an older contract parses the issue with a strict schema and refuses the whole body for
// a key it does not name. The golden's own issue carries no completionPhase, as the state source
// writes none, so every key the record carries is the route's.
func TestTheRecordServesTheCompletionPhaseOfTheClaimItsCallerNames(t *testing.T) {
	const key = "LEGION-208"
	state := populatedState(t)
	if carried := state.Issues[key].CompletionPhase; carried != "" {
		t.Fatalf("the populated state's %s carries completionPhase %q, want none: the state source writes none", key, carried)
	}
	tester, implementer := freshSessionToken(t, key, claim.RoleTester), freshSessionToken(t, key, claim.RoleImplementer)
	entry := entryNumber(completionPhaseContract)
	const operator = "192.0.2.1:41000"
	for _, tc := range []struct {
		name     string
		remote   string
		contract int
		pod      int
		token    claim.Token
		want     phase.Phase
	}{
		{name: "a caller in no pod stating no contract, naming the tester", remote: operator, pod: DaemonAPIVersion(), token: tester, want: phase.Testing},
		{name: "a caller stating the entry's contract, naming the tester", remote: operator, pod: DaemonAPIVersion(), contract: entry, token: tester, want: phase.Testing},
		{name: "a caller stating the contract just below the entry", remote: operator, pod: DaemonAPIVersion(), contract: entry - 1, token: tester},
		// A pod's claims place only a process below shapedAnswersContract (podContracts), which
		// is below the entry too.
		{name: "a pod whose claims record pauseContract", remote: statePodAddr + ":41000", pod: pauseContract, token: tester},
		{name: "a caller naming no claim", remote: operator, pod: DaemonAPIVersion(), contract: entry},
		{name: "a caller naming a claim that runs no run of the issue", remote: operator, pod: DaemonAPIVersion(), contract: entry, token: implementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := stateOptions(state, podClaims(tc.pod))
			options.Record = runPhases{Store: record.NewStore(), phases: map[string]map[claim.Token]phase.Phase{key: {tester: phase.Testing}}}
			handler := NewServer("127.0.0.1", 8437, options).Handler

			served, carried := recordNaming(t, handler, tc.remote, key, tc.token, tc.contract)["completionPhase"]
			if carried != (tc.want != "") {
				t.Fatalf("the record of %s carries completionPhase: %v (%s), want %v", key, carried, served, tc.want != "")
			}
			if want, _ := json.Marshal(tc.want); carried && string(served) != string(want) {
				t.Errorf("the record of %s serves completionPhase %s, want %s", key, served, want)
			}
			for issue, view := range issueViews(t, stateStating(t, handler, tc.remote, tc.contract)) {
				if at, carried := view["completionPhase"]; carried {
					t.Errorf("the whole-project body serves %s completionPhase %v, want none: the state names no claim", issue, at)
				}
			}
		})
	}
}
