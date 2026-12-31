//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var (
	FormerA = strings.Repeat("a", 40)
	FormerB = strings.Repeat("b", 40)
	FormerC = strings.Repeat("c", 40)
	FormerD = strings.Repeat("d", 40)
	FormerE = strings.Repeat("e", 40)
)

func FormerSecond(seconds int) time.Time {
	return time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC).Add(time.Duration(seconds) * time.Second)
}

type HeadWrite struct {
	action, head, before string
	at                   time.Time
}

func PushOf(before, head string, at int) HeadWrite {
	return HeadWrite{"synchronize", head, before, FormerSecond(at)}
}
func PrEventOf(action, head string, at int) HeadWrite {
	return HeadWrite{action, head, "", FormerSecond(at)}
}

func WriteHeadOf(t *testing.T, database *store.Store, repo string, number int, issue string, w HeadWrite) {
	t.Helper()
	at, now := w.at, time.Now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: w.head, HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "The work", EventAt: &at, CheckedAt: &now,
		FromEvent: w.action != "read", Before: w.before, Reopened: w.action == "reopened",
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, "title"
	}
	switch w.action {
	case "closed":
		head.State = "closed"
	case "merged":
		head.State, head.MergeCommitSHA, head.MergedAt = "merged", MergeCommit, &at
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, head); err != nil {
		t.Fatalf("write %s of %s#%d at %.7s: %v", w.action, repo, number, w.head, err)
	}
}

func AbbreviatedSubjects(subjects map[string][]int) map[string][]int {
	short := map[string][]int{}
	for head, numbers := range subjects {
		short[head[:min(7, len(head))]] = numbers
	}
	return short
}

func Abbreviated(commits []string) []string {
	short := make([]string, len(commits))
	for index, commit := range commits {
		short[index] = commit[:min(7, len(commit))]
	}
	return short
}
