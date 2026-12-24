package api

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: a2AttemptsContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/wait": reflect.TypeFor[WaitRequest](),
		},
		states: func(*testing.T) []State { return []State{a2AttemptsState()} },
		answers: func(*testing.T) map[AnswerID]answerFixture {
			contract := entryNumber(a2AttemptsContract)
			historical := stateFor(a2AttemptsState(), contract, contract, nil)
			issues := make([]any, 0, len(historical.Issues))
			for _, key := range slices.Sorted(maps.Keys(historical.Issues)) {
				issues = append(issues, historical.Issues[key])
			}
			stepless := claimWaitGolden()
			return map[AnswerID]answerFixture{
				AnswerRuntimeHandle: {roots: typesOf(engineevent.EngineRuntimeHandle{}), bodies: []any{runtimeHandleGolden}},
				AnswerState:         {bodies: []any{historical}},
				AnswerIssueRecord:   {bodies: issues},
				AnswerWait:          {bodies: []any{WaitResponse{Wait: stepless}}},
			}
		},
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) > 0 {
				shown := a2AttemptsState().Issues["LEGION-301"]
				issue := issues[keys[0]]
				issue.Mode, issue.RunEpoch, issue.ModeEpoch = shown.Mode, shown.RunEpoch, shown.ModeEpoch
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

func a2AttemptsState() State {
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	attempt := func(token claim.Token, state string) ClaimView {
		return ClaimView{Session: "ses-" + string(token), State: string(supervise.StateReady), PluginContract: 1,
			RequestID: "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e", RunEpoch: 1, ModeEpoch: 2, Attempt: string(token) + ":1", AttemptState: state}
	}
	issue := func(key string, state string) Issue {
		architect := attempt(claim.Token("legion-legion-"+key+"-architect"), state)
		worker := attempt(claim.Token("legion-legion-"+key+"-req-a"), state)
		return Issue{Key: key, Generation: 1, Phase: phase.Admitted, Status: "in_progress", Tree: key, Repo: "acme/widgets", DefaultBranch: "main",
			Mode: "a2", RunEpoch: 1, ModeEpoch: 2, Architect: &architect,
			Workers: map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: worker}},
			Claims:  map[claim.Token]IssueClaimView{claim.Token("legion-legion-" + key + "-req-a"): {Role: claim.RoleImplementer, Claim: worker}}}
	}
	issues := map[string]Issue{}
	for i, state := range []string{supervise.AttemptWanted, supervise.AttemptStarting, supervise.AttemptRunning, supervise.AttemptFailed} {
		key := "LEGION-30" + string(rune('1'+i))
		issues[key] = issue(key, state)
	}
	issues["LEGION-305"] = Issue{Key: "LEGION-305", Generation: 1, Phase: phase.Implementing, Status: "in_progress", Tree: "LEGION-305",
		Repo: "acme/widgets", DefaultBranch: "main", Mode: "a1", RunEpoch: 1, ModeEpoch: 1, Workers: map[claim.Role]PhaseView{}}
	return State{Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 1, FirstBootAt: at, StartedAt: at}, Issues: issues}
}

var runtimeHandleGolden = func() engineevent.EngineRuntimeHandle {
	model, agent, commit, base := "claude-opus", "fresh-implementer", strings.Repeat("a", 40), "main"
	link, start, end := "https://github.com/acme/widgets/pull/12", strings.Repeat("b", 40), strings.Repeat("c", 40)
	obligation := "0b0b0b0b-0000-4000-8000-000000000001"
	return engineevent.EngineRuntimeHandle{
		RuntimeHandle: "rh-0b9c6a1e", IssueKey: "LEGION-208", RequestID: "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e",
		RunEpoch: 1, ModeEpoch: 2, TaskID: "t1", Role: "tester", Model: &model, WorkLabel: "the change's test", AgentKey: &agent,
		Brief:    "Test the widget change and pass it or fail it.",
		Checkout: engineevent.EngineCheckout{Repo: "acme/widgets", Ref: "legion-208-t1", Commit: &commit, Base: &base},
		Inputs: []engineevent.EngineWorkReport{{HandoffID: "h1", Phase: "implementer", RequestID: "11111111-7c8f-4b2a-9d3e-1f2a3b4c5d6e",
			Attempt: "legion-legion-legion-208-req-a:1", Outcome: "done", Author: "ses-implementer", RecordedAt: "2026-12-24T09:00:00Z",
			Credited: true, ObligationID: &obligation, Evidence: engineevent.EngineReportEvidence{StartCommit: &start, EndCommit: &end, Link: &link,
				PullRequests: []engineevent.EnginePullRequestHead{{Repo: "acme/widgets", Number: 12, Head: end}}}}},
	}
}()

// The answer this entry adds: runtime-handle.json is a requested tester's work, pinned to a
// commit on its base, starting from its implementer's credited report.
func TestRuntimeHandleAnswerGolden(t *testing.T) {
	golden(t, "runtime-handle.json", runtimeHandleGolden)
}

func claimWaitGolden() *WaitView {
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	return ClaimWaitViewOf("LEGION-301", record.HeldWait{Claim: "legion-legion-legion-301-architect",
		Wait: record.ClaimWait{RunWait: record.RunWait{ID: "merge-of-12", WaitingOn: "the merge of acme/widgets#12", WakeAt: at.Add(time.Hour),
			DeclaredAt: at, Session: "ses-architect"}, EndsOn: []string{engineevent.EventPullRequestFinalized}, RunEpoch: 1}})
}

func TestClaimWaitAnswerGolden(t *testing.T) {
	golden(t, "wait-claim.json", WaitResponse{Wait: claimWaitGolden()})
}
