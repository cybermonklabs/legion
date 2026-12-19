package main

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	standInAppToken     = "app-installation-token"
	standInRulesetToken = "ruleset-token"
	standInAgentToken   = "agent-token"
	standInRulesetID    = 28951581
)

// standInRules is the scratch ruleset as a github-groups run leaves it: merge-bot from App 5341240
// alone required, and legion's merge queue of 2 entries to build and 10 to merge, beside rules the
// handover must not change.
const standInRules = `[
	{"type":"deletion"},
	{"type":"required_linear_history"},
	{"type":"pull_request","parameters":{"allowed_merge_methods":["squash"],"dismiss_stale_reviews_on_push":false,"require_code_owner_review":false,"require_last_push_approval":false,"required_approving_review_count":0,"required_review_thread_resolution":false}},
	{"type":"required_status_checks","parameters":{"do_not_enforce_on_create":false,"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"merge-bot","integration_id":5341240}]}},
	{"type":"merge_queue","parameters":{"check_response_timeout_minutes":60,"grouping_strategy":"HEADGREEN","max_entries_to_build":2,"max_entries_to_merge":10,"merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0}}
]`

// handoverStandIn stands in for a scratch repository's git data, pull requests and GitHub stacks,
// check runs, ruleset, HEADGREEN merge queue, merges and merge-async requests, for three tokens:
// the App's, the ruleset token, which alone reads and writes the ruleset, and a role's agent token,
// which may enter and merge but not post a check run.
//
// A pull request's head runs the mirrored ci.yaml's ci-ok and pr-title, passed at once. A merge group
// is built one queue read after the change that calls for it, within the entries to build; its
// workflows start at the second read that shows it and pass once hold reads have seen it. GitHub
// merges every entry up to the last merge group whose required checks all passed, within the
// entries to merge. Without a merge_queue rule there is no queue: the rule's removal abandons every
// entry. PUT .../merge refuses while the merge_queue rule stands, and refuses a head whose latest run
// of a required check (from the pinned App) has not succeeded. merge-async answers pending, reads
// pending once more, and decides at the second read, all layers or none.
type handoverStandIn struct {
	t     *testing.T
	mu    sync.Mutex
	hold  int
	rules []any
	seq   int
	// trees holds each tree's files, changes the entries that made a tree from its base, commits each
	// commit's tree.
	trees    map[string]map[string]string
	changes  map[string]map[string]*string
	commits  map[string]string
	refs     map[string]string
	main     string
	pulls    map[int]*standInPull
	stacks   [][]int
	queue    []int
	group    map[int]string // each queued entry's merge group, empty until GitHub builds it
	pending  map[int]bool   // entries whose merge group GitHub builds at the next read
	reads    map[string]int // queue reads that have seen each merge group
	bot      map[string][]checkRun
	asyncs   map[string]*standInAsync
	requests int
	// rulesetWrites counts the ruleset's writes; repoAs is the full_name GitHub answers for the
	// scratch repository, empty for acme/spike; each write of the token redirect names is answered
	// with a redirect, and redirected counts the requests that followed one.
	rulesetWrites int
	repoAs        string
	redirect      string
	redirected    int
	// broken, when set, answers each read of a path it holds with an error.
	broken func(path string) bool
	// workflowWrites counts the trees written that change a workflow file.
	workflowWrites int
	// ciAnswer, when set, changes the answer of the nth read of main's ci.yaml; ciReads counts them.
	ciAnswer func(read int, file map[string]any)
	ciReads  int
	// foreignAtPause has another token's pull request enter the queue as the run's pause starts;
	// foreign is its number.
	foreignAtPause bool
	foreign        int
	// failAfterForeign fails the first queue read after another token's entry, once.
	failAfterForeign bool
	// foreignAtEnd has another token's pull request enter the queue once the rollback's queue
	// first reads empty, so it stands at the cleanup.
	foreignAtEnd bool
	// agentHold, when set, is the hold of a merge group whose last entry the agent token entered, in
	// place of hold; byAgent holds those entries, and holds each such group's hold.
	agentHold int
	byAgent   map[int]bool
	holds     map[string]int
}

type standInPull struct {
	number   int
	head     string
	base     string
	merged   *time.Time
	mergedBy string
}

