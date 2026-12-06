package api

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The background-hold entry's rows of this package's test tables (entryTestRows): one state body
// whose held tasks carry `pendingTask.backgroundHold` with every word of its `kinds`, at the
// architect's view and at a worker's (states), which the records of the state and of the issue
// record are taken from, and the key written on LEGION-208's implementer's task in narrowingState
// (carry), so the entry's band finds it there and writes its own line.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  backgroundHoldContract,
		states: func(*testing.T) []State { return []State{backgroundHoldState()} },
		carry:  withBackgroundHold,
	})
}

// backgroundHoldAt is the time of the report that opened each hold of these rows.
var backgroundHoldAt = time.Date(2026, 12, 6, 15, 18, 6, 0, time.UTC)

// backgroundHoldState is a state whose LEGION-208 architect holds a task its implementer's
// reported running work of every known kind holds; whose implementer holds a task its own work of
// every known kind holds, after two sends that never reached a turn; whose tester holds a task
// work reported with no kinds holds; and whose LEGION-209 implementer holds a task nothing holds.
// So the body carries the hold at both claim views the entry declares `kinds` at, with each word
// of it, and without `kinds`, and each held task carries the other fields of a pending task, which
// a caller served the task without its hold keeps.
func backgroundHoldState() State {
	queued := backgroundHoldAt.Add(-3 * time.Minute)
	words := make([]string, len(backgroundHoldKinds))
	for i, kind := range backgroundHoldKinds {
		words[i] = kind.Value
	}
	held := func(session string, task PendingTaskView) ClaimView {
		return ClaimView{Session: session, State: string(supervise.StateIdle), PendingTask: &task}
	}
	architect := held("ses_architect_208", PendingTaskView{QueuedAt: queued,
		BackgroundHold: &BackgroundHoldView{Role: claim.Agent(claim.RoleImplementer), Kinds: words, Since: backgroundHoldAt}})
	return State{
		Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 1, FirstBootAt: queued, StartedAt: queued},
		Issues: map[string]Issue{
			"LEGION-208": {Key: "LEGION-208", Generation: 2, Phase: phase.Testing, Status: "testing", Tree: "LEGION-208",
				Repo: "acme/widgets", DefaultBranch: "main", Architect: &architect,
				Workers: map[claim.Role]PhaseView{
					claim.RoleImplementer: {Claim: held("ses_implementer_208", PendingTaskView{Phase: phase.Implementing, QueuedAt: queued,
						SendFailures: 2, LastSendError: "post the prompt: the agent's stream closed",
						BackgroundHold: &BackgroundHoldView{Role: claim.Agent(claim.RoleImplementer), Kinds: words, Since: backgroundHoldAt}})},
					claim.RoleTester: {Claim: held("ses_tester_208", PendingTaskView{Phase: phase.Testing, QueuedAt: queued,
						BackgroundHold: &BackgroundHoldView{Role: claim.Agent(claim.RoleTester), Since: backgroundHoldAt}})},
				}},
			"LEGION-209": {Key: "LEGION-209", Generation: 1, Phase: phase.Implementing, Status: "in_progress", Tree: "LEGION-209",
				Repo: "acme/widgets", DefaultBranch: "main",
				Workers: map[claim.Role]PhaseView{
					claim.RoleImplementer: {Claim: held("ses_implementer_209", PendingTaskView{Phase: phase.Implementing, QueuedAt: queued})},
				}},
		},
	}
}

// withBackgroundHold is state with LEGION-208's implementer's pending task held by the
// architect's reported running subagent, written on a copy of its task, its view and the issue's
// worker map, so the state it was given is left as it was. A state whose implementer holds no task
// is returned as it was given.
func withBackgroundHold(state State) State {
	issue, held := state.Issues["LEGION-208"]
	worker, working := issue.Workers[claim.RoleImplementer]
	if !held || !working || worker.Claim.PendingTask == nil {
		return state
	}
	task := *worker.Claim.PendingTask
	task.BackgroundHold = &BackgroundHoldView{Role: claim.Agent(claim.RoleArchitect), Kinds: []string{"subagent"}, Since: backgroundHoldAt}
	worker.Claim.PendingTask = &task
	issue.Workers = maps.Clone(issue.Workers)
	issue.Workers[claim.RoleImplementer] = worker
	state.Issues = maps.Clone(state.Issues)
	state.Issues["LEGION-208"] = issue
	return state
}

