//go:build e2e

// GitHub's merge queue as the backlog freeze proof (TestBacklogFreezeInIssuePod,
// backlog_freeze_kind_live_test.go) writes and reads it: the one seam the proof reaches the queue
// through (freezeQueue) and the rehearsal's GraphQL stand-in of it (freezeQueueStandin), which
// records every enqueue and dequeue and can make the faults the script's --queue-fault drives.
// scripts/e2e/backlog-freeze-kind.sh lays this file over the candidate's tree with the driver.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// freezeQueueProbe is the pull request the seam's own control enqueues and dequeues before the
// run, which a read must then show out of the queue.
const freezeQueueProbe = 84

// freezeQueue is GitHub's merge queue as the proof writes and reads it: the one seam the proof
// reaches GitHub's queue through. freezeQueueStandin is the rehearsal's. A run against a test
// repository with a merge-queue ruleset implements it with GitHub's own GraphQL as a person:
// enqueuePullRequest for enqueue; for entry, the pull request's mergeQueueEntry, headRefOid and
// merged, so the judge can establish that the same pull request at the same head is still queued;
// and no ledger of writes, so writesAfter answers false and the judge reads the entry alone
// (scripts/e2e/docs/backlog-freeze-kind.md says what such a seam must hold).
type freezeQueue interface {
	describe() string
	enqueue(number int) error
	entry(number int) (freezeQueueEntry, error)
	writesAfter(at time.Time) ([]string, bool)
	controlRead(t *testing.T)
}

// freezeQueueStandin answers GitHub's GraphQL for the queue of the stand-in's repository: each
// enqueuePullRequest and dequeuePullRequest, from any caller, changes the queue and is recorded;
// the read of a pull request answers its queue entry, its head and whether it merged. Every other
// request goes on to the GitHub stand-in behind it. The stand-in's queue never advances on its
// own: no merge group runs, so an entry keeps its place and its head until a write or a fault
// (fault) moves it.
type freezeQueueStandin struct {
	url string
	// head is every pull request's head, the commit the GitHub stand-in answers for the issue's.
	head string

	mu      sync.Mutex
	entries []int
	writes  []freezeQueueWrite
	// merged and heads are what a fault changed: a pull request merged, and one moved to a head.
	merged map[int]bool
	heads  map[int]string
}

// freezeQueueWrite is one write the stand-in took: when, which mutation, the pull request it names
// (-1 where its id is none of the stand-in's), whether the proof made it, and its whole request.
type freezeQueueWrite struct {
	at     time.Time
	op     string
	number int
	proof  bool
	body   string
}

// freezeQueueHeader marks the proof's own writes, which writesAfter leaves out.
const freezeQueueHeader = "X-Backlog-Freeze-Proof"

// freezeQueueRead is the GraphQL read of a pull request's merge queue entry.
const freezeQueueRead = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){number merged headRefOid mergeQueueEntry{position state}}}}`

// freezeNodeID is the stand-in's node id of pull request number.
func freezeNodeID(number int) string { return "PR_backlog_freeze_" + strconv.Itoa(number) }

// freezeNodePattern reads a pull request's node id back to its number.
var freezeNodePattern = regexp.MustCompile(`PR_backlog_freeze_(\d+)`)

// serveFreezeGitHub serves the GitHub stand-in of serveFirstMessageGitHub with the queue in front of
// it, and points the daemon at it.
func serveFreezeGitHub(t *testing.T, r *rig, issue string, repo firstMessageRepository) *freezeQueueStandin {
	t.Helper()
	queue := &freezeQueueStandin{head: repo.head, merged: map[int]bool{}, heads: map[int]string{}}
	github := &liveGitHub{t: t, base: repo.branch, sha: repo.head, key: issue, number: firstMessagePullRequest, also: map[string]any{}}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if queue.serve(w, req) {
			return
		}
		if req.Method != http.MethodGet || !answerFirstMessageRepository(t, w, req.URL.Path, issue, repo) {
			github.ServeHTTP(w, req)
		}
	}})
	r.githubAPI = github.url
	queue.url = github.url
	return queue
}

// serve answers a GraphQL request of the queue, and says whether it was one.
func (q *freezeQueueStandin) serve(w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodPost || req.URL.Path != "/graphql" {
		return false
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "unreadable query", http.StatusBadRequest)
		return true
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if json.Unmarshal(raw, &request) != nil {
		return false
	}
	op := ""
	switch {
	case strings.Contains(request.Query, "dequeuePullRequest"):
		op = "dequeuePullRequest"
	case strings.Contains(request.Query, "enqueuePullRequest"):
		op = "enqueuePullRequest"
	case request.Query == freezeQueueRead:
		number, _ := request.Variables["number"].(float64)
		entry := q.entryOf(int(number))
		answer := map[string]any{"number": int(number), "merged": entry.Merged, "headRefOid": entry.Head, "mergeQueueEntry": nil}
		if entry.Queued {
			answer["mergeQueueEntry"] = map[string]any{"position": entry.Position, "state": entry.State}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": answer}}})
		return true
	default:
		return false
	}
	// Every write is recorded, whoever made it and whatever it names: a write the stand-in cannot
	// match to a pull request of its own is still a write to the queue, and the judge fails on it.
	number := -1
	if match := freezeNodePattern.FindStringSubmatch(string(raw)); match != nil {
		number, _ = strconv.Atoi(match[1])
	}
	q.mu.Lock()
	q.writes = append(q.writes, freezeQueueWrite{at: time.Now(), op: op, number: number, proof: req.Header.Get(freezeQueueHeader) != "", body: string(raw)})
	if number >= 0 {
		q.entries = slices.DeleteFunc(q.entries, func(n int) bool { return n == number })
		if op == "enqueuePullRequest" {
			q.entries = append(q.entries, number)
		}
	}
	q.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"data":{%q:{"clientMutationId":null}}}`, op)
	return true
}

