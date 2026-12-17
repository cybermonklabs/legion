package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// commitGraph is a repository's commits as GitHub's REST API answers them: each commit's parents,
// and its branches' heads, main the default branch. It answers GET /repos/{repo} (the default
// branch), GET /commits/{sha} (a commit it does not hold is GitHub's 422) and GET
// /compare/{base}...{head} with git's status by ancestry.
type commitGraph struct {
	parents  map[string][]string
	branches map[string]string
}

func (g commitGraph) resolve(ref string) string {
	if head, ok := g.branches[ref]; ok {
		return head
	}
	return ref
}

// holds says whether from reaches sha by parents, sha itself included.
func (g commitGraph) holds(from, sha string) bool {
	seen := map[string]bool{}
	for walk := []string{from}; len(walk) > 0; {
		at := walk[len(walk)-1]
		walk = walk[:len(walk)-1]
		if at == sha {
			return true
		}
		if !seen[at] {
			seen[at] = true
			walk = append(walk, g.parents[at]...)
		}
	}
	return false
}

func (g commitGraph) serve(t *testing.T) string {
	t.Helper()
	const repo = "/repos/acme/widgets"
	answer := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == repo:
			answer(w, http.StatusOK, map[string]string{"full_name": "acme/widgets", "default_branch": "main"})
		case strings.HasPrefix(path, repo+"/commits/"):
			sha := strings.TrimPrefix(path, repo+"/commits/")
			parents, ok := g.parents[g.resolve(sha)]
			if !ok {
				answer(w, http.StatusUnprocessableEntity, map[string]string{"message": "No commit found for SHA: " + sha})
				return
			}
			listed := []map[string]string{}
			for _, parent := range parents {
				listed = append(listed, map[string]string{"sha": parent})
			}
			answer(w, http.StatusOK, map[string]any{"sha": g.resolve(sha), "parents": listed})
		case strings.HasPrefix(path, repo+"/compare/"):
			base, head, ok := strings.Cut(strings.TrimPrefix(path, repo+"/compare/"), "...")
			base, head = g.resolve(base), g.resolve(head)
			if _, known := g.parents[base]; !ok || !known {
				http.NotFound(w, r)
				return
			}
			if _, known := g.parents[head]; !known {
				http.NotFound(w, r)
				return
			}
			status := "diverged"
			switch {
			case base == head:
				status = "identical"
			case g.holds(head, base):
				status = "ahead"
			case g.holds(base, head):
				status = "behind"
			}
			answer(w, http.StatusOK, map[string]string{"status": status})
		default:
			_, _ = io.WriteString(w, "")
			http.NotFound(w, r)
		}
	}})
	return server.URL
}

// A move of a pull request's head is a forward merge of main only where every commit from the
// recorded head to the new head is a merge commit of exactly two parents, the task's head before it
// and a commit of main (the repository's default branch, its head or an ancestor of it) that the
// task's head does not already hold (spec v129 R13; Design, "A forward merge"). The merge-state read
// judges the whole move, every commit of it, so two merges of main in one push are one forward
// merge. A merge of more than two parents, a merge that brings in nothing the head did not hold, a
// merge of another task's head (also into a pull request based on that task's branch), a plain
// commit and a plain commit on top of a merge of main are none, and a commit GitHub holds no
// record of is none.
func TestAMoveIsAForwardMergeWhereEveryCommitOfItMergesMainIntoTheTaskHead(t *testing.T) {
	t.Parallel()
	// base0 <- main1 <- main2 (main); base0 <- h1 = H (the task); base0 <- b1 (task B's head).
	graph := commitGraph{parents: map[string][]string{
		"base0": {}, "main1": {"base0"}, "main2": {"main1"}, "h1": {"base0"}, "b1": {"base0"},
		"merged":     {"h1", "main2"},
		"reversed":   {"main2", "h1"},
		"octopus":    {"h1", "main2", "b1"},
		"nothing":    {"h1", "base0"},
		"task-b":     {"h1", "b1"},
		"plain":      {"h1"},
		"first":      {"h1", "main1"},
		"second":     {"first", "main2"},
		"plain-over": {"merged"},
	}, branches: map[string]string{"main": "main2", "legion/B": "b1"}}
	api := graph.serve(t)
	pool := isolatedOutboxPool(t)
	for _, tc := range []struct {
		name, base, head string
		forward          bool
	}{
		{name: "a merge of main into the task's head", base: "main", head: "merged", forward: true},
		{name: "a merge of main with its parents in the other order", base: "main", head: "reversed", forward: true},
		{name: "two merges of main in one push", base: "main", head: "second", forward: true},
		{name: "a merge of three parents", base: "main", head: "octopus"},
		{name: "a merge that brings in nothing the head held not", base: "main", head: "nothing"},
		{name: "a merge of another task's head", base: "main", head: "task-b"},
		{name: "a merge of another task's head into a pull request based on its branch", base: "legion/B", head: "task-b"},
		{name: "a plain commit", base: "main", head: "plain"},
		{name: "a plain commit on top of a merge of main", base: "main", head: "plain-over"},
		{name: "a commit GitHub holds no record of", base: "main", head: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := readRuntime(pool, api, slog.New(slog.DiscardHandler))
			facts := &outboxFactHandler{}
			w.handlers = []intake.Handler{facts}
			mergeable := true
			pull := githubPullRequest{Number: 86, State: "open", Mergeable: &mergeable, MergeableState: "clean"}
			pull.Base.Ref, pull.Head.Ref, pull.Head.SHA = tc.base, "legion/CAPTURE-1", tc.head
			github := githubrest.Client{Token: "outbox-token", API: githubrest.RepositoryAPI(api, ghrepo.MustParse("acme/widgets"))}
			owed := []record.MoveRead{{Before: "h1", SHA: tc.head}}
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, Base: tc.base,
				HeadSHA: tc.head, MoveReads: owed}
			if _, err := w.applyMergeabilityAnswer(t.Context(), github, pr, pull, time.Now().UTC(), "move-"+tc.head+"-"+tc.base); err != nil {
				t.Fatalf("apply the read: %v", err)
			}
			applied := facts.facts()
			if len(applied) != 1 {
				t.Fatalf("the read applied %d facts, want its one mergeability", len(applied))
			}
			fact := applied[0].(intake.PullRequestMergeability)
			judged, changed := classify.MoveReadsJudged(owed, fact.Moves)
			if !changed || judged[0].Forward == nil {
				t.Fatalf("the read judged no move: moves %+v, %d unread", fact.Moves, fact.MovesUnread)
			}
			if got := *judged[0].Forward; got != tc.forward {
				t.Fatalf("the move from h1 to %s on base %s is judged a forward merge of main: %t, want %t (%s)", tc.head, tc.base, got, tc.forward,
					fmt.Sprintf("%+v", fact.Moves))
			}
		})
	}
}