// A caller below the background-hold entry did not ask for `pendingTask.backgroundHold`: its band
// serves each claim view's pending task without it (withoutBackgroundHold), to a caller stating a
// contract below the entry and to one from a pod whose claims record one, on the record route as
// on the state, and every other field of the task as the source holds it. A caller at the entry's
// contract, and one stating nothing from no pod, reads the hold as the source holds it. The older
// callers are asked first, of the one state value every case serves, so a narrowing that wrote
// into a task the source shares would show in the later answers; and the source is read again at
// the end. The entry's enumerated row names the three words the store keeps of a report's kinds
// (claim.KnownBackgroundWorkKind) and no other.
func TestAnOlderContractSeesNoBackgroundHold(t *testing.T) {
	for _, kind := range backgroundHoldKinds {
		if !claim.KnownBackgroundWorkKind(kind.Value) {
			t.Errorf("backgroundHoldKinds names %q, which is no kind the store keeps of a report (claim.KnownBackgroundWorkKind)", kind.Value)
		}
	}
	if len(backgroundHoldKinds) != 3 {
		t.Errorf("backgroundHoldKinds names %d words, want the three known kinds", len(backgroundHoldKinds))
	}

	state := backgroundHoldState()
	source := sourceTasks(state)
	// views is where each claim view of LEGION-208 stands in an issue's body, by the name a
	// failure gives it.
	views := map[string][]string{
		"architect":   {"architect"},
		"implementer": {"workers", "implementer", "claim"},
		"tester":      {"workers", "tester", "claim"},
	}
	const operator = "192.0.2.1:41000"
	for _, tc := range []struct {
		name    string
		remote  string
		claims  []supervise.Claim
		stated  int
		carried bool
	}{
		{name: "a caller stating the contract just below", remote: operator, claims: podClaims(DaemonAPIVersion()),
			stated: entryNumber(backgroundHoldContract) - 1},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract)},
		{name: "a caller stating the contract", remote: operator, claims: podClaims(pauseContract),
			stated: entryNumber(backgroundHoldContract), carried: true},
		{name: "a caller in no pod stating nothing", remote: operator, claims: podClaims(pauseContract), carried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, state, tc.claims)
			issues := issueViews(t, stateStating(t, handler, tc.remote, tc.stated))
			var record map[string]any
			if err := json.Unmarshal(recordOf(t, handler, tc.remote, "LEGION-208", tc.stated), &record); err != nil {
				t.Fatalf("decode the record of LEGION-208: %v", err)
			}
			for _, answer := range []struct {
				name  string
				issue map[string]any
			}{{"the state's LEGION-208", issues["LEGION-208"]}, {"the record of LEGION-208", record}} {
				for name, path := range views {
					want := wireOf(t, source[name])
					if !tc.carried {
						delete(want, "backgroundHold")
					}
					got, served := taskAt(answer.issue, path)
					if !served {
						t.Errorf("%s serves the %s no pendingTask, want %s", answer.name, name, canonicalOf(t, want))
						continue
					}
					if canonicalOf(t, got) != canonicalOf(t, want) {
						t.Errorf("%s serves the %s's pendingTask as %s, want %s", answer.name, name, canonicalOf(t, got), canonicalOf(t, want))
					}
				}
			}
			unheld, served := taskAt(issues["LEGION-209"], views["implementer"])
			if want := wireOf(t, *state.Issues["LEGION-209"].Workers[claim.RoleImplementer].Claim.PendingTask); !served ||
				canonicalOf(t, unheld) != canonicalOf(t, want) {
				t.Errorf("LEGION-209's implementer's pendingTask is served as %v, want %s, the task nothing holds as the source holds it", unheld, canonicalOf(t, want))
			}
		})
	}

	// The band on its own: the issue it returns holds copies of the views and tasks it changed,
	// and the source issue keeps every task, every hold and its own worker map.
	issue := state.Issues["LEGION-208"]
	narrowed, moved := withoutBackgroundHold(issue)
	if !moved {
		t.Error("withoutBackgroundHold reports no move for an issue whose tasks carry holds")
	}
	if narrowed.Architect == issue.Architect || narrowed.Architect.PendingTask == issue.Architect.PendingTask {
		t.Error("withoutBackgroundHold cleared the architect's hold on the source's own view or task, want a copy of each")
	}
	if narrowed.Architect.PendingTask.BackgroundHold != nil {
		t.Errorf("the narrowed architect's task still carries %+v", narrowed.Architect.PendingTask.BackgroundHold)
	}
	if again, moved := withoutBackgroundHold(state.Issues["LEGION-209"]); moved || again.Workers[claim.RoleImplementer].Claim.PendingTask !=
		state.Issues["LEGION-209"].Workers[claim.RoleImplementer].Claim.PendingTask {
		t.Error("withoutBackgroundHold moved an issue none of whose tasks carries a hold, want it returned as the source answered it")
	}
	for name, task := range sourceTasks(state) {
		if canonicalOf(t, wireOf(t, task)) != canonicalOf(t, wireOf(t, source[name])) {
			t.Errorf("the source's %s task is %s after the answers, want %s, as it was", name, canonicalOf(t, wireOf(t, task)), canonicalOf(t, wireOf(t, source[name])))
		}
	}
	for name, task := range map[string]*PendingTaskView{
		"architect":   state.Issues["LEGION-208"].Architect.PendingTask,
		"implementer": state.Issues["LEGION-208"].Workers[claim.RoleImplementer].Claim.PendingTask,
		"tester":      state.Issues["LEGION-208"].Workers[claim.RoleTester].Claim.PendingTask,
	} {
		if task.BackgroundHold == nil {
			t.Errorf("the source's %s task lost its backgroundHold, want it left as it was", name)
		}
	}
}

// sourceTasks is a copy of each pending task LEGION-208's claim views hold in state, by role, with
// its hold copied too, so a later read compares what the source holds then with what it held.
func sourceTasks(state State) map[string]PendingTaskView {
	issue := state.Issues["LEGION-208"]
	tasks := map[string]PendingTaskView{
		"architect":   *issue.Architect.PendingTask,
		"implementer": *issue.Workers[claim.RoleImplementer].Claim.PendingTask,
		"tester":      *issue.Workers[claim.RoleTester].Claim.PendingTask,
	}
	for name, task := range tasks {
		if task.BackgroundHold != nil {
			hold := *task.BackgroundHold
			task.BackgroundHold = &hold
			tasks[name] = task
		}
	}
	return tasks
}

// taskAt is the pendingTask of the claim view at path in an issue's body, and whether the body
// serves one there.
func taskAt(issue map[string]any, path []string) (map[string]any, bool) {
	view := issue
	for _, step := range path {
		next, isObject := view[step].(map[string]any)
		if !isObject {
			return nil, false
		}
		view = next
	}
	task, isObject := view["pendingTask"].(map[string]any)
	return task, isObject
}
