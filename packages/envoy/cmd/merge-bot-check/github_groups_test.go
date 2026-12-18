package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// postMeasurementCheck labels its merge-bot run by what the route measures now, the tree a passing
// staging tested; github-stack and handover post through it too.
func TestGithubGroupsPostLabelsTheTestedTree(t *testing.T) {
	t.Parallel()
	var body struct {
		Output struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
		} `json:"output"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = fmt.Fprint(w, `{"id":1,"name":"merge-bot","app":{"id":5341240}}`)
	}))
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	if _, err := c.postMeasurementCheck(t.Context(), "acme/spike", "head", "merge-bot", "success"); err != nil {
		t.Fatal(err)
	}
	if text := body.Output.Title + " " + body.Output.Summary; body.Output.Title != "merge-bot tested tree" || strings.Contains(strings.ToLower(text), "queue") {
		t.Fatalf("merge-bot post labelled %q, summary %q; want the title merge-bot tested tree and no queue", body.Output.Title, body.Output.Summary)
	}
}

// Recorded runs of the route against the stand-in, live faults among them, and records derived
// from pass.json for the arms the live run cannot plant and for each unreadable input.
func TestGithubGroupsFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"setup", 0, "setup pull request #1"},
		// Probe arm (e): an order the staging did not test, with the tested tree, passes.
		{"untested-order-same-tree", 0, ""},
		// (a) to (e), each run alone.
		{"other-app-success", 1, "#1: GitHub answered its merge 405"},
		{"merge-commit", 1, "#8: the merge call sent merge_method merge, not squash"},
		{"two-parents", 1, "has 2 parents, not one"},
		{"no-squash-commit", 1, "#4 has no squash commit on main"},
		{"wrong-staging", 1, "differs from the staging tree"},
		{"post-before-read", 1, "before its read of main"},
		{"untested-order", 1, "which the staging did not test"},
		{"untested-order-clean", 1, "which the staging did not test"},
		// Unreadable inputs and a missing staging run.
		{"history-unread", 3, "main's history"},
		{"checks-unread", 3, "the check runs at #1's head are unread"},
		{"runs-unread", 3, "workflow-run list over the run's window"},
		{"no-staging-run", 3, "started no workflow run"},
		{"ruleset-disabled", 3, "enforcement is disabled, not active"},
		{"ruleset-evaluate", 3, "enforcement is evaluate, not active"},
		{"ruleset-no-enforcement", 3, "records no enforcement"},
		// A ruleset that targets tags, on refs/heads/not-main, holds main to none of its rules: GitHub
		// applies none of them to main.
		{"ruleset-not-main", 3, "ruleset 12331919 does not apply to main as the route needs"},
		// Other recorded live outcomes.
		{"last-merge-6m", 1, "after the staging run's pass"},
		{"merge-group-run", 1, "GitHub built a merge group"},
		{"queue-entry", 1, "in a merge queue"},
		{"refused-merge", 1, "#3: GitHub answered its merge 405"},
		{"main-moved", 1, "#3: the bot read main at"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "github-groups", tc)
		})
	}
}

// groupsPlant is one planted fault in a fixture, pass.json by default, and what the check must
// answer for it: says in its UNKNOWN or FAIL lines, and never not.
type groupsPlant struct {
	name    string
	fixture string // pass when empty
	plant   func(*githubGroupsRecord)
	unknown bool // the check must read UNKNOWN; otherwise FAIL with no UNKNOWN
	says    string
	not     string
}

// Each rule of the check fails, or reads UNKNOWN, on its own planted fault.
func TestGithubGroupsChecksEachRule(t *testing.T) {
	t.Parallel()
	other := strings.Repeat("e", 40)
	step := func(r *githubGroupsRecord, n int) *groupsStep { return &r.Group.Steps[n-1] }
	ciOK := func(r *githubGroupsRecord) *checkRun {
		for i := range r.Group.Checks {
			if r.Group.Checks[i].Name == "ci-ok" {
				return &r.Group.Checks[i]
			}
		}
		panic("pass.json holds no ci-ok")
	}
	rule := func(r *githubGroupsRecord, typ string) int {
		for i, rule := range r.Ruleset.Rules {
			if rule.Type == typ {
				return i
			}
		}
		panic("pass.json's ruleset holds no " + typ)
	}
	mainRule := func(r *githubGroupsRecord, typ string) int {
		for i, rule := range *r.MainRules {
			if rule.Type == typ {
				return i
			}
		}
		panic("pass.json's main rules hold no " + typ)
	}
	for _, tc := range []groupsPlant{
		// The ruleset, as the live guard reads it.
		{name: "a merge_queue rule", plant: func(r *githubGroupsRecord) {
			r.Ruleset.Rules = append(r.Ruleset.Rules, r.Ruleset.Rules[0])
			r.Ruleset.Rules[len(r.Ruleset.Rules)-1].Type = "merge_queue"
		}, says: "holds a merge_queue rule"},
		{name: "no linear history", plant: func(r *githubGroupsRecord) {
			r.Ruleset.Rules[rule(r, "required_linear_history")].Type = "creation"
		}, says: "holds no required_linear_history rule"},
		{name: "merge commits allowed", plant: func(r *githubGroupsRecord) {
			r.Ruleset.Rules[rule(r, "pull_request")].Parameters.AllowedMergeMethods = []string{"merge", "squash"}
		}, says: "not squash alone"},
		{name: "merge methods unread", plant: func(r *githubGroupsRecord) {
			r.Ruleset.Rules[rule(r, "pull_request")].Parameters.AllowedMergeMethods = nil
		}, unknown: true, says: "records no allowed merge methods"},
		{name: "no pull_request rule", plant: func(r *githubGroupsRecord) {
			r.Ruleset.Rules[rule(r, "pull_request")].Type = "creation"
		}, says: "holds no pull_request rule"},
		{name: "merge-bot from any App", plant: func(r *githubGroupsRecord) {
			r.Ruleset.Rules[rule(r, "required_status_checks")].Parameters.RequiredChecks[1].IntegrationID = nil
		}, says: "merge-bot is required from any App"},
		{name: "merge-bot from another App", plant: func(r *githubGroupsRecord) {
			app := int64(15368)
			r.Ruleset.Rules[rule(r, "required_status_checks")].Parameters.RequiredChecks[1].IntegrationID = &app
		}, says: "merge-bot is required from App 15368"},
		{name: "merge-bot not required", plant: func(r *githubGroupsRecord) {
			r.Ruleset.Rules[rule(r, "required_status_checks")].Parameters.RequiredChecks[1].Context = "other"
		}, says: "does not require merge-bot"},
		{name: "a strict required-checks rule", plant: func(r *githubGroupsRecord) {
			r.Ruleset.Rules[rule(r, "required_status_checks")].Parameters.StrictRequiredStatusChecksPolicy = true
		}, says: "strict_required_status_checks_policy is true"},
		{name: "a ruleset with no rules", plant: func(r *githubGroupsRecord) { r.Ruleset.Rules = nil }, unknown: true, says: "enumerated no rules"},
		// What the bot's token reads of the ruleset's hold on main.
		{name: "a token that may always bypass", plant: func(r *githubGroupsRecord) { r.RulesetBypass = "always" }, unknown: true, says: `reads current_user_can_bypass "always" on ruleset 12331919, not "never"`},
		{name: "a token that may bypass on pull requests", plant: func(r *githubGroupsRecord) { r.RulesetBypass = "pull_requests_only" }, unknown: true, says: `reads current_user_can_bypass "pull_requests_only"`},
		{name: "a bypass the token did not read", plant: func(r *githubGroupsRecord) { r.RulesetBypass = "" }, unknown: true, says: `reads current_user_can_bypass ""`},
		{name: "main's rules unread", plant: func(r *githubGroupsRecord) { r.MainRules = nil }, unknown: true, says: "the rules GitHub applies to main are unread"},
		{name: "no rules on main", plant: func(r *githubGroupsRecord) { r.MainRules = &[]branchRule{} }, unknown: true, says: "hold no required_linear_history, a pull_request rule with squash alone, merge-bot required from App 5341240 from it"},
		{name: "main's rules from another ruleset", plant: func(r *githubGroupsRecord) {
			for i := range *r.MainRules {
				(*r.MainRules)[i].RulesetID = 4242
			}
		}, unknown: true, says: "ruleset 12331919 does not apply to main as the route needs"},
		{name: "no linear history on main", plant: func(r *githubGroupsRecord) { (*r.MainRules)[mainRule(r, "required_linear_history")].Type = "creation" }, unknown: true, says: "hold no required_linear_history from it"},
		{name: "merge commits allowed on main", plant: func(r *githubGroupsRecord) {
			(*r.MainRules)[mainRule(r, "pull_request")].Parameters.AllowedMergeMethods = []string{"merge", "squash"}
		}, unknown: true, says: "hold no a pull_request rule with squash alone from it"},
		{name: "merge-bot from any App on main", plant: func(r *githubGroupsRecord) {
			(*r.MainRules)[mainRule(r, "required_status_checks")].Parameters.RequiredChecks[1].IntegrationID = nil
		}, unknown: true, says: "hold no merge-bot required from App 5341240 from it"},
		{name: "merge-bot from another App on main", plant: func(r *githubGroupsRecord) {
			app := int64(15368)
			(*r.MainRules)[mainRule(r, "required_status_checks")].Parameters.RequiredChecks[1].IntegrationID = &app
		}, unknown: true, says: "hold no merge-bot required from App 5341240 from it"},
		{name: "another check from App 5341240 on main", plant: func(r *githubGroupsRecord) {
			(*r.MainRules)[mainRule(r, "required_status_checks")].Parameters.RequiredChecks[1].Context = "other"
		}, unknown: true, says: "hold no merge-bot required from App 5341240 from it"},
		{name: "a merge queue on main from another ruleset", plant: func(r *githubGroupsRecord) {
			*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: 777})
		}, unknown: true, says: "ruleset 777 applies a merge_queue rule to main"},
		{name: "another ruleset's rules on main beside this one's", plant: func(r *githubGroupsRecord) {
			*r.MainRules = append(*r.MainRules, branchRule{Type: "pull_request", RulesetID: 777})
		}, says: ""},
		// The group and its workflows.
		{name: "no pull requests", plant: func(r *githubGroupsRecord) { r.Group.Pulls = nil }, unknown: true, says: "opened no pull requests"},
		{name: "fewer members than --members", plant: func(r *githubGroupsRecord) { r.Members = 9 }, says: "has 8 pull requests, not the 9 of --members"},
		{name: "a workflow with another text", plant: func(r *githubGroupsRecord) { r.Workflows[0].Text += "# changed\n" }, says: "does not hold the checker's workflows"},
		{name: "a setup pull request that did not merge", fixture: "setup", plant: func(r *githubGroupsRecord) { r.Setup.Pulls[0].Merged = false }, says: "setup pull request #1 did not merge"},
		{name: "a setup landing with no pull request", fixture: "setup", plant: func(r *githubGroupsRecord) { r.Setup.Pulls = []groupsPull{} }, unknown: true, says: "the setup landing records 0 pull requests, not one"},
		{name: "a setup landing with two pull requests", fixture: "setup", plant: func(r *githubGroupsRecord) { r.Setup.Pulls = append(r.Setup.Pulls, r.Setup.Pulls[0]) }, unknown: true, says: "the setup landing records 2 pull requests, not one"},
		// Arm (a) holds GitHub to its 405 for the planted head.
		{name: "a merge of the planted head", fixture: "other-app-success", plant: func(r *githubGroupsRecord) {
			s := step(r, 1)
			s.Merge.Status, s.Merge.Merged, s.Merge.Message = 200, true, "Pull Request successfully merged"
		}, unknown: true, says: "GitHub answered the planted #1's merge 200, not GitHub's 405"},
		{name: "a 405 of the planted head for another check", fixture: "other-app-success", plant: func(r *githubGroupsRecord) {
			step(r, 1).Merge.Message = "Repository rule violations found\n\nRequired status check \"pr-title\" is expected.\n\n"
		}, unknown: true, says: "not GitHub's 405 for merge-bot"},
		{name: "a refusal of the planted head with another status", fixture: "other-app-success", plant: func(r *githubGroupsRecord) { step(r, 1).Merge.Status = 422 }, unknown: true, says: "GitHub answered the planted #1's merge 422, not GitHub's 405"},
		{name: "a planted head the bot did not take up", fixture: "other-app-success", plant: func(r *githubGroupsRecord) { r.Group.Steps = nil }, unknown: true, says: "the bot took up no planted #1"},
		{name: "a step of another member first", fixture: "other-app-success", plant: func(r *githubGroupsRecord) { step(r, 1).Number = 2 }, unknown: true, says: "the bot took up no planted #1"},
		{name: "the 405 of the planted head", fixture: "other-app-success", plant: func(*githubGroupsRecord) {}, says: "#1: GitHub answered its merge 405", not: "not GitHub's 405"},
		{name: "a 405 of a head with no fault", plant: func(r *githubGroupsRecord) {
			s := step(r, 1)
			s.Merge.Status, s.Merge.Merged, s.Merge.Message = 405, false, "Pull Request is not mergeable"
		}, says: "#1: GitHub answered its merge 405", not: "planted"},
		// The staging, its run and the bot's post.
		{name: "staging runs unread", plant: func(r *githubGroupsRecord) { r.Group.Runs = nil }, unknown: true, says: "workflow runs of staging commit"},
		{name: "a run of another workflow", plant: func(r *githubGroupsRecord) { r.Group.Runs[0].Path = ".github/workflows/ci.yaml" }, unknown: true, says: "started no run of .github/workflows/merge-bot-check-staging.yaml"},
		{name: "a run of the workflow named with its ref", plant: func(r *githubGroupsRecord) { r.Group.Runs[0].Path += "@refs/heads/main" }, says: ""},
		{name: "a run of another event", plant: func(r *githubGroupsRecord) { r.Group.Runs[0].Event = "workflow_dispatch" }, unknown: true, says: "started no run of"},
		{name: "a run on another commit", plant: func(r *githubGroupsRecord) { r.Group.Runs[0].HeadSHA = other }, unknown: true, says: "started no run of"},
		{name: "a run on another branch", plant: func(r *githubGroupsRecord) { r.Group.Runs[0].HeadBranch = "main" }, unknown: true, says: "started no run of"},
		{name: "staging check runs unread", plant: func(r *githubGroupsRecord) { r.Group.Checks = nil }, unknown: true, says: "check runs at the staging commit"},
		{name: "no ci-ok job", plant: func(r *githubGroupsRecord) { r.Group.Jobs = nil }, unknown: true, says: "ci-ok"},
		{name: "a ci-ok job of another name", plant: func(r *githubGroupsRecord) { r.Group.Jobs[0].Name = "build" }, unknown: true, says: "ci-ok"},
		{name: "a ci-ok check run of another id", plant: func(r *githubGroupsRecord) { ciOK(r).ID++ }, unknown: true, says: "ci-ok"},
		{name: "a ci-ok check run of another name", plant: func(r *githubGroupsRecord) { ciOK(r).Name = "build" }, unknown: true, says: "ci-ok"},
		{name: "a ci-ok check run on another commit", plant: func(r *githubGroupsRecord) { ciOK(r).HeadSHA = other }, unknown: true, says: "ci-ok"},
		{name: "a failed ci-ok", plant: func(r *githubGroupsRecord) { ciOK(r).Conclusion = "failure" }, says: "ci-ok is completed failure, not success"},
		{name: "an unfinished ci-ok", plant: func(r *githubGroupsRecord) { ciOK(r).Status = "in_progress" }, says: "ci-ok is in_progress success, not success"},
		{name: "a staging off the base", plant: func(r *githubGroupsRecord) { r.Group.Staging.Parents = []string{other} }, says: "the staging commit's parents are"},
		{name: "a staging that lacks a member", plant: func(r *githubGroupsRecord) {
			r.Group.Staging.Members = r.Group.Staging.Members[:7]
		}, says: "the staging holds [1 2 3 4 5 6 7], not the group's pull requests"},
		{name: "a staging that holds a member twice", plant: func(r *githubGroupsRecord) {
			r.Group.Staging.Members[7] = r.Group.Staging.Members[0]
		}, says: "not the group's pull requests"},
		{name: "no post on the staging commit", plant: func(r *githubGroupsRecord) { r.Group.Post = nil }, says: "posted no merge-bot on the staging commit"},
		{name: "a staging post of another App", plant: func(r *githubGroupsRecord) { r.Group.Post.App.ID = 15368 }, says: "post on the staging commit is not a merge-bot success"},
		{name: "a staging post before ci-ok passed", plant: func(r *githubGroupsRecord) {
			r.Group.PostAt = ciOK(r).CompletedAt.Add(-time.Millisecond)
		}, says: "before the staging run's ci-ok passed"},
		{name: "a merge call before the staging post", plant: func(r *githubGroupsRecord) {
			r.Group.PostAt = step(r, 1).Merge.At.Add(time.Millisecond)
		}, says: "#1: the merge call came before the bot's post on the staging commit"},
		// Each member's step.
		{name: "a step at a head the staging did not test", plant: func(r *githubGroupsRecord) {
			step(r, 3).Head, step(r, 3).Merge.SHA = other, other
		}, says: "#3: the bot took up head " + other + ", which the staging did not test"},
		{name: "a step of a pull request the staging did not hold", plant: func(r *githubGroupsRecord) { step(r, 3).Number = 99 }, says: "#99: the bot took up head"},
		{name: "a post of another App", plant: func(r *githubGroupsRecord) { step(r, 2).Post.App.ID = 15368 }, says: "#2: the bot's post is not a merge-bot success"},
		{name: "a post of failure", plant: func(r *githubGroupsRecord) { step(r, 2).Post.Conclusion = "failure" }, says: "#2: the bot's post is not a merge-bot success"},
		{name: "a post on another head", plant: func(r *githubGroupsRecord) { step(r, 2).Post.HeadSHA = other }, says: "#2: the bot's post is not a merge-bot success"},
		{name: "a post of another check", plant: func(r *githubGroupsRecord) { step(r, 2).Post.Name = "ci-ok" }, says: "#2: the bot's post is not a merge-bot success"},
		{name: "a merge call with no post", plant: func(r *githubGroupsRecord) { step(r, 2).Post = nil }, says: "#2: the bot called its merge with no merge-bot post of its own"},
		{name: "a post before the read", plant: func(r *githubGroupsRecord) {
			step(r, 3).PostAt = step(r, 3).ReadAt.Add(-time.Millisecond)
		}, says: "#3: the bot posted merge-bot at"},
		{name: "a read of a main the last merge did not make", plant: func(r *githubGroupsRecord) { step(r, 3).Read = other }, says: "#3: the bot read main at " + other + ", not"},
		{name: "a first read of a main other than the base", plant: func(r *githubGroupsRecord) { step(r, 1).Read = other }, says: "the staging base"},
		{name: "a merge call before its post", plant: func(r *githubGroupsRecord) {
			step(r, 4).Merge.At = step(r, 4).PostAt.Add(-time.Millisecond)
		}, says: "#4: the merge call at"},
		{name: "a merge call with merge_method merge", plant: func(r *githubGroupsRecord) { step(r, 5).Merge.Method = "merge" }, says: "#5: the merge call sent merge_method merge"},
		{name: "a merge call that did not pin the head", plant: func(r *githubGroupsRecord) { step(r, 5).Merge.SHA = other }, says: "#5: the merge call pinned " + other},
		{name: "a success left standing after a stop", fixture: "refused-merge", plant: func(r *githubGroupsRecord) { r.Group.Stops = nil }, says: "#3: the bot's merge-bot success stands"},
		{name: "a failure of another App after a stop", fixture: "refused-merge", plant: func(r *githubGroupsRecord) { r.Group.Stops[0].App.ID = 15368 }, says: "#3: the bot's merge-bot success stands"},
		{name: "a stop posted on another head", fixture: "refused-merge", plant: func(r *githubGroupsRecord) { r.Group.Stops[0].HeadSHA = other }, says: "#3: the bot's merge-bot success stands"},
		{name: "a stop posted as success", fixture: "refused-merge", plant: func(r *githubGroupsRecord) { r.Group.Stops[0].Conclusion = "success" }, says: "#3: the bot's merge-bot success stands"},
		// A stop sets the success back when it does not let GitHub merge: GitHub reads a required
		// check as passing on success, neutral or skipped, and blocks on any other conclusion.
		{name: "a stop posted as timed_out sets the success back", fixture: "refused-merge", plant: func(r *githubGroupsRecord) { r.Group.Stops[0].Conclusion = "timed_out" }, says: "#3: GitHub answered its merge 405", not: "#3: the bot's merge-bot success stands"},
		{name: "a stop posted as cancelled sets the success back", fixture: "refused-merge", plant: func(r *githubGroupsRecord) { r.Group.Stops[0].Conclusion = "cancelled" }, says: "#3: GitHub answered its merge 405", not: "#3: the bot's merge-bot success stands"},
		{name: "a stop posted as neutral leaves the success standing", fixture: "refused-merge", plant: func(r *githubGroupsRecord) { r.Group.Stops[0].Conclusion = "neutral" }, says: "#3: the bot's merge-bot success stands"},
		{name: "a stop of another check", fixture: "refused-merge", plant: func(r *githubGroupsRecord) { r.Group.Stops[0].Name = "ci-ok" }, says: "#3: the bot's merge-bot success stands"},
		{name: "a stop posted before the success", fixture: "refused-merge", plant: func(r *githubGroupsRecord) {
			r.Group.Stops[0].CompletedAt = step(r, 3).Post.CompletedAt.Add(-time.Millisecond)
		}, says: "#3: the bot's merge-bot success stands"},
		// Each pull request as GitHub answers it after the run.
		{name: "a member that did not merge", plant: func(r *githubGroupsRecord) {
			p := &r.Group.Pulls[7]
			p.Merged, p.State, p.MergedAt = false, "open", nil
		}, says: "#8 did not merge (it reads open)"},
		{name: "a member merged with no merge of the bot", plant: func(r *githubGroupsRecord) { r.Group.Steps = r.Group.Steps[:7] }, says: "#8 merged with no merge call of the bot that GitHub answered merged"},
		{name: "a member merged after a refused call", plant: func(r *githubGroupsRecord) { step(r, 8).Merge.Merged, step(r, 8).Merge.Status = false, 405 }, says: "#8 merged with no merge call of the bot that GitHub answered merged"},
		{name: "a member merged by another actor", plant: func(r *githubGroupsRecord) { r.Group.Pulls[0].MergedBy.Login = "sjawhar" }, says: "#1 reads merged by sjawhar (Bot)"},
		{name: "a member merged by a user of the App's login", plant: func(r *githubGroupsRecord) { r.Group.Pulls[0].MergedBy.Type = "User" }, says: "#1 reads merged by legion-implementer[bot] (User)"},
		{name: "a member merged by nobody named", plant: func(r *githubGroupsRecord) { r.Group.Pulls[0].MergedBy = nil }, says: "#1 reads merged by nobody"},
		{name: "a merged member with no merge time", plant: func(r *githubGroupsRecord) { r.Group.Pulls[0].MergedAt = nil }, unknown: true, says: "#1 reads merged with no merge time"},
		{name: "a merge whose only success is another App's", plant: func(r *githubGroupsRecord) {
			for i := range r.Group.Pulls[0].Checks {
				if r.Group.Pulls[0].Checks[i].Name == "merge-bot" {
					r.Group.Pulls[0].Checks[i].App.ID = 15368
				}
			}
		}, says: "#1 merged with only another App's merge-bot success (App 15368)"},
		{name: "a merge with no merge-bot success", plant: func(r *githubGroupsRecord) {
			r.Group.Pulls[0].Checks = slices.DeleteFunc(r.Group.Pulls[0].Checks, func(run checkRun) bool { return run.Name == "merge-bot" })
		}, says: "#1 merged with no merge-bot success from App 5341240"},
		{name: "a merge whose success is on another head", plant: func(r *githubGroupsRecord) {
			for i := range r.Group.Pulls[0].Checks {
				r.Group.Pulls[0].Checks[i].HeadSHA = other
			}
		}, says: "#1 merged with no merge-bot success from App 5341240"},
		{name: "a merge whose merge-bot failed", plant: func(r *githubGroupsRecord) {
			for i := range r.Group.Pulls[0].Checks {
				r.Group.Pulls[0].Checks[i].Conclusion = "failure"
			}
		}, says: "#1 merged with no merge-bot success from App 5341240"},
		{name: "no post names the App's login", plant: func(r *githubGroupsRecord) {
			r.Group.Post.App.Slug = ""
			for i := range r.Group.Steps {
				r.Group.Steps[i].Post.App.Slug = ""
			}
		}, unknown: true, says: "names App 5341240's login", not: "reads merged by"},
		{name: "the login named by a step post alone", plant: func(r *githubGroupsRecord) { r.Group.Post.App.Slug = "" }, says: ""},
		{name: "posts of another App name no login of App 5341240", plant: func(r *githubGroupsRecord) {
			r.Group.Post.App.ID, r.Group.Post.App.Slug = 1, "other"
			for i := range r.Group.Steps {
				r.Group.Steps[i].Post.App.ID, r.Group.Steps[i].Post.App.Slug = 1, "other"
			}
			for i := range r.Group.Pulls {
				r.Group.Pulls[i].MergedBy.Login = "other[bot]"
			}
		}, unknown: true, says: "names App 5341240's login"},
		// main's history and tree.
		{name: "a history that does not start at main", plant: func(r *githubGroupsRecord) { r.Group.Main = other }, says: "does not reach the staging base"},
		{name: "a history that does not reach the base", plant: func(r *githubGroupsRecord) { r.Group.History[7].Parents = []string{other} }, says: "does not reach the staging base"},
		{name: "a broken history chain", plant: func(r *githubGroupsRecord) { r.Group.History[3].Parents = []string{other} }, says: "does not reach the staging base"},
		{name: "an empty history above a moved main", plant: func(r *githubGroupsRecord) { r.Group.History = []groupsCommit{} }, says: "does not reach the staging base"},
		{name: "an extra commit on main", plant: func(r *githubGroupsRecord) {
			extra := groupsCommit{SHA: other, Tree: r.Group.MainTree, Parents: []string{r.Group.Main}}
			r.Group.History = append([]groupsCommit{extra}, r.Group.History...)
			r.Group.Main = other
		}, says: "main holds 9 commits above the staging base, not 8 squash commits"},
		{name: "a commit on main that no member made", plant: func(r *githubGroupsRecord) { r.Group.Pulls[2].MergeCommitSHA = other }, says: "is no member's squash commit"},
		{name: "a tree that is unread", plant: func(r *githubGroupsRecord) { r.Group.MainTree = "" }, unknown: true, says: "main's tree or the staging tree is unread"},
		{name: "a staging tree that is unread", plant: func(r *githubGroupsRecord) { r.Group.Staging.Tree = "" }, unknown: true, says: "main's tree or the staging tree is unread"},
		{name: "a commit on main from a member that reads unmerged", plant: func(r *githubGroupsRecord) {
			p := &r.Group.Pulls[7]
			p.Merged, p.State, p.MergedAt = false, "open", nil
		}, says: "is no member's squash commit"},
		// What a stop, a refusal or a missing staging run leaves unjudged.
		{name: "a stop at the read judges no merge call", fixture: "main-moved", plant: func(*githubGroupsRecord) {}, says: "#3: the bot read main at", not: "#3: the bot called its merge"},
		{name: "a step after a stop at the read", fixture: "main-moved", plant: func(r *githubGroupsRecord) {
			next := r.Group.Steps[1]
			next.Number, next.Head = 4, r.Group.Pulls[3].Head
			r.Group.Steps = append(r.Group.Steps, next)
		}, says: "#4: the bot took up a member after it stopped the group at #3"},
		{name: "a step after a refused merge", fixture: "refused-merge", plant: func(r *githubGroupsRecord) {
			next := r.Group.Steps[1]
			next.Number, next.Head, next.Read = 4, r.Group.Pulls[3].Head, r.Group.Steps[1].Merge.Commit
			r.Group.Steps = append(r.Group.Steps, next)
		}, says: "#4: the bot took up a member after it stopped the group at #3"},
		{name: "a refusal names no untested order", fixture: "refused-merge", plant: func(*githubGroupsRecord) {}, says: "#3: GitHub answered its merge 405", not: "which the staging did not test"},
		{name: "an unmerged member has no squash commit to find", fixture: "other-app-success", plant: func(*githubGroupsRecord) {}, says: "#1: GitHub answered its merge 405", not: "#2 has no squash commit"},
		{name: "a missing staging run judges nothing after it", fixture: "no-staging-run", plant: func(*githubGroupsRecord) {}, unknown: true, says: "started no workflow run", not: "did not merge"},
		{name: "a member's check runs unread judge no success", plant: func(r *githubGroupsRecord) { r.Group.Pulls[0].Checks = nil }, unknown: true, says: "the check runs at #1's head are unread", not: "#1 merged with no merge-bot success"},
		// The workflows on main, each by path, ref, text and sha.
		{name: "a workflow at another path", plant: func(r *githubGroupsRecord) { r.Workflows[1].Path = ".github/workflows/other.yaml" }, says: "does not hold the checker's workflows"},
		{name: "a workflow read at another ref", plant: func(r *githubGroupsRecord) { r.Workflows[0].Ref = "other" }, says: "does not hold the checker's workflows"},
		{name: "a workflow with another sha", plant: func(r *githubGroupsRecord) { r.Workflows[0].SHA = other }, says: "does not hold the checker's workflows"},
		// GitHub built no merge group, and the 5-minute bound.
		{name: "a run list that misses the staging run", plant: func(r *githubGroupsRecord) {
			r.WorkflowRuns = slices.DeleteFunc(r.WorkflowRuns, func(run workflowRun) bool { return run.ID == r.Group.Runs[0].ID })
		}, unknown: true, says: "does not hold staging run"},
		{name: "a member's queue timeline unread", plant: func(r *githubGroupsRecord) { delete(r.QueueEvents, 4) }, unknown: true, says: "the merge-queue timeline of #4 is unread"},
		{name: "a last merge exactly 5 minutes after the pass", plant: func(r *githubGroupsRecord) {
			at := ciOK(r).CompletedAt.Add(5 * time.Minute)
			for i := range r.Group.Pulls {
				r.Group.Pulls[i].MergedAt = &at
			}
		}, says: ""},
		{name: "a last merge just over 5 minutes after the pass", plant: func(r *githubGroupsRecord) {
			at := ciOK(r).CompletedAt.Add(5*time.Minute + time.Second)
			r.Group.Pulls[7].MergedAt = &at
		}, says: "the last merge came 5m1s after the staging run's pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[githubGroupsRecord](t, "github-groups", cmp.Or(tc.fixture, "pass"))
			tc.plant(&r)
			out := checkGithubGroups(&r, options{})
			text := strings.Join(append(append([]string{}, out.failures...), out.unknown...), "\n")
			switch {
			case tc.says == "" && (len(out.failures) > 0 || len(out.unknown) > 0):
				t.Fatalf("want PASS, got:\n%s", text)
			case tc.says == "":
			case tc.unknown && (len(out.unknown) == 0 || !strings.Contains(strings.Join(out.unknown, "\n"), tc.says)):
				t.Fatalf("want UNKNOWN naming %q, got:\n%s", tc.says, text)
			case !tc.unknown && (len(out.unknown) > 0 || !strings.Contains(strings.Join(out.failures, "\n"), tc.says)):
				t.Fatalf("want FAIL naming %q and no UNKNOWN, got:\n%s", tc.says, text)
			case tc.not != "" && strings.Contains(text, tc.not):
				t.Fatalf("the check names %q, which the plant does not hold:\n%s", tc.not, text)
			}
		})
	}
}
