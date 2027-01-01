//go:build testhooks

package apitest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	CutChainWholeReader  = "cut-chain-whole-reader@example.com"
	CutChainSeenReader   = "cut-chain-seen-reader@example.com"
	CutChainHiddenReader = "cut-chain-hidden-reader@example.com"
)

const (
	CutChainA = "cut-chain-a"
	CutChainB = "cut-chain-b"
)

const cutChainPadding = 40

type cutChainIssue struct {
	Key, parent string
	priority    *int16
	advances    []string
}

var CutChains = []struct {
	Name   string
	Issues []cutChainIssue
}{
	{"a hidden issue at three depths of one chain, each above a cut root", []cutChainIssue{
		{"SEEN-1", "", new(int16(1)), []string{CutChainA}},
		{"HIDE-1", "SEEN-1", nil, nil},
		{"SEEN-2", "HIDE-1", nil, nil},
		{"HIDE-2", "SEEN-2", new(int16(3)), []string{CutChainB}},
		{"SIDE-1", "HIDE-2", nil, nil},
		{"SIDE-2", "SIDE-1", new(int16(2)), []string{CutChainB}},
		{"HIDE-3", "SIDE-2", nil, nil},
		{"SEEN-3", "HIDE-3", nil, nil},
		{"SEEN-4", "SEEN-3", nil, nil},
	}},
	{"two cut roots on one chain, the upper with values of its own that the lower's hidden parent carries", []cutChainIssue{
		{"SIDE-3", "", new(int16(2)), []string{CutChainB}},
		{"HIDE-4", "SIDE-3", nil, nil},
		{"SEEN-5", "HIDE-4", new(int16(1)), []string{CutChainA}},
		{"SEEN-6", "SEEN-5", nil, nil},
		{"HIDE-5", "SEEN-6", nil, nil},
		{"SIDE-4", "HIDE-5", nil, nil},
		{"SIDE-5", "SIDE-4", nil, nil},
	}},
	{"a cut root with a priority of its own under a hidden parent of another level", []cutChainIssue{
		{"SEEN-7", "", new(int16(0)), nil},
		{"HIDE-6", "SEEN-7", new(int16(3)), []string{CutChainB}},
		{"SEEN-8", "HIDE-6", new(int16(2)), nil},
		{"SEEN-9", "SEEN-8", nil, nil},
		{"SIDE-6", "SEEN-8", nil, nil},
	}},
	{"a cut root that states a priority its hidden parent states too", []cutChainIssue{
		{"SIDE-7", "", new(int16(1)), []string{CutChainA}},
		{"HIDE-7", "SIDE-7", nil, []string{CutChainA, CutChainB}},
		{"SIDE-8", "HIDE-7", nil, []string{CutChainA}},
		{"SIDE-9", "SIDE-8", nil, nil},
		{"SEEN-10", "SIDE-9", nil, nil},
	}},
	{"an issue with values of its own below a cut root with none", []cutChainIssue{
		{"SEEN-11", "", new(int16(0)), []string{CutChainB}},
		{"HIDE-8", "SEEN-11", new(int16(1)), []string{CutChainA}},
		{"SEEN-12", "HIDE-8", nil, nil},
		{"SEEN-13", "SEEN-12", new(int16(3)), []string{CutChainA}},
		{"SEEN-14", "SEEN-13", nil, nil},
		{"SIDE-10", "SEEN-14", nil, nil},
	}},
	{"parents across a project one restricted reader may read and the other may not", []cutChainIssue{
		{"SEEN-15", "", new(int16(2)), []string{CutChainA}},
		{"WIDE-1", "SEEN-15", nil, nil},
		{"SIDE-11", "WIDE-1", nil, nil},
		{"SIDE-12", "SIDE-11", new(int16(0)), nil},
		{"SEEN-16", "SIDE-12", nil, nil},
		{"WIDE-2", "SEEN-16", nil, []string{CutChainB}},
		{"SEEN-17", "WIDE-2", nil, nil},
	}},
	{"a cut root of one restricted reader below a cut root of the other", []cutChainIssue{
		{"HIDE-9", "", new(int16(1)), []string{CutChainB}},
		{"WIDE-3", "HIDE-9", nil, nil},
		{"SEEN-18", "WIDE-3", nil, nil},
		{"WIDE-4", "WIDE-3", new(int16(2)), []string{CutChainA}},
		{"SEEN-19", "WIDE-4", nil, nil},
		{"SEEN-20", "SEEN-19", new(int16(3)), nil},
	}},
	{"a cut root under a hidden root that resolves no priority", []cutChainIssue{
		{"HIDE-10", "", nil, []string{CutChainB}},
		{"SEEN-21", "HIDE-10", nil, nil},
		{"SIDE-13", "SEEN-21", nil, []string{CutChainA}},
		{"SEEN-22", "SIDE-13", new(int16(1)), nil},
	}},
}

