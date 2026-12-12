package classify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// sharedNameHead is the head the shared-name fixture's settlements are of.
const sharedNameHead = "b3931ac9dde17d67298c99aeb35d1470a8ec04cf"

// sharedNameCandidates is each settlement of the shared fixture
// packages/contracts/fixtures/checks-settlement/shared-name-apps.json, which Envoy's listener test
// writes from its fold, in order, as the daemon's intake reads one into a candidate (decodeChecks):
// each check_runs entry with its id and word, a run the skipped group names skipped, the failed and
// cancelled names, the generation and snapshot, and the terminal statuses; and whose summary loop
// published each (settledBy).
func sharedNameCandidates(t *testing.T) ([]SettlementCandidate, []string) {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "shared-name-apps.json"))
	if err != nil {
		t.Fatalf("read the shared fixture: %v", err)
	}
	var fixture struct {
		Steps []struct {
			SettledBy  string `json:"settledBy"`
			Settlement struct {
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
			} `json:"settlement"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture: %v", err)
	}
	candidates := make([]SettlementCandidate, 0, len(fixture.Steps))
	settledBy := make([]string, 0, len(fixture.Steps))
	for _, step := range fixture.Steps {
		s := step.Settlement
		candidate := SettlementCandidate{Head: s.SHA, Generation: s.Generation, Snapshot: s.Snapshot,
			Failing: s.Failed.Checks, Cancelled: s.Cancelled.Checks, Statuses: s.Statuses}
		for _, run := range s.CheckRuns {
			attempt := record.AttemptRun{Name: run.Name, ID: run.ID, GitHubConclusion: run.Conclusion}
			if slices.Contains(s.Skipped.Checks, run.Name) {
				attempt.Conclusion = record.RunSkipped
			}
			candidate.CheckRuns = append(candidate.CheckRuns, attempt)
		}
		candidates = append(candidates, candidate)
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
