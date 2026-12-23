package main

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// stackStandIn stands in for a scratch repository whose main GitHub guards as the route needs:
// merge-bot required from App 5341240, squash the one merge method, linear history and no
// merge_queue rule.
// merge-async on a stack layer answers 202 pending and decides at the second result read, all or
// nothing, with the probe's answers: it fails a merge with no squash method, and a stack whose layer
// at or below the requested one lacks the App's merge-bot success at its head; otherwise it lands
// each layer bottom first as one squash commit, merged by legion-implementer[bot]. A call whose sha
// is not the layer's head is accepted, and its request fails with GitHub's message for a moved head.
// A merge of a pull request with no approval by a login other than its author is refused, and only
// the reviewer token may approve: an approval sent with the author's token is refused as GitHub
// refuses an author's own.
// Each take* knob makes it take, instead of refuse, the one call its negative case makes.
type stackStandIn struct {
	t  *testing.T
	mu sync.Mutex

	fullName      string // the name GitHub answers for acme/spike, as for a renamed repository
	repoID        int64  // the id GitHub answers for acme/spike; 0 answers 4242
	defaultBranch string // the default branch GitHub answers; "" answers main
	enforcement   string // main's ruleset's enforcement; "" is active, and any other leaves its rules out of main's
	redirectWrite bool   // answer every write 307, to the same path under cybermonklabs/legion
	legionHits    int    // requests that reached a path under cybermonklabs/legion
	rules         any    // main's rules; nil answers pass.json's
	noStack       int    // a pull request answered without its stack object
	fault         string // the fault the live run plants, by its flag's name

	takeNoMethod  bool // merge a call with no merge_method as merge commits
	takeUnchecked bool // merge a stack whose lower layer lacks the App's merge-bot
	takeMovedHead bool // merge a call whose sha is not the top layer's head

	ignoreReviews      bool // count none of the run's approvals, as for a reviewer without write access
	lagHead            int  // GET .../pulls/<n> answers a pushed head only after this many reads
	moveMainAfterPlain bool // land another commit on main right after the plain pull request merges
	refusePlain        bool // answer PUT .../pulls/1/merge with GitHub's 405 refusal
	failGroupCall      bool // fail the request of the group's merge-async call
	conflictMovedHead  bool // answer a merge-async call whose sha is not the head 409, as PUT .../merge does
	wrongTree          bool // land the group's top layer with a file the staging tree lacks
	checksWait         time.Duration
	reviewToken        string // GH_REVIEWER_TOKEN for the run; newStackStandIn sets standReviewToken
	authorToken        string // GH_AUTHOR_TOKEN for the run; newStackStandIn sets standAuthorToken
	// codeOwners is CODEOWNERS on main by its place; a place without one answers 404.
	// codeOwnersStatus, when set, answers every read of CODEOWNERS instead. codeOwnersNoContent
	// answers a found CODEOWNERS as GitHub answers a file above 1 MB: encoding none, no content.
	codeOwners          map[string]string
	codeOwnersStatus    int
	codeOwnersNoContent bool
	// bypass is current_user_can_bypass by ruleset id, as GitHub answers it to the bot's token; an id
	// it lacks answers "never". bypassStatus, when set, answers every ruleset read instead.
	bypass       map[int64]string
	bypassStatus int

	commits   map[string]standCommit
	trees     map[string][]string // tree id to its sorted paths
	branches  map[string]string
	prs       map[int]*standPR
	stacks    map[int][]int
	checks    map[string][]standCheck // head to each check posted there, in order
	reviews   map[int][]standReview   // pull request to each review GitHub took, in order
	checkApps map[int]int64           // check run id to its App
	asyncs    map[string]*standAsync
	main      string

	requests   []string         // every request, as its method and path
	asyncCalls []map[string]any // every merge-async body, with its number
	written    []string         // every path a tree write added, in order
	record     string           // the live run's record
}

type standCommit struct {
	tree    string
	parents []string
}

type standPR struct {
	branch, base, head string
	heads              []string // every head the pull request held, in order
	author             string   // the login of the token that opened it
	pending            string   // a pushed head GET .../pulls/<n> does not answer yet
	lag                int      // reads before pending becomes head
	merged             *time.Time
	mergeCommit        string
}

// standCheck and standReview keep at, the index in requests of the request that made them.
type standCheck struct {
	app        int64
	conclusion string
	at         int
}

type standReview struct {
	login, commit, state string
	at                   int
}

type standAsync struct {
	layers          []int
	squash          bool
	stale           bool // the call's sha was not the pull request's head
	status, message string
	reads           int
}

func newStackStandIn(t *testing.T) *stackStandIn {
	return &stackStandIn{
		t: t, commits: map[string]standCommit{"base": {tree: "tree()"}}, trees: map[string][]string{"tree()": nil},
		branches: map[string]string{}, prs: map[int]*standPR{}, stacks: map[int][]int{}, checks: map[string][]standCheck{},
		checkApps: map[int]int64{}, asyncs: map[string]*standAsync{}, reviews: map[int][]standReview{}, main: "base",
		reviewToken: standReviewToken, authorToken: standAuthorToken,
	}
}

func (s *stackStandIn) treeOf(paths []string) string {
	paths = slices.Compact(slices.Sorted(slices.Values(paths)))
	id := "tree(" + strings.Join(paths, ",") + ")"
	s.trees[id] = paths
	return id
}

func (s *stackStandIn) commit(tree string, parents ...string) string {
	sha := fmt.Sprintf("c%d", len(s.commits))
	s.commits[sha] = standCommit{tree: tree, parents: parents}
	return sha
}

