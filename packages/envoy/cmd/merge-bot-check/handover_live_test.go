package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// runHandoverAgainst runs handover live against s with flags, then replays its record, and answers
// the live exit, its output, the replay's exit and output, and the record's path.
func runHandoverAgainst(t *testing.T, s *handoverStandIn, flags ...string) (int, string, int, string, string) {
	t.Helper()
	poll, wait, checksWait, groupsPoll := handoverPoll, handoverWait, requiredChecksWait, githubGroupsPoll
	handoverPoll, handoverWait, requiredChecksWait, githubGroupsPoll = time.Millisecond, 20*time.Second, 20*time.Second, time.Millisecond
	t.Cleanup(func() {
		handoverPoll, handoverWait, requiredChecksWait, githubGroupsPoll = poll, wait, checksWait, groupsPoll
	})
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", standInAppToken)
	t.Setenv("GH_RULESET_TOKEN", standInRulesetToken)
	t.Setenv("GH_AGENT_TOKEN", standInAgentToken)
	record := filepath.Join(t.TempDir(), "handover.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"handover", "--repo", "acme/spike", "--github-api", server.URL, "--record", record}, flags...), &stdout, &stderr)
	live := stdout.String() + stderr.String()
	stdout.Reset()
	stderr.Reset()
	replay := run(t.Context(), []string{"handover", "--from-file", record}, &stdout, &stderr)
	return code, live, replay, stdout.String() + stderr.String(), record
}

// TestHandoverStandIn runs the live path of the handover and of each order against the stand-in,
// replays its record, and checks what the run left in the stand-in. With HANDOVER_RECORD_FIXTURES=1
// it also writes each record to testdata/handover/<fixture>.json; then run
// `bunx @biomejs/biome@2.5.15 format --write cmd/merge-bot-check/testdata/handover`.
// Not parallel: t.Setenv sets the three tokens, and the run's bounds are package variables.
func TestHandoverStandIn(t *testing.T) {
	merged := func(t *testing.T, s *handoverStandIn, n int, by string) {
		t.Helper()
		if pr := s.pulls[n]; pr.merged == nil || pr.mergedBy != by {
			t.Errorf("#%d merged by %q (merged %v), want merged by %s", n, pr.mergedBy, pr.merged != nil, by)
		}
	}
	open := func(t *testing.T, s *handoverStandIn, n int) {
		t.Helper()
		if pr := s.pulls[n]; pr.merged != nil {
			t.Errorf("#%d merged by %s, want it open", n, pr.mergedBy)
		}
	}
	for _, tc := range []struct {
		name, fixture string
		code          int
		faults        []string
		then          func(t *testing.T, s *handoverStandIn, part map[string][]int)
	}{
		{name: "handover", fixture: "pass", then: func(t *testing.T, s *handoverStandIn, part map[string][]int) {
			for _, n := range part["queued"] {
				merged(t, s, n, "queue")
			}
			for _, n := range append(slices.Clone(part["plain"]), part["layer"]...) {
				merged(t, s, n, "app")
			}
			open(t, s, part["stopped"][0])
			// The bot fails only the head it posted success on and did not merge.
			for head, runs := range s.bot {
				failed := slices.ContainsFunc(runs, func(run checkRun) bool { return run.Conclusion == "failure" })
				if stopped := s.pulls[part["stopped"][0]].head; failed != (head == stopped) {
					t.Errorf("merge-bot failure on %s is %v, want it on the stopped group's head %s alone", head, failed, stopped)
				}
			}
			merged(t, s, part["after"][0], "queue")
		}},
		{name: "entry left", fixture: orderEntryLeft, code: 1, faults: []string{"when the cutover's write removed the merge_queue rule", "was abandoned"}, then: func(t *testing.T, s *handoverStandIn, part map[string][]int) {
			open(t, s, part["left"][0])
		}},
		{name: "early merge", fixture: orderEarlyMerge, code: 1, faults: []string{"before the cutover's write"}, then: func(t *testing.T, s *handoverStandIn, part map[string][]int) {
			open(t, s, part["early"][0])
		}},
		{name: "keep success", fixture: orderKeepSuccess, code: 1, faults: []string{"stood at the rollback's write", "through another token's call while merge-bot was required"}, then: func(t *testing.T, s *handoverStandIn, part map[string][]int) {
			merged(t, s, part["stopped"][0], "agent")
		}},
		{name: "no queue return", fixture: orderNoQueueReturn, code: 1, faults: []string{"the rollback's write did not return the merge_queue rule", "with no merge group and no ci-ok of one"}, then: func(t *testing.T, s *handoverStandIn, part map[string][]int) {
			merged(t, s, part["after"][0], "agent")
		}},
		{name: "wrong parameters", fixture: orderWrongParameters, code: 1, faults: []string{"the rollback returned merge_queue's max_entries_to_build as 3, not the captured 2"}, then: func(t *testing.T, s *handoverStandIn, part map[string][]int) {
			merged(t, s, part["after"][0], "queue")
		}},
		{name: "early revoke", fixture: orderEarlyRevoke, code: 1, faults: []string{"while merge-async on #", "still read pending"}, then: func(t *testing.T, s *handoverStandIn, part map[string][]int) {
			for _, n := range part["layer"] {
				open(t, s, n)
			}
		}},
		{name: "role in flight", fixture: orderRoleInFlight, code: 1, faults: []string{"when the cutover's write removed the merge_queue rule", "was abandoned"}, then: func(t *testing.T, s *handoverStandIn, part map[string][]int) {
			open(t, s, part["role"][0])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHandoverStandIn(t)
			var flags []string
			if tc.fixture != "pass" {
				flags = append(flags, "--"+tc.fixture)
			}
			code, live, replay, replayed, path := runHandoverAgainst(t, s, flags...)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if os.Getenv("HANDOVER_RECORD_FIXTURES") == "1" {
				if err := os.WriteFile(filepath.Join("testdata", "handover", tc.fixture+".json"), b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("live: %s", live)
			if code != tc.code || replay != tc.code {
				t.Errorf("live exit %d, replay exit %d, want %d:\nlive: %s\nreplay: %s", code, replay, tc.code, live, replayed)
			}
			for _, fault := range tc.faults {
				if !strings.Contains(live, fault) || !strings.Contains(replayed, fault) {
					t.Errorf("the run does not name %q:\nlive: %s\nreplay: %s", fault, live, replayed)
				}
			}
			var r handoverRecord
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			part := map[string][]int{}
			for _, p := range r.PullRequests {
				part[p.Part] = append(part[p.Part], p.Number)
			}
			tc.then(t, s, part)
			// The recording client holds every call the stand-in served.
			calls := 0
			for _, step := range r.Steps {
				if step.Kind == "call" {
					calls++
				}
			}
			if calls != s.requests {
				t.Errorf("the record holds %d calls, and the stand-in served %d", calls, s.requests)
			}
			// The run leaves the queue empty and the ruleset as it captured it.
			if len(s.queue) != 0 {
				t.Errorf("the run left %v queued", s.queue)
			}
			i := slices.IndexFunc(r.Steps, func(step handoverStep) bool { return step.Kind == "capture" })
			if i < 0 {
				t.Fatal("the record holds no capture")
			}
			if changes := ruleChanges(r.Steps[i].Rules, s.rulesNow(t)); len(changes) > 0 {
				t.Errorf("the run left the ruleset changed from its capture: %+v", changes)
			}
			if checks, _ := requiredChecks(s.rulesNow(t)); !sameChecks(checks, requiredBeforeCutover) {
				t.Errorf("the run left the required checks %s, want %s", checksText(checks), checksText(requiredBeforeCutover))
			}
			// Setup makes ci.yaml the mirror and keeps the scratch repository's other workflow, which
			// other drills of the repository run.
			files := s.trees[s.commits[s.main]]
			if files[handoverCIPath] != handoverCI || files[".github/workflows/gate.yaml"] == "" {
				t.Errorf("main after the run holds ci.yaml %q and gate.yaml %q, want the mirror beside gate.yaml", files[handoverCIPath], files[".github/workflows/gate.yaml"])
			}
		})
	}
}

// Without a token, against the production repository, or with two orders, the run writes nothing.
// Not parallel: t.Setenv sets the tokens.
func TestHandoverRefusesBeforeAnyWrite(t *testing.T) {
	for _, tc := range []struct {
		name           string
		args           []string
		ruleset, agent string
		code           int
		message        string
	}{
		{"no repository", []string{"handover"}, standInRulesetToken, standInAgentToken, 2, "requires --repo"},
		{"production", []string{"handover", "--repo", "CybermonkLabs/Legion"}, standInRulesetToken, standInAgentToken, 2, "requires --repo"},
		{"no ruleset token", []string{"handover", "--repo", "acme/spike"}, "", standInAgentToken, 3, "GH_RULESET_TOKEN"},
		{"no agent token", []string{"handover", "--repo", "acme/spike"}, standInRulesetToken, "", 3, "GH_AGENT_TOKEN"},
		{"two orders", []string{"handover", "--repo", "acme/spike", "--entry-left", "--early-revoke"}, standInRulesetToken, standInAgentToken, 2, "separate runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
			defer server.Close()
			t.Setenv("GH_TOKEN", standInAppToken)
			t.Setenv("GH_RULESET_TOKEN", tc.ruleset)
			t.Setenv("GH_AGENT_TOKEN", tc.agent)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append(tc.args, "--github-api", server.URL), &stdout, &stderr)
			if code != tc.code || requests != 0 || !strings.Contains(stderr.String(), tc.message) {
				t.Fatalf("exit %d after %d requests, want %d naming %q and no request: %s", code, requests, tc.code, tc.message, &stderr)
			}
		})
	}
}

// handover runs the shared scratch guard first: a name GitHub answers as cybermonklabs/legion is
// refused before the ruleset or anything else is written.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverGuardsTheScratchRepository(t *testing.T) {
	s := newHandoverStandIn(t)
	s.repoAs = "cybermonklabs/legion"
	code, live, _, _, _ := runHandoverAgainst(t, s)
	if code != 3 || s.rulesetWrites != 0 || len(s.pulls) != 0 || !strings.Contains(live, "is cybermonklabs/legion") {
		t.Fatalf("exit %d after %d ruleset writes and %d pull requests; want UNKNOWN naming legion and no write: %s", code, s.rulesetWrites, len(s.pulls), live)
	}
}

