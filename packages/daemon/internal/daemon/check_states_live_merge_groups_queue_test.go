//go:build e2e

package daemon

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const statesMergeQueueStack = "merge-queue"

func init() {
	registerStatesStack(statesMergeQueueStack, startStatesMergeQueue)
}

func startStatesMergeQueue(r *statesProof) {
	if r.windows == nil {
		r.t.Fatalf("the stack part %s needs the stack part %s to start before it", statesMergeQueueStack, statesMergeWindowStack)
	}
	for _, w := range r.windows {
		w.github.mu.Lock()
		w.github.mergeQueue, w.github.queuePage = true, 1
		w.github.mu.Unlock()
	}
}

type rankQueueEntry struct {
	Group    string
	Position int
	State    string
	Number   int
	Head     string
}

type rankWindowRead struct {
	At     time.Time
	Kind   string
	Cursor string
}

const (
	rankReadQueue  = "merge queue"
	rankReadRules  = "branch rules"
	rankReadCensus = "readiness census"
)

var rankQueueFirst = regexp.MustCompile(`entries\(first:(\d+)`)

var rankMergeQueueRule = map[string]any{"type": "merge_queue", "parameters": map[string]any{
	"check_response_timeout_minutes": 60, "grouping_strategy": "ALLGREEN", "max_entries_to_build": 5,
	"max_entries_to_merge": 5, "merge_method": "MERGE", "min_entries_to_merge": 1, "min_entries_to_merge_wait_minutes": 0,
}}

func (g *rankWindowGitHub) setQueue(entries ...rankQueueEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queue = slices.Clone(entries)
	slices.SortFunc(g.queue, func(a, b rankQueueEntry) int { return a.Position - b.Position })
}

func (g *rankWindowGitHub) noteRead(kind, cursor string) {
	g.reads = append(g.reads, rankWindowRead{At: time.Now(), Kind: kind, Cursor: cursor})
}

func (g *rankWindowGitHub) readsBetween(from, to time.Time) []rankWindowRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	var reads []rankWindowRead
	for _, read := range g.reads {
		if !read.At.Before(from) && !read.At.After(to) {
			reads = append(reads, read)
		}
	}
	return reads
}

func (g *rankWindowGitHub) queueAnswer(body rankWindowQuery) map[string]any {
	cursor, _ := body.Variables["cursor"].(string)
	g.noteRead(rankReadQueue, cursor)
	size := 100
	if match := rankQueueFirst.FindStringSubmatch(body.Query); match != nil {
		size, _ = strconv.Atoi(match[1])
	}
	if g.queuePage > 0 {
		size = min(size, g.queuePage)
	}
	start := 0
	if after, ok := strings.CutPrefix(cursor, "entry-"); ok {
		start, _ = strconv.Atoi(after)
	}
	start = min(max(start, 0), len(g.queue))
	end := min(start+max(size, 0), len(g.queue))
	nodes := make([]any, 0, end-start)
	for _, entry := range g.queue[start:end] {
		state := entry.State
		if state == "" {
			state = "AWAITING_CHECKS"
		}
		node := map[string]any{"position": entry.Position, "state": state, "headCommit": nil, "pullRequest": nil}
		if entry.Group != "" {
			node["headCommit"] = map[string]any{"oid": entry.Group}
		}
		if entry.Number != 0 {
			node["pullRequest"] = map[string]any{"number": entry.Number, "headRefOid": entry.Head}
		}
		nodes = append(nodes, node)
	}
	page := map[string]any{"hasNextPage": end < len(g.queue)}
	if end > start {
		page["endCursor"] = "entry-" + strconv.Itoa(end)
	}
	return map[string]any{"nameWithOwner": g.repo, "isPrivate": false,
		"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": g.base}},
		"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": page, "nodes": nodes}}}
}

func (g *rankWindowGitHub) armLostCreate(head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.loseCreate == nil {
		g.loseCreate = map[string]bool{}
	}
	g.loseCreate[head] = true
}

func (g *rankWindowGitHub) dropAnswer(head string) bool {
	if !g.loseCreate[head] {
		return false
	}
	delete(g.loseCreate, head)
	return true
}

func rankWorkflowState(path string) map[string]any {
	return map[string]any{"id": 1, "name": path, "path": path, "state": "active"}
}

func (g *rankWindowGitHub) setBranch(name, sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.branches == nil {
		g.branches = map[string]string{}
	}
	g.branches[name] = sha
}

func (g *rankWindowGitHub) branchesAnswer(path, repo string) []any {
	held := map[string]string{"main": g.base}
	for name, sha := range g.branches {
		held[name] = sha
	}
	names := make([]string, 0, len(held))
	for name := range held {
		names = append(names, name)
	}
	slices.Sort(names)
	answer := []any{}
	prefix, refs := strings.CutPrefix(path, repo+"/git/matching-refs/heads/")
	for _, name := range names {
		switch {
		case !refs:
			answer = append(answer, map[string]any{"name": name, "protected": name == "main", "commit": map[string]any{"sha": held[name]}})
		case strings.HasPrefix(name, prefix):
			answer = append(answer, map[string]any{"ref": "refs/heads/" + name, "object": map[string]any{"sha": held[name], "type": "commit"}})
		}
	}
	return answer
}
