package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// branchPullsStandIn is GitHub's REST API for acme/widgets answering each pull request of pulls,
// its number and the branch it is open on, at head pushed on main, and its reviews with none,
// counting the reads of each pull request. GitHub answers the first read of the pull request
// computing with `mergeable` null, still computing its merge, and every other read of every pull
// request MERGEABLE and clean.
type branchPullsStandIn struct {
	*httptest.Server
	mu   sync.Mutex
	read map[int]int
}

func newBranchPullsStandIn(t *testing.T, pulls map[int]string, computing int) *branchPullsStandIn {
	t.Helper()
	stand := &branchPullsStandIn{read: map[int]int{}}
	stand.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, reviews := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/pulls/"), "/reviews")
		number, err := strconv.Atoi(path)
		branch, open := pulls[number]
		if err != nil || !open {
			http.NotFound(w, r)
			return
		}
		if reviews {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		stand.mu.Lock()
		stand.read[number]++
		first := stand.read[number] == 1
		stand.mu.Unlock()
		mergeable := `true,"mergeable_state":"clean"`
		if number == computing && first {
			mergeable = `null,"mergeable_state":"unknown"`
		}
		_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","html_url":"https://github.com/acme/widgets/pull/%d","body":"Dispatch: CAPTURE-1",`+
			`"base":{"ref":"main"},"head":{"ref":%q,"sha":"pushed"},"updated_at":"2026-11-23T01:00:00Z","mergeable":%s,`+
			`"requested_reviewers":[],"requested_teams":[]}`, number, number, branch, mergeable)
	}))
	t.Cleanup(stand.Server.Close)
	return stand
}

// reads is how often the stand-in answered a read of each pull request.
func (s *branchPullsStandIn) reads() map[int]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	counted := map[int]int{}
	for number, n := range s.read {
		counted[number] = n
	}
	return counted
}

// The daemon's start reads each open pull request it lists by its branch, the record's key for it
// (issuesInWorkflow, issueRecordOnBranch), whatever task that branch holds or none, and a ladder it
// queues for one is of that pull request's branch (ladderAtStart, mergeTargetOf). CAPTURE-1's tasks
// a and b stand with a at its review and b at its implementer's step, which the implementer's
// latest row runs (seedTasks); b's #87 is open on legion/CAPTURE-1.b, and #88 on
// legion/CAPTURE-1.spike, a branch no task of the plan holds, so #88 names no task. The start reads
// #87 once and #88 once. With a second pull request naming no task, #89 on legion/CAPTURE-1.x,
// whose first read GitHub answers with `mergeable` null, the start reads each of the three once, and
// the ladder it queues for #89 reads #89 again and #88 no more.
//
// The faults it catches are a listed pull request read by the task the issue's record selects
// (issueRecordSelectedTask), which reads no pull request on this plan with no unique merge task,
// so #88 is never read; and two pull requests that name no task read as one, by a start read or a
// ladder keyed by the issue and the zero task, of the first of them in branch order, so #89 is
// never read, or its ladder reads #88.
func TestTheStartReadReadsEachPullRequestItListsByItsBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		pulls     map[int]string
		computing int
		want      map[int]int
	}{
		{name: "a pull request naming no task beside the task the implementer's row runs",
			pulls: map[int]string{87: "legion/CAPTURE-1.b", 88: "legion/CAPTURE-1.spike"},
			want:  map[int]int{87: 1, 88: 1}},
		{name: "two pull requests naming no task, GitHub still computing the second's merge",
			pulls:     map[int]string{87: "legion/CAPTURE-1.b", 88: "legion/CAPTURE-1.spike", 89: "legion/CAPTURE-1.x"},
			computing: 89,
			want:      map[int]int{87: 1, 88: 1, 89: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			var open []record.PullRequest
			for number, branch := range tc.pulls {
				open = append(open, openOn(number, branch, "pushed"))
			}
			seedTasks(t, pool, []string{"a", "b"}, "a", open...)
			github := newBranchPullsStandIn(t, tc.pulls, tc.computing)
			w := readRuntime(pool, github.URL, quietLogger())
			w.mergeStateRetry = readRigWait
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go w.readMergeStates(ctx)

			w.readIssuesAtStart(ctx)
			testwait.Eventually(t, "the ladders the start read queued to end", func() bool { return mergeReadsSettled(w) })
			if got := github.reads(); fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("the start read each pull request %v times, want %v", got, tc.want)
			}
		})
	}
}
