package classify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// sharedNameHead is the head the shared-name fixture's settlements are of.
const sharedNameHead = "b3931ac9dde17d67298c99aeb35d1470a8ec04cf"

// settlementPayload is the part of a checks settlement's payload the daemon's intake reads into a
// candidate (decodeChecks).
type settlementPayload struct {
	Repo      string `json:"repo"`
	Number    string `json:"number"`
	SHA       string `json:"sha"`
	CheckRuns []struct {
		Name       string `json:"name"`
		ID         int64  `json:"id"`
		Conclusion string `json:"conclusion"`
	} `json:"check_runs"`
	Generation int64                     `json:"generation"`
	Snapshot   string                    `json:"snapshot"`
	Failed     struct{ Checks []string } `json:"failed"`
	Cancelled  struct{ Checks []string } `json:"cancelled"`
	Skipped    struct{ Checks []string } `json:"skipped"`
	Statuses   []record.CommitStatus     `json:"statuses"`
}

// candidate is the settlement as the intake reads it: each check_runs entry with its id and word, a
// run the skipped group names skipped, the failed and cancelled names, the generation and snapshot,
// and the terminal statuses.
func (s settlementPayload) candidate() SettlementCandidate {
	candidate := SettlementCandidate{Head: s.SHA, Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: s.Failed.Checks, Cancelled: s.Cancelled.Checks, Statuses: s.Statuses}
	for _, run := range s.CheckRuns {
		attempt := record.AttemptRun{Name: run.Name, ID: run.ID, GitHubConclusion: run.Conclusion}
		if slices.Contains(s.Skipped.Checks, run.Name) {
			attempt.Conclusion = record.RunSkipped
		}
		candidate.CheckRuns = append(candidate.CheckRuns, attempt)
	}
	return candidate
}

