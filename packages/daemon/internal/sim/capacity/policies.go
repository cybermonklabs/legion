package capacity

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// `legion-sim capacity policies` writes two documents from one capacity input for one workload:
// the runner policy (RunnerPolicy), which pool runs each job and how many at once, and the
// cancellation policy (CancellationPolicy), which act cancels a run and how long its stop takes.
// Each is one JSON object in canonical key order (document.go) with a schema_version of its own,
// the workload revisions it covers, the digests of the inputs it read and the commit of the
// build that wrote it; its SHA-256 is the run header's runner_policy_digest or
// cancellation_policy_digest. Neither infers a fact its input lacks: a fact the record does not
// hold is named, and the document says it is incomplete.

// The schema versions of the two policies, each independent of the other and of InputVersion.
const (
	RunnerPolicyVersion       = 1
	CancellationPolicyVersion = 1
)

// The status of a policy, a pool and a revision's acts: complete, or incomplete with each fact it
// lacks named.
const (
	PolicyComplete   = "complete"
	PolicyIncomplete = "incomplete"
)

// ReleaseAtEffectiveEnd is the one release rule of a runner: a job holds its slot until its
// effective end, the stop of a cancelled job included, never only until a cancel is requested.
const ReleaseAtEffectiveEnd = "effective_end"

// PolicyGap is a fact a policy lacks: the repository it is of, what it is about, and why.
type PolicyGap struct {
	Reason     string `json:"reason"`
	Repository string `json:"repository"`
	Subject    string `json:"subject"`
}

func comparePolicyGaps(a, b PolicyGap) int {
	if c := strings.Compare(a.Repository, b.Repository); c != 0 {
		return c
	}
	if c := strings.Compare(a.Subject, b.Subject); c != 0 {
		return c
	}
	return strings.Compare(a.Reason, b.Reason)
}

// headRevisionEvents are the events whose run GitHub makes from the workflow file at the run's
// head commit, the rule by which selection proves their revision too (provenance.go); a
// pull_request, pull_request_review or pull_request_target run runs another commit than its head.
var headRevisionEvents = []string{"delete", "merge_group", "push", "schedule", "workflow_dispatch", "workflow_run"}

// projectRepositories is the input's repositories whose own runs a replay simulates, each with its
// capacity reads finished and not read for occupancy alone, in name order.
func projectRepositories(in Inputs) []string {
	var repos []string
	for _, repo := range slices.Sorted(maps.Keys(in.Repositories)) {
		if r := in.Repositories[repo]; r != nil && r.Coverage != nil && !r.Coverage.OccupancyOnly {
			repos = append(repos, repo)
		}
	}
	return repos
}

// workloadPlacement is where a policy's workload stands: the revisions it covers, and each
// project repository's recorded runs placed at the workflow revision they ran, or the reason none
// is known.
type workloadPlacement struct {
	candidate bool
	revisions []string
	placed    map[string]map[int64]string
	unplaced  map[string]map[int64]string
}

// placeWorkload places workload: `historical`, whose revisions are those the recorded runs of the
// project repositories ran, or the candidate's final head commit, its one revision. A run's
// revision is its exact workflow revision where the input's selection facts prove it, else its head
// commit for an event GitHub runs at its head (headRevisionEvents); any other run is unplaced and
// keeps the reason. A historical workload none of whose runs is placed covers no revision and is
// refused.
func placeWorkload(in Inputs, workload string) (workloadPlacement, error) {
	w := workloadPlacement{candidate: workload != selection.WorkloadHistorical,
		placed: map[string]map[int64]string{}, unplaced: map[string]map[int64]string{}}
	if w.candidate && !raw.IsCommitSHA(workload) {
		return workloadPlacement{}, fmt.Errorf("--workload %q is neither historical nor a whole commit", workload)
	}
	revisions := map[string]bool{}
	for _, repo := range projectRepositories(in) {
		r := in.Repositories[repo]
		proven := map[int64]selection.Provenance{}
		if facts := in.Selection[repo]; facts != nil {
			for _, p := range facts.Provenance {
				proven[p.Run] = p
			}
		}
		placed, unplaced := map[int64]string{}, map[int64]string{}
		for _, run := range r.Runs {
			p, held := proven[run.ID]
			switch {
			case held && p.Status == selection.Exact && p.WorkflowRevision != nil:
				placed[run.ID] = p.WorkflowRevision.Commit
			case slices.Contains(headRevisionEvents, run.Event):
				placed[run.ID] = run.HeadSHA
			case held:
				unplaced[run.ID] = fmt.Sprintf("its workflow revision is %s, which names no commit: %s", p.Status, p.Reason)
			default:
				unplaced[run.ID] = fmt.Sprintf("a %s run's workflow revision is no head commit, and the input holds no proof of it", run.Event)
			}
		}
		for _, revision := range placed {
			revisions[revision] = true
		}
		w.placed[repo], w.unplaced[repo] = placed, unplaced
	}
	if w.candidate {
		w.revisions = []string{workload}
		return w, nil
	}
	if len(revisions) == 0 {
		return workloadPlacement{}, errors.New("no recorded run of the capacity input stands at a known workflow revision, so a historical policy would cover none")
	}
	w.revisions = slices.Sorted(maps.Keys(revisions))
	return w, nil
}

// validWorkload says whether a policy's workload and revisions agree: a candidate covers its one
// commit, and every revision is a whole commit, sorted and named once.
func validWorkload(workload string, revisions []string) bool {
	if len(revisions) == 0 || !ascending(revisions, strings.Compare) || slices.ContainsFunc(revisions, func(r string) bool { return !raw.IsCommitSHA(r) }) {
		return false
	}
	if workload == selection.WorkloadHistorical {
		return true
	}
	return raw.IsCommitSHA(workload) && len(revisions) == 1 && revisions[0] == workload
}

// validDigests says whether a policy names the digests of the inputs it read: the capacity
// input's, and the background manifest's or null where it read none.
func validDigests(capacityInput string, background *string) bool {
	return inputDigest(capacityInput) && (background == nil || inputDigest(*background))
}

// validGaps says whether a policy's gaps each name a subject and a reason, in their order, each
// once.
func validGaps(gaps []PolicyGap) bool {
	return ascending(gaps, comparePolicyGaps) && !slices.ContainsFunc(gaps, func(g PolicyGap) bool { return g.Subject == "" || g.Reason == "" })
}