// land merges pull request n onto main: a squash commit with main its one parent, or a merge commit
// with the head its second.
func (s *stackStandIn) land(n int, squash bool) {
	pr := s.prs[n]
	paths := append(slices.Clone(s.trees[s.commits[s.main].tree]), s.trees[s.commits[pr.head].tree]...)
	if s.wrongTree && n == 4 {
		paths = append(paths, "elsewhere/stray.txt")
	}
	tree := s.treeOf(paths)
	parents := []string{s.main}
	if !squash {
		parents = append(parents, pr.head)
	}
	s.main = s.commit(tree, parents...)
	at := time.Now().UTC()
	pr.merged, pr.mergeCommit = &at, s.main
}

// appPassed is whether the last check the App posted at head is a merge-bot success.
func (s *stackStandIn) appPassed(head string) bool {
	last := ""
	for _, check := range s.checks[head] {
		if check.app == legionAppID {
			last = check.conclusion
		}
	}
	return last == "success"
}

// approved is whether GitHub counts an approval of pull request n: one by a login other than its
// author.
func (s *stackStandIn) approved(n int) bool {
	return !s.ignoreReviews && slices.ContainsFunc(s.reviews[n], func(r standReview) bool {
		return r.state == "APPROVED" && r.login != s.prs[n].author
	})
}

// stackOf answers the stack holding number, its layers and the place of number there, from 0.
func (s *stackStandIn) stackOf(number int) (int, []int, int) {
	for id, layers := range s.stacks {
		if i := slices.Index(layers, number); i >= 0 {
			return id, layers, i
		}
	}
	return 0, nil, -1
}

func (s *stackStandIn) resolve(a *standAsync) {
	switch {
	case a.stale && !s.takeMovedHead:
		a.status, a.message = "failed", headModified
		return
	case s.failGroupCall && slices.Contains(a.layers, 2):
		a.status, a.message = "failed", "The stand-in failed the group's request."
		return
	case !a.squash && !s.takeNoMethod:
		a.status, a.message = "failed", mergeCommitRefusal
		return
	}
	for _, n := range a.layers {
		if !s.appPassed(s.prs[n].head) && !s.takeUnchecked {
			a.status, a.message = "failed", probeRefusal
			return
		}
		if !s.approved(n) {
			a.status, a.message = "failed", approvalRefusal
			return
		}
	}
	for _, n := range a.layers {
		s.land(n, a.squash)
	}
	a.status, a.message = "merged", "Pull request was merged."
}