type standInAsync struct {
	top                 int
	sha, method, by     string
	reads               int
	status, message, at string
}

func newHandoverStandIn(t *testing.T) *handoverStandIn {
	s := &handoverStandIn{t: t, hold: 5, trees: map[string]map[string]string{}, changes: map[string]map[string]*string{}, commits: map[string]string{}, refs: map[string]string{}, pulls: map[int]*standInPull{}, group: map[int]string{}, pending: map[int]bool{}, reads: map[string]int{}, bot: map[string][]checkRun{}, asyncs: map[string]*standInAsync{}, byAgent: map[int]bool{}, holds: map[string]int{}}
	// main as an earlier measurement left it: a workflow named gate beside the code.
	s.trees["tree-0"] = map[string]string{".github/workflows/gate.yaml": "name: gate\n", "README.md": "scratch\n"}
	s.commits["main-0"] = "tree-0"
	s.main = "main-0"
	if err := json.Unmarshal([]byte(standInRules), &s.rules); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *handoverStandIn) next(kind string) string {
	s.seq++
	return fmt.Sprintf("%s-%d", kind, s.seq)
}

func (s *handoverStandIn) rule(kind string) map[string]any {
	for _, rule := range s.rules {
		if rule := rule.(map[string]any); rule["type"] == kind {
			params, _ := rule["parameters"].(map[string]any)
			return params
		}
	}
	return nil
}

func (s *handoverStandIn) queueOn() bool { return s.rule(ruleMergeQueue) != nil }

// size is one of the merge queue rule's sizes.
func (s *handoverStandIn) size(name string) int {
	n, _ := s.rule(ruleMergeQueue)[name].(float64)
	return int(n)
}

type standInCheck struct {
	context string
	app     int64
}

// required is the ruleset's required checks, by context and pinned App.
func (s *handoverStandIn) required() []standInCheck {
	var out []standInCheck
	checks, _ := s.rule(ruleRequiredChecks)[ruleRequiredChecks].([]any)
	for _, check := range checks {
		check := check.(map[string]any)
		app, _ := check["integration_id"].(float64)
		out = append(out, standInCheck{check["context"].(string), int64(app)})
	}
	return out
}

func (s *handoverStandIn) isGroup(sha string) bool { return strings.HasPrefix(sha, "group-") }

// runs is every check run on a commit: the bot's, then the workflows its tree runs.
func (s *handoverStandIn) runs(sha string) []checkRun {
	out := append([]checkRun{}, s.bot[sha]...) // GitHub answers an empty list, never null
	ci := s.trees[s.commits[sha]][handoverCIPath]
	workflow := func(name string, done bool) {
		run := checkRun{ID: int64(len(out) + 100000), Name: name, HeadSHA: sha, Status: "in_progress"}
		run.App.ID = githubActionsAppID
		if done {
			run.Status, run.Conclusion = "completed", "success"
		}
		out = append(out, run)
	}
	switch {
	case !s.isGroup(sha):
		if strings.Contains(ci, "pull_request:") {
			workflow("ci-ok", true)
			workflow("pr-title", true)
		}
	case s.reads[sha] >= 2 && strings.Contains(ci, "merge_group:"):
		// The workflows start at the second read that shows the group, so a group removed at once
		// never gets them.
		hold := cmp.Or(s.holds[sha], s.hold)
		workflow("ci-ok", s.reads[sha] >= hold)
		workflow("pr-title", s.reads[sha] >= hold)
	}
	return out
}

// missing is the first required check whose latest run on sha, from the pinned App, has not
// succeeded, empty when none.
func (s *handoverStandIn) missing(sha string) string {
	runs := s.runs(sha)
	for _, check := range s.required() {
		var latest *checkRun
		for i, run := range runs {
			if run.Name == check.context && (check.app == 0 || run.App.ID == check.app) && (latest == nil || run.ID > latest.ID) {
				latest = &runs[i]
			}
		}
		if latest == nil || latest.Status != "completed" || latest.Conclusion != "success" {
			return check.context
		}
	}
	return ""
}

// invalidate drops the merge group of each entry from position from on; GitHub builds each again
// at the next read.
func (s *handoverStandIn) invalidate(from int) {
	for _, n := range s.queue[from:] {
		s.group[n] = ""
		s.pending[n] = true
	}
}