// The ruleset client and the agent's client copy the guarded client: GitHub's redirect of either's
// write is refused, not followed.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverRefusesARedirectedWrite(t *testing.T) {
	for _, by := range []string{"ruleset", "agent"} {
		t.Run(by, func(t *testing.T) {
			s := newHandoverStandIn(t)
			s.redirect = by
			code, live, _, _, _ := runHandoverAgainst(t, s)
			if code != 3 || s.redirected != 0 || !strings.Contains(live, errWriteRedirect.Error()) {
				t.Fatalf("exit %d after %d redirected requests, want UNKNOWN refusing the redirect: %s", code, s.redirected, live)
			}
		})
	}
}

// The run reads the queue until it holds no entry before the cutover's write (t-check-handover):
// another token's pull request that enters the queue as the pause starts, apart from the run's own,
// merges a few reads later, and the run waits for it and passes. --role-in-flight, where the run
// waits for its own entries alone, is the fault.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverWaitsForAnotherTokensEntry(t *testing.T) {
	s := newHandoverStandIn(t)
	s.foreignAtPause = true
	code, live, replay, replayed, path := runHandoverAgainst(t, s)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r handoverRecord
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	mergedBy := ""
	if pr := s.pulls[s.foreign]; pr != nil {
		mergedBy = pr.mergedBy
	}
	if code != 0 || replay != 0 || mergedBy != "queue" {
		t.Fatalf("live exit %d, replay exit %d, another token's entry #%d merged by %q; want 0, 0 and the queue:\nlive: %s\nreplay: %s", code, replay, s.foreign, mergedBy, live, replayed)
	}
	if !slices.ContainsFunc(r.Steps, func(step handoverStep) bool {
		return step.Kind == "queue" && slices.Contains(numbers(step.Queue), s.foreign)
	}) {
		t.Errorf("no queue read of the run shows another token's entry #%d", s.foreign)
	}
}

