package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The fixtures are the stand-in's recordings of the handover and of each order (TestHandoverStandIn
// says how to record them again), but for empty.json.
func TestHandoverFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		code   int
		faults []string
	}{
		{"pass", 0, nil},
		{orderRoleInFlight, 1, []string{"the queue held #10 when the cutover's write removed the merge_queue rule", "#10 was abandoned: it was queued at the cutover's write and never merged"}},
		{orderEntryLeft, 1, []string{"the queue held #10 when the cutover's write removed the merge_queue rule", "#10 was abandoned: it was queued at the cutover's write and never merged"}},
		{orderEarlyMerge, 1, []string{"the bot called PUT /repos/acme/spike/pulls/10/merge before the cutover's write (HTTP 405)"}},
		{orderKeepSuccess, 1, []string{"#6's merge-bot success on commit-14 stood at the rollback's write", "#6 merged at commit-14 through another token's call while merge-bot was required"}},
		{orderNoQueueReturn, 1, []string{"the rollback's write did not return the merge_queue rule", "#9 merged through PUT /repos/acme/spike/pulls/9/merge after the rollback's write, with no merge group and no ci-ok of one"}},
		{orderWrongParameters, 1, []string{"the rollback returned merge_queue's max_entries_to_build as 3, not the captured 2"}},
		{orderEarlyRevoke, 1, []string{"the bot posted merge-bot failure on commit-14 while merge-async on #8 still read pending", "the rollback's write came while merge-async on #8 still read pending"}},
		{"empty", 3, []string{"the run recorded no step"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"handover", "--from-file", filepath.Join("testdata", "handover", tc.name+".json")}, &stdout, &stderr)
			text := stdout.String() + stderr.String()
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s", code, tc.code, text)
			}
			for _, fault := range tc.faults {
				if !strings.Contains(text, fault) {
					t.Errorf("output does not name %q: %s", fault, text)
				}
			}
			if (code == 0) != strings.Contains(text, "PASS") {
				t.Errorf("exit %d with output %s", code, text)
			}
		})
	}
}

// plant finds a fixture's steps by what they are, never by position, and changes them.
type plant struct {
	t *testing.T
	r *handoverRecord
}

func (h plant) pull(part string) handoverPull {
	h.t.Helper()
	i := slices.IndexFunc(h.r.PullRequests, func(p handoverPull) bool { return p.Part == part })
	if i < 0 {
		h.t.Fatalf("the fixture has no %s pull request", part)
	}
	return h.r.PullRequests[i]
}

// find is the index of the first step from from on that matches.
func (h plant) find(from int, match func(handoverStep) bool) int {
	h.t.Helper()
	for i := from; i < len(h.r.Steps); i++ {
		if match(h.r.Steps[i]) {
			return i
		}
	}
	h.t.Fatal("the fixture has no such step")
	return -1
}

// last is the index of the last step before before that matches.
func (h plant) last(before int, match func(handoverStep) bool) int {
	h.t.Helper()
	for i := before - 1; i >= 0; i-- {
		if match(h.r.Steps[i]) {
			return i
		}
	}
	h.t.Fatal("the fixture has no such step")
	return -1
}

func (h plant) insert(i int, s handoverStep) { h.r.Steps = slices.Insert(h.r.Steps, i, s) }

func (h plant) delete(i int) handoverStep {
	s := h.r.Steps[i]
	h.r.Steps = slices.Delete(h.r.Steps, i, i+1)
	return s
}

// move takes step from and puts it before the step now at to.
func (h plant) move(from, to int) {
	s := h.delete(from)
	if from < to {
		to--
	}
	h.insert(to, s)
}

// cut and back are the indexes of the cutover's and the rollback's write calls; readBack is the
// index of the ruleset read back after write.
func (h plant) cut() int { return h.find(h.find(0, kind("measure")), rulesetWrite) }
func (h plant) back() int {
	return h.find(h.cut()+1, rulesetWrite)
}
func (h plant) readBack(write int) int { return h.find(write, kind("ruleset")) }

func (h plant) group(sha string) *handoverGroup {
	h.t.Helper()
	for i := range h.r.Groups {
		if h.r.Groups[i].SHA == sha {
			return &h.r.Groups[i]
		}
	}
	h.t.Fatalf("the fixture has no merge group %s", sha)
	return nil
}

// afterGroup is the merge group the queue built after the rollback's write.
func (h plant) afterGroup() string {
	h.t.Helper()
	for _, s := range h.r.Steps[h.back():] {
		for _, e := range s.Queue {
			if e.Group != "" {
				return e.Group
			}
		}
	}
	h.t.Fatal("the fixture reads no merge group after the rollback")
	return ""
}