func (s *stackStandIn) handler() http.HandlerFunc {
	t := s.t
	rules := s.rules
	if rules == nil {
		rules = readFixture[map[string]any](t, "github-stack", "pass")["main_rules"]
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/repos/"+productionRepo) {
			s.legionHits++
			http.NotFound(w, r)
			return
		}
		if s.redirectWrite && r.Method != http.MethodGet {
			w.Header().Set("Location", "/repos/"+productionRepo+strings.TrimPrefix(r.URL.Path, "/repos/acme/spike"))
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		auth := r.Header.Get("Authorization")
		review := r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews")
		if auth == "Bearer "+standReviewToken && !review {
			t.Errorf("the reviewer token reached %s %s", r.Method, r.URL.Path)
		}
		if bot := strings.HasSuffix(r.URL.Path, "/check-runs") || strings.HasSuffix(r.URL.Path, "/merge") || strings.HasSuffix(r.URL.Path, "/merge-async"); auth == "Bearer "+standAuthorToken && bot && r.Method != http.MethodGet {
			t.Errorf("the author token reached the bot's write %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		answer := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		number := func() int {
			n, _ := strconv.Atoi(parts[1])
			return n
		}
		switch {
		case path == "":
			answer(http.StatusOK, map[string]any{"id": cmp.Or(s.repoID, 4242), "full_name": cmp.Or(s.fullName, "acme/spike"), "default_branch": cmp.Or(s.defaultBranch, "main")})
		case path == "/rules/branches/main" && s.enforcement != "":
			// GitHub leaves the rules of a disabled or evaluate-only ruleset out of a branch's rules.
			answer(http.StatusOK, []any{})
		case path == "/rules/branches/main":
			answer(http.StatusOK, rules)
		case strings.HasPrefix(path, "/rulesets/") && r.Method == http.MethodGet:
			id, _ := strconv.ParseInt(parts[1], 10, 64)
			if auth != "Bearer "+standToken {
				t.Errorf("ruleset %d read with another token than GH_TOKEN, so its current_user_can_bypass is not the bot's", id)
			}
			if s.bypassStatus != 0 {
				answer(s.bypassStatus, map[string]string{"message": "Resource not accessible by integration"})
				return
			}
			answer(http.StatusOK, map[string]any{"id": id, "enforcement": "active", "current_user_can_bypass": cmp.Or(s.bypass[id], "never")})
		case path == "/git/ref/heads/main":
			answer(http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": s.main, "type": "commit"}})
		case path == "/git/trees":
			paths := slices.Clone(s.trees[body["base_tree"].(string)])
			for _, entry := range body["tree"].([]any) {
				paths = append(paths, entry.(map[string]any)["path"].(string))
				s.written = append(s.written, entry.(map[string]any)["path"].(string))
			}
			answer(http.StatusCreated, map[string]string{"sha": s.treeOf(paths)})
		case strings.HasPrefix(path, "/contents/") && r.Method == http.MethodGet:
			place := strings.TrimPrefix(path, "/contents/")
			if ref := r.URL.Query().Get("ref"); ref != s.main {
				t.Errorf("%s read at %q, not at main's head %s", place, ref, s.main)
			}
			text, found := s.codeOwners[place]
			switch {
			case s.codeOwnersStatus != 0:
				answer(s.codeOwnersStatus, map[string]string{"message": "Resource not accessible by integration"})
			case !found:
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
			case s.codeOwnersNoContent:
				answer(http.StatusOK, map[string]any{"type": "file", "encoding": "none", "path": place, "content": ""})
			default:
				// GitHub breaks a file's base64 content into lines of 60 characters.
				encoded, content := base64.StdEncoding.EncodeToString([]byte(text)), ""
				for len(encoded) > 60 {
					content, encoded = content+encoded[:60]+"\n", encoded[60:]
				}
				answer(http.StatusOK, map[string]any{"type": "file", "encoding": "base64", "path": place, "content": content + encoded + "\n"})
			}
		case path == "/git/commits":
			var parents []string
			for _, p := range body["parents"].([]any) {
				parents = append(parents, p.(string))
			}
			answer(http.StatusCreated, map[string]string{"sha": s.commit(body["tree"].(string), parents...)})
		case strings.HasPrefix(path, "/git/commits/"):
			sha := strings.TrimPrefix(path, "/git/commits/")
			commit, ok := s.commits[sha]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			parents := []map[string]string{}
			for _, p := range commit.parents {
				parents = append(parents, map[string]string{"sha": p})
			}
			answer(http.StatusOK, map[string]any{"sha": sha, "tree": map[string]string{"sha": commit.tree}, "parents": parents})
		case path == "/git/refs":
			s.branches[strings.TrimPrefix(body["ref"].(string), "refs/heads/")] = body["sha"].(string)
			answer(http.StatusCreated, map[string]any{"ref": body["ref"], "object": map[string]any{"sha": body["sha"]}})
		case strings.HasPrefix(path, "/git/refs/heads/") && r.Method == http.MethodPatch:
			branch := strings.TrimPrefix(path, "/git/refs/heads/")
			sha := body["sha"].(string)
			s.branches[branch] = sha
			for _, pr := range s.prs {
				if pr.branch != branch {
					continue
				}
				pr.heads = append(pr.heads, sha)
				if s.lagHead > 0 {
					pr.pending, pr.lag = sha, s.lagHead
				} else {
					pr.head = sha
				}
			}
			answer(http.StatusOK, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"sha": sha}})
		case path == "/pulls" && r.Method == http.MethodPost:
			n := len(s.prs) + 1
			head := body["head"].(string)
			s.prs[n] = &standPR{branch: head, base: body["base"].(string), head: s.branches[head], heads: []string{s.branches[head]}, author: standLogin(auth)}
			answer(http.StatusCreated, map[string]any{"number": n, "user": map[string]string{"login": standLogin(auth)}})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "reviews" && r.Method == http.MethodPost:
			n := number()
			login := standLogin(auth)
			if login == "" || login == s.prs[n].author {
				answer(http.StatusUnprocessableEntity, map[string]any{"message": "Unprocessable Entity", "errors": []string{"Review " + ownApproval}, "status": "422"})
				return
			}
			if auth != "Bearer "+standReviewToken {
				t.Errorf("an approval of #%d was sent without the reviewer token", n)
			}
			commit, _ := body["commit_id"].(string)
			state := map[any]string{"APPROVE": "APPROVED"}[body["event"]]
			s.reviews[n] = append(s.reviews[n], standReview{login: login, commit: commit, state: state, at: len(s.requests)})
			answer(http.StatusOK, map[string]any{"id": 7000 + len(s.requests), "user": map[string]any{"login": login, "type": "Bot"}, "state": state, "commit_id": commit, "submitted_at": time.Now().UTC().Truncate(time.Second)})
		case path == "/stacks" && r.Method == http.MethodPost:
			var layers []int
			for _, n := range body["pull_requests"].([]any) {
				layers = append(layers, int(n.(float64)))
			}
			for i, n := range layers {
				want := "main"
				if i > 0 {
					want = s.prs[layers[i-1]].branch
				}
				if s.prs[n].base != want {
					answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
					return
				}
			}
			id := 42 + len(s.stacks)
			s.stacks[id] = layers
			answer(http.StatusCreated, map[string]any{"number": id, "base": map[string]string{"ref": "main"}, "open": true})
		case len(parts) == 2 && parts[0] == "stacks" && r.Method == http.MethodGet:
			layers := s.stacks[number()]
			open := slices.ContainsFunc(layers, func(n int) bool { return s.prs[n].merged == nil })
			answer(http.StatusOK, map[string]any{"number": number(), "base": map[string]string{"ref": "main"}, "open": open})
		case len(parts) == 2 && parts[0] == "pulls" && r.Method == http.MethodGet:
			n := number()
			pr := s.prs[n]
			if pr.pending != "" {
				if pr.lag > 0 {
					pr.lag--
				} else {
					pr.head, pr.pending = pr.pending, ""
				}
			}
			// Under API version 2022-11-28 an open pull request's merge_commit_sha is its test merge.
			read := map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "user": map[string]string{"login": pr.author}, "state": "open", "head": map[string]string{"sha": pr.head}, "base": map[string]string{"ref": pr.base}, "created_at": time.Now().UTC(), "merged_at": pr.merged, "merge_commit_sha": fmt.Sprintf("test-merge-%d", n), "merged_by": nil}
			if pr.merged != nil {
				read["state"], read["merge_commit_sha"], read["merged_by"] = "closed", pr.mergeCommit, map[string]string{"login": standBot}
			}
			// GitHub's default version, 2026-03-10, which a read with no version gets, omits it.
			if version := r.Header.Get("X-GitHub-Api-Version"); version != "2022-11-28" {
				t.Errorf("a read of #%d asked API version %q, not 2022-11-28, so GitHub answers it with no merge_commit_sha", n, version)
				delete(read, "merge_commit_sha")
			}
			if id, layers, i := s.stackOf(n); i >= 0 && n != s.noStack {
				read["stack"] = map[string]any{"id": 5414000 + id, "number": id, "position": i + 1, "size": len(layers), "base": map[string]string{"ref": "main"}}
			}
			answer(http.StatusOK, read)
		case path == "/check-runs" && r.Method == http.MethodPost:
			sha := body["head_sha"].(string)
			id := len(s.checkApps) + 1
			s.checkApps[id] = legionAppID
			if body["name"] == "merge-bot" {
				s.checks[sha] = append(s.checks[sha], standCheck{app: legionAppID, conclusion: body["conclusion"].(string), at: len(s.requests)})
			}
			at, _ := time.Parse(time.RFC3339Nano, body["completed_at"].(string))
			answer(http.StatusCreated, map[string]any{"id": id, "name": body["name"], "head_sha": sha, "status": "completed", "conclusion": body["conclusion"], "completed_at": at.Truncate(time.Second), "app": map[string]any{"id": legionAppID, "slug": "legion-implementer"}})
		case len(parts) == 2 && parts[0] == "check-runs" && r.Method == http.MethodGet:
			app, ok := s.checkApps[number()]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			answer(http.StatusOK, map[string]any{"id": number(), "name": "merge-bot", "app": map[string]any{"id": app, "slug": "legion-implementer"}})
		case strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
			answer(http.StatusOK, map[string]any{"total_count": 0, "check_runs": []any{}})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge-async" && r.Method == http.MethodPut:
			n := number()
			body["number"] = n
			s.asyncCalls = append(s.asyncCalls, body)
			_, layers, i := s.stackOf(n)
			if i < 0 {
				answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
				return
			}
			stale := body["sha"] != s.prs[n].head
			if stale && s.conflictMovedHead {
				answer(http.StatusConflict, map[string]string{"message": headModified})
				return
			}
			method, _ := body["merge_method"].(string)
			action, _ := body["merge_action"].(string)
			uuid := fmt.Sprintf("uuid-%d", len(s.asyncs))
			s.asyncs[uuid] = &standAsync{layers: slices.Clone(layers[:i+1]), squash: method == "squash", stale: stale, status: "pending", message: "Merge request enqueued."}
			answer(http.StatusAccepted, map[string]any{"status": "pending", "details": map[string]any{"message": "Merge request enqueued.", "uuid": uuid, "merge_method": cmp.Or(method, "default"), "merge_action": cmp.Or(action, "default"), "expected_head_sha": body["sha"], "bypass_rules": false}})
		case len(parts) == 4 && parts[0] == "pulls" && parts[2] == "merge-async":
			a, ok := s.asyncs[parts[3]]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			if a.status == "pending" {
				if a.reads++; a.reads >= 2 {
					s.resolve(a)
				}
			}
			details := map[string]any{"message": a.message}
			if a.status == "merged" {
				details["sha"] = s.main
			}
			answer(http.StatusOK, map[string]any{"status": a.status, "details": details})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge" && r.Method == http.MethodPut:
			n := number()
			pr := s.prs[n]
			switch {
			case n == 1 && s.refusePlain:
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + probeRefusal + "\n\n", "status": "405"})
			case body["sha"] != pr.head:
				answer(http.StatusConflict, map[string]string{"message": headModified})
			case body["merge_method"] != "squash":
				answer(http.StatusMethodNotAllowed, map[string]string{"message": mergeCommitRefusal})
			case !s.appPassed(pr.head):
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + probeRefusal + "\n\n", "status": "405"})
			case !s.approved(n):
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + approvalRefusal + "\n\n", "status": "405"})
			default:
				s.land(n, true)
				answer(http.StatusOK, map[string]any{"sha": s.main, "merged": true, "message": "Pull Request successfully merged"})
				if n == 1 && s.moveMainAfterPlain {
					s.main = s.commit(s.treeOf(append(slices.Clone(s.trees[s.commits[s.main].tree]), "elsewhere/landed.txt")), s.main)
				}
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
		}
	}
}