// openForeign opens another token's pull request, apart from the run's own, and enters it in the
// queue: one file on main's tree, whose mirrored workflows pass.
func (s *handoverStandIn) openForeign() int {
	content := "foreign\n"
	tree, sha := s.next("tree"), s.next("commit")
	s.trees[tree] = maps.Clone(s.trees[s.commits[s.main]])
	s.trees[tree]["foreign.txt"] = content
	s.changes[tree], s.commits[sha] = map[string]*string{"foreign.txt": &content}, tree
	n := len(s.pulls) + 1
	s.pulls[n] = &standInPull{number: n, head: sha, base: "main"}
	s.queue = append(s.queue, n)
	s.invalidate(len(s.queue) - 1)
	return n
}

// apply is files with the changes of each pull request's head.
func (s *handoverStandIn) apply(files map[string]string, prs ...int) map[string]string {
	files = maps.Clone(files)
	for _, n := range prs {
		for path, content := range s.changes[s.commits[s.pulls[n].head]] {
			if content == nil {
				delete(files, path)
			} else {
				files[path] = *content
			}
		}
	}
	return files
}

// build makes a merge group for each pending entry within the entries to build: main's files and
// the changes of every entry up to it.
func (s *handoverStandIn) build() {
	for i, n := range s.queue {
		if !s.pending[n] || i >= s.size("max_entries_to_build") {
			continue
		}
		tree, sha := s.next("tree"), s.next("group")
		s.trees[tree], s.commits[sha] = s.apply(s.trees[s.commits[s.main]], s.queue[:i+1]...), tree
		s.group[n] = sha
		if s.agentHold > 0 && s.byAgent[n] {
			s.holds[sha] = s.agentHold
		}
		delete(s.pending, n)
	}
}

// readQueue counts a read of each built merge group, merges every entry up to the last group whose
// required checks all passed, then builds the groups the last change called for, which this read
// does not yet show.
func (s *handoverStandIn) readQueue() []queuedEntry {
	for _, n := range s.queue {
		if s.group[n] != "" {
			s.reads[s.group[n]]++
		}
	}
	for j := min(len(s.queue), s.size("max_entries_to_merge")) - 1; j >= 0; j-- {
		if sha := s.group[s.queue[j]]; sha == "" || s.missing(sha) != "" {
			continue
		}
		at := time.Now().UTC()
		for _, n := range s.queue[:j+1] {
			s.pulls[n].merged, s.pulls[n].mergedBy = &at, "queue"
		}
		s.main = s.group[s.queue[j]]
		s.queue = s.queue[j+1:]
		break
	}
	shown := make([]queuedEntry, len(s.queue))
	for i, n := range s.queue {
		shown[i] = queuedEntry{Number: n, Group: s.group[n]}
	}
	s.build()
	return shown
}

// squash lands pr's changes on main as one squash commit, merged by the token by names.
func (s *handoverStandIn) squash(pr *standInPull, by string) string {
	tree, sha := s.next("tree"), s.next("squash")
	s.trees[tree], s.commits[sha] = s.apply(s.trees[s.commits[s.main]], pr.number), tree
	s.main = sha
	at := time.Now().UTC()
	pr.merged, pr.mergedBy = &at, by
	return sha
}

// refusal is why GitHub refuses to merge pr at sha with method now, empty when it would merge it.
func (s *handoverStandIn) refusal(pr *standInPull, sha, method string) string {
	switch {
	case pr == nil || pr.merged != nil:
		return "Pull Request is not mergeable"
	case sha != pr.head:
		return "Head branch was modified. Review and try the merge again."
	case method != "squash":
		return "Merge method " + method + " is not allowed on this repository"
	case s.queueOn():
		return "Repository rule violations found\n\nChanges must be made through the merge queue\n\n"
	}
	if missing := s.missing(pr.head); missing != "" {
		return fmt.Sprintf("Repository rule violations found\n\nRequired status check %q is expected.\n\n", missing)
	}
	return ""
}

// stackBelow is top's GitHub stack from its lowest unmerged layer up to top, or top alone.
func (s *handoverStandIn) stackBelow(top int) []int {
	for _, stack := range s.stacks {
		if at := slices.Index(stack, top); at >= 0 {
			return slices.DeleteFunc(slices.Clone(stack[:at+1]), func(n int) bool { return s.pulls[n].merged != nil })
		}
	}
	return []int{top}
}