// sharedNameCandidates is each settlement of the shared fixture
// packages/contracts/fixtures/checks-settlement/shared-name-apps.json, which Envoy's listener test
// writes from its fold, in order, as the daemon's intake reads one into a candidate, and whose
// summary loop published each (settledBy).
func sharedNameCandidates(t *testing.T) ([]SettlementCandidate, []string) {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "shared-name-apps.json"))
	if err != nil {
		t.Fatalf("read the shared fixture: %v", err)
	}
	var fixture struct {
		Steps []struct {
			SettledBy  string            `json:"settledBy"`
			Settlement settlementPayload `json:"settlement"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture: %v", err)
	}
	candidates := make([]SettlementCandidate, 0, len(fixture.Steps))
	settledBy := make([]string, 0, len(fixture.Steps))
	for _, step := range fixture.Steps {
		candidates = append(candidates, step.Settlement.candidate())
		settledBy = append(settledBy, step.SettledBy)
	}
	if len(candidates) == 0 {
		t.Fatal("the shared fixture holds no settlement")
	}
	return candidates, settledBy
}

// The settlements of the shared-name fixture, two Apps' runs of one name whose failing App changes
// (App A fails at id 100, App B passes at 200, App A passes at 300, App B fails at 400), replayed in
// the order the listener published them on one pull request at their head, are each newer than the
// fence they meet, never older and never mixed (CompareAttemptSets), and each applies
// (ApplySettlement): a name's id never goes down. The settlement the listener publishes after the
// build before's has the same runs at a higher generation, and is newer by it. The fence
// (mergeAttemptSets) keeps each name's run of highest id whole: its id, its head and its conclusion
// are all one run's, so the shared name's run never takes another run's conclusion, and the pull
// request fails the name exactly where the settlement does, App A's failure below App B's pass
// among them.
func TestTheSharedNameSettlementsNeverReadAsOlder(t *testing.T) {
	candidates, settledBy := sharedNameCandidates(t)
	pr := record.PullRequest{HeadSHA: sharedNameHead, CheckedHead: sharedNameHead}
	sawEqual := false
	for i, in := range candidates {
		if in.Head != sharedNameHead {
			t.Fatalf("step %d settles %s, want %s", i, in.Head, sharedNameHead)
		}
		order := CompareAttemptSets(pr.CheckRuns, in.CheckRuns)
		switch {
		case i > 0 && order != AttemptSetNewer && order != AttemptSetEqual:
			t.Fatalf("step %d (%s) reads %s against the fence %+v: %+v", i, settledBy[i], order, pr.CheckRuns, in.CheckRuns)
		case order == AttemptSetEqual && i > 0:
			if in.Generation <= pr.Generation {
				t.Fatalf("step %d (%s) names the fence's runs again at generation %d after %d, want a higher one", i, settledBy[i], in.Generation, pr.Generation)
			}
			sawEqual = sawEqual || settledBy[i-1] == "build before" && settledBy[i] == "listener"
		}
		if classified := ClassifySettlement(pr, in); classified != SettlementNewer {
			t.Fatalf("step %d (%s) is %s, want newer", i, settledBy[i], classified)
		}
		fence := mergeAttemptSets(pr.CheckRuns, stampedRuns(in))
		for _, run := range stampedRuns(in) {
			i := slices.IndexFunc(fence, func(kept record.AttemptRun) bool { return kept.Name == run.Name })
			if i < 0 || fence[i] != run {
				t.Fatalf("the fence %+v does not keep the settlement's run %+v whole", fence, run)
			}
		}
		next, applied := ApplySettlement(pr, in)
		if !applied || !reflect.DeepEqual(next.CheckRuns, fence) || !slices.Equal(next.Failing, in.Failing) || next.Generation != in.Generation {
			t.Fatalf("step %d (%s) applied %t: fence %+v, failing %v, generation %d; want %+v, %v, %d",
				i, settledBy[i], applied, next.CheckRuns, next.Failing, next.Generation, fence, in.Failing, in.Generation)
		}
		pr = next
	}
	if !sawEqual {
		t.Fatal("the shared fixture holds no settlement of the listener after the build before's of the same runs")
	}
}

// mixedBuildSequence is the settlements of one head on one surface of the shared fixture
// packages/contracts/fixtures/checks-settlement/mixed-builds.jsonl, in the order a listener of
// either build published them: what one daemon subscribed to that surface receives of the head.
type mixedBuildSequence struct {
	key        string
	candidates []SettlementCandidate
}

// mixedBuildSequences is the mixed-build fixture's settlements read as the intake reads each into a
// candidate, grouped by the sequence each line names, its pull request and its head, each group in
// the fixture's order.
func mixedBuildSequences(t *testing.T) []mixedBuildSequence {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "mixed-builds.jsonl"))
	if err != nil {
		t.Fatalf("read the mixed-build fixture: %v", err)
	}
	var sequences []mixedBuildSequence
	at := map[string]int{}
	for i, text := range strings.Split(strings.TrimSpace(string(encoded)), "\n") {
		if text == "" {
			continue
		}
		var line struct {
			Sequence string `json:"sequence"`
			Envelope struct {
				Payload string `json:"payload"`
			} `json:"envelope"`
		}
		var s settlementPayload
		if err := json.Unmarshal([]byte(text), &line); err != nil || line.Sequence == "" || json.Unmarshal([]byte(line.Envelope.Payload), &s) != nil || s.SHA == "" {
			t.Fatalf("line %d of the mixed-build fixture is no sequence and settlement (%v): %s", i+1, err, text)
		}
		key := fmt.Sprintf("%s %s#%s@%s", line.Sequence, s.Repo, s.Number, s.SHA)
		j, ok := at[key]
		if !ok {
			j = len(sequences)
			at[key] = j
			sequences = append(sequences, mixedBuildSequence{key: key})
		}
		sequences[j].candidates = append(sequences[j].candidates, s.candidate())
	}
	if len(sequences) == 0 {
		t.Fatal("the mixed-build fixture holds no settlement")
	}
	return sequences
}

// Each head's settlements of the mixed-build fixture, replayed in the order the surface published
// them, main's listener's and this change's interleaved as a rolling deploy and a rollback publish
// them, are each newer than the fence they meet, a news of statuses alone, or the same settlement
// again: none reads older (stale) or mixed (conflict), and each newer one applies.
func TestTheMixedBuildSettlementsNeverReadAsOlder(t *testing.T) {
	for _, sequence := range mixedBuildSequences(t) {
		head := sequence.candidates[0].Head
		pr := record.PullRequest{HeadSHA: head, CheckedHead: head}
		for i, in := range sequence.candidates {
			switch classified := ClassifySettlement(pr, in); classified {
			case SettlementNewer, SettlementStatusesOnly:
				next, applied := ApplySettlement(pr, in)
				if !applied {
					t.Fatalf("%s: settlement %d is %s and does not apply to %+v", sequence.key, i, classified, pr)
				}
				pr = next
			case SettlementDuplicate:
			default:
				t.Fatalf("%s: settlement %d (generation %d, runs %+v) is %s against the fence %+v at generation %d",
					sequence.key, i, in.Generation, in.CheckRuns, classified, pr.CheckRuns, pr.Generation)
			}
		}
	}
}