// fastStackBounds shortens the run's poll and its wait for required checks for a local stand-in.
func fastStackBounds(t *testing.T, wait time.Duration) {
	t.Helper()
	poll, checks := githubStackPoll, requiredChecksWait
	githubStackPoll, requiredChecksWait = 5*time.Millisecond, wait
	t.Cleanup(func() { githubStackPoll, requiredChecksWait = poll, checks })
}

// runStackAgainst runs github-stack live against s, with s.fault's flag when it names one, then
// replays its record, and answers the live exit, its output and the replay's exit.
func runStackAgainst(t *testing.T, s *stackStandIn) (int, string, int) {
	t.Helper()
	fastStackBounds(t, cmp.Or(s.checksWait, 30*time.Second))
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", standToken)
	t.Setenv("GH_REVIEWER_TOKEN", s.reviewToken)
	t.Setenv("GH_AUTHOR_TOKEN", s.authorToken)
	record := filepath.Join(t.TempDir(), "stack.json")
	s.record = record
	args := []string{"github-stack", "--repo", "acme/spike", "--github-api", server.URL, "--record", record}
	if s.fault != "" {
		args = append(args, "--"+s.fault)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	out := stdout.String() + stderr.String()
	// Neither token may reach the record.
	b, err := os.ReadFile(record)
	if err != nil {
		t.Errorf("the run wrote no record: %v", err)
	}
	for _, token := range []string{standToken, standReviewToken, standAuthorToken} {
		if bytes.Contains(b, []byte(token)) {
			t.Errorf("the record holds the token %q", token)
		}
	}
	stdout.Reset()
	stderr.Reset()
	replay := run(t.Context(), []string{"github-stack", "--from-file", record}, &stdout, &stderr)
	return code, out, replay
}

// merged answers the pull requests of s that merged, in number order.
func (s *stackStandIn) merged() []int {
	var out []int
	for n := 1; n <= len(s.prs); n++ {
		if s.prs[n].merged != nil {
			out = append(out, n)
		}
	}
	return out
}

// The live run makes the group's plain pull request #1 and stack #42 (#2 to #4), then one stack per
// negative case: no-merge-method #5 and #6, lower-layer-unchecked #7 and #8, and moved-head #9 and
// #10.
func TestGithubStackStandIn(t *testing.T) {
	t.Run("the group lands, and GitHub refuses each negative case", func(t *testing.T) {
		s := newStackStandIn(t)
		s.lagHead = 2
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || len(s.prs) != 10 {
			t.Fatalf("live exit %d, replay exit %d, %d pull requests, want 10: %s", code, replay, len(s.prs), out)
		}
		if reads, early := s.readsOf("rulesets/"); !early || !slices.Equal(reads, []string{"28951581"}) {
			t.Errorf("read rulesets %v (before the first write: %v), want 28951581, the one ruleset of main's rules, before it", reads, early)
		}
		parent := "base"
		for n := 1; n <= 4; n++ {
			pr := s.prs[n]
			if pr.merged == nil || !slices.Equal(s.commits[pr.mergeCommit].parents, []string{parent}) {
				t.Fatalf("#%d merged %v as %s with parents %v, want one parent %s", n, pr.merged, pr.mergeCommit, s.commits[pr.mergeCommit].parents, parent)
			}
			parent = pr.mergeCommit
		}
		if !slices.Equal(s.merged(), []int{1, 2, 3, 4}) {
			t.Errorf("merged %v; want only the group", s.merged())
		}
		var calls []string
		for _, call := range s.asyncCalls {
			calls = append(calls, fmt.Sprintf("#%v %v %v", call["number"], call["merge_method"], call["merge_action"]))
		}
		if want := []string{"#4 squash <nil>", "#6 <nil> <nil>", "#8 squash <nil>", "#10 squash <nil>"}; !slices.Equal(calls, want) {
			t.Fatalf("merge-async calls %v, want %v", calls, want)
		}
		if s.asyncCalls[3]["sha"] == s.prs[10].head {
			t.Errorf("moved-head called at the moved head %v", s.prs[10].head)
		}
		for _, request := range s.requests {
			if strings.HasSuffix(request, "/unstack") {
				t.Errorf("the run unstacked: %s", request)
			}
		}
		// No success stands: each head of a refused case that holds the App's success gets failure.
		for n := 5; n <= 10; n++ {
			if s.appPassed(s.prs[n].head) {
				t.Errorf("#%d's head %s still holds the App's merge-bot success", n, s.prs[n].head)
			}
		}
		if !slices.ContainsFunc(s.checks[s.prs[10].head], func(c standCheck) bool { return c.conclusion == "success" }) {
			t.Errorf("moved-head posted no success on its moved head %s", s.prs[10].head)
		}
		// Every head each pull request held has the approver's approval, sent before the App's
		// first merge-bot success at that head.
		for n := 1; n <= 10; n++ {
			for _, head := range s.prs[n].heads {
				first := slices.IndexFunc(s.checks[head], func(c standCheck) bool { return c.conclusion == "success" })
				approval := slices.IndexFunc(s.reviews[n], func(r standReview) bool {
					return r.login == standBot && r.state == "APPROVED" && r.commit == head
				})
				switch {
				case approval < 0:
					t.Errorf("#%d has no approval by %s at its head %s", n, standBot, head)
				case first >= 0 && s.reviews[n][approval].at > s.checks[head][first].at:
					t.Errorf("#%d's approval at %s came after the App's merge-bot success there", n, head)
				}
			}
		}
		if len(s.prs[10].heads) != 2 {
			t.Errorf("moved-head's top layer held heads %v, want its tested head and one moved head", s.prs[10].heads)
		}
		for n := 1; n <= 10; n++ {
			if s.prs[n].author != standAuthor {
				t.Errorf("#%d was opened by %q, not the author token's %s", n, s.prs[n].author, standAuthor)
			}
		}
	})
	for _, tc := range []struct {
		name  string
		take  func(*stackStandIn)
		fault string
	}{
		{"GitHub merging a call with no merge method", func(s *stackStandIn) { s.takeNoMethod = true }, "no-merge-method left a merge commit on main"},
		{"GitHub merging a stack whose lower layer lacks merge-bot", func(s *stackStandIn) { s.takeUnchecked = true }, "lower-layer-unchecked: layer #7 merged"},
		{"GitHub merging a moved head", func(s *stackStandIn) { s.takeMovedHead = true }, "moved-head: layer #9 merged"},
	} {
		t.Run(tc.name+" fails the check", func(t *testing.T) {
			s := newStackStandIn(t)
			tc.take(s)
			code, out, replay := runStackAgainst(t, s)
			if code != 1 || replay != 1 || !strings.Contains(out, tc.fault) {
				t.Fatalf("live exit %d, replay exit %d, want 1 naming %q: %s", code, replay, tc.fault, out)
			}
		})
	}
	t.Run("main's rules that allow merge commits refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["allowed_merge_methods"] = []any{"merge", "squash"}
		s.rules = rules
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "squash as their one merge method") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("main's rules that need two approvals refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["required_approving_review_count"] = 2
		s.rules = rules
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "required_approving_review_count 2") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("main's rules that require no approval refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["required_approving_review_count"] = 0
		s.rules = rules
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "required_approving_review_count 0") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("a layer without a stack object stops the run before any post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.noStack = 3
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.asyncCalls) != 0 || !strings.Contains(out, "stack object") {
			t.Fatalf("live exit %d, posts on %v, merge-async calls %v: %s", code, s.checks, s.asyncCalls, out)
		}
	})
	t.Run("approvals that GitHub does not count leave every merge refused, and the check fails", func(t *testing.T) {
		s := newStackStandIn(t)
		s.ignoreReviews = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || len(s.merged()) != 0 || !strings.Contains(out, "GitHub refused the plain merge of #1") || !strings.Contains(out, approvalRefusal) {
			t.Fatalf("live exit %d, replay exit %d, merged %v: %s", code, replay, s.merged(), out)
		}
	})
	t.Run("with no author token the run refuses before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		s.authorToken = ""
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "GH_AUTHOR_TOKEN") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("pull requests opened with the bot's token get no approval GitHub takes, and the run stops before its first post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.authorToken = standToken
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.merged()) != 0 || !strings.Contains(out, ownApproval) {
			t.Fatalf("live exit %d, posts on %v, merged %v: %s", code, s.checks, s.merged(), out)
		}
	})
	t.Run("with no reviewer token the run refuses before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		s.reviewToken = ""
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "GH_REVIEWER_TOKEN") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("an approval sent with the author's token is refused, and the run stops before its first post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.reviewToken = standAuthorToken
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.merged()) != 0 || !strings.Contains(out, ownApproval) {
			t.Fatalf("live exit %d, posts on %v, merged %v: %s", code, s.checks, s.merged(), out)
		}
	})
	t.Run("main moving after the plain merge stops the run before any layer post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.moveMainAfterPlain = true
		code, out, _ := runStackAgainst(t, s)
		layerPosts := 0
		for n := 2; n <= 4; n++ {
			layerPosts += len(s.checks[s.prs[n].head])
		}
		if code != 3 || layerPosts != 0 || len(s.asyncCalls) != 0 || !strings.Contains(out, "main is ") {
			t.Fatalf("live exit %d, %d layer posts, merge-async calls %v: %s", code, layerPosts, s.asyncCalls, out)
		}
	})
	t.Run("a refused plain merge leaves merge-bot failure on its head", func(t *testing.T) {
		s := newStackStandIn(t)
		s.refusePlain = true
		code, out, replay := runStackAgainst(t, s)
		checks := s.checks[s.prs[1].head]
		if code != 1 || replay != 1 || len(checks) < 2 || checks[len(checks)-1].conclusion != "failure" || !strings.Contains(out, "GitHub refused the plain merge of #1") {
			t.Fatalf("live exit %d, replay exit %d, checks on #1's head %v: %s", code, replay, checks, out)
		}
	})
	t.Run("a group request GitHub fails leaves merge-bot failure on every layer's head", func(t *testing.T) {
		s := newStackStandIn(t)
		s.failGroupCall = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "the group's merge request reads failed") {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		for n := 2; n <= 4; n++ {
			if checks := s.checks[s.prs[n].head]; len(checks) < 2 || checks[len(checks)-1].conclusion != "failure" {
				t.Errorf("checks on #%d's head %v; want the App's success, then its failure", n, checks)
			}
		}
	})
	t.Run("a required check that never passes stops the run before any post", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		required := stackValue(rules, 1, "parameters").(map[string]any)
		required["required_status_checks"] = append(required["required_status_checks"].([]any), map[string]any{"context": "pr-title", "integration_id": 15368})
		s.rules, s.checksWait = rules, 300*time.Millisecond
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || !strings.Contains(out, "pr-title") {
			t.Fatalf("live exit %d, posts on %v: %s", code, s.checks, out)
		}
	})
	t.Run("GitHub refusing a moved head with HTTP 409 passes, and leaves merge-bot failure on its heads", func(t *testing.T) {
		s := newStackStandIn(t)
		s.conflictMovedHead = true
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || !strings.Contains(out, "moved-head: GitHub refused it for the pin: "+headModified) {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		for n := 9; n <= 10; n++ {
			if s.appPassed(s.prs[n].head) {
				t.Errorf("#%d's head %s still holds the App's merge-bot success", n, s.prs[n].head)
			}
		}
	})
	t.Run("GitHub landing a tree other than the staging tree fails the check", func(t *testing.T) {
		s := newStackStandIn(t)
		s.wrongTree = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "not the staging tree") {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
	})
}