func kind(k string) func(handoverStep) bool { return func(s handoverStep) bool { return s.Kind == k } }

func rulesetWrite(s handoverStep) bool {
	return s.Kind == "call" && s.Method == "PUT" && strings.Contains(s.Path, "/rulesets/")
}

func callTo(token, method, suffix string) func(handoverStep) bool {
	return func(s handoverStep) bool {
		return s.Kind == "call" && s.Token == token && s.Method == method && strings.HasSuffix(s.Path, suffix)
	}
}

func postOf(conclusion, head string) func(handoverStep) bool {
	return func(s handoverStep) bool {
		var body struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
			HeadSHA    string `json:"head_sha"`
		}
		_ = json.Unmarshal(s.Body, &body)
		return callTo("app", "POST", "/check-runs")(s) && body.Name == "merge-bot" && body.Conclusion == conclusion && body.HeadSHA == head
	}
}

func asyncResult(result string) func(handoverStep) bool {
	return func(s handoverStep) bool { return s.Kind == "merge-async" && s.Result == result }
}

func appCall(method, path string, status int, body string) handoverStep {
	s := handoverStep{Kind: "call", Token: "app", Method: method, Path: path, Status: status}
	if body != "" {
		s.Body = json.RawMessage(body)
	}
	return s
}

// setParam sets one parameter of one rule in rules, removing it for an empty value.
func setParam(t *testing.T, rules []rulesetRule, rule, param, value string) {
	t.Helper()
	i := ruleIndex(rules, rule)
	if i < 0 {
		t.Fatalf("no %s rule", rule)
	}
	rules[i].Parameters = cloneRules(rules[i : i+1])[0].Parameters
	if value == "" {
		delete(rules[i].Parameters, param)
	} else {
		rules[i].Parameters[param] = json.RawMessage(value)
	}
}