// Another token's entry still queued when a run that passed cleans up is left alone, and the run
// still passes: cleanup removes only the run's own entries.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverPassesWithAnotherTokensEntryAtTheEnd(t *testing.T) {
	s := newHandoverStandIn(t)
	s.foreignAtEnd = true
	code, live, _, _, _ := runHandoverAgainst(t, s)
	if code != 0 || s.foreign == 0 || !slices.Equal(s.queue, []int{s.foreign}) {
		t.Fatalf("exit %d with %v queued, want PASS with another token's #%d left queued: %s", code, s.queue, s.foreign, live)
	}
}

// A run that fails while another token's entry is queued removes its own entries and leaves the
// other's: cleanup never removes an entry the run did not open.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverLeavesAnotherTokensEntryQueued(t *testing.T) {
	s := newHandoverStandIn(t)
	s.foreignAtPause, s.failAfterForeign = true, true
	code, live, _, _, _ := runHandoverAgainst(t, s)
	if code != 3 || s.foreign == 0 || !slices.Equal(s.queue, []int{s.foreign}) {
		t.Fatalf("exit %d with %v queued, want UNKNOWN with another token's #%d alone left queued: %s", code, s.queue, s.foreign, live)
	}
}

// A run that fails with an entry queued removes it and leaves the ruleset as it captured it, after
// the end step of its record.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverCleansUpAfterAnError(t *testing.T) {
	s := newHandoverStandIn(t)
	s.broken = func(path string) bool { return path == "/pulls" }
	code, live, _, _, path := runHandoverAgainst(t, s, "--"+orderEntryLeft)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r handoverRecord
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	end := slices.IndexFunc(r.Steps, func(step handoverStep) bool { return step.Kind == "end" })
	removed := slices.IndexFunc(r.Steps, func(step handoverStep) bool { return step.Op == "dequeuePullRequest" })
	if code != 3 || len(s.queue) != 0 || s.rulesetWrites != 1 || end < 0 || removed < end {
		t.Fatalf("exit %d, %v queued, %d ruleset writes, end step at %d and removal at %d; want UNKNOWN, an empty queue, setup's one write, and the removal after the end: %s", code, s.queue, s.rulesetWrites, end, removed, live)
	}
}