// A linked pull request from main onto a release branch, approved at A, main's head then. A
// feature f merges into main by a merge commit B = merge(A, f), and main's head and the pull
// request's head move to B. B's parents are the head before the move and a commit of main that
// brings something in, but B is main itself: the move merges no main into the task's head, it
// brings in f, which nobody reviewed. A move whose new head is on main is no forward merge of
// main (Review9524-2's round 7), and the control, a merge of main into a head that is not on main,
// still is one.
func TestAMoveWhoseNewHeadIsOnMainIsNoForwardMerge(t *testing.T) {
	t.Parallel()
	graph := commitGraph{parents: map[string][]string{
		"base0": {}, "A": {"base0"}, "f1": {"base0"}, "B": {"A", "f1"},
		"h1": {"base0"}, "merged": {"h1", "B"},
	}, branches: map[string]string{"main": "B", "release/1": "base0"}}
	api := graph.serve(t)
	pool := isolatedOutboxPool(t)
	for _, tc := range []struct {
		name, before, head string
		forward            bool
	}{
		{name: "main's own head moves on by a merge of a feature", before: "A", head: "B"},
		{name: "control: a merge of main into a head that is not on main", before: "h1", head: "merged", forward: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := readRuntime(pool, api, slog.New(slog.DiscardHandler))
			facts := &outboxFactHandler{}
			w.handlers = []intake.Handler{facts}
			mergeable := true
			pull := githubPullRequest{Number: 87, State: "open", Mergeable: &mergeable, MergeableState: "clean"}
			pull.Base.Ref, pull.Head.Ref, pull.Head.SHA = "release/1", "main", tc.head
			github := githubrest.Client{Token: "outbox-token", API: githubrest.RepositoryAPI(api, ghrepo.MustParse("acme/widgets"))}
			owed := []record.MoveRead{{Before: tc.before, SHA: tc.head}}
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 87, Base: "release/1",
				HeadSHA: tc.head, MoveReads: owed, Linked: true}
			if _, err := w.applyMergeabilityAnswer(t.Context(), github, pr, pull, time.Now().UTC(), "on-main-"+tc.head); err != nil {
				t.Fatalf("apply the read: %v", err)
			}
			applied := facts.facts()
			if len(applied) != 1 {
				t.Fatalf("the read applied %d facts, want its one mergeability", len(applied))
			}
			fact := applied[0].(intake.PullRequestMergeability)
			judged, changed := classify.MoveReadsJudged(owed, fact.Moves)
			if !changed || judged[0].Forward == nil {
				t.Fatalf("the read judged no move: moves %+v, %d unread", fact.Moves, fact.MovesUnread)
			}
			if got := *judged[0].Forward; got != tc.forward {
				t.Fatalf("the move from %s to %s is judged a forward merge of main: %t, want %t (%+v)", tc.before, tc.head, got, tc.forward, fact.Moves)
			}
		})
	}
}
