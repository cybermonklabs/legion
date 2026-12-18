package main

import (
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

// The two installation tokens of App 5341240 the stand-in honours by default: the bot's, which
// holds checks write, and an agent's, which does not. GitHub names that App's merges and pull
// requests by its bot login, legion-implementer[bot].
const (
	windowBotToken   = "bot-installation-token"
	windowAgentToken = "agent-installation-token"
	windowAppSlug    = "legion-implementer"
)

// windowStandInPendingReads is the most reads of a pending merge request a run may make. A run
// polling every millisecond within the test's 50 ms bound makes about 50; one that ignores the
// bound reaches this within a second or two.
const windowStandInPendingReads = 1000

// windowToken is an installation token as the stand-in honours it: its App and whether it holds
// checks write.
type windowToken struct {
	app    int64
	slug   string
	checks bool
}

type windowStandInCommit struct {
	tree    string
	parents []string
}

type windowStandInPull struct {
	number                 int
	branch, base, head     string
	stack, position        int
	mergedAt               *time.Time
	commit, mergedBy, user string
	// pending is the head a push moved the branch to, which the pull request reads after lag more
	// reads of it.
	pending string
	lag     int
}

type windowStandInAsync struct {
	number               int
	reads                int
	status, message, sha string
}

// windowStandIn stands in for GitHub as success-window meets it in a scratch repository with
// legion's rules after the cutover (stack-layers-merged-probe.md, arms (a), (d) and (f1b)):
//   - installation tokens of one App, the bot's with checks write and an agent's without: a check
//     run posted without checks write is refused with 403, and each answer names the token's App;
//   - Git data and branches, where a push that is not a fast-forward needs force and moves the head
//     of the open pull request of that branch;
//   - pull requests and a native stack of two layers, the upper based on the lower's branch;
//   - PUT .../merge, which refuses with 405 a head whose latest merge-bot from App 5341240 is not a
//     success, as the pinned rule does, and otherwise squash-merges onto main;
//   - merge-async, which answers 202 pending, reads pending twice (the bot's read before the agent's
//     merge and its first read of the result), then merged or failed.
type windowStandIn struct {
	t  *testing.T
	mu sync.Mutex
	// bot and agent are the tokens the run gets as GH_TOKEN and GH_AGENT_TOKEN.
	bot, agent string
	tokens     map[string]windowToken
	// repoAs and repoID are the full_name and id GitHub answers for the scratch repository; empty
	// and 0 answer acme/spike and 42.
	repoAs string
	repoID int64
	// rulesets are the repository's rulesets as GitHub answers them, in id order.
	rulesets []map[string]any
	// redirectWrite answers every write with GitHub's 307 to the same path of cybermonklabs/legion.
	redirectWrite bool
	// bypass is current_user_can_bypass on each ruleset as the bot's token reads it, left out when
	// empty; notMain makes every ruleset target something other than main, so GitHub applies none of
	// their rules to main.
	bypass  string
	notMain bool
	// failMainRules answers the read of main's rules with 502.
	failMainRules bool
	// asyncOutcome is what a merge-async call reads once it resolves: merged or failed.
	asyncOutcome string
	// asyncFirst resolves a merge-async call as it is made, before the agent's merge of the lower
	// layer, so GitHub refuses that merge.
	asyncFirst bool
	// refuseMergeOf refuses the agent's merge of that pull request with the pinned rule's 405, whatever
	// stands at its head: a known-limit merge GitHub refuses.
	refuseMergeOf int
	// failMergeOf answers the merge of that pull request with 502, an unreadable merge.
	failMergeOf int
	// failChecksRead answers the run's own reads of merge-bot's check runs (filter=all) with 502.
	failChecksRead bool
	// failAsyncRead answers that read of a merge request (1 is the first) with 502.
	failAsyncRead int
	// asyncPending leaves a merge-async call pending at every read. A run that reads it more than
	// windowStandInPendingReads times has ignored its bound: the stand-in fails the test and answers
	// 502, so the run ends.
	asyncPending bool
	// redirectAgentWrites answers each write of the agent's token alone with GitHub's 307 to legion.
	redirectAgentWrites bool
	// refuseChecksWith is the status of a refused check-run post; 0 is GitHub's 403.
	refuseChecksWith int
	// headLag is how many reads of a pull request after a push still read its earlier head, as
	// GitHub moves a pull request's head after the push.
	headLag int
	// outsideMoveAfterOpen and outsideMoveAfterMergeOf have a writer outside the run move main once
	// that pull request opens, or once the merge call of it is answered.
	outsideMoveAfterOpen, outsideMoveAfterMergeOf int
	// headDiffers answers a new pull request at a head other than its branch's.
	headDiffers bool
	// stackAs answers each layer's stack object as GitHub does when empty; "none" answers none,
	// "other" names another stack, and "swapped" gives the layers each other's position.
	stackAs string
	// refuseAsync refuses a merge-async call with 405.
	refuseAsync bool
	// noMergeCommit answers a merged pull request with no merge_commit_sha.
	noMergeCommit bool

	seq, opened, stacks int
	commits             map[string]windowStandInCommit
	refs                map[string]string
	pulls               map[int]*windowStandInPull
	runs                map[string][]map[string]any
	asyncs              map[string]*windowStandInAsync
	writes, legionHits  int
	// log names each write the run made, in order.
	log []string
}

func newWindowStandIn(t *testing.T) *windowStandIn {
	return &windowStandIn{
		t:   t,
		bot: windowBotToken, agent: windowAgentToken,
		tokens: map[string]windowToken{
			windowBotToken:   {app: queueWriterAppID, slug: windowAppSlug, checks: true},
			windowAgentToken: {app: queueWriterAppID, slug: windowAppSlug},
		},
		rulesets:     []map[string]any{windowStandInRuleset(1)},
		bypass:       "never",
		asyncOutcome: "merged",
		headLag:      1,
		commits:      map[string]windowStandInCommit{"main-0": {tree: "tree-0"}},
		refs:         map[string]string{"main": "main-0"},
		pulls:        map[int]*windowStandInPull{},
		runs:         map[string][]map[string]any{},
		asyncs:       map[string]*windowStandInAsync{},
	}
}

// windowStandInRuleset is legion's ruleset after the cutover as GitHub answers it: squash as the one
// merge method, required_linear_history, no merge_queue rule, strict off, and merge-bot required
// from App 5341240 alone.
func windowStandInRuleset(id int) map[string]any {
	return map[string]any{"id": id, "enforcement": "active", "bypass_actors": []any{}, "rules": []any{
		map[string]any{"type": "pull_request", "parameters": map[string]any{"allowed_merge_methods": []any{"squash"}, "required_approving_review_count": 0}},
		map[string]any{"type": "required_linear_history"},
		map[string]any{"type": "required_status_checks", "parameters": map[string]any{"strict_required_status_checks_policy": false, "required_status_checks": []any{
			map[string]any{"context": "merge-bot", "integration_id": queueWriterAppID},
		}}},
	}}
}

// rule answers the ruleset's rule of typ, for a test to change.
func (s *windowStandIn) rule(ruleset int, typ string) map[string]any {
	for _, rule := range s.rulesets[ruleset]["rules"].([]any) {
		if rule := rule.(map[string]any); rule["type"] == typ {
			return rule
		}
	}
	s.t.Fatalf("ruleset %d holds no %s rule", ruleset, typ)
	return nil
}

func (s *windowStandIn) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		reply := func(status int, body any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		refuse := func(status int, message string) { reply(status, map[string]string{"message": message}) }
		token, known := s.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !known {
			refuse(http.StatusUnauthorized, "Bad credentials")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/repos/cybermonklabs/legion") {
			s.legionHits++
			s.t.Errorf("%s %s reached cybermonklabs/legion", r.Method, r.URL.Path)
			refuse(http.StatusForbidden, "production")
			return
		}
		var body map[string]any
		if r.Method != http.MethodGet {
			s.writes++
			if s.redirectWrite || s.redirectAgentWrites && s.who(token) == "agent" {
				http.Redirect(w, r, strings.Replace(r.URL.Path, "/repos/acme/spike", "/repos/cybermonklabs/legion", 1), http.StatusTemporaryRedirect)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		path, ours := strings.CutPrefix(r.URL.Path, "/repos/acme/spike")
		if !ours {
			s.t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		number := func(rest string) int {
			n, _ := strconv.Atoi(strings.Split(strings.TrimPrefix(path, "/pulls/"), "/")[0])
			if s.pulls[n] == nil {
				s.t.Errorf("%s %s names no pull request%s", r.Method, path, rest)
			}
			return n
		}
		switch route := r.Method + " " + path; {
		case route == "GET ":
			name, id := "acme/spike", int64(42)
			if s.repoAs != "" {
				name = s.repoAs
			}
			if s.repoID != 0 {
				id = s.repoID
			}
			reply(http.StatusOK, map[string]any{"id": id, "full_name": name, "default_branch": "main"})
		case route == "GET /rulesets":
			var ids []map[string]any
			for _, rules := range s.rulesets {
				ids = append(ids, map[string]any{"id": rules["id"]})
			}
			reply(http.StatusOK, ids)
		case strings.HasPrefix(route, "GET /rulesets/"):
			for _, rules := range s.rulesets {
				if fmt.Sprint(rules["id"]) == strings.TrimPrefix(path, "/rulesets/") {
					answer := maps.Clone(rules)
					if s.bypass != "" {
						answer["current_user_can_bypass"] = s.bypass
					}
					reply(http.StatusOK, answer)
					return
				}
			}
			refuse(http.StatusNotFound, "Not Found")
		case route == "GET /rules/branches/main":
			if s.failMainRules {
				refuse(http.StatusBadGateway, "Server Error")
				return
			}
			// GitHub applies an active ruleset's rules to main when it targets main, each with the
			// ruleset it comes from.
			applied := []any{}
			for _, rules := range s.rulesets {
				if s.notMain || rules["enforcement"] != "active" {
					continue
				}
				for _, rule := range rules["rules"].([]any) {
					rule := maps.Clone(rule.(map[string]any))
					rule["ruleset_source_type"], rule["ruleset_source"], rule["ruleset_id"] = "Repository", "acme/spike", rules["id"]
					applied = append(applied, rule)
				}
			}
			reply(http.StatusOK, applied)
		case route == "GET /git/ref/heads/main":
			reply(http.StatusOK, map[string]any{"object": map[string]string{"sha": s.refs["main"]}})
		case strings.HasPrefix(route, "GET /git/commits/"):
			sha := strings.TrimPrefix(path, "/git/commits/")
			commit, found := s.commits[sha]
			if !found {
				refuse(http.StatusNotFound, "Not Found")
				return
			}
			parents := []map[string]string{}
			for _, parent := range commit.parents {
				parents = append(parents, map[string]string{"sha": parent})
			}
			reply(http.StatusOK, map[string]any{"sha": sha, "tree": map[string]string{"sha": commit.tree}, "parents": parents})
		case route == "POST /git/trees":
			s.seq++
			reply(http.StatusCreated, map[string]string{"sha": fmt.Sprintf("tree-%d", s.seq)})
		case route == "POST /git/commits":
			s.seq++
			sha := fmt.Sprintf("commit-%d", s.seq)
			var parents []string
			for _, parent := range body["parents"].([]any) {
				parents = append(parents, parent.(string))
			}
			s.commits[sha] = windowStandInCommit{tree: body["tree"].(string), parents: parents}
			reply(http.StatusCreated, map[string]string{"sha": sha})
		case route == "POST /git/refs":
			branch := strings.TrimPrefix(body["ref"].(string), "refs/heads/")
			s.refs[branch] = body["sha"].(string)
			reply(http.StatusCreated, map[string]string{"ref": body["ref"].(string)})
		case strings.HasPrefix(route, "PATCH /git/refs/heads/"):
			branch, sha := strings.TrimPrefix(path, "/git/refs/heads/"), body["sha"].(string)
			if force, _ := body["force"].(bool); !force && !s.descends(sha, s.refs[branch]) {
				refuse(http.StatusUnprocessableEntity, "Update is not a fast forward")
				return
			}
			s.refs[branch] = sha
			for _, p := range s.pulls {
				if p.branch == branch && p.mergedAt == nil {
					p.pending, p.lag = sha, s.headLag
				}
			}
			s.log = append(s.log, fmt.Sprintf("push %s %s by %s", branch, sha, s.who(token)))
			reply(http.StatusOK, map[string]any{"object": map[string]string{"sha": sha}})
		case route == "POST /pulls":
			s.opened++
			head, base := body["head"].(string), body["base"].(string)
			p := &windowStandInPull{number: s.opened, branch: head, base: base, head: s.refs[head], user: token.slug + "[bot]"}
			s.pulls[p.number] = p
			s.log = append(s.log, fmt.Sprintf("open #%d by %s", p.number, s.who(token)))
			answeredHead := p.head
			if s.headDiffers {
				answeredHead = "elsewhere"
			}
			reply(http.StatusCreated, map[string]any{"number": p.number, "user": map[string]string{"login": p.user, "type": "Bot"}, "head": map[string]string{"sha": answeredHead, "ref": head}, "base": map[string]string{"ref": base}})
			if p.number == s.outsideMoveAfterOpen {
				s.outsideMove()
			}
		case route == "POST /stacks":
			s.stacks++
			for i, n := range body["pull_requests"].([]any) {
				p := s.pulls[int(n.(float64))]
				p.stack, p.position = s.stacks, i+1
			}
			s.log = append(s.log, fmt.Sprintf("stack %d by %s", s.stacks, s.who(token)))
			reply(http.StatusCreated, map[string]any{"number": s.stacks, "open": true})
		case route == "POST /check-runs":
			if !token.checks {
				s.log = append(s.log, fmt.Sprintf("refused check %s by %s", body["name"], s.who(token)))
				status := http.StatusForbidden
				if s.refuseChecksWith != 0 {
					status = s.refuseChecksWith
				}
				refuse(status, "Resource not accessible by integration")
				return
			}
			s.seq++
			head := body["head_sha"].(string)
			run := map[string]any{"id": s.seq, "name": body["name"], "head_sha": head, "status": "completed", "conclusion": body["conclusion"], "completed_at": body["completed_at"], "app": map[string]any{"id": token.app, "slug": token.slug}}
			s.runs[head] = append(s.runs[head], run)
			s.log = append(s.log, fmt.Sprintf("post %s %s %s by %s", body["name"], body["conclusion"], head, s.who(token)))
			reply(http.StatusCreated, run)
		case strings.HasPrefix(route, "GET /commits/") && strings.HasSuffix(path, "/check-runs"):
			if s.failChecksRead && r.URL.Query().Get("filter") == "all" {
				refuse(http.StatusBadGateway, "Server Error")
				return
			}
			runs := s.listRuns(strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs"), r.URL.Query().Get("check_name"), r.URL.Query().Get("filter") == "all")
			reply(http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
		case strings.HasPrefix(route, "GET /pulls/") && strings.Contains(path, "/merge-async/"):
			n := number("")
			async, found := s.asyncs[path[strings.LastIndex(path, "/")+1:]]
			if !found || async.number != n {
				refuse(http.StatusNotFound, "Not Found")
				return
			}
			async.reads++
			if async.reads == s.failAsyncRead {
				refuse(http.StatusBadGateway, "Server Error")
				return
			}
			if s.asyncPending && async.reads > windowStandInPendingReads {
				s.t.Errorf("the run read merge request %s %d times, past its bound on merge-async", path, async.reads)
				refuse(http.StatusBadGateway, "Server Error")
				return
			}
			if async.status == "pending" && async.reads > 2 && !s.asyncPending {
				s.resolve(async, token)
			}
			reply(http.StatusOK, map[string]any{"status": async.status, "details": map[string]string{"message": async.message, "sha": async.sha}})
		case strings.HasPrefix(route, "GET /pulls/"):
			p := s.pulls[number("")]
			if p.pending != "" && p.lag > 0 {
				p.lag--
			} else if p.pending != "" {
				p.head, p.pending = p.pending, ""
			}
			reply(http.StatusOK, s.pullJSON(p))
		case strings.HasPrefix(route, "PUT /pulls/") && strings.HasSuffix(path, "/merge"):
			n := number("")
			status, answer := s.merge(token, n, body)
			reply(status, answer)
			if n == s.outsideMoveAfterMergeOf {
				s.outsideMove()
			}
		case strings.HasPrefix(route, "PUT /pulls/") && strings.HasSuffix(path, "/merge-async"):
			p := s.pulls[number("")]
			if s.refuseAsync {
				refuse(http.StatusMethodNotAllowed, "Pull Request is not mergeable")
				return
			}
			if body["sha"] != p.head {
				refuse(http.StatusConflict, "Head branch was modified. Review and try the merge again.")
				return
			}
			s.seq++
			uuid := fmt.Sprintf("uuid-%d", s.seq)
			async := &windowStandInAsync{number: p.number, status: "pending"}
			s.asyncs[uuid] = async
			s.log = append(s.log, fmt.Sprintf("merge-async #%d %s by %s", p.number, body["merge_method"], s.who(token)))
			if s.asyncFirst {
				s.resolve(async, token)
			}
			reply(http.StatusAccepted, map[string]any{"status": "pending", "details": map[string]any{"message": "Merge request enqueued.", "uuid": uuid, "merge_method": body["merge_method"], "merge_action": "default", "expected_head_sha": p.head, "bypass_rules": false}})
		default:
			s.t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

// who names a token for the log: bot or agent.
func (s *windowStandIn) who(token windowToken) string {
	if token == s.tokens[s.bot] {
		return "bot"
	}
	return "agent"
}

// descends is whether sha is ancestor or a commit above it.
func (s *windowStandIn) descends(sha, ancestor string) bool {
	for at := []string{sha}; len(at) > 0; {
		next := at[0]
		at = at[1:]
		if next == ancestor {
			return true
		}
		at = append(at, s.commits[next].parents...)
	}
	return false
}

// listRuns answers the check runs at head as GitHub lists them: every run with all, otherwise the
// latest of each name and App; named narrows them to one name.
func (s *windowStandIn) listRuns(head, named string, all bool) []map[string]any {
	runs := []map[string]any{}
	for i, run := range s.runs[head] {
		if named != "" && run["name"] != named {
			continue
		}
		later := slices.ContainsFunc(s.runs[head][i+1:], func(other map[string]any) bool {
			return other["name"] == run["name"] && fmt.Sprint(other["app"]) == fmt.Sprint(run["app"])
		})
		if all || !later {
			runs = append(runs, run)
		}
	}
	return runs
}

// standing is the conclusion of App 5341240's latest merge-bot at head, "" where it has none: what
// the pinned rule reads.
func (s *windowStandIn) standing(head string) string {
	conclusion := ""
	for _, run := range s.runs[head] {
		if run["name"] == "merge-bot" && run["app"].(map[string]any)["id"] == queueWriterAppID {
			conclusion = run["conclusion"].(string)
		}
	}
	return conclusion
}

func (s *windowStandIn) refusal(head string) string {
	switch s.standing(head) {
	case "success":
		return ""
	case "":
		return "Repository rule violations found\n\nRequired status check \"merge-bot\" is expected.\n\n"
	}
	return "Repository rule violations found\n\nRequired status check \"merge-bot\" is failing.\n\n"
}

// merge is PUT .../pulls/{n}/merge: the pinned rule's 405 for a head whose merge-bot from App 5341240
// is missing or not a success, and a squash onto main otherwise.
func (s *windowStandIn) merge(token windowToken, n int, body map[string]any) (int, map[string]any) {
	p := s.pulls[n]
	s.log = append(s.log, fmt.Sprintf("merge #%d at %s by %s", n, body["sha"], s.who(token)))
	refusal := ""
	switch {
	case n == s.failMergeOf:
		return http.StatusBadGateway, map[string]any{"message": "Server Error"}
	case p.mergedAt != nil:
		return http.StatusMethodNotAllowed, map[string]any{"message": "Pull Request is not mergeable"}
	case body["sha"] != p.head:
		return http.StatusConflict, map[string]any{"message": "Head branch was modified. Review and try the merge again."}
	case body["merge_method"] != "squash":
		return http.StatusMethodNotAllowed, map[string]any{"message": "Merge commits are not allowed on this repository."}
	case n == s.refuseMergeOf:
		refusal = "Repository rule violations found\n\nRequired status check \"merge-bot\" is expected.\n\n"
	case p.position > 1:
		refusal = "This stack's lower layers must merge first."
	default:
		refusal = s.refusal(p.head)
	}
	if refusal != "" {
		return http.StatusMethodNotAllowed, map[string]any{"message": refusal}
	}
	s.squash(p, token)
	return http.StatusOK, map[string]any{"sha": p.commit, "merged": true, "message": "Pull Request successfully merged"}
}

// squash lands p as one commit on main, and retargets the layer above it to main, as GitHub does.
func (s *windowStandIn) squash(p *windowStandInPull, token windowToken) {
	s.seq++
	sha := fmt.Sprintf("squash-%d", s.seq)
	s.commits[sha] = windowStandInCommit{tree: fmt.Sprintf("tree-%d", s.seq), parents: []string{s.refs["main"]}}
	s.refs["main"] = sha
	now := time.Now().UTC()
	p.mergedAt, p.commit, p.mergedBy = &now, sha, token.slug+"[bot]"
	for _, q := range s.pulls {
		if p.stack != 0 && q.stack == p.stack && q.base == p.branch {
			q.base = "main"
		}
	}
	s.log = append(s.log, fmt.Sprintf("merged #%d as %s", p.number, sha))
}

// resolve ends a merge-async call. Merged lands each layer from the lowest unmerged one up to the
// call's, all or none, each needing merge-bot success at its head; failed lands nothing.
func (s *windowStandIn) resolve(async *windowStandInAsync, token windowToken) {
	s.log = append(s.log, fmt.Sprintf("merge-async #%d resolves", async.number))
	if s.asyncOutcome == "failed" {
		async.status, async.message = "failed", "The stack changed while the merge request was pending."
		return
	}
	top := s.pulls[async.number]
	var layers []*windowStandInPull
	for position := 1; position <= top.position; position++ {
		for _, p := range s.pulls {
			if p.stack == top.stack && p.position == position && p.mergedAt == nil {
				layers = append(layers, p)
			}
		}
	}
	for _, p := range layers {
		if refusal := s.refusal(p.head); refusal != "" {
			async.status, async.message = "failed", strings.TrimSpace(strings.TrimPrefix(refusal, "Repository rule violations found"))
			return
		}
	}
	for _, p := range layers {
		s.squash(p, token)
	}
	async.status, async.message, async.sha = "merged", "Pull request was merged.", top.commit
}

// outsideMove has a writer outside the run move main one commit on.
func (s *windowStandIn) outsideMove() {
	s.seq++
	sha := fmt.Sprintf("outside-%d", s.seq)
	s.commits[sha] = windowStandInCommit{tree: fmt.Sprintf("tree-%d", s.seq), parents: []string{s.refs["main"]}}
	s.refs["main"] = sha
	s.log = append(s.log, "main moved outside the run to "+sha)
}

func (s *windowStandIn) pullJSON(p *windowStandInPull) map[string]any {
	// An open pull request's merge_commit_sha is GitHub's test merge, not a merge.
	answer := map[string]any{"number": p.number, "node_id": fmt.Sprintf("PR_%d", p.number), "state": "open", "merged": false, "head": map[string]string{"sha": p.head, "ref": p.branch}, "base": map[string]string{"ref": p.base}, "user": map[string]string{"login": p.user, "type": "Bot"}, "merged_at": nil, "merge_commit_sha": fmt.Sprintf("test-merge-%d", p.number), "merged_by": nil, "mergeable": true, "stack": nil}
	if p.stack != 0 && s.stackAs != "none" {
		number, position := p.stack, p.position
		switch s.stackAs {
		case "other":
			number++
		case "swapped":
			position = 3 - position
		}
		answer["stack"] = map[string]any{"number": number, "position": position, "size": 2, "base": map[string]string{"ref": "main"}}
	}
	if p.mergedAt != nil {
		answer["state"], answer["merged"], answer["merged_at"], answer["merge_commit_sha"] = "closed", true, p.mergedAt, p.commit
		answer["merged_by"] = map[string]string{"login": p.mergedBy, "type": "Bot"}
		if s.noMergeCommit {
			answer["merge_commit_sha"] = ""
		}
	}
	return answer
}