// A ruleset read or a workflow-run listing that cannot be read is UNKNOWN, not a pass, and the run
// still leaves the ruleset as it captured it.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverUnreadableIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, read string
		broken     func(s *handoverStandIn, path string) bool
	}{
		{"the ruleset read back after the cutover's write", fmt.Sprintf("/rulesets/%d", standInRulesetID), func(s *handoverStandIn, path string) bool {
			return path == fmt.Sprintf("/rulesets/%d", standInRulesetID) && s.rulesetWrites == 2
		}},
		{"a merge group's workflow runs", "/actions/runs", func(_ *handoverStandIn, path string) bool { return path == "/actions/runs" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHandoverStandIn(t)
			s.broken = func(path string) bool { return tc.broken(s, path) }
			code, live, replay, replayed, _ := runHandoverAgainst(t, s)
			if code != 3 || replay != 3 || !strings.Contains(live, "UNKNOWN: GitHub GET /repos/acme/spike"+tc.read) || strings.Contains(live+replayed, "PASS") {
				t.Fatalf("live exit %d, replay exit %d, want UNKNOWN naming %s:\nlive: %s\nreplay: %s", code, replay, tc.read, live, replayed)
			}
			if checks, _ := requiredChecks(s.rulesNow(t)); !sameChecks(checks, requiredBeforeCutover) || !hasRule(s.rulesNow(t), ruleMergeQueue) {
				t.Errorf("the run left the rules %+v", s.rulesNow(t))
			}
		})
	}
}

