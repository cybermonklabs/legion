package blockers

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestBlockedByRequiresCurrentPlannedMerges(t *testing.T) {
	t.Parallel()
	const repo, branch, key = "acme/widgets", "feature/one", "CODE-1"
	at := time.Unix(120, 0).UTC()
	good := record.BlockerPull{Repo: repo, HeadRepo: repo, Branch: branch, Base: "main", DefaultBranch: "main", State: record.PullRequestMerged, MergedAt: at}
	cases := []struct {
		name string
		edit func(*Row)
		hold bool
	}{
		{name: "all planned merges on main"},
		{name: "missing branch", hold: true, edit: func(row *Row) { row.Merge.Planned[0] = "" }},
		{name: "missing merge evidence", hold: true, edit: func(row *Row) { row.Merge = nil }},
		{name: "unknown possible match", hold: true, edit: func(row *Row) {
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{Repo: repo})
		}},
		{name: "wrong base", hold: true, edit: func(row *Row) { row.Merge.Pulls[0].Base = "release" }},
		{name: "fork", hold: true, edit: func(row *Row) { row.Merge.Pulls[0].HeadRepo = "example/widgets" }},
		{name: "wrong repository", hold: true, edit: func(row *Row) { row.Merge.Pulls[0].Repo = "acme/other" }},
		{name: "planned branch name in another repository", hold: true, edit: func(row *Row) {
			row.Merge.Pulls[0].Repo, row.Merge.Pulls[0].HeadRepo = "acme/other", "acme/other"
		}},
		{name: "unread history", hold: true, edit: func(row *Row) { row.Merge.HistoryKnown = false }},
		{name: "before reopen", hold: true, edit: func(row *Row) { row.Merge.ReopenedAt = at.Add(time.Second) }},
		{name: "Dispatch advanced", hold: true, edit: func(row *Row) { row.Seq++ }},
		{name: "open pull on planned branch", hold: true, edit: func(row *Row) {
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{Repo: repo, HeadRepo: repo, Branch: branch, State: record.PullRequestOpen})
		}},
		{name: "unrelated open pull", edit: func(row *Row) {
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{Repo: repo, HeadRepo: repo, Branch: "feature/other", State: record.PullRequestOpen})
		}},
		{name: "first of two merges", hold: true, edit: func(row *Row) { row.Merge.Planned = append(row.Merge.Planned, "feature/two") }},
		{name: "both planned merges", edit: func(row *Row) {
			row.Merge.Planned = append(row.Merge.Planned, "feature/two")
			second := good
			second.Branch = "feature/two"
			row.Merge.Pulls = append(row.Merge.Pulls, second)
		}},
		{name: "closed without a pull request", edit: func(row *Row) { row.Status, row.Merge = "done", nil }},
		{name: "unplanned blocker merges in another repository", edit: func(row *Row) {
			row.Merge.Planned = nil
			row.Merge.Pulls[0].Repo, row.Merge.Pulls[0].HeadRepo = "acme/other", "acme/other"
		}},
		{name: "unplanned blocker has another open pull", hold: true, edit: func(row *Row) {
			row.Merge.Planned = nil
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{
				Repo: "acme/other", HeadRepo: "acme/other", Branch: "feature/open", State: record.PullRequestOpen,
			})
		}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			row := Row{Status: "verifying", Seq: 12, Merge: &record.BlockerMerge{
				Seq: 12, Repo: repo, Planned: []string{branch}, HistoryKnown: true, Pulls: []record.BlockerPull{good},
			}}
			if tt.edit != nil {
				tt.edit(&row)
			}
			wait := UnfinishedOf(map[string]Row{key: row}, []string{key})
			if (len(wait) != 0) != tt.hold {
				t.Fatalf("UnfinishedOf = %v, hold = %t", wait, tt.hold)
			}
		})
	}
}

func TestStartedGenerationKeepsItsMergedInputAfterReopen(t *testing.T) {
	t.Parallel()
	const blocker, dependent = "CODE-1", "CODE-2"
	rows := map[string]Row{
		blocker:   {Status: "in_progress", Seq: 3},
		dependent: {Blockers: []string{blocker}, Accepted: map[string]uint64{blocker: 7}},
	}
	if got := unfinishedStarted(rows, record.Issue{Key: dependent, Generation: 7}); len(got) != 0 {
		t.Fatalf("started generation waits again: %v", got)
	}
	if got := unfinishedStarted(rows, record.Issue{Key: dependent, Generation: 8}); len(got) != 1 || got[0] != blocker {
		t.Fatalf("new generation waits on %v, want %s", got, blocker)
	}
	if got := Unfinished(rows, dependent); len(got) != 1 || got[0] != blocker {
		t.Fatalf("before admission, waits on %v, want %s", got, blocker)
	}
}