// entryOf is number's queue state now: its place, its head and whether it merged.
func (q *freezeQueueStandin) entryOf(number int) freezeQueueEntry {
	q.mu.Lock()
	defer q.mu.Unlock()
	entry := freezeQueueEntry{Head: q.head, Merged: q.merged[number]}
	if moved, ok := q.heads[number]; ok {
		entry.Head = moved
	}
	if at := slices.Index(q.entries, number); at >= 0 {
		entry.Queued, entry.Position, entry.State = true, at+1, "QUEUED"
	}
	return entry
}

// The faults the stand-in can make in the queue after the move, so the run's inconclusive branch
// can be driven (freezeQueueFaultEnv): the pull request merges, as a queue whose minimum is one
// entry merges it once its required check passes, or it moves to another head, as a push does.
const (
	freezeQueueFaultMerge = "merge"
	freezeQueueFaultHead  = "head"
)

// freezeQueueMovedHead is the head the head fault moves the pull request to.
const freezeQueueMovedHead = "0000000000000000000000000000000000000f2e"

// fault makes fault happen to pull request number now, as GitHub would, with no write of the
// queue's: the merge takes it out of the queue merged, and the head fault moves it to another head
// in its place.
func (q *freezeQueueStandin) fault(fault string, number int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch fault {
	case freezeQueueFaultMerge:
		q.entries = slices.DeleteFunc(q.entries, func(n int) bool { return n == number })
		q.merged[number] = true
	case freezeQueueFaultHead:
		q.heads[number] = freezeQueueMovedHead
	}
}

func (q *freezeQueueStandin) describe() string {
	return "the GraphQL merge-queue stand-in of " + burstableLiveRepository.String()
}

// graphql posts one GraphQL request as the proof's person and decodes its data into into.
func (q *freezeQueueStandin) graphql(query string, variables map[string]any, into any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, q.url+"/graphql", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(freezeQueueHeader, "1")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub's GraphQL answered %d %s (%v)", response.StatusCode, answer, err)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(answer, into)
}

func (q *freezeQueueStandin) enqueue(number int) error {
	return q.graphql(`mutation($id:ID!){enqueuePullRequest(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": freezeNodeID(number)}, nil)
}

func (q *freezeQueueStandin) dequeue(number int) error {
	return q.graphql(`mutation($id:ID!){dequeuePullRequest(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": freezeNodeID(number)}, nil)
}

// entry reads the pull request's queue state: its merge queue entry, the head it stands at, and
// whether it merged, as GitHub's own GraphQL answers them.
func (q *freezeQueueStandin) entry(number int) (freezeQueueEntry, error) {
	var answer struct {
		Data struct {
			Repository struct {
				PullRequest *struct {
					Merged          bool   `json:"merged"`
					HeadRefOid      string `json:"headRefOid"`
					MergeQueueEntry *struct {
						Position int    `json:"position"`
						State    string `json:"state"`
					} `json:"mergeQueueEntry"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := q.graphql(freezeQueueRead, map[string]any{"owner": burstableLiveRepository.Owner(), "name": burstableLiveRepository.Name(), "number": number}, &answer); err != nil {
		return freezeQueueEntry{}, err
	}
	pr := answer.Data.Repository.PullRequest
	if pr == nil {
		return freezeQueueEntry{}, fmt.Errorf("GitHub answered no pull request #%d", number)
	}
	entry := freezeQueueEntry{Head: pr.HeadRefOid, Merged: pr.Merged}
	if pr.MergeQueueEntry != nil {
		entry.Queued, entry.Position, entry.State = true, pr.MergeQueueEntry.Position, pr.MergeQueueEntry.State
	}
	return entry, nil
}

// writesAfter is each write to the queue after at by any caller but the proof.
func (q *freezeQueueStandin) writesAfter(at time.Time) ([]string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []string
	for _, w := range q.writes {
		if !w.proof && w.at.After(at) {
			out = append(out, fmt.Sprintf("%s #%d at %s: %s", w.op, w.number, freezeStamp(w.at), w.body))
		}
	}
	return out, true
}

// controlRead holds the seam's read to a queue it changed: the probe pull request enqueued reads
// queued, and dequeued reads out of the queue, so a read that answers "queued" for everything,
// or "not queued" for everything, fails here and not as the verdict.
func (q *freezeQueueStandin) controlRead(t *testing.T) {
	t.Helper()
	if err := q.enqueue(freezeQueueProbe); err != nil {
		t.Fatalf("the queue's control: enqueue #%d: %v", freezeQueueProbe, err)
	}
	if entry, err := q.entry(freezeQueueProbe); err != nil || !entry.Queued {
		t.Fatalf("the queue's control: #%d enqueued reads %+v (%v), want queued", freezeQueueProbe, entry, err)
	}
	if err := q.dequeue(freezeQueueProbe); err != nil {
		t.Fatalf("the queue's control: dequeue #%d: %v", freezeQueueProbe, err)
	}
	if entry, err := q.entry(freezeQueueProbe); err != nil || entry.Queued {
		t.Fatalf("the queue's control: #%d dequeued reads %+v (%v), want out of the queue", freezeQueueProbe, entry, err)
	}
}