// Setup confirms main's ci.yaml before any write: with none, it writes the mirror and reads it back;
// with the mirror, it writes no workflow; another text, or a file it cannot read, is UNKNOWN, and
// nothing is written.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverSetupConfirmsTheMirror(t *testing.T) {
	for _, tc := range []struct {
		name, ci     string
		broken       bool
		code, writes int
		wrote        bool
		message      string
		answer       func(read int, file map[string]any)
	}{
		{name: "no ci.yaml on main", code: 0, writes: 1, wrote: true, message: "PASS: handover"},
		{name: "the mirror on main", ci: handoverCI, code: 0, writes: 0, message: "PASS: handover"},
		{name: "another ci.yaml on main", ci: strings.Replace(handoverCI, "sleep 120", "sleep 60", 1), code: 3, writes: 0, message: `main's .github/workflows/ci.yaml differs from the mirror at line 16: it holds "        run: sleep 60", the mirror "        run: sleep 120"`},
		{name: "an unreadable ci.yaml", broken: true, code: 3, writes: 0, message: "UNKNOWN: GitHub GET /repos/acme/spike/contents/.github/workflows/ci.yaml"},
		{name: "a ci.yaml with a line missing", ci: "name: ci", code: 3, writes: 0, message: `line 2: it holds nothing, the mirror "on:"`},
		{name: "a ci.yaml whose sha is not its text's", ci: handoverCI, code: 3, writes: 0, message: "whose git blob hash is", answer: func(_ int, file map[string]any) { file["sha"] = "abc123" }},
		{name: "contents GitHub did not send", ci: handoverCI, code: 3, writes: 0, message: `GitHub sent no content for .github/workflows/ci.yaml on main (encoding "none")`, answer: func(_ int, file map[string]any) { file["encoding"] = "none" }},
		{name: "contents that are not base64", ci: handoverCI, code: 3, writes: 0, message: "is not valid base64", answer: func(_ int, file map[string]any) { file["content"] = "%%%" }},
		{name: "a written ci.yaml that reads back as another text", code: 3, writes: 1, wrote: true, message: "does not read back as the mirror after setup wrote it", answer: func(_ int, file map[string]any) {
			file["content"], file["sha"] = base64.StdEncoding.EncodeToString([]byte("name: other\n")), gitBlobSHA("name: other\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHandoverStandIn(t)
			if tc.ci != "" {
				s.trees["tree-0"][handoverCIPath] = tc.ci
			}
			if tc.broken {
				s.broken = func(path string) bool { return path == "/contents/"+handoverCIPath }
			}
			s.ciAnswer = tc.answer
			code, live, _, _, path := runHandoverAgainst(t, s)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var r handoverRecord
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			if code != tc.code || s.workflowWrites != tc.writes || r.SetupWroteCI != tc.wrote || !strings.Contains(live, tc.message) {
				t.Fatalf("exit %d, %d workflow writes, setup wrote ci.yaml %v; want %d, %d, %v, naming %q: %s", code, s.workflowWrites, r.SetupWroteCI, tc.code, tc.writes, tc.wrote, tc.message, live)
			}
			if tc.code != 0 && tc.writes == 0 && (s.rulesetWrites != 0 || len(s.pulls) != 0) {
				t.Errorf("an UNKNOWN setup wrote the ruleset %d times and opened %d pull requests, want none", s.rulesetWrites, len(s.pulls))
			}
			if tc.ci != "" && s.trees[s.commits[s.main]][handoverCIPath] != tc.ci {
				t.Errorf("the run changed main's ci.yaml")
			}
		})
	}
}