// decide decides a merge-async request at its second result read, for every layer or none.
func (s *handoverStandIn) decide(a *standInAsync) {
	a.status = "failed"
	layers := s.stackBelow(a.top)
	if top := s.pulls[a.top]; top.merged == nil && top.head != a.sha {
		a.message = "Head branch was modified. Review and try the merge again."
		return
	}
	for _, n := range layers {
		if a.message = s.refusal(s.pulls[n], s.pulls[n].head, a.method); a.message != "" {
			return
		}
	}
	for _, n := range layers {
		a.at = s.squash(s.pulls[n], a.by)
	}
	a.status, a.message = "merged", "Pull request was merged."
}

func (s *handoverStandIn) handler() http.HandlerFunc {
	t := s.t
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests++
		w.Header().Set("Content-Type", "application/json")
		answer := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		if r.URL.Path == "/elsewhere" {
			s.redirected++
			answer(http.StatusOK, map[string]any{})
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		by := map[string]string{standInAppToken: "app", standInRulesetToken: "ruleset", standInAgentToken: "agent"}[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if by == "" || strings.HasPrefix(path, "/rulesets") != (by == "ruleset") {
			t.Errorf("%s %s used the %q token: the ruleset token reads and writes the ruleset alone", r.Method, r.URL.Path, by)
		}
		if s.redirect == by && r.Method != http.MethodGet {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		if s.broken != nil && r.Method == http.MethodGet && s.broken(path) {
			answer(http.StatusInternalServerError, map[string]any{"message": "Server Error"})
			return
		}
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		number := func() int {
			n, _ := strconv.Atoi(parts[1])
			return n
		}
		switch {
		case path == "/rulesets":
			answer(http.StatusOK, []any{map[string]any{"id": standInRulesetID}})
		case path == fmt.Sprintf("/rulesets/%d", standInRulesetID) && r.Method == http.MethodPut:
			// A round trip through JSON, as GitHub stores what it was sent.
			b, _ := json.Marshal(body["rules"])
			s.rules = nil
			_ = json.Unmarshal(b, &s.rules)
			s.rulesetWrites++
			if !s.queueOn() {
				// The queue goes with its rule: each entry is abandoned.
				s.queue, s.group, s.pending = nil, map[int]string{}, map[int]bool{}
			}
			answer(http.StatusOK, map[string]any{"id": standInRulesetID})
		case path == fmt.Sprintf("/rulesets/%d", standInRulesetID):
			answer(http.StatusOK, map[string]any{"id": standInRulesetID, "enforcement": "active", "bypass_actors": []any{}, "rules": s.rules})
		case path == "":
			answer(http.StatusOK, map[string]any{"id": 42, "full_name": cmp.Or(s.repoAs, "acme/spike"), "default_branch": "main"})
		case path == "/git/ref/heads/main":
			answer(http.StatusOK, map[string]any{"object": map[string]any{"sha": s.main}})
		case strings.HasPrefix(path, "/git/commits/"):
			answer(http.StatusOK, map[string]any{"tree": map[string]any{"sha": s.commits[strings.TrimPrefix(path, "/git/commits/")]}})
		case path == "/contents/"+handoverCIPath:
			content, ok := s.trees[s.commits[s.main]][handoverCIPath]
			if r.URL.Query().Get("ref") != "main" || !ok {
				answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
				return
			}
			file := map[string]any{"type": "file", "path": handoverCIPath, "sha": gitBlobSHA(content), "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}
			if s.ciReads++; s.ciAnswer != nil {
				s.ciAnswer(s.ciReads, file)
			}
			answer(http.StatusOK, file)
		case strings.HasPrefix(path, "/git/trees/"):
			entries := []any{}
			for p, content := range s.trees[strings.TrimPrefix(path, "/git/trees/")] {
				entries = append(entries, map[string]any{"path": p, "type": "blob", "sha": gitBlobSHA(content)})
			}
			answer(http.StatusOK, map[string]any{"truncated": false, "tree": entries})
		case path == "/git/trees":
			files, changed := maps.Clone(s.trees[body["base_tree"].(string)]), map[string]*string{}
			if slices.ContainsFunc(body["tree"].([]any), func(entry any) bool {
				return strings.HasPrefix(entry.(map[string]any)["path"].(string), ".github/workflows/")
			}) {
				s.workflowWrites++
			}
			for _, entry := range body["tree"].([]any) {
				entry := entry.(map[string]any)
				p := entry["path"].(string)
				if content, ok := entry["content"].(string); ok {
					files[p], changed[p] = content, &content
				} else {
					delete(files, p)
					changed[p] = nil
				}
			}
			tree := s.next("tree")
			s.trees[tree], s.changes[tree] = files, changed
			answer(http.StatusCreated, map[string]any{"sha": tree})
		case path == "/git/commits":
			sha := s.next("commit")
			s.commits[sha] = body["tree"].(string)
			answer(http.StatusCreated, map[string]any{"sha": sha})
		case path == "/git/refs":
			s.refs[strings.TrimPrefix(body["ref"].(string), "refs/heads/")] = body["sha"].(string)
			answer(http.StatusCreated, map[string]any{})
		case path == "/pulls" && r.Method == http.MethodGet:
			open := []any{}
			for _, n := range slices.Sorted(maps.Keys(s.pulls)) {
				if pr := s.pulls[n]; pr.merged == nil {
					open = append(open, map[string]any{"number": n, "head": map[string]any{"sha": pr.head}})
				}
			}
			answer(http.StatusOK, open)
		case path == "/pulls":
			n := len(s.pulls) + 1
			s.pulls[n] = &standInPull{number: n, head: s.refs[body["head"].(string)], base: body["base"].(string)}
			answer(http.StatusCreated, map[string]any{"number": n})
		case path == "/stacks":
			var stack []int
			for i, n := range body["pull_requests"].([]any) {
				stack = append(stack, int(n.(float64)))
				// GitHub stacks only pull requests each based on the branch of the one below.
				if pr := s.pulls[stack[i]]; i == 0 && pr.base != "main" || i > 0 && s.refs[pr.base] != s.pulls[stack[i-1]].head {
					answer(http.StatusUnprocessableEntity, map[string]any{"message": fmt.Sprintf("#%d is not based on the layer below", pr.number)})
					return
				}
			}
			s.stacks = append(s.stacks, stack)
			answer(http.StatusCreated, map[string]any{"number": len(s.stacks)})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge" && r.Method == http.MethodPut:
			pr := s.pulls[number()]
			sha, _ := body["sha"].(string)
			method, _ := body["merge_method"].(string)
			if why := s.refusal(pr, sha, method); why != "" {
				answer(http.StatusMethodNotAllowed, map[string]any{"message": why})
				return
			}
			answer(http.StatusOK, map[string]any{"sha": s.squash(pr, by), "merged": true, "message": "Pull Request successfully merged"})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge-async" && r.Method == http.MethodPut:
			id := s.next("request")
			sha, _ := body["sha"].(string)
			method, _ := body["merge_method"].(string)
			s.asyncs[id] = &standInAsync{top: number(), sha: sha, method: method, by: by, status: "pending"}
			answer(http.StatusAccepted, map[string]any{"status": "pending", "details": map[string]any{"message": "Merge request enqueued.", "uuid": id, "merge_method": method, "merge_action": "default", "expected_head_sha": sha, "bypass_rules": false}})
		case len(parts) == 4 && parts[0] == "pulls" && parts[2] == "merge-async":
			a := s.asyncs[parts[3]]
			if a == nil || a.top != number() {
				answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
				return
			}
			if a.reads++; a.reads == 2 {
				s.decide(a)
			}
			answer(http.StatusOK, map[string]any{"status": a.status, "details": map[string]any{"message": a.message, "sha": a.at}})
		case len(parts) == 2 && parts[0] == "pulls":
			pr := s.pulls[number()]
			answer(http.StatusOK, map[string]any{"number": pr.number, "node_id": fmt.Sprintf("PR_%d", pr.number), "head": map[string]any{"sha": pr.head}, "created_at": time.Now().UTC(), "merged_at": pr.merged})
		case path == "/check-runs":
			if by != "app" {
				answer(http.StatusForbidden, map[string]any{"message": "Resource not accessible by integration"})
				return
			}
			run := checkRun{ID: int64(s.seq + 1), Name: body["name"].(string), HeadSHA: body["head_sha"].(string), Status: "completed", Conclusion: body["conclusion"].(string), CompletedAt: time.Now().UTC()}
			run.App.ID = queueWriterAppID
			s.seq++
			s.bot[run.HeadSHA] = append(s.bot[run.HeadSHA], run)
			answer(http.StatusCreated, run)
		case strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
			runs := s.runs(strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs"))
			answer(http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
		case path == "/actions/runs":
			sha, runs := r.URL.Query().Get("head_sha"), []any{}
			if r.URL.Query().Get("event") == "merge_group" && s.isGroup(sha) {
				for _, check := range s.runs(sha) {
					if check.Name == "ci-ok" {
						runs = append(runs, map[string]any{"id": check.ID, "event": "merge_group", "head_sha": sha, "path": handoverCIPath, "status": check.Status, "conclusion": check.Conclusion})
					}
				}
			}
			answer(http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": runs})
		case r.URL.Path == "/graphql":
			s.graphql(w, by, body)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

func (s *handoverStandIn) graphql(w http.ResponseWriter, by string, body map[string]any) {
	query, _ := body["query"].(string)
	vars, _ := body["variables"].(map[string]any)
	id, _ := vars["id"].(string)
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "PR_"))
	refuse := func(message string) {
		_, _ = fmt.Fprintf(w, `{"data":null,"errors":[{"message":%q}]}`, message)
	}
	switch {
	case strings.Contains(query, "enqueuePullRequest"):
		pr := s.pulls[n]
		switch head, _ := vars["head"].(string); {
		case !s.queueOn():
			refuse("Merge queue is not enabled for this branch")
		case pr == nil || head != pr.head:
			refuse("expected head is not the pull request's head")
		case s.missing(pr.head) != "":
			refuse(fmt.Sprintf("Required status check %q is expected.", s.missing(pr.head)))
		default:
			s.queue = append(s.queue, n)
			s.invalidate(len(s.queue) - 1)
			if by == "agent" {
				s.byAgent[n] = true
			}
			_, _ = fmt.Fprint(w, `{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"queued"}}}}`)
		}
	case strings.Contains(query, "dequeuePullRequest"):
		if at := slices.Index(s.queue, n); at >= 0 {
			s.queue = slices.Delete(s.queue, at, at+1)
			delete(s.pending, n)
			s.invalidate(at)
		}
		_, _ = fmt.Fprint(w, `{"data":{"dequeuePullRequest":{"clientMutationId":null}}}`)
	case strings.Contains(query, "mergeQueue"):
		if !s.queueOn() {
			_, _ = fmt.Fprint(w, `{"data":{"repository":{"mergeQueue":null}}}`)
			return
		}
		// failAfterForeign fails the first read after another token's entry, once.
		if s.foreign != 0 && s.failAfterForeign {
			s.failAfterForeign = false
			refuse("Something went wrong while executing your query.")
			return
		}
		// Another token's pull request enters at the first read that shows the run's two queued
		// entries, which follows the pause.
		if s.foreignAtPause && s.foreign == 0 && len(s.queue) == 2 {
			s.foreign = s.openForeign()
		}
		shown := s.readQueue()
		// With foreignAtEnd it enters once a read after the rollback's write leaves the queue empty;
		// the next read, the cleanup's, shows it.
		if s.foreignAtEnd && s.foreign == 0 && s.rulesetWrites >= 3 && len(s.queue) == 0 {
			s.foreign = s.openForeign()
		}
		nodes := []any{}
		for i, e := range shown {
			node := map[string]any{"position": i + 1, "pullRequest": map[string]any{"number": e.Number}}
			if e.Group != "" {
				node["headCommit"] = map[string]any{"oid": e.Group}
			}
			nodes = append(nodes, node)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}}}})
	default:
		s.t.Errorf("unexpected GraphQL by %s: %s", by, query)
	}
}

// rulesNow is the stand-in's ruleset as the run reads it.
func (s *handoverStandIn) rulesNow(t *testing.T) []rulesetRule {
	t.Helper()
	var out []rulesetRule
	b, _ := json.Marshal(s.rules)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