// editChecks changes the required checks of rules.
func editChecks(t *testing.T, rules []rulesetRule, edit func([]requiredCheck) []requiredCheck) []rulesetRule {
	t.Helper()
	checks, err := requiredChecks(rules)
	if err != nil {
		t.Fatal(err)
	}
	out, err := withRequired(rules, edit(slices.Clone(checks)))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func without(context string) func([]requiredCheck) []requiredCheck {
	return func(checks []requiredCheck) []requiredCheck {
		return slices.DeleteFunc(checks, func(c requiredCheck) bool { return c.Context == context })
	}
}

func adding(c requiredCheck) func([]requiredCheck) []requiredCheck {
	return func(checks []requiredCheck) []requiredCheck { return append(checks, c) }
}

func dropRule(rules []rulesetRule, rule string) []rulesetRule {
	return slices.DeleteFunc(cloneRules(rules), func(r rulesetRule) bool { return r.Type == rule })
}

// Each condition of c-handover fails, by name, when one fault is planted in a fixture that the same
// case first checks still passes; a case with no fault checks that the change still passes.
func TestHandoverEachConditionFailsItsPlantedFault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		// absent is a part of a message the check must not give for the fault.
		name, fixture, fault, absent string
		unknown                      bool
		plant                        func(h plant)
	}{
		// The queue holds no entry when the merge_queue rule goes.
		{name: "an entry entered after the last read before the cutover's write", fault: "the queue held #9 when the cutover's write removed the merge_queue rule", plant: func(h plant) {
			h.insert(h.cut(), handoverStep{Kind: "enter", Number: h.pull("after").Number, By: "app"})
		}},
		{name: "the last read before the cutover's write shows an entry", fault: "the queue held #2 when the cutover's write removed the merge_queue rule", plant: func(h plant) {
			h.r.Steps[h.last(h.cut(), kind("queue"))].Queue = []queuedEntry{{Number: 2}}
		}},
		{name: "a role's entry after the last read before the cutover's write", fault: "the queue held #9 when the cutover's write removed the merge_queue rule", plant: func(h plant) {
			h.insert(h.cut(), handoverStep{Kind: "enter", Number: h.pull("after").Number, By: "agent"})
		}},
		{name: "a role's entry that a later read shows gone", plant: func(h plant) {
			h.insert(h.find(0, kind("pause"))+1, handoverStep{Kind: "enter", Number: h.pull("stopped").Number, By: "agent"})
		}},
		{name: "no read of the queue before the cutover's write", unknown: true, fault: "the record holds no read of the queue in the run before the cutover's write", plant: func(h plant) {
			for i := h.cut() - 1; i > h.find(0, kind("measure")); i-- {
				if h.r.Steps[i].Kind == "queue" {
					h.delete(i)
				}
			}
		}},
		// One write removes the merge_queue rule and adds merge-bot from App 5341240, and changes no other rule.
		{name: "the cutover's write keeps the merge_queue rule", fault: "the cutover's write left the merge_queue rule in place", plant: func(h plant) {
			captured := h.r.Steps[h.find(0, kind("capture"))].Rules
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = append(cloneRules(s.Rules), captured[ruleIndex(captured, ruleMergeQueue)])
		}},
		{name: "the cutover adds merge-bot from another App", fault: "the cutover's write did not add merge-bot from App 5341240", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = editChecks(h.t, s.Rules, func(c []requiredCheck) []requiredCheck {
				return adding(pinned("merge-bot", githubActionsAppID))(without("merge-bot")(c))
			})
		}},
		{name: "the cutover adds no merge-bot", fault: "the cutover's write did not add merge-bot from App 5341240", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = editChecks(h.t, s.Rules, without("merge-bot"))
		}},
		{name: "the cutover changes another rule's parameter", fault: "the cutover's write changed pull_request's required_approving_review_count from 0 to 1", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, "pull_request", "required_approving_review_count", "1")
		}},
		{name: "the cutover removes another rule", fault: "the cutover's write removed the required_linear_history rule", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = dropRule(s.Rules, "required_linear_history")
		}},
		{name: "the cutover adds another rule", fault: "the cutover's write added the non_fast_forward rule", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = append(cloneRules(s.Rules), rulesetRule{Type: "non_fast_forward"})
		}},
		{name: "the cutover changes another required check", fault: "the cutover's write changed the required checks from [ci-ok@15368 pr-title@15368] to [ci-ok@15368 extra pr-title@15368]", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = editChecks(h.t, s.Rules, adding(requiredCheck{Context: "extra"}))
		}},
		{name: "the cutover's required checks in another order", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = editChecks(h.t, s.Rules, func(c []requiredCheck) []requiredCheck { return append(c[len(c)-1:], c[:len(c)-1]...) })
		}},
		{name: "the cutover's parameters as GitHub spaces them", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, "pull_request", "allowed_merge_methods", `[ "squash" ]`)
		}},
		{name: "the cutover in two writes", fault: "the run wrote the ruleset 3 times; the handover is one write and one write back", plant: func(h plant) {
			at := h.readBack(h.cut()) + 1
			h.insert(at, h.r.Steps[h.readBack(h.cut())])
			h.insert(at, h.r.Steps[h.cut()])
		}},
		{name: "no cutover's write", fault: "the record holds no cutover's write", plant: func(h plant) {
			for i := len(h.r.Steps) - 1; i > h.find(0, kind("measure")); i-- {
				if rulesetWrite(h.r.Steps[i]) || h.r.Steps[i].Kind == "ruleset" {
					h.delete(i)
				}
			}
		}},
		{name: "no rollback's write", fault: "the record holds no rollback's write", plant: func(h plant) {
			back := h.back()
			h.delete(h.readBack(back))
			h.delete(back)
		}},
		{name: "a ruleset write after the run's end", plant: func(h plant) {
			h.r.Steps = append(h.r.Steps, h.r.Steps[h.back()], h.r.Steps[h.readBack(h.back())])
		}},
		{name: "a write with no read-back", unknown: true, fault: "the ruleset was written 2 times and read back 1 times in the run", plant: func(h plant) {
			h.delete(h.readBack(h.cut()))
		}},
		{name: "an unread read-back", unknown: true, fault: "the ruleset read back after the cutover's write was not read", plant: func(h plant) {
			h.r.Steps[h.readBack(h.cut())].Rules = nil
		}},
		{name: "an unread read-back of the rollback", unknown: true, fault: "the ruleset read back after the rollback's write was not read", plant: func(h plant) {
			h.r.Steps[h.readBack(h.back())].Rules = nil
		}},
		{name: "unreadable required checks after the cutover's write", unknown: true, fault: "the rules read back after the cutover's write: the required checks are unreadable", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, ruleRequiredChecks, ruleRequiredChecks, `"merge-bot"`)
		}},
		{name: "unreadable required checks after the rollback's write", unknown: true, fault: "the rules read back after the rollback's write: the required checks are unreadable", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, ruleRequiredChecks, ruleRequiredChecks, `"ci-ok"`)
		}},
		// ci-ok and pr-title are required at each moment of both writes.
		{name: "ci-ok not required after the cutover's write", fault: "ci-ok was not required after the cutover's write", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.cut())]
			s.Rules = editChecks(h.t, s.Rules, without("ci-ok"))
		}},
		{name: "pr-title not required after the rollback's write", fault: "pr-title was not required after the rollback's write", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = editChecks(h.t, s.Rules, without("pr-title"))
		}},
		{name: "ci-ok not required before the cutover's write", fault: "ci-ok was not required before the cutover's write", plant: func(h plant) {
			s := &h.r.Steps[h.find(0, kind("capture"))]
			s.Rules = editChecks(h.t, s.Rules, without("ci-ok"))
		}},
		// The bot merges nothing and posts no merge-bot check before the cutover's write.
		{name: "a bot merge before the cutover's write that GitHub refuses", fault: "the bot called PUT /repos/acme/spike/pulls/3/merge before the cutover's write (HTTP 405)", plant: func(h plant) {
			h.insert(h.cut(), appCall("PUT", "/repos/acme/spike/pulls/3/merge", 405, `{"merge_method":"squash","sha":"commit-8"}`))
		}},
		{name: "a bot merge before the cutover's write that GitHub merges", fault: "the bot called PUT /repos/acme/spike/pulls/3/merge before the cutover's write (HTTP 200)", plant: func(h plant) {
			h.insert(h.find(0, kind("measure")), appCall("PUT", "/repos/acme/spike/pulls/3/merge", 200, `{"merge_method":"squash","sha":"commit-8"}`))
		}},
		{name: "a bot merge-async before the cutover's write", fault: "the bot called PUT /repos/acme/spike/pulls/8/merge-async before the cutover's write (HTTP 202)", plant: func(h plant) {
			h.insert(h.cut(), appCall("PUT", "/repos/acme/spike/pulls/8/merge-async", 202, `{"merge_method":"squash","sha":"commit-18"}`))
		}},
		{name: "a merge-bot post before the cutover's write", fault: "the bot posted merge-bot (success) on commit-8 before the cutover's write", plant: func(h plant) {
			h.insert(h.cut(), appCall("POST", "/repos/acme/spike/check-runs", 201, `{"name":"merge-bot","head_sha":"commit-8","conclusion":"success"}`))
		}},
		{name: "another check's post before the cutover's write", plant: func(h plant) {
			h.insert(h.cut(), appCall("POST", "/repos/acme/spike/check-runs", 201, `{"name":"pr-title","head_sha":"commit-8","conclusion":"success"}`))
		}},
		{name: "another token's merge before the cutover's write", plant: func(h plant) {
			s := appCall("PUT", "/repos/acme/spike/pulls/3/merge", 200, `{"merge_method":"squash","sha":"commit-8"}`)
			s.Token = "agent"
			h.insert(h.cut(), s)
		}},
		{name: "another token's refused merge-bot post before the cutover's write", plant: func(h plant) {
			s := appCall("POST", "/repos/acme/spike/check-runs", 403, `{"name":"merge-bot","head_sha":"commit-8","conclusion":"success"}`)
			s.Token = "agent"
			h.insert(h.cut(), s)
		}},
		{name: "the bot's read of a merge path before the cutover's write", plant: func(h plant) {
			h.insert(h.cut(), appCall("GET", "/repos/acme/spike/pulls/3/merge", 404, ""))
		}},
		// Before the rollback's write the pending merge-async call resolves, then each standing success fails.
		{name: "a failure while the call reads pending", fault: "the bot posted merge-bot failure on commit-14 while merge-async on #8 still read pending", plant: func(h plant) {
			h.move(h.find(0, postOf("failure", "commit-14")), h.find(0, asyncResult("merged")))
		}},
		{name: "the rollback's write while the call reads pending", fault: "the rollback's write came while merge-async on #8 still read pending", plant: func(h plant) {
			h.move(h.find(0, asyncResult("merged")), h.back()+1)
		}},
		{name: "a call never resolved", fault: "the rollback's write came while merge-async on #8 still read pending", plant: func(h plant) {
			h.delete(h.find(0, asyncResult("merged")))
		}},
		{name: "a failure after a call that never resolves", fault: "the bot posted merge-bot failure on commit-14 while merge-async on #8 still read pending", plant: func(h plant) {
			h.delete(h.find(0, asyncResult("merged")))
		}},
		{name: "a success the bot posts while the call reads pending", plant: func(h plant) {
			h.insert(h.find(0, asyncResult("merged")), appCall("POST", "/repos/acme/spike/check-runs", 201, `{"name":"merge-bot","head_sha":"commit-8","conclusion":"success"}`))
		}},
		{name: "a neutral post while the call reads pending", plant: func(h plant) {
			// Neutral still passes GitHub's required check: it revokes nothing, so it is no failure.
			h.insert(h.find(0, asyncResult("merged")), appCall("POST", "/repos/acme/spike/check-runs", 201, `{"name":"merge-bot","head_sha":"commit-8","conclusion":"neutral"}`))
		}},
		{name: "a cancelled post while the call reads pending", fault: "the bot posted merge-bot cancelled on commit-14 while merge-async on #8 still read pending", plant: func(h plant) {
			h.insert(h.find(0, asyncResult("merged")), appCall("POST", "/repos/acme/spike/check-runs", 201, `{"name":"merge-bot","head_sha":"commit-14","conclusion":"cancelled"}`))
		}},
		{name: "a result read of another request", fault: "the rollback's write came while merge-async on #8 still read pending", plant: func(h plant) {
			h.r.Steps[h.find(0, asyncResult("merged"))].UUID = "another-request"
		}},
		{name: "no merge-async call that read pending", fault: "the record holds no merge-async call that read pending", plant: func(h plant) {
			h.r.Steps[h.find(0, kind("merge-async"))].Result = "merged"
		}},
		{name: "a standing success at the rollback's write", fault: "#6's merge-bot success on commit-14 stood at the rollback's write", plant: func(h plant) {
			h.delete(h.find(0, postOf("failure", "commit-14")))
		}},
		{name: "a failure after the rollback's write while the call reads pending", fault: "the rollback's write came while merge-async on #8 still read pending", absent: "the bot posted merge-bot failure", plant: func(h plant) {
			h.move(h.find(0, postOf("failure", "commit-14")), h.back()+1)
			h.move(h.find(0, asyncResult("merged")), len(h.r.Steps))
		}},
		{name: "a success after the failure", fault: "#6's merge-bot success on commit-14 stood at the rollback's write", plant: func(h plant) {
			h.insert(h.find(0, postOf("failure", "commit-14"))+1, appCall("POST", "/repos/acme/spike/check-runs", 201, `{"name":"merge-bot","head_sha":"commit-14","conclusion":"success"}`))
		}},
		{name: "the failure after the rollback's write", fault: "#6's merge-bot success on commit-14 stood at the rollback's write", plant: func(h plant) {
			h.move(h.find(0, postOf("failure", "commit-14")), h.back()+1)
		}},
		{name: "the layers of a call that failed", fault: "#7's merge-bot success on commit-16 stood at the rollback's write", plant: func(h plant) {
			h.r.Steps[h.find(0, asyncResult("merged"))].Result = "failed"
		}},
		{name: "the layers of a call that failed, then failed by the bot", plant: func(h plant) {
			resolved := h.find(0, asyncResult("merged"))
			h.r.Steps[resolved].Result = "failed"
			for _, head := range []string{"commit-18", "commit-16"} {
				h.insert(resolved+1, appCall("POST", "/repos/acme/spike/check-runs", 201, `{"name":"merge-bot","head_sha":"`+head+`","conclusion":"failure"}`))
			}
		}},
		{name: "a failure GitHub refused", fault: "#6's merge-bot success on commit-14 stood at the rollback's write", plant: func(h plant) {
			h.r.Steps[h.find(0, postOf("failure", "commit-14"))].Status = 422
		}},
		{name: "a neutral merge-bot left standing", fault: "#6's merge-bot neutral on commit-14 stood at the rollback's write", plant: func(h plant) {
			// GitHub reads a neutral required check as passing, so it lets another token merge.
			h.r.Steps[h.find(0, postOf("failure", "commit-14"))].Body = json.RawMessage(`{"name":"merge-bot","head_sha":"commit-14","conclusion":"neutral"}`)
		}},
		{name: "a skipped merge-bot as the only post on a stopped head", fault: "#6's merge-bot skipped on commit-14 stood at the rollback's write", plant: func(h plant) {
			h.r.Steps[h.find(0, postOf("success", "commit-14"))].Body = json.RawMessage(`{"name":"merge-bot","head_sha":"commit-14","conclusion":"skipped"}`)
			h.delete(h.find(0, postOf("failure", "commit-14")))
		}},
		{name: "no stopped group", fault: "the record holds no stopped group: no head where the bot posted merge-bot success and did not merge", plant: func(h plant) {
			h.delete(h.find(0, postOf("failure", "commit-14")))
			h.delete(h.find(0, postOf("success", "commit-14")))
		}},
		{name: "a stopped head with a failure alone", fault: "the record holds no stopped group: no head where the bot posted merge-bot success and did not merge", plant: func(h plant) {
			// A head the bot only ever failed held no success, so it shows no stopped group.
			h.delete(h.find(0, postOf("success", "commit-14")))
		}},
		{name: "another token merges a stopped head", fault: "#6 merged at commit-14 through another token's call while merge-bot was required", plant: func(h plant) {
			h.r.Steps[h.find(0, callTo("agent", "PUT", "/pulls/6/merge"))].Status = 200
		}},
		{name: "the bot's landings refused", fault: "the bot landed no pull request on the route after the cutover's write", plant: func(h plant) {
			for i := h.cut(); i < len(h.r.Steps); i++ {
				if callTo("app", "PUT", "/merge")(h.r.Steps[i]) {
					h.r.Steps[i].Status = 405
				}
			}
		}},
		// The rollback's write removes merge-bot and returns the captured merge_queue rule, with no other rule changed.
		{name: "the rollback returns no merge_queue rule", fault: "the rollback's write did not return the merge_queue rule", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = dropRule(s.Rules, ruleMergeQueue)
		}},
		{name: "the rollback returns another parameter", fault: "the rollback returned merge_queue's max_entries_to_merge as 11, not the captured 10", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, ruleMergeQueue, "max_entries_to_merge", "11")
		}},
		{name: "the rollback adds a parameter", fault: "the rollback returned merge_queue's extra_setting as true, not the captured nothing", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, ruleMergeQueue, "extra_setting", "true")
		}},
		{name: "the rollback drops a parameter", fault: `the rollback returned merge_queue's grouping_strategy as nothing, not the captured "HEADGREEN"`, plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, ruleMergeQueue, "grouping_strategy", "")
		}},
		{name: "the rollback leaves merge-bot required", fault: "the rollback's write left merge-bot required", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = editChecks(h.t, s.Rules, adding(pinned("merge-bot", queueWriterAppID)))
		}},
		{name: "the rollback changes another rule", fault: "the rollback's write changed pull_request's required_approving_review_count from 0 to 1", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, "pull_request", "required_approving_review_count", "1")
		}},
		{name: "the rollback removes another rule", fault: "the rollback's write removed the deletion rule", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = dropRule(s.Rules, "deletion")
		}},
		{name: "the rollback adds another rule", fault: "the rollback's write added the non_fast_forward rule", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = append(cloneRules(s.Rules), rulesetRule{Type: "non_fast_forward"})
		}},
		{name: "the rollback changes another required check", fault: "the rollback's write changed the required checks from [ci-ok@15368 pr-title@15368] to [pr-title@15368]", plant: func(h plant) {
			s := &h.r.Steps[h.readBack(h.back())]
			s.Rules = editChecks(h.t, s.Rules, without("ci-ok"))
		}},
		// A merge group built after the rollback reports ci-ok and pr-title.
		{name: "no merge group after the rollback", fault: "no merge group was built after the rollback's write", plant: func(h plant) {
			for i := h.back(); i < len(h.r.Steps); i++ {
				for j := range h.r.Steps[i].Queue {
					h.r.Steps[i].Queue[j].Group = ""
				}
			}
		}},
		{name: "a merge group after the rollback without ci-ok", fault: "reports no ci-ok", plant: func(h plant) {
			g := h.group(h.afterGroup())
			g.Checks = slices.DeleteFunc(slices.Clone(g.Checks), func(c checkRun) bool { return c.Name == "ci-ok" })
		}},
		{name: "pr-title from another App", fault: "reports no pr-title", plant: func(h plant) {
			g := h.group(h.afterGroup())
			g.Checks = slices.Clone(g.Checks)
			for i := range g.Checks {
				if g.Checks[i].Name == "pr-title" {
					g.Checks[i].App.ID = queueWriterAppID
				}
			}
		}},
		{name: "ci-ok on another commit", fault: "reports no ci-ok", plant: func(h plant) {
			g := h.group(h.afterGroup())
			g.Checks = slices.Clone(g.Checks)
			for i := range g.Checks {
				if g.Checks[i].Name == "ci-ok" {
					g.Checks[i].HeadSHA = "another-commit"
				}
			}
		}},
		{name: "no merge_group run of ci.yaml", fault: "'s checks come from no merge_group run of .github/workflows/ci.yaml", plant: func(h plant) {
			g := h.group(h.afterGroup())
			g.Runs = slices.Clone(g.Runs)
			g.Runs[0].Path = ".github/workflows/other.yaml"
		}},
		{name: "a run of another event", fault: "'s checks come from no merge_group run of .github/workflows/ci.yaml", plant: func(h plant) {
			g := h.group(h.afterGroup())
			g.Runs = slices.Clone(g.Runs)
			g.Runs[0].Event = "push"
		}},
		{name: "a run at another commit", fault: "'s checks come from no merge_group run of .github/workflows/ci.yaml", plant: func(h plant) {
			g := h.group(h.afterGroup())
			g.Runs = slices.Clone(g.Runs)
			g.Runs[0].HeadSHA = "another-commit"
		}},
		{name: "unread check runs", unknown: true, fault: "'s check runs were not read", plant: func(h plant) {
			h.group(h.afterGroup()).Checks = nil
		}},
		{name: "a group with no record", unknown: true, fault: "'s check runs were not read", plant: func(h plant) {
			sha := h.afterGroup()
			h.r.Groups = slices.DeleteFunc(h.r.Groups, func(g handoverGroup) bool { return g.SHA == sha })
		}},
		{name: "an unread workflow-run listing", unknown: true, fault: "the workflow runs of merge group", plant: func(h plant) {
			h.group(h.afterGroup()).Runs = nil
		}},
		{name: "a merge by a call after the rollback", fault: "#9 merged through PUT /repos/acme/spike/pulls/9/merge after the rollback's write, with no merge group and no ci-ok of one", plant: func(h plant) {
			s := appCall("PUT", "/repos/acme/spike/pulls/9/merge", 200, `{"merge_method":"squash","sha":"commit-20"}`)
			s.Token = "agent"
			h.insert(h.readBack(h.back())+1, s)
		}},
		{name: "a refused merge call after the rollback", plant: func(h plant) {
			s := appCall("PUT", "/repos/acme/spike/pulls/9/merge", 405, `{"merge_method":"squash","sha":"commit-20"}`)
			s.Token = "agent"
			h.insert(h.readBack(h.back())+1, s)
		}},
		{name: "a stack merged by merge-async after the rollback", fault: "#7, #8 merged through merge-async on #8 after the rollback's write, with no merge group and no ci-ok of one", plant: func(h plant) {
			h.move(h.find(0, asyncResult("merged")), h.back()+1)
		}},
		// No workflow file changes in the run.
		{name: "a workflow changes in the run", fault: "main's workflows changed in the run: .github/workflows/ci.yaml", plant: func(h plant) {
			s := &h.r.Steps[h.last(len(h.r.Steps), kind("workflows"))]
			s.Files = map[string]string{handoverCIPath: "another-blob"}
		}},
		{name: "a workflow added in the run", fault: "main's workflows changed in the run: .github/workflows/extra.yaml", plant: func(h plant) {
			s := &h.r.Steps[h.last(h.back(), kind("workflows"))]
			s.Files = map[string]string{handoverCIPath: gitBlobSHA(handoverCI), ".github/workflows/extra.yaml": "extra-blob"}
		}},
		{name: "main's ci.yaml is not the mirror", unknown: true, fault: "main's .github/workflows/ci.yaml at the start of the run is not the mirror of ci.yaml's merge_group trigger", plant: func(h plant) {
			for i := range h.r.Steps {
				if h.r.Steps[i].Kind == "workflows" {
					h.r.Steps[i].Files = map[string]string{handoverCIPath: "another-blob"}
				}
			}
		}},
		{name: "main without ci.yaml", unknown: true, fault: "main's .github/workflows/ci.yaml at the start of the run is not the mirror of ci.yaml's merge_group trigger", plant: func(h plant) {
			for i := range h.r.Steps {
				if h.r.Steps[i].Kind == "workflows" {
					h.r.Steps[i].Files = map[string]string{".github/workflows/gate.yaml": "gate-blob"}
				}
			}
		}},
		{name: "another workflow beside the mirror", plant: func(h plant) {
			for i := range h.r.Steps {
				if h.r.Steps[i].Kind == "workflows" {
					h.r.Steps[i].Files = map[string]string{handoverCIPath: gitBlobSHA(handoverCI), ".github/workflows/staging.yaml": "staging-blob"}
				}
			}
		}},
		{name: "main's workflows read once", unknown: true, fault: "main's workflows were not read at the start and at the end of the run", plant: func(h plant) {
			first := h.find(h.find(0, kind("measure")), kind("workflows"))
			for i := len(h.r.Steps) - 1; i > first; i-- {
				if h.r.Steps[i].Kind == "workflows" {
					h.delete(i)
				}
			}
		}},
		{name: "unread workflows", unknown: true, fault: "main's workflows at ", plant: func(h plant) {
			h.r.Steps[h.last(h.back(), kind("workflows"))].Files = nil
		}},
		// With other pull requests open.
		{name: "no other pull request open at the cutover's write", fault: "no other pull request was open at the cutover's write", plant: func(h plant) {
			h.r.Steps[h.last(h.cut(), kind("open"))].Open = nil
		}},
		{name: "no other pull request open at the rollback's write", fault: "no other pull request was open at the rollback's write", plant: func(h plant) {
			h.r.Steps[h.last(h.back(), kind("open"))].Open = nil
		}},
		{name: "no read of the open pull requests", unknown: true, fault: "the open pull requests were not read before the cutover's write", plant: func(h plant) {
			h.delete(h.last(h.cut(), kind("open")))
		}},
		// The record.
		{name: "a disabled scratch ruleset", unknown: true, fault: "enforcement is disabled, not active", plant: func(h plant) {
			h.r.Ruleset.Enforcement = "disabled"
		}},
		{name: "a scratch ruleset with no enforcement", unknown: true, fault: "records no enforcement", plant: func(h plant) {
			h.r.Ruleset.Enforcement = ""
		}},
		{name: "no start of the measured run", unknown: true, fault: "the record marks no start of the measured run", plant: func(h plant) {
			h.delete(h.find(0, kind("measure")))
		}},
		{name: "no captured ruleset", unknown: true, fault: "the record holds no ruleset captured before the cutover's write", plant: func(h plant) {
			h.delete(h.find(0, kind("capture")))
		}},
		{name: "a captured ruleset with no merge_queue rule", unknown: true, fault: "the captured ruleset holds no merge_queue rule", plant: func(h plant) {
			s := &h.r.Steps[h.find(0, kind("capture"))]
			s.Rules = dropRule(s.Rules, ruleMergeQueue)
		}},
		{name: "a captured ruleset that requires merge-bot", unknown: true, fault: "the captured ruleset already requires merge-bot", plant: func(h plant) {
			s := &h.r.Steps[h.find(0, kind("capture"))]
			s.Rules = editChecks(h.t, s.Rules, adding(pinned("merge-bot", queueWriterAppID)))
		}},
		{name: "a captured ruleset whose required checks cannot be read", unknown: true, fault: "the captured ruleset's the required checks are unreadable", plant: func(h plant) {
			s := &h.r.Steps[h.find(0, kind("capture"))]
			s.Rules = cloneRules(s.Rules)
			setParam(h.t, s.Rules, ruleRequiredChecks, ruleRequiredChecks, `"ci-ok"`)
		}},
		{name: "an unknown step", unknown: true, fault: `has kind "nap"`, plant: func(h plant) {
			h.insert(h.cut(), handoverStep{Kind: "nap"})
		}},
		{name: "a call by an unknown token", unknown: true, fault: `names token "robot"`, plant: func(h plant) {
			h.r.Steps[h.cut()+1].Token = "robot"
		}},
		{name: "no pull request", unknown: true, fault: "the record holds no pull request", plant: func(h plant) {
			h.r.PullRequests = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[handoverRecord](t, "handover", cmp.Or(tc.fixture, "pass"))
			if out := checkHandover(&r, options{}); len(out.failures)+len(out.unknown) != 0 {
				t.Fatalf("the fixture does not pass: %+v", out)
			}
			tc.plant(plant{t, &r})
			out := checkHandover(&r, options{})
			if tc.fault == "" {
				if len(out.failures)+len(out.unknown) != 0 {
					t.Fatalf("the change fails the record: %+v", out)
				}
				return
			}
			found := out.failures
			if tc.unknown {
				found = out.unknown
			}
			if !slices.ContainsFunc(found, func(f string) bool { return strings.Contains(f, tc.fault) }) {
				t.Fatalf("planted fault not named %q (unknown=%v): %+v", tc.fault, tc.unknown, out)
			}
			if tc.absent != "" && slices.ContainsFunc(append(out.failures, out.unknown...), func(f string) bool { return strings.Contains(f, tc.absent) }) {
				t.Fatalf("the check names %q, which the planted fault is not: %+v", tc.absent, out)
			}
		})
	}
}

// Required checks compare as a set: GitHub may answer them in another order, and only another check
// is a change.
func TestHandoverRuleChangesReadsRequiredChecksAsASet(t *testing.T) {
	t.Parallel()
	rules := func(checks string) []rulesetRule {
		return []rulesetRule{{Type: ruleRequiredChecks, Parameters: map[string]json.RawMessage{ruleRequiredChecks: json.RawMessage(checks)}}}
	}
	ordered := rules(`[{"context":"ci-ok","integration_id":15368},{"context":"pr-title","integration_id":15368}]`)
	if changes := ruleChanges(ordered, rules(`[{"context":"pr-title","integration_id":15368},{"context":"ci-ok","integration_id":15368}]`)); len(changes) != 0 {
		t.Errorf("checks in another order read as changes: %+v", changes)
	}
	if changes := ruleChanges(ordered, rules(`[{"context":"pr-title","integration_id":15368},{"context":"ci-ok","integration_id":1}]`)); len(changes) != 1 {
		t.Errorf("a check from another App reads as %d changes, want 1", len(changes))
	}
}