// Each fault flag plants its fault in the group of a live run, alone, and opens no negative case:
// the plain pull request #1 and stack #42 (#2 to #4). The check must then fail the run, live and on
// replay, for the fault it names, and leave no merge-bot success on a head that did not merge.
// moved-layer fails both where GitHub takes the call and fails its request, and where it refuses
// the call at the stale sha with HTTP 409, as moved-head allows.
func TestGithubStackStandInFaults(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fault   string
		knob    func(*stackStandIn)
		failure string
		merged  []int
		planted func(*stackStandIn) bool
	}{
		{"no-merge-method", "no-merge-method", nil, `the group's merge-async asked merge_method ""`, []int{1}, func(s *stackStandIn) bool {
			return len(s.asyncCalls) == 1 && s.asyncCalls[0]["merge_method"] == nil
		}},
		{"lower-unposted", "lower-unposted", nil, "lower-unposted: the group's merge call came with no merge-bot on layer #2's head", []int{1}, func(s *stackStandIn) bool {
			return len(s.checks[s.prs[2].heads[0]]) == 0 && len(s.checks[s.prs[3].heads[0]]) > 0
		}},
		{"moved-layer", "moved-layer", nil, "the group's merge request reads failed (" + headModified, []int{1}, func(s *stackStandIn) bool {
			return len(s.prs[4].heads) == 2 && len(s.asyncCalls) == 1 && s.asyncCalls[0]["sha"] == s.prs[4].heads[0]
		}},
		{"moved-layer refused with HTTP 409", "moved-layer", func(s *stackStandIn) { s.conflictMovedHead = true }, "GitHub refused the group's merge-async on #4: HTTP 409 " + headModified, []int{1}, func(s *stackStandIn) bool {
			return len(s.prs[4].heads) == 2 && len(s.asyncCalls) == 1 && s.asyncCalls[0]["sha"] == s.prs[4].heads[0]
		}},
		{"wrong-staging", "wrong-staging", nil, "not the staging tree", []int{1, 2, 3, 4}, func(s *stackStandIn) bool {
			return slices.ContainsFunc(s.written, func(path string) bool { return strings.HasSuffix(path, "/group/staging-only.txt") })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackStandIn(t)
			s.fault = tc.fault
			if tc.knob != nil {
				tc.knob(s)
			}
			code, out, replay := runStackAgainst(t, s)
			if code != 1 || replay != 1 || !strings.Contains(out, tc.failure) {
				t.Fatalf("live exit %d, replay exit %d, want 1 naming %q: %s", code, replay, tc.failure, out)
			}
			if len(s.prs) != 4 || !slices.Equal(s.merged(), tc.merged) {
				t.Errorf("%d pull requests, merged %v; want the group's 4, merged %v", len(s.prs), s.merged(), tc.merged)
			}
			if !tc.planted(s) {
				t.Errorf("the run did not plant %s", tc.fault)
			}
			for n := 2; n <= 4; n++ {
				if s.prs[n].merged == nil && s.appPassed(s.prs[n].heads[0]) {
					t.Errorf("#%d's head %s still holds the App's merge-bot success", n, s.prs[n].heads[0])
				}
			}
		})
	}
}

