//go:build e2e

package daemon

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// statesMergeQueueStack makes both repositories of the merge window's stack part keep GitHub's
// merge queue from Dispatch's first read: each branch rules read answers a merge_queue rule, and the
// merge queue read answers the entries a case sets (rankWindowGitHub.setQueue), one entry a page,
// so a reader that does not follow the page cursor misses every entry after the first. A read of a
// workflow's state answers an active workflow (rankWorkflowState). It must start after
// statesMergeWindowStack in a case's Stack.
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

// rankQueueEntry is one entry of the merge queue the window's GitHub stand-in answers: the merge
// group commit GitHub tests the entry in (Group), its position from 1, its state, and the pull
// request with the head the queue lists it at.
type rankQueueEntry struct {
	Group    string
	Position int
	State    string
	Number   int
	Head     string
}

// rankWindowRead is one read the stand-in answered that tells the window's reconcile apart: when
// it came, its kind, and for a merge queue read the page cursor it named ("" for the first page).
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

// rankMergeQueueRule is the merge_queue rule GitHub answers for a branch that keeps a merge queue.
var rankMergeQueueRule = map[string]any{"type": "merge_queue", "parameters": map[string]any{
	"check_response_timeout_minutes": 60, "grouping_strategy": "ALLGREEN", "max_entries_to_build": 5,
	"max_entries_to_merge": 5, "merge_method": "MERGE", "min_entries_to_merge": 1, "min_entries_to_merge_wait_minutes": 0,
}}

// setQueue makes the merge queue read answer these entries, in position order.
func (g *rankWindowGitHub) setQueue(entries ...rankQueueEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queue = slices.Clone(entries)
	slices.SortFunc(g.queue, func(a, b rankQueueEntry) int { return a.Position - b.Position })
}

// noteRead logs one read for the reconcile-read watch. The caller holds g.mu.
func (g *rankWindowGitHub) noteRead(kind, cursor string) {
	g.reads = append(g.reads, rankWindowRead{At: time.Now(), Kind: kind, Cursor: cursor})
}

// readsBetween is every read of the kinds the watch tells apart that the stand-in answered from
// from to to, inclusive.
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

// queueAnswer is the repository answer to a merge queue read: one page of the entries the case set,
// of at most the query's first:N entries and of at most queuePage where that is set, after the
// entry the cursor names. The caller holds g.mu.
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

// armLostCreate makes the stand-in take the next `Dispatch verification` create at head and answer
// it 502, as a create whose acknowledgment was lost: the run exists, and its writer is not told so.
func (g *rankWindowGitHub) armLostCreate(head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.loseCreate == nil {
		g.loseCreate = map[string]bool{}
	}
	g.loseCreate[head] = true
}

// dropAnswer reports whether the create at head is the armed lost create, and disarms it. The
// caller holds g.mu.
func (g *rankWindowGitHub) dropAnswer(head string) bool {
	if !g.loseCreate[head] {
		return false
	}
	delete(g.loseCreate, head)
	return true
}

// rankWorkflowState answers GitHub's read of one workflow by its path: an active workflow. The
// project's default repository is acme/legion in the merge group cases, so Dispatch's CI-results
// repair reads the state of acme/legion's CI-results workflows before it lists their runs; a 404
// there would make it take the workflow as missing and list nothing.
func rankWorkflowState(path string) map[string]any {
	return map[string]any{"id": 1, "name": path, "path": path, "state": "active"}
}

// setBranch makes the branch listings answer name at sha, beside main at the base.
func (g *rankWindowGitHub) setBranch(name, sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.branches == nil {
		g.branches = map[string]string{}
	}
	g.branches[name] = sha
}

// branchesAnswer answers a branch listing (GET /repos/R/branches) or a listing of matching refs
// (GET /repos/R/git/matching-refs/heads/<prefix>) from the branches a case pushed. The caller holds
// g.mu.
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
