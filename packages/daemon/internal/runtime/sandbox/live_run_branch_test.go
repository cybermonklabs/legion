//go:build e2e

package sandbox

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"time"
)

// Live proofs of one shared repository use different seeds so no run writes another run's branch.
func runIssue(seed string) string {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(seed))
	return fmt.Sprintf("S4A-%d", sum.Sum32())
}

// A live run killed by the 150-minute test timeout skips branch cleanup.
const staleRunBranchAge = 4 * time.Hour

var runBranchName = regexp.MustCompile(`^legion/S4A-[0-9]+$`)

// The commit message distinguishes a proof's branch from a person's branch of the same shape.
func runCommitMessage(branch string) string { return "Stage 4a: " + branch + "'s own commit" }

// runBranch is a branch of the run's repository, its commit's message and when it was committed.
type runBranch struct {
	name, message string
	committed     time.Time
}

// The age and commit message protect both a running proof and a person's branch from cleanup.
func staleRunBranches(branches []runBranch, now time.Time) []string {
	var stale []string
	for _, b := range branches {
		if runBranchName.MatchString(b.name) && b.message == runCommitMessage(b.name) && now.Sub(b.committed) > staleRunBranchAge {
			stale = append(stale, b.name)
		}
	}
	return stale
}
