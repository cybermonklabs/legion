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

// The workspace-release-confirmation entry's rows of this package's test tables (entryTestRows):
// the body of the controller's confirmation route, which the `legion` tool sends; the fixture of
// its answer, AnswerPodReleaseRecords; a state body holding an issue that carries every key of the
// `podReleaseRecords` it adds; and that key carried into narrowingState, so the entry's band finds
// it there and writes its own line. The operator's confirmation is the `legion` command's
// (routesWithNoPluginBody), and the two reads decode no body.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: workspaceReleaseConfirmationContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/issues/pod-release-confirmation": reflect.TypeFor[PodReleaseConfirmationRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			// The maximal records: an observation whose architect's notice was delivered, whose
			// controller's notice is queued again after a failed attempt, and whose pod a later read
			// found no reader in again, and a confirmation of the controller's, used by an act. The
			// golden `pod-release-confirmation.json` pins a real answer of the route, which carries
			// fewer keys.
			return map[AnswerID]answerFixture{
				AnswerPodReleaseRecords: {roots: typesOf(PodReleaseRecordsView{}), bodies: []any{podReleaseRecordsFixture()}},
			}
		},
		states: func(*testing.T) []State { return []State{podReleaseRecordsState()} },
		carry: func(state State) State {
			// The first issue of the golden, in key order, carries the records, so the band of this
			// entry finds a podReleaseRecords to take there.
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

// podReleaseRecordsFixture is the records of one issue with every key the view can carry: an
// observation whose architect's notice was delivered and whose controller's notice waits after a
// failed attempt, with a later read of its pod that found no reader again, and an older one of a
// pod made before, whose two notices stand the other way and whose pod was read once.
func podReleaseRecordsFixture() PodReleaseRecordsView {
	at := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	delivered := NoReaderNoticeView{OutboxID: 41, Attempts: 1, Outcome: "delivered", DeliveredAt: new(at.Add(time.Minute))}
	waiting := NoReaderNoticeView{OutboxID: 42, Queued: true, Attempts: 2, LastError: "no controller holds the role",
		NextAt: new(at.Add(5 * time.Minute))}
	evidence := []string{"architect: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"}
	return PodReleaseRecordsView{
		Observations: []NoReaderObservationView{
			{PodUID: "pod-a", Operation: "idle_release", Evidence: evidence, ObservedAt: at, LastReadAt: new(at.Add(30 * time.Minute)),
				LastEvidence: evidence[:1], ArchitectNotice: delivered, ControllerNotice: new(waiting)},
			{PodUID: "pod-0", Operation: "update_round", Evidence: evidence, ObservedAt: at.Add(-time.Hour), ArchitectNotice: waiting, ControllerNotice: new(delivered)},
		},
		Confirmations: []PodReleaseConfirmationView{{ID: 3, PodUID: "pod-a",
			Caller: PauseActorView{Kind: "controller", Session: "ses_controller"}, ConfirmedBy: "a person",
			Source: "dispatch://ACME-1115/ask/7", Reason: "The person answered the ask and lets the workspace go.",
			ConfirmedAt: at.Add(time.Hour), StartedRow: 12, TurnStart: new(at.Add(-time.Hour)),
			UsedAt: new(at.Add(2 * time.Hour)), UsedAct: "idle_release"}},
	}
}

// podReleaseRecordsState is a state holding an issue with the records of a pod that no path could
// read, every key of them, and an issue at work that holds none.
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
