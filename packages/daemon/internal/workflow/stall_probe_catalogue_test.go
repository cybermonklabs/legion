package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every action declaration is classified, including helpers and environment actions, so a new
// daemon action cannot enter through a wrapper without this check noticing its declaration.
// This is scope coverage, not a claim that every refused input of each action is enumerated.
var stallProbeCatalogue = map[string]string{
	"initScenario":      "Fixture initialization, not a transition the daemon can refuse.",
	"initIn":            "Fixture initialization wrapper around initScenario.",
	"initWith":          "Fixture initialization wrapper around initIn.",
	"init":              "Nondeterministic fixture selection, not a daemon transition.",
	"pushHeadWith":      "GitHub/environment push; the daemon receives applyHeadEventAt instead.",
	"pushHead":          "Nondeterministic wrapper around the environment's pushHeadWith.",
	"pushBaseWith":      "GitHub/environment push; the daemon receives applyBaseEventAt instead.",
	"pushBase":          "Nondeterministic wrapper around the environment's pushBaseWith.",
	"compute":           "GitHub computes an answer; no daemon fact represents its computation.",
	"runCIWith":         "External CI settlement; valid settlements are replayed, not daemon decisions to reject CI.",
	"runCI":             "Nondeterministic wrapper around the external runCIWith.",
	"moveTo":            "Shared phase-move implementation; advance and moveBack select its API path.",
	"advance":           "Rollback probes: stale worker generations, held completion, replaced head, implementing before a recorded PR, acceptance/sign-off phase and undecided approval. Other worker/sign-off moves may precede a recorded PR.",
	"moveBack":          "Rollback probe: backward move with no target; selected valid moves replay through backward.",
	"review":            "Rollback probe: technical completion outside reviewing, comparing only phase/notice effects. Repeated technical handoffs in reviewing are valid replay actions, not refusals.",
	"merge":             "External GitHub merged observation, not a daemon permission to merge; replayed when recorded, with a rollback probe showing an unrecorded PR is ignored.",
	"close":             "GitHub close observation, not a daemon permission to close; replayed as the external fact.",
	"reopen":            "GitHub reopen observation; lifecycle freshness is probed through applyHeadEventAt's same synchronize intake.",
	"launchWith":        "External session/launch change followed by ClaimReady; receipt replay guards are probed under readyAgain.",
	"readyAgain":        "Rollback probes: launch zero, a launch already covered by a pending row or SentLaunch, and an unassigned recipient.",
	"crashWith":         "External session disappearance; no engine fact or policy decision rejects it.",
	"crash":             "Nondeterministic wrapper around the external crashWith.",
	"launch":            "Nondeterministic wrapper around launchWith.",
	"holdWith":          "External issue-hold observation; held worker completion is probed under advance.",
	"pauseProject":      "External project-pause change; no engine fact refuses it. The daemon delivery replay checks the modeled pause gate and leaves rows waiting.",
	"resumeProject":     "External project-resume change; no engine refusal applies. The daemon delivery replay checks the row's delivery after the model resumes.",
	"stopAccepting":     "External listener change: the listener starts refusing forwards. No engine fact refuses it; the daemon delivery replay answers each row with ErrNotDelivered, ErrRefusedByHolder and ErrPublishDenied.",
	"acceptForwards":    "External listener change: the listener accepts forwards again. No engine fact refuses it.",
	"refuseWith":        "Listener answer to one outbox run, not an engine decision; the engine replay keeps a retried row and drops an architect notice the executor finishes, and the delivery replay compares each answer with the code.",
	"refuse":            "Nondeterministic listener-answer wrapper around refuseWith.",
	"attempt":           "Choice between deliver and refuse for one outbox run.",
	"applyHeadEventAt":  "Rollback probes: repeated head and older lifecycle clock; valid head observations replay through synchronized.",
	"applyHeadEvent":    "Index-zero wrapper around applyHeadEventAt.",
	"applyAnyHeadEvent": "Nondeterministic event-index wrapper around applyHeadEventAt.",
	"applyBaseEventAt":  "Rollback probe: already recorded BaseMoved identity.",
	"applyBaseEvent":    "Index-zero wrapper around applyBaseEventAt.",
	"applyAnyBaseEvent": "Nondeterministic event-index wrapper around applyBaseEventAt.",
	"readWith":          "Scheduler I/O, not an engine fact; TestStallNoticeReadsAgreeWithTheModel checks its obligations, answers and emitted facts.",
	"read":              "Nondeterministic rules-answer wrapper around readWith.",
	"confirmRowWith":    "Rollback probes cover absent/stale first-read completion and too-early confirmation; the reads replay checks row eligibility and I/O.",
	"confirmRow":        "Nondeterministic rules/give-up wrapper around confirmRowWith.",
	"applyRead":         "Rollback probes: unrecorded/closed PR, wrong head, older read clock and conflicting confirmation before the minute bound.",
	"tick":              "Advances the model clock only; no intake fact or engine action exists to refuse. Due-row behavior belongs to the reads replay.",
	"expireReviews":     "Rollback probe when no deferred review exists; enabled expiry advances past the deadline and replays expireDeferredReviews. The model has no early-deadline expiry action.",
	"restart":           "Recreates in-memory scheduling, not persisted engine state; startup reads and preserved state are checked by the reads replay.",
	"deliver":           "deliveryGuards probes notice/merge-forward workflow fences and wrong identities; the daemon replay covers architect notices, sessions and pauses.",
	"environment":       "Choice among the individually classified external/phase/session actions.",
	"applyAny":          "Nondeterministic in-flight index wrapper around applyRead.",
	"deliverFor":        "Nondeterministic row wrapper around deliver.",
	"daemon":            "Choice among the individually classified daemon actions.",
	"step":              "Choice between environment and daemon; no separate Go transition.",
}