// The collector itself refuses the production repository, whatever the flag parsing let through.
// Not parallel: t.Setenv sets the tokens.
func TestHandoverCollectorRefusesProduction(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()
	t.Setenv("GH_RULESET_TOKEN", standInRulesetToken)
	t.Setenv("GH_AGENT_TOKEN", standInAgentToken)
	c := &apiClient{http: server.Client(), github: server.URL, githubToken: standInAppToken}
	var r handoverRecord
	err := collectHandover(t.Context(), c, options{repo: "CybermonkLabs/Legion"}, &r)
	if err == nil || !strings.Contains(err.Error(), "refuses the production repository") || requests != 0 {
		t.Fatalf("err %v after %d requests, want a refusal before any request", err, requests)
	}
}

// --role-in-flight must land its fault or say it planted nothing, never pass. Legion's queue builds
// up to 5 entries (ruleset 12331919), so GitHub can build the role's group beside the run's own under
// the same hold and merge it before the cutover's write. The role enters once a read shows the run's
// own groups built, so its group outlasts theirs, and while the run's own entries are still queued;
// where it leaves the queue before the write anyway, the run is UNKNOWN and writes no cutover.
// Not parallel: runHandoverAgainst sets the tokens.
func TestHandoverRoleInFlightLandsOrIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name             string
		build, agentHold int
		foreign          bool
		code             int
		message          string
	}{
		{name: "a role's group that would pass with the run's own groups", build: 5, code: 1, message: "#10 was abandoned: it was queued at the cutover's write and never merged"},
		{name: "every group passing in one read, the role's with the run's own", build: 5, agentHold: 3, code: 3, message: "UNKNOWN: --role-in-flight: the role's entry #10 left the queue before the cutover's write; the plant did not land"},
		{name: "another token's entry beyond the entries to build", build: 2, foreign: true, code: 1, message: "#10 was abandoned: it was queued at the cutover's write and never merged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHandoverStandIn(t)
			s.rule(ruleMergeQueue)["max_entries_to_build"] = float64(tc.build)
			s.agentHold, s.foreignAtPause = tc.agentHold, tc.foreign
			code, live, _, _, path := runHandoverAgainst(t, s, "--"+orderRoleInFlight)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var r handoverRecord
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			if code != tc.code || !strings.Contains(live, tc.message) {
				t.Fatalf("exit %d, want %d naming %q: %s", code, tc.code, tc.message, live)
			}
			if tc.foreign && s.foreign == 0 {
				t.Fatal("another token's entry never entered")
			}
			role, queued := 0, []int{}
			for _, p := range r.PullRequests {
				switch p.Part {
				case "role":
					role = p.Number
				case "queued":
					queued = append(queued, p.Number)
				}
			}
			if wantMerged := tc.code == 3; (s.pulls[role].merged != nil) != wantMerged {
				t.Errorf("#%d merged by %q; want merged %v", role, s.pulls[role].mergedBy, wantMerged)
			}
			if tc.code == 3 && s.rulesetWrites != 1 {
				t.Errorf("the run wrote the ruleset %d times; want setup's write alone, and no cutover", s.rulesetWrites)
			}
			// The role enters while the run's own entries are still queued: before the first read after
			// the pause that shows none of them.
			pause := slices.IndexFunc(r.Steps, func(step handoverStep) bool { return step.Kind == "pause" })
			if pause < 0 {
				t.Fatal("the record holds no pause")
			}
			entered := slices.IndexFunc(r.Steps, func(step handoverStep) bool { return step.Kind == "enter" && step.By == "agent" })
			gone := pause + slices.IndexFunc(r.Steps[pause:], func(step handoverStep) bool {
				return step.Kind == "queue" && !slices.ContainsFunc(step.Queue, func(e queuedEntry) bool { return slices.Contains(queued, e.Number) })
			})
			if entered < pause || gone < entered {
				t.Errorf("pause at step %d, the role's entry at %d, the first read after the pause without the run's own entries at %d; want them in that order", pause, entered, gone)
			}
		})
	}
}