// readsOf answers what follows prefix in each read the run sent under it, in order, and whether
// every one came before the run's first write.
func (s *stackStandIn) readsOf(prefix string) ([]string, bool) {
	var reads []string
	early, wrote := true, false
	for _, request := range s.requests {
		if read, ok := strings.CutPrefix(request, "GET /repos/acme/spike/"+prefix); ok {
			reads = append(reads, read)
			early = early && !wrote
		}
		wrote = wrote || !strings.HasPrefix(request, "GET ")
	}
	return reads, early
}

// main's rules require a code owner's review, as the route's ruleset 12331919 does and pass.json's
// rules, the stand-in's default, do, so the run reads CODEOWNERS at main's head where GitHub looks
// for it, in GitHub's order, before its first write, and refuses when the first file found gives any
// of the run's files a code owner or cannot be read. Rules without that review are not the route's,
// and refuse the run before any write, with no read of CODEOWNERS.
func TestGithubStackStandInCodeOwners(t *testing.T) {
	t.Run("with no CODEOWNERS the group lands, and the read names every file the run writes", func(t *testing.T) {
		s := newStackStandIn(t)
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		if reads, early := s.readsOf("contents/"); !early || !slices.Equal(reads, []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}) {
			t.Errorf("read CODEOWNERS at %v (before the first write: %v), want .github/, the root and docs/ before it", reads, early)
		}
		b, err := os.ReadFile(s.record)
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			CodeOwners struct {
				Main  string   `json:"main"`
				Paths []string `json:"paths"`
			} `json:"code_owners"`
		}
		if err := json.Unmarshal(b, &record); err != nil {
			t.Fatal(err)
		}
		if record.CodeOwners.Main != "base" {
			t.Errorf("the record reads CODEOWNERS at %q, not main's head base", record.CodeOwners.Main)
		}
		written := slices.Compact(slices.Sorted(slices.Values(s.written)))
		if paths := slices.Sorted(slices.Values(record.CodeOwners.Paths)); len(written) == 0 || !slices.Equal(paths, written) {
			t.Errorf("CODEOWNERS was judged on %v, but the run wrote %v", paths, written)
		}
	})
	for _, tc := range []struct {
		name   string
		owners map[string]string
		knob   func(*stackStandIn)
		reads  []string
		names  []string
	}{
		{"a .github/CODEOWNERS whose * owns every file", map[string]string{".github/CODEOWNERS": "* @acme/owners\n"}, nil,
			[]string{".github/CODEOWNERS"}, []string{".github/CODEOWNERS line 1 gives merge-bot-stack-", `(pattern "*")`}},
		{"a root CODEOWNERS whose pattern names the run's prefix", map[string]string{"CODEOWNERS": "/docs/ @acme/docs\n/merge-bot-stack-*/ @acme/owners\n"}, nil,
			[]string{".github/CODEOWNERS", "CODEOWNERS"}, []string{"CODEOWNERS line 2 gives merge-bot-stack-", `(pattern "/merge-bot-stack-*/")`}},
		{"a CODEOWNERS GitHub does not let the run read", nil, func(s *stackStandIn) { s.codeOwnersStatus = http.StatusForbidden },
			[]string{".github/CODEOWNERS"}, []string{".github/CODEOWNERS on main is unreadable (HTTP 403)"}},
		{"a CODEOWNERS too large for GitHub to give its content", map[string]string{".github/CODEOWNERS": "/docs/ @acme/docs\n"}, func(s *stackStandIn) { s.codeOwnersNoContent = true },
			[]string{".github/CODEOWNERS"}, []string{".github/CODEOWNERS on main is unreadable (HTTP 200)"}},
	} {
		t.Run(tc.name+" refuses the run before any write", func(t *testing.T) {
			s := newStackStandIn(t)
			s.codeOwners = tc.owners
			if tc.knob != nil {
				tc.knob(s)
			}
			code, out, replay := runStackAgainst(t, s)
			writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
			if reads, _ := s.readsOf("contents/"); code != 3 || replay != 3 || len(writes) != 0 || !slices.Equal(reads, tc.reads) {
				t.Fatalf("live exit %d, replay exit %d, writes %v, CODEOWNERS read at %v, want %v: %s", code, replay, writes, reads, tc.reads, out)
			}
			for _, name := range tc.names {
				if !strings.Contains(out, name) {
					t.Errorf("output does not name %q: %s", name, out)
				}
			}
		})
	}
	t.Run("rules without a code owner's review refuse the run before any write, and read no CODEOWNERS", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["require_code_owner_review"] = false
		s.rules, s.codeOwners = rules, map[string]string{".github/CODEOWNERS": "* @acme/owners\n"}
		code, out, replay := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if reads, _ := s.readsOf("contents/"); code != 3 || replay != 3 || len(writes) != 0 || len(reads) != 0 || !strings.Contains(out, "require_code_owner_review") {
			t.Fatalf("live exit %d, replay exit %d, writes %v, CODEOWNERS read at %v: %s", code, replay, writes, reads, out)
		}
	})
	for _, tc := range []struct {
		name   string
		owners map[string]string
		reads  []string
	}{
		{"the first CODEOWNERS found decides: a .github one that misses the run's files, beside a root one that owns every file,",
			map[string]string{".github/CODEOWNERS": "/docs/ @acme/docs\n", "CODEOWNERS": "* @acme/owners\n"}, []string{".github/CODEOWNERS"}},
		{"a docs/CODEOWNERS whose patterns miss the run's files",
			map[string]string{"docs/CODEOWNERS": "*.go @acme/go\n/docs/ @acme/docs\n"}, []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}},
	} {
		t.Run(tc.name+" lets the group land", func(t *testing.T) {
			s := newStackStandIn(t)
			s.codeOwners = tc.owners
			code, out, replay := runStackAgainst(t, s)
			if reads, early := s.readsOf("contents/"); code != 0 || replay != 0 || !early || !slices.Equal(reads, tc.reads) {
				t.Fatalf("live exit %d, replay exit %d, CODEOWNERS read at %v (before the first write: %v), want %v: %s", code, replay, reads, early, tc.reads, out)
			}
		})
	}
}