var stallActionDeclaration = regexp.MustCompile(`(?m)^\s*action\s+([A-Za-z_][A-Za-z_0-9]*)\b`)

func checkStallProbeCatalogue(source string) error {
	declarations := stallActionDeclaration.FindAllStringSubmatch(source, -1)
	if len(declarations) == 0 {
		return fmt.Errorf("UNKNOWN: stall_notice.qnt has no readable action declarations")
	}
	seen := map[string]bool{}
	for _, declaration := range declarations {
		name := declaration[1]
		if seen[name] {
			return fmt.Errorf("duplicate model action %s", name)
		}
		seen[name] = true
		if strings.TrimSpace(stallProbeCatalogue[name]) == "" {
			return fmt.Errorf("model action %s has no refusal-probe or scope entry; add its driven probe or state why it has no engine refusal", name)
		}
	}
	var removed []string
	for name := range stallProbeCatalogue {
		if !seen[name] {
			removed = append(removed, name)
		}
	}
	if len(removed) > 0 {
		slices.Sort(removed)
		return fmt.Errorf("probe catalogue names absent model actions: %s", strings.Join(removed, ", "))
	}
	return nil
}

func TestStallNoticeProbeCatalogueNamesEveryAction(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "tests", "models", "stall-notice", "stall_notice.qnt"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	end := strings.LastIndex(text, "}")
	if end < 0 {
		t.Fatal("UNKNOWN: model module has no closing brace")
	}
	control := text[:end] + "\n  action uncataloguedDaemonDecision = true\n" + text[end:]
	if err := checkStallProbeCatalogue(control); err == nil || !strings.Contains(err.Error(), "uncataloguedDaemonDecision") {
		t.Fatalf("new-action control did not identify the uncatalogued daemon action: %v", err)
	} else {
		t.Logf("new-action control refused: %v", err)
	}
	if err := checkStallProbeCatalogue(""); err == nil || !strings.Contains(err.Error(), "UNKNOWN") {
		t.Fatalf("empty-source control was accepted: %v", err)
	}
	if err := checkStallProbeCatalogue(text); err != nil {
		t.Fatal(err)
	}
	t.Logf("catalogued all %d model action declarations: rollback probes, delivery fences, scheduler checks or explicit non-engine scope", len(stallProbeCatalogue))
}
