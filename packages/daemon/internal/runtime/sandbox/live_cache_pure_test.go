//go:build e2e

// The Stage 4a cache checks' pure logic. None of it touches a cluster.
package sandbox

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"time"
)

func runIssue(seed string) string {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(seed))
	return fmt.Sprintf("S4A-%d", sum.Sum32())
}

func cacheRunIssue(project string) string { return runIssue(project) }

const staleRunBranchAge = 4 * time.Hour

var cacheBranch = regexp.MustCompile(`^legion/S4A-[0-9]+$`)

func runCommitMessage(branch string) string { return "Stage 4a: " + branch + "'s own commit" }

type runBranch struct {
	name, message string
	committed     time.Time
}

func staleRunBranches(branches []runBranch, now time.Time) []string {
	var stale []string
	for _, b := range branches {
		if cacheBranch.MatchString(b.name) && b.message == runCommitMessage(b.name) && now.Sub(b.committed) > staleRunBranchAge {
			stale = append(stale, b.name)
		}
	}
	return stale
}