// The bot's token must read current_user_can_bypass "never" on each ruleset that applies the route's
// rules to main, before the run's first write: with a token that may bypass one, the plain pull
// request's PUT .../merge would pass its rules, and the merge would not show they gated it. The
// record keeps each read, an unreadable one with no value.
func TestGithubStackStandInBypass(t *testing.T) {
	for _, tc := range []struct {
		name     string
		knob     func(*stackStandIn)
		reads    []string
		recorded string
		names    []string
	}{
		{"a bot token that can always bypass the ruleset", func(s *stackStandIn) { s.bypass = map[int64]string{28951581: "always"} },
			[]string{"28951581"}, "[{28951581 always}]", []string{`current_user_can_bypass "always" on ruleset 28951581`}},
		{"a bot token that can bypass the ruleset through a pull request", func(s *stackStandIn) { s.bypass = map[int64]string{28951581: "pull_requests_only"} },
			[]string{"28951581"}, "[{28951581 pull_requests_only}]", []string{`current_user_can_bypass "pull_requests_only" on ruleset 28951581`}},
		{"a ruleset the bot's token cannot read", func(s *stackStandIn) { s.bypassStatus = http.StatusForbidden },
			[]string{"28951581"}, "[{28951581 }]", []string{"ruleset 28951581", "HTTP 403"}},
		{"a second ruleset, holding linear history, that the bot's token can always bypass", func(s *stackStandIn) {
			rules := readFixture[map[string]any](s.t, "github-stack", "pass")["main_rules"].([]any)
			stackValue(rules, 2).(map[string]any)["ruleset_id"] = 31000001
			s.rules, s.bypass = rules, map[int64]string{31000001: "always"}
		}, []string{"28951581", "31000001"}, "[{28951581 never} {31000001 always}]", []string{`current_user_can_bypass "always" on ruleset 31000001`}},
	} {
		t.Run(tc.name+" refuses the run before any write", func(t *testing.T) {
			s := newStackStandIn(t)
			tc.knob(s)
			code, out, replay := runStackAgainst(t, s)
			writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
			if reads, _ := s.readsOf("rulesets/"); code != 3 || replay != 3 || len(writes) != 0 || !slices.Equal(reads, tc.reads) {
				t.Fatalf("live exit %d, replay exit %d, writes %v, rulesets read %v, want %v: %s", code, replay, writes, reads, tc.reads, out)
			}
			for _, name := range tc.names {
				if !strings.Contains(out, name) {
					t.Errorf("output does not name %q: %s", name, out)
				}
			}
			b, err := os.ReadFile(s.record)
			if err != nil {
				t.Fatal(err)
			}
			var record struct {
				Bypass []struct {
					RulesetID int64  `json:"ruleset_id"`
					Value     string `json:"current_user_can_bypass"`
				} `json:"ruleset_bypass"`
			}
			if err := json.Unmarshal(b, &record); err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(record.Bypass); got != tc.recorded {
				t.Errorf("the record keeps the bypass reads %s, want %s", got, tc.recorded)
			}
		})
	}
}
