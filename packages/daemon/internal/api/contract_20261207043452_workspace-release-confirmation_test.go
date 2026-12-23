package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: workspaceReleaseConfirmationContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/issues/pod-release-confirmation": reflect.TypeFor[PodReleaseConfirmationRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerPodReleaseRecords: {roots: typesOf(PodReleaseRecordsView{}), bodies: []any{podReleaseRecordsFixture()}},
			}
		},
		states: func(*testing.T) []State { return []State{podReleaseRecordsState()} },
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) > 0 {
				issue := issues[keys[0]]
				issue.PodReleaseRecords = new(podReleaseRecordsFixture())
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

func podReleaseRecordsFixture() PodReleaseRecordsView {
	at := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	delivered := NoReaderNoticeView{OutboxID: 41, Attempts: 1, Outcome: "delivered", DeliveredAt: new(at.Add(time.Minute))}
	waiting := NoReaderNoticeView{OutboxID: 42, Queued: true, Attempts: 2, LastError: "no controller holds the role",
		NextAt: new(at.Add(5 * time.Minute))}
	evidence := []string{"architect: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"}
	return PodReleaseRecordsView{
		Observations: []NoReaderObservationView{
			{PodUID: "pod-a", Operation: "idle_release", Evidence: evidence, ObservedAt: at, LastReadAt: new(at.Add(30 * time.Minute)),
				LastEvidence: evidence[:1], ArchitectNotice: delivered, ControllerNotice: waiting},
			{PodUID: "pod-0", Operation: "update_round", Evidence: evidence, ObservedAt: at.Add(-time.Hour), ArchitectNotice: waiting, ControllerNotice: delivered},
		},
		Confirmations: []PodReleaseConfirmationView{{ID: 3, PodUID: "pod-a",
			Caller: PauseActorView{Kind: "controller", Session: "ses_controller"}, ConfirmedBy: "a person",
			Source: "dispatch://ACME-1115/ask/7", Reason: "The person answered the ask and lets the workspace go.",
			ConfirmedAt: at.Add(time.Hour), StartedRow: 12, TurnStart: new(at.Add(-time.Hour)),
			UsedAt: new(at.Add(2 * time.Hour)), UsedAct: "idle_release"}},
	}
}

func podReleaseRecordsState() State {
	at := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	return State{
		Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 1, FirstBootAt: at, StartedAt: at},
		Issues: map[string]Issue{
			"LEGION-208": {Key: "LEGION-208", Generation: 2, Phase: phase.Admitted, Status: "in_progress", Tree: "LEGION-208",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
				PodReleaseRecords: new(podReleaseRecordsFixture())},
			"LEGION-209": {Key: "LEGION-209", Generation: 1, Phase: phase.Implementing, Status: "in_progress", Tree: "LEGION-209",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{}},
		},
	}
}

// A caller below the workspace-release-confirmation entry did not ask for `podReleaseRecords`: its
// band serves every issue without it (withoutPodReleaseRecords), to a caller stating a contract
// below the entry and to one from a pod whose claims record one, on the record route as on the
// state. A caller at the entry's contract, and one stating nothing from no pod, reads it as the
// source holds it, and the source is left as it was.
func TestAnOlderContractSeesNoPodReleaseRecords(t *testing.T) {
	state := podReleaseRecordsState()
	const operator = "192.0.2.1:41000"
	for _, tc := range []struct {
		name    string
		remote  string
		claims  []supervise.Claim
		stated  int
		carried bool
	}{
		{name: "a caller stating the contract just below", remote: operator, claims: podClaims(DaemonAPIVersion()),
			stated: entryNumber(workspaceReleaseConfirmationContract) - 1},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract)},
		{name: "a caller stating the contract", remote: operator, claims: podClaims(pauseContract),
			stated: entryNumber(workspaceReleaseConfirmationContract), carried: true},
		{name: "a caller in no pod stating nothing", remote: operator, claims: podClaims(pauseContract), carried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, state, tc.claims)
			var served struct {
				Issues map[string]map[string]json.RawMessage `json:"issues"`
			}
			if err := json.Unmarshal(stateStating(t, handler, tc.remote, tc.stated), &served); err != nil {
				t.Fatalf("decode the state: %v", err)
			}
			if _, carried := served.Issues["LEGION-208"]["podReleaseRecords"]; carried != tc.carried {
				t.Errorf("LEGION-208 carries podReleaseRecords = %v, want %v: %s", carried, tc.carried, served.Issues["LEGION-208"]["podReleaseRecords"])
			}
			if records, carried := served.Issues["LEGION-209"]["podReleaseRecords"]; carried {
				t.Errorf("LEGION-209 carries podReleaseRecords %s, want none", records)
			}

			recorded := asked(t, handler, tc.remote, "/legion/v1/issues/LEGION-208/record", tc.stated)
			if recorded.Code != http.StatusOK {
				t.Fatalf("the record of LEGION-208 = %d, want 200; body %s", recorded.Code, recorded.Body)
			}
			var issue map[string]json.RawMessage
			if err := json.Unmarshal(recorded.Body.Bytes(), &issue); err != nil {
				t.Fatalf("decode the record %s: %v", recorded.Body, err)
			}
			if _, carried := issue["podReleaseRecords"]; carried != tc.carried {
				t.Errorf("the record of LEGION-208 carries podReleaseRecords = %v, want %v", carried, tc.carried)
			}
		})
	}
	if got := state.Issues["LEGION-208"].PodReleaseRecords; got == nil {
		t.Error("the source issue lost its podReleaseRecords, want it left as it was")
	}
}
