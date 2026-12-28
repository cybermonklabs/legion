package api

import (
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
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
