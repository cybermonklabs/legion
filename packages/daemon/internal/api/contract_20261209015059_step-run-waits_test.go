package api

import (
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func waitContractView() *WaitView {
	at := time.Date(2026, 12, 8, 23, 18, 48, 0, time.UTC)
	return &WaitView{ID: "wait-a", Issue: "LEGION-208", Generation: 1, Task: "a", Kind: "step", Position: 2, Attempt: 1,
		Claim: "legion-legion-legion-208-tester", WaitingOn: "the check result", DeclaredAt: at, WakeAt: at.Add(time.Hour),
		TakenEntry: 3, TakenDelivery: "delivery-a"}
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: stepRunWaitsContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/wait":      reflect.TypeFor[WaitRequest](),
			"POST /legion/v1/claims/wait-news": reflect.TypeFor[WaitNewsRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerWait:     {roots: typesOf(WaitResponse{}), bodies: []any{WaitResponse{Wait: waitContractView()}}},
				AnswerWaitNews: {roots: typesOf(WaitNewsResponse{}), bodies: []any{WaitNewsResponse{Ended: true, UpdateAsk: true}}},
				AnswerOwed: {roots: typesOf(OwedResponse{}), bodies: []any{OwedResponse{Owes: true,
					Work: "the testing phase of LEGION-208", Architect: "legion-legion-legion-208-architect", Wait: waitContractView()}}},
			}
		},
		states: func(*testing.T) []State {
			return []State{{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208", Generation: 1,
				Phase: phase.Testing, Status: "testing", Tree: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
				Workers: map[claim.Role]PhaseView{}, Waits: []*WaitView{waitContractView()}}}}}
		},
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) != 0 {
				issue := issues[keys[0]]
				wait := waitContractView()
				wait.Issue = keys[0]
				issue.Waits = []*WaitView{wait}
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

// The two answers this entry adds, each written from the body its answer rows above record:
// wait.json is a declared wait as `claims/wait` answers it, and wait-news.json is the news of a
// wait that ended with an update asked for, each key the answer can carry.
func TestStepRunWaitAnswerGoldens(t *testing.T) {
	t.Parallel()
	golden(t, "wait.json", WaitResponse{Wait: waitContractView()})
	golden(t, "wait-news.json", WaitNewsResponse{Ended: true, UpdateAsk: true})
}

func TestDeclaredWaitKeysAreAbsentBelowTheirContract(t *testing.T) {
	t.Parallel()
	entry := entryNumber(stepRunWaitsContract)
	issue := Issue{Waits: []*WaitView{waitContractView()}}
	for _, contract := range []int{entry - 1, entry} {
		shaped, _ := shapeAnswer(AnswerIssueRecord, issue, contract, contract)
		if got := len(shaped.(Issue).Waits) != 0; got != (contract == entry) {
			t.Errorf("contract %d carries waits %t, want %t", contract, got, contract == entry)
		}
		owed, _ := shapeAnswer(AnswerOwed, OwedResponse{Owes: true, Work: "the testing phase", Wait: waitContractView()}, contract, contract)
		if got := owed.(OwedResponse).Wait != nil; got != (contract == entry) {
			t.Errorf("contract %d carries an owed wait %t, want %t", contract, got, contract == entry)
		}
	}
	if len(issue.Waits) != 1 {
		t.Fatal("serving an older caller changed the source snapshot")
	}
}