var cutChainProjects = []string{"SEEN", "SIDE", "HIDE", "WIDE"}

func WriteCutChains(t *testing.T, database *store.Store) {
	t.Helper()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var written []cutChainIssue
	for _, chain := range CutChains {
		written = append(written, chain.Issues...)
	}
	for n := range cutChainPadding {
		written = append(written, cutChainIssue{Key: fmt.Sprintf("WIDE-%d", 5+n)})
	}
	keys, projects, parents, ranks := make([]string, len(written)), make([]string, len(written)), make([]*string, len(written)), make([]string, len(written))
	numbers, priorities := make([]int, len(written)), make([]*int16, len(written))
	numbered := map[string]int{}
	for index, issue := range written {
		project, number, ok := strings.Cut(issue.Key, "-")
		n, err := strconv.Atoi(number)
		if !ok || err != nil {
			t.Fatalf("%s is no key of a project and a number", issue.Key)
		}
		keys[index], projects[index], numbers[index], priorities[index], ranks[index] = issue.Key, project, n, issue.priority, SeededRank(index)
		if issue.parent != "" {
			parents[index] = &issue.parent
		}
		numbered[project] = max(numbered[project], n)
	}
	var projectRows [][]any
	for _, key := range cutChainProjects {
		projectRows = append(projectRows, SeededProject(key, numbered[key], at))
	}
	CopySeededRows(t, database, "projects", SeededProjectColumns, projectRows)
	SeedExec(t, database, "the three readers", `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full'), ($3, 'full')`,
		CutChainWholeReader, CutChainSeenReader, CutChainHiddenReader)
	SeedExec(t, database, "the private projects of the reader who sees every project", `
		update projects set owner = $1, visibility = 'private' where key not in ('SEEN', 'SIDE')`, CutChainWholeReader)
	SeedExec(t, database, "the access lists for the reader of every project but HIDE", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select key, 'person', $1, jsonb_build_object('kind', 'user', 'id', 'alice')
		from projects where key not in ('SEEN', 'SIDE', 'HIDE')`, CutChainHiddenReader)
	SeedExec(t, database, "the issues", `
		insert into issues (key, project_key, number, title, status, parent_key, priority, created_by, rank)
		select r.key, r.project, r.number, 'Cut chain ' || r.key, 'todo', r.parent, r.priority, $7::jsonb, r.rank
		from unnest($1::text[], $2::text[], $3::int[], $4::text[], $5::smallint[], $6::text[]) r (key, project, number, parent, priority, rank)`,
		keys, projects, numbers, parents, priorities, ranks, SeededWriter)
	CopySeededRows(t, database, "priority_nodes", SeededNodeColumns, [][]any{
		SeededPriorityNode(t, CutChainA, "Cut chain A", "What chain A is for.", "alice", "c01", at),
		SeededPriorityNode(t, CutChainB, "Cut chain B", "What chain B is for.", "alice", "c02", at),
	})
	var tuples [][]any
	for _, issue := range written {
		for _, id := range issue.advances {
			tuples = append(tuples, SeededAdvancesTuple(issue.Key, id, at.Add(time.Minute)))
		}
	}
	CopySeededRows(t, database, "priority_tuples", SeededTupleColumns, tuples)
}

func CutChainLevel(priority *int16) string {
	if priority == nil {
		return "none"
	}
	return strconv.Itoa(int(*priority))
}

type CutChainRead struct {
	Query    string
	Levels   []int16
	None     bool
	Advances string
	Own      bool
}

func (read CutChainRead) Keeps(issues map[string]StoredIssueMeta, stated map[string][]string, key string, sees func(StoredIssueMeta) bool) bool {
	if read.Advances == "" {
		priority, _ := OracleReadablePriority(issues, key, sees)
		if priority == nil {
			return read.None
		}
		return slices.Contains(read.Levels, *priority)
	}
	own, inherited := OracleReadableAdvances(issues, stated, key, sees)
	return OracleMatchesAdvances(read.Advances, read.Own, own, inherited)
}
