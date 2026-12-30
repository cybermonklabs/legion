package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const ghRelayDispatchPath = "/repos/acme/widgets/actions/workflows/4242/dispatches"

func ghRelayWorkflowAt(proxy *captureProxy, declares ...bool) {
	files := make([]string, len(declares))
	for i, takes := range declares {
		files[i] = ghRelayWorkflowText(takes)
	}
	ghRelayWorkflowFile(proxy, files...)
}

func ghRelayWorkflowText(declares bool) string {
	inputs, title := "      script:\n        type: string\n", ""
	if declares {
		inputs += "      request_id:\n        type: string\n"
		title = "run-name: ${{ inputs.request_id && format('{0} · {1}', github.workflow, inputs.request_id) || '' }}\n"
	}
	return "name: E2E proofs\n" + title + "on:\n  workflow_dispatch:\n    inputs:\n" + inputs + "jobs: {}\n"
}

func ghRelayWorkflowFile(proxy *captureProxy, files ...string) {
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242",
		ghRelayReply{Status: 200, Body: `{"id":4242,"path":".github/workflows/e2e.yaml"}`})
	replies := make([]ghRelayReply, len(files))
	for i, file := range files {
		replies[i] = ghRelayFileReply(file)
	}
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml?*", replies...)
}

func ghRelayFileReply(file string) ghRelayReply {
	return ghRelayReply{Status: 200, Body: fmt.Sprintf(`{"content":%q,"encoding":"base64"}`, base64.StdEncoding.EncodeToString([]byte(file)))}
}

func ghRelayDispatchInputs(t *testing.T, request ghRelayCapturedRequest) map[string]string {
	t.Helper()
	var sent struct {
		Inputs map[string]string `json:"inputs"`
	}
	if err := json.Unmarshal([]byte(request.body), &sent); err != nil {
		t.Fatalf("the dispatch's body %q: %v", request.body, err)
	}
	return sent.Inputs
}

func TestARetriedDispatchWhoseAnswerWasLostDispatchesOnce(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Details: true, Body: `{"workflow_run_id":907,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/907","html_url":"https://github.com/acme/widgets/actions/runs/907"}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the dispatch whose answer was lost exited 0: stdout %q", run.stdout)
	}
	sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(sent) != 1 {
		t.Fatalf("the first run dispatched %d times, want once", len(sent))
	}
	id := ghRelayDispatchInputs(t, sent[0])["request_id"]

	ghRelayAgeJournal(t, env, 30*time.Second)
	runs := fmt.Sprintf(`{"total_count":3,"workflow_runs":[`+
		`{"id":900,"display_title":"E2E proofs","url":"https://api.github.com/repos/acme/widgets/actions/runs/900","html_url":"https://github.com/acme/widgets/actions/runs/900"},`+
		`{"id":902,"display_title":"E2E proofs · %[1]s","url":"https://api.github.com/repos/acme/widgets/actions/runs/902","html_url":"https://github.com/acme/widgets/actions/runs/902"},`+
		`{"id":901,"display_title":"E2E proofs · %[1]s","url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}]}`, id)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*", ghRelayReply{Status: 200, Body: runs})
	rerun := ghRelayRun(t, env, args...)
	seen := proxy.relayTake()
	if posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath); len(posts) != 0 {
		t.Fatalf("the re-run dispatched %d more times, want none: GitHub took the first dispatch", len(posts))
	}
	want := `{"workflow_run_id":901,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}`
	if rerun.code != 0 || strings.TrimSpace(rerun.stdout) != want {
		t.Fatalf("the re-run = exit %d, stdout %q, stderr %q; want exit 0 and %s, the lowest run whose title holds the id", rerun.code, rerun.stdout, rerun.stderr, want)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(id) || ghRelayDispatchInputs(t, sent[0])["script"] != "child-adoption" {
		t.Fatalf("the dispatch's inputs = %v, want its own input and a request_id of 16 hex", ghRelayDispatchInputs(t, sent[0]))
	}
	lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
	if len(lists) != 1 {
		t.Fatalf("the re-run listed the workflow's runs %d times, want once", len(lists))
	}
	if got := lists[0].headers.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("dispatch recovery requested Cache-Control %q, want no-cache", got)
	}
	query, err := url.ParseQuery(strings.SplitN(lists[0].uri, "?", 2)[1])
	if err != nil || query.Get("event") != "workflow_dispatch" || query.Get("branch") != "main" || !strings.HasPrefix(query.Get("created"), ">=") {
		t.Fatalf("the re-run listed %s, want the workflow's dispatched runs at main since a minute before the first attempt", lists[0].uri)
	}
	if created, err := time.Parse(time.RFC3339, strings.TrimPrefix(query.Get("created"), ">=")); err != nil ||
		created.After(time.Now().Add(-80*time.Second)) || created.Before(time.Now().Add(-120*time.Second)) {
		t.Fatalf("the re-run listed runs created %s, want a minute before the first attempt, 30 s ago", query.Get("created"))
	}

	if run := ghRelayRun(t, env, args...); run.code != 0 || !strings.Contains(run.stdout, `"workflow_run_id":907`) {
		t.Fatalf("the deliberate second dispatch = exit %d, stdout %q; want GitHub's answer, run 907", run.code, run.stdout)
	}
	second := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(second) != 1 || ghRelayDispatchInputs(t, second[0])["request_id"] == id {
		t.Fatalf("the deliberate second dispatch sent %d dispatches, want one, with a request_id of its own", len(second))
	}
}

func TestADispatchWhoseLostAnswerNoRunAnswersIsAnsweredUnknownAndNotSentAgain(t *testing.T) {
	t.Parallel()
	for name, list := range map[string]ghRelayReply{
		"no run holds the key": {Status: 200, Body: `{"total_count":1,"workflow_runs":[{"id":900,"display_title":"E2E proofs · 0123456789abcdef",` +
			`"url":"https://api.github.com/repos/acme/widgets/actions/runs/900","html_url":"https://github.com/acme/widgets/actions/runs/900"}]}`},
		"GitHub refuses the run list": {Status: 403, Body: `{"message":"Resource not accessible by integration"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			ghRelayWorkflowAt(proxy, true)
			ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
			proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Close: true},
				ghRelayReply{Status: 200, Details: true, Body: `{"workflow_run_id":917,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/917","html_url":"https://github.com/acme/widgets/actions/runs/917"}`})
			args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

			if run := ghRelayRun(t, env, args...); run.code == 0 {
				t.Fatalf("the dispatch whose answer was lost exited 0: stdout %q", run.stdout)
			}
			sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
			if len(sent) != 1 {
				t.Fatalf("the first run dispatched %d times, want once", len(sent))
			}
			id := ghRelayDispatchInputs(t, sent[0])["request_id"]

			ghRelayAgeJournal(t, env, ghKeyedLag+5*time.Second)
			proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*", list)
			rerun := ghRelayRun(t, env, args...)

			seen := proxy.relayTake()
			if posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath); len(posts) != 0 {
				t.Fatalf("the run again dispatched %d times and = exit %d, stdout %q; want no dispatch: the lost send may have started the run",
					len(posts), rerun.code, rerun.stdout)
			}
			if lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs"); len(lists) != 1 {
				t.Fatalf("the run again listed the workflow's runs %d times, want once", len(lists))
			}
			if said := rerun.stdout + rerun.stderr; rerun.code == 0 || id == "" || !strings.Contains(said, id) {
				t.Fatalf("the run again = exit %d, stdout %q, stderr %q; want a failure that names the key %q", rerun.code, rerun.stdout, rerun.stderr, id)
			}
			if attempt := ghRelayJournalAttempt(t, env); !attempt.Answered {
				t.Fatalf("the attempt after the unknown answer = %+v, want it answered: gh was told the outcome is unknown", attempt)
			}

			next := ghRelayRun(t, env, args...)

			seen = proxy.relayTake()
			posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
			lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
			if len(posts) != 1 || len(lists) != 0 || next.code != 0 || !strings.Contains(next.stdout, `"workflow_run_id":917`) {
				t.Fatalf("the next identical dispatch sent %d dispatches, listed %d times and = exit %d, stdout %q; want one dispatch, no list and run 917",
					len(posts), len(lists), next.code, next.stdout)
			}
			if again := ghRelayDispatchInputs(t, posts[0])["request_id"]; again == "" || again == id {
				t.Fatalf("the next identical dispatch's request_id = %q, want an id of its own, not the unknown attempt's %s", again, id)
			}
		})
	}
}

func TestAJournalThatDoesNotParseIsReported(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Details: true, Body: `{"workflow_run_id":920,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/920","html_url":"https://github.com/acme/widgets/actions/runs/920"}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the dispatch whose answer was lost exited 0: stdout %q", run.stdout)
	}
	sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(sent) != 1 {
		t.Fatalf("the first run dispatched %d times, want once", len(sent))
	}
	journal := ghRelayJournalPath(env)
	if err := os.WriteFile(journal, []byte("{\"writes\":"), 0o600); err != nil {
		t.Fatal(err)
	}

	rerun := ghRelayRun(t, env, args...)

	posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(posts) != 1 || rerun.code != 0 || ghRelayDispatchInputs(t, posts[0])["request_id"] == ghRelayDispatchInputs(t, sent[0])["request_id"] {
		t.Fatalf("the run after the journal broke sent %d dispatches and = exit %d, stdout %q; want one dispatch under a new key: the journal held no attempt it could read",
			len(posts), rerun.code, rerun.stdout)
	}
	if !strings.Contains(rerun.stderr, journal) {
		t.Fatalf("the run after the journal broke wrote %q to stderr, want a warning that names the journal %s", rerun.stderr, journal)
	}
}

func TestADispatchLookCutShortLeavesItsAttemptOpen(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Details: true, Body: `{"workflow_run_id":919,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/919","html_url":"https://github.com/acme/widgets/actions/runs/919"}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the dispatch whose answer was lost exited 0: stdout %q", run.stdout)
	}
	sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(sent) != 1 {
		t.Fatalf("the first run dispatched %d times, want once", len(sent))
	}
	id := ghRelayDispatchInputs(t, sent[0])["request_id"]

	ghRelayAgeJournal(t, env, ghKeyedLag+5*time.Second)
	named := fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":901,"display_title":"E2E proofs · %s",`+
		`"url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}]}`, id)
	looking, held := make(chan struct{}, 1), make(chan struct{})
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*",
		ghRelayReply{Status: 200, Body: `{"total_count":0,"workflow_runs":[]}`, Arrived: looking, After: held}, ghRelayReply{Status: 200, Body: named})
	cut := ghRelayRunLeftWhileTheRelayReads(t, env, looking, held, args...)

	if posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath); len(posts) != 0 || cut.code == 0 {
		t.Fatalf("the cut run dispatched %d times and exited %d, want no dispatch and a failure: gh went away before any answer", len(posts), cut.code)
	}
	if attempt := ghRelayJournalAttempt(t, env); attempt.Answered {
		t.Fatalf("the attempt after the cut run = %+v, want it still open: gh read no answer", attempt)
	}

	rerun := ghRelayRun(t, env, args...)

	if posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath); len(posts) != 0 || rerun.code != 0 || !strings.Contains(rerun.stdout, `"workflow_run_id":901`) {
		t.Fatalf("the run after the cut one dispatched %d times and = exit %d, stdout %q; want no dispatch and the run whose title holds the key, 901",
			len(posts), rerun.code, rerun.stdout)
	}
}

func TestADispatchGitHubAnswersIsAnsweredWithTheRunGitHubReturned(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body    string
		headers http.Header
		version string
	}{
		"gh's body asks for nothing":       {body: `{"ref":"main","inputs":{"script":"child-adoption"}}`, version: ghRunDetailsVersion},
		"the request names no API version": {body: `{"ref":"main","inputs":{"script":"child-adoption"}}`, headers: http.Header{"X-Github-Api-Version": nil}},
		"the agent's body asks for no run": {body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":false}`, version: ghRunDetailsVersion},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			ghRelayWorkflowAt(proxy, true)
			ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: tc.body, Headers: tc.headers})
			const run = `{"workflow_run_id":916,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/916","html_url":"https://github.com/acme/widgets/actions/runs/916"}`
			proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 200, Details: true, Body: run})

			dispatched := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])

			seen := proxy.relayTake()
			posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
			if lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs"); len(posts) != 1 || len(lists) != 0 {
				t.Fatalf("the dispatch sent %d dispatches and listed the workflow's runs %d times, want one dispatch and no list", len(posts), len(lists))
			}
			if version := posts[0].headers.Get("X-GitHub-Api-Version"); version != tc.version {
				t.Fatalf("%s the dispatch reached GitHub in API version %q, want %q", ghRelayHarnessError, version, tc.version)
			}
			if dispatched.code != 0 || strings.TrimSpace(dispatched.stdout) != run {
				t.Fatalf("the dispatch = exit %d, stdout %q, stderr %q; want exit 0 and the run GitHub returned, %s", dispatched.code, dispatched.stdout, dispatched.stderr, run)
			}
			if inputs := ghRelayDispatchInputs(t, posts[0]); len(inputs) != 2 || inputs["script"] != "child-adoption" || inputs["request_id"] == "" {
				t.Fatalf("the dispatch's inputs = %v, want its own input and the attempt's request_id", inputs)
			}
			if attempt := ghRelayJournalAttempt(t, env); !attempt.Answered {
				t.Fatalf("the attempt = %+v, want it answered: GitHub returned its run", attempt)
			}
		})
	}
}

func TestADispatchInAPIVersion20260310AsksForNoRunDetails(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`,
		Headers: http.Header{"X-Github-Api-Version": {"2026-03-10"}}})
	const run = `{"workflow_run_id":918,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/918","html_url":"https://github.com/acme/widgets/actions/runs/918"}`
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 200, Body: run})

	dispatched := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])

	posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(posts) != 1 || dispatched.code != 0 || strings.TrimSpace(dispatched.stdout) != run {
		t.Fatalf("the dispatch sent %d dispatches and = exit %d, stdout %q; want one dispatch and the run GitHub returned, %s", len(posts), dispatched.code, dispatched.stdout, run)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal([]byte(posts[0].body), &sent); err != nil {
		t.Fatalf("the dispatch's body %q: %v", posts[0].body, err)
	}
	if _, asked := sent["return_run_details"]; asked || ghRelayDispatchInputs(t, posts[0])["request_id"] == "" {
		t.Fatalf("the dispatch's body = %s, want the agent's fields and the attempt's request_id, with no return_run_details", posts[0].body)
	}
}

func TestADispatchOfAWorkflowWithNoRequestIDInputIsSentAsItIs(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, false)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 204})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}
	for i := range 2 {
		if run := ghRelayRun(t, env, args...); run.code != 0 {
			t.Fatalf("dispatch %d = exit %d: %s", i+1, run.code, run.stderr)
		}
	}
	seen := proxy.relayTake()
	posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
	if len(posts) != 2 {
		t.Fatalf("the two dispatches sent %d, want two", len(posts))
	}
	for _, post := range posts {
		if inputs := ghRelayDispatchInputs(t, post); len(inputs) != 1 || inputs["script"] != "child-adoption" {
			t.Fatalf("a dispatch's inputs = %v, want its own input alone", inputs)
		}
	}
	if reads := len(ghRelayPosts(seen, "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml")); reads != 1 {
		t.Fatalf("the two dispatches read the workflow's file %d times, want once: the read is kept for the ref", reads)
	}
}

func TestADispatchOfAWorkflowWhoseTitleCarriesNoRequestIDIsSentAsItIs(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowFile(proxy, "name: E2E proofs\nrun-name: E2E ${{ inputs.script }}\non:\n  workflow_dispatch:\n    inputs:\n"+
		"      script:\n        type: string\n      request_id:\n        type: string\njobs: {}\n")
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 204})

	if run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:]); run.code != 0 {
		t.Fatalf("the dispatch = exit %d: %s", run.code, run.stderr)
	}

	posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(posts) != 1 {
		t.Fatalf("the dispatch sent %d, want one", len(posts))
	}
	if inputs := ghRelayDispatchInputs(t, posts[0]); len(inputs) != 1 || inputs["script"] != "child-adoption" {
		t.Fatalf("the dispatch's inputs = %v, want its own input alone: the workflow's title carries no request_id", inputs)
	}
}

func TestTwoIdenticalDispatchesAtOnceStartTwoRuns(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	first, second, release := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":911}`, Arrived: first, After: release},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":912}`, Arrived: second})
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*",
		ghRelayReply{Status: 200, Body: `{"total_count":0,"workflow_runs":[]}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}
	runs := make(chan ghShimRun, 2)
	go func() { runs <- ghRelayRun(t, env, args...) }()
	select {
	case <-first:
	case <-time.After(time.Minute):
	}
	go func() { runs <- ghRelayRun(t, env, args...) }()
	arrived := false
	select {
	case <-second:
		arrived = true
	case <-time.After(10 * time.Second):
	}
	close(release)
	a, b := testwait.Receive(t, "the first dispatch's run", runs), testwait.Receive(t, "the second dispatch's run", runs)

	if !arrived {
		t.Fatalf("the second dispatch did not reach GitHub while the first's answer was pending: the second run = exit %d, stderr %q",
			b.code, b.stderr)
	}
	posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(posts) != 2 || a.code != 0 || b.code != 0 {
		t.Fatalf("the two dispatches sent %d dispatches and exited %d and %d; want two dispatches and two exits 0", len(posts), a.code, b.code)
	}
	if one, two := ghRelayDispatchInputs(t, posts[0])["request_id"], ghRelayDispatchInputs(t, posts[1])["request_id"]; one == "" || one == two {
		t.Fatalf("the two dispatches' request_ids = %q and %q, want two of their own", one, two)
	}
	if !strings.Contains(a.stdout+b.stdout, `"workflow_run_id":911`) || !strings.Contains(a.stdout+b.stdout, `"workflow_run_id":912`) {
		t.Fatalf("the two runs answered %q and %q, want GitHub's two runs, 911 and 912", a.stdout, b.stdout)
	}
}

func TestARetriedDispatchLooksAgainBeforeItAnswers(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":908}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatal("the dispatch whose answer was lost exited 0")
	}
	sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(sent) != 1 {
		t.Fatalf("the first run dispatched %d times, want once", len(sent))
	}
	id := ghRelayDispatchInputs(t, sent[0])["request_id"]

	ghRelayAgeJournal(t, env, ghKeyedSettle+5*time.Second)
	named := fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":901,"display_title":"E2E proofs · %s",`+
		`"url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}]}`, id)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*",
		ghRelayReply{Status: 200, Body: `{"total_count":0,"workflow_runs":[]}`}, ghRelayReply{Status: 200, Body: named})
	env[testSteppedClockEnv] = "1"
	rerun := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	if posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath); len(posts) != 0 {
		t.Fatalf("the re-run dispatched %d more times, want none: GitHub's list named the run on its second read", len(posts))
	}
	lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
	if len(lists) != 2 || rerun.code != 0 || !strings.Contains(rerun.stdout, `"workflow_run_id":901`) {
		t.Fatalf("the re-run listed %d times and = exit %d, stdout %q; want two lists and the run GitHub made, 901", len(lists), rerun.code, rerun.stdout)
	}
}

func TestAKeyedDispatchGitHubRefusesIsSentAgainWithoutTheKey(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const token = "ghs_quota_fixture_dispatch"
	writeQuotaFixtureHosts(t, env["GH_CONFIG_DIR"], "101", token, token)
	reset := time.Now().Add(time.Hour).Unix()
	ghRelayWorkflowAt(proxy, true)
	declared := ghRelayFileReply(ghRelayWorkflowText(true))
	removed := ghRelayFileReply(ghRelayWorkflowText(false))
	removed.Headers = quotaFixtureHeaders(71, 29, reset)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml?*", declared, removed)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 422, Headers: quotaFixtureHeaders(70, 30, reset), Body: `{"message":"Unexpected inputs provided: [\"request_id\"]"}`},
		ghRelayReply{Status: 200, Headers: quotaFixtureHeaders(72, 28, reset), Body: `{"workflow_run_id":903}`})

	run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])
	refused := ghRelayJournalAttempt(t, env)
	first := proxy.relayTake()
	next := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])

	posts := ghRelayPosts(first, "POST", ghRelayDispatchPath)
	if len(posts) != 2 {
		t.Fatalf("the dispatch was sent %d times, want twice: the keyed one GitHub refused and the agent's own", len(posts))
	}
	if inputs := ghRelayDispatchInputs(t, posts[1]); len(inputs) != 1 || inputs["script"] != "child-adoption" {
		t.Fatalf("the second dispatch's inputs = %v, want the agent's own input alone", inputs)
	}
	if reads := len(ghRelayPosts(first, "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml")); reads != 2 {
		t.Fatalf("the dispatch read the workflow's file %d times, want twice: before the keyed send and after its refusal", reads)
	}
	receipts := ghQuotaFixtureLines(t, run)
	if len(receipts) != 3 {
		t.Fatalf("got %d receipts; want the actual 422, the recovery read and the unkeyed resend", len(receipts))
	}
	wantRefused := ghQuotaFixtureSample("101", 422, 70, 30, reset)
	wantRefused["method"] = http.MethodPost
	wantQuotaReceipt(t, receipts[0], wantRefused)
	wantQuotaReceipt(t, receipts[1], ghQuotaFixtureSample("101", 200, 71, 29, reset))
	wantResend := ghQuotaFixtureSample("101", 200, 72, 28, reset)
	wantResend["method"] = http.MethodPost
	wantQuotaReceipt(t, receipts[2], wantResend)
	if run.code != 0 || !strings.Contains(run.stdout, `"workflow_run_id":903`) {
		t.Fatalf("the dispatch = exit %d, stdout %q, stderr %q; want exit 0 and GitHub's answer to the unkeyed send", run.code, run.stdout, run.stderr)
	}
	if !refused.Answered {
		t.Fatalf("the refused attempt = %+v, want it answered: GitHub made no run of a dispatch it refused", refused)
	}
	seen := proxy.relayTake()
	reads := len(ghRelayPosts(seen, "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml"))
	lists := len(ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs"))
	nextPosts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
	if reads != 0 || lists != 0 || next.code != 0 || len(nextPosts) != 1 || ghRelayDispatchInputs(t, nextPosts[0])["request_id"] != "" {
		t.Fatalf("the dispatch after the refusal read the workflow's file %d times, listed %d times, sent %d dispatches and exited %d; want no read, no list, one unkeyed dispatch and exit 0",
			reads, lists, len(nextPosts), next.code)
	}
}

func TestAKeyedDispatchRefusedForTheAgentsOwnInputIsAnsweredAsGitHubAnswered(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"nope"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 422, Body: `{"message":"Provided value 'nope' for input 'script' not in the list of allowed values"}`},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":913}`})

	run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])

	seen := proxy.relayTake()
	posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
	reads := ghRelayPosts(seen, "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml")
	if len(posts) != 1 || len(reads) != 2 {
		t.Fatalf("the dispatch was sent %d times and read the workflow's file %d times; want one keyed send, and a read before it and after its refusal",
			len(posts), len(reads))
	}
	if run.code == 0 || !strings.Contains(run.stdout+run.stderr, "Provided value 'nope' for input 'script'") {
		t.Fatalf("the dispatch = exit %d, stdout %q, stderr %q; want GitHub's 422 for the agent's own input", run.code, run.stdout, run.stderr)
	}
	if refused := ghRelayJournalAttempt(t, env); !refused.Answered {
		t.Fatalf("the refused attempt = %+v, want it answered: GitHub made no run of a dispatch it refused", refused)
	}
}

func TestADispatchOfAWorkflowWhoseRequestIDIsNoStringIsSentAsItIs(t *testing.T) {
	t.Parallel()
	for name, declared := range map[string]string{
		"a choice": "      request_id:\n        type: choice\n        options: [a, b]\n",
		"a number": "      request_id:\n        type: number\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			ghRelayWorkflowFile(proxy, "name: E2E proofs\nrun-name: ${{ inputs.request_id && format('{0} · {1}', github.workflow, inputs.request_id) || '' }}\n"+
				"on:\n  workflow_dispatch:\n    inputs:\n      script:\n        type: string\n"+declared+"jobs: {}\n")
			ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
			proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 204})

			if run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:]); run.code != 0 {
				t.Fatalf("the dispatch = exit %d: %s", run.code, run.stderr)
			}

			posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
			if len(posts) != 1 {
				t.Fatalf("the dispatch sent %d, want one", len(posts))
			}
			if inputs := ghRelayDispatchInputs(t, posts[0]); len(inputs) != 1 || inputs["script"] != "child-adoption" {
				t.Fatalf("the dispatch's inputs = %v, want its own input alone: the workflow's request_id is %s", inputs, name)
			}
		})
	}
}

func TestADispatchOfAWorkflowWhoseRequestIDHasNoTypeIsKeyed(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowFile(proxy, "name: E2E proofs\nrun-name: ${{ inputs.request_id && format('{0} · {1}', github.workflow, inputs.request_id) || '' }}\n"+
		"on:\n  workflow_dispatch:\n    inputs:\n      script:\n        type: string\n      request_id:\n        description: the relay's key\njobs: {}\n")
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 204})

	if run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:]); run.code != 0 {
		t.Fatalf("the dispatch = exit %d: %s", run.code, run.stderr)
	}

	posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(posts) != 1 || ghRelayDispatchInputs(t, posts[0])["request_id"] == "" {
		t.Fatalf("the dispatch sent %d, want one carrying a request_id", len(posts))
	}
}

func TestARefusedDispatchIsAnsweredSoTheNextRunDispatchesAtOnce(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 403, Body: `{"message":"Resource not accessible by integration"}`},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":904}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	ghRelayRun(t, env, args...)
	refused := ghRelayJournalAttempt(t, env)
	proxy.relayTake()

	next := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
	lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
	if len(posts) != 1 || len(lists) != 0 {
		t.Fatalf("the run after the refusal sent %d dispatches and %d list reads, want one dispatch and no read", len(posts), len(lists))
	}
	if !refused.Answered || next.code != 0 || !strings.Contains(next.stdout, `"workflow_run_id":904`) {
		t.Fatalf("the refused attempt = %+v and the run after it = exit %d, stdout %q; want the refusal answered and GitHub's answer to the new dispatch",
			refused, next.code, next.stdout)
	}
	if ghRelayDispatchInputs(t, posts[0])["request_id"] == refused.ID {
		t.Fatalf("the run after the refusal kept the refused attempt's id %s, want an id of its own", refused.ID)
	}
}

func TestAnUnkeyedResendWhoseAnswerIsLostFailsItsCallAndHoldsNothing(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]ghRelayReply{
		"a lost answer": {Close: true},
		"a 5xx":         {Status: 503, Body: `{"message":"Service Unavailable"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			ghRelayWorkflowAt(proxy, true, false)
			ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
			proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
				ghRelayReply{Status: 422, Body: `{"message":"Unexpected inputs provided: [\"request_id\"]"}`},
				lost,
				ghRelayReply{Status: 200, Body: `{"workflow_run_id":905}`})
			args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

			run := ghRelayRun(t, env, args...)

			if posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath); len(posts) != 2 {
				t.Fatalf("the first run sent %d dispatches, want two: the keyed one and the agent's own", len(posts))
			}
			said := run.stdout + run.stderr
			for _, want := range []string{"outcome is unknown", "a run may have started", "gh run list --workflow <w> --event workflow_dispatch", "Unexpected inputs provided", "request_id",
				"declare request_id in it as a string input"} {
				if run.code == 0 || !strings.Contains(said, want) {
					t.Fatalf("the dispatch whose resend has %s = exit %d, stdout %q, stderr %q; want a failure that says %q", name, run.code, run.stdout, run.stderr, want)
				}
			}

			next := ghRelayRun(t, env, args...)

			seen := proxy.relayTake()
			posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
			lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
			if len(posts) != 1 || len(lists) != 0 || next.code != 0 || !strings.Contains(next.stdout, `"workflow_run_id":905`) {
				t.Fatalf("the next identical dispatch sent %d dispatches, listed %d times and = exit %d, stdout %q, stderr %q; want one dispatch, no list and run 905",
					len(posts), len(lists), next.code, next.stdout, next.stderr)
			}
			if ghRelayDispatchInputs(t, posts[0])["request_id"] != "" {
				t.Fatalf("the next dispatch's inputs = %v, want the agent's own alone: the workflow no longer takes the key", ghRelayDispatchInputs(t, posts[0]))
			}
		})
	}
}

func TestAnUnkeyedResendAfterAFailedReadHoldsNoKeyedDispatch(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	declared := ghRelayFileReply(ghRelayWorkflowText(true))
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml?*",
		declared, ghRelayReply{Status: 500, Body: `{"message":"Server Error"}`}, declared)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 422, Body: `{"message":"Unexpected inputs provided: [\"request_id\"]"}`},
		ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":906}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	run := ghRelayRun(t, env, args...)
	refused := ghRelayJournalAttempt(t, env)

	if posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath); len(posts) != 2 || run.code == 0 || !strings.Contains(run.stdout+run.stderr, "outcome is unknown") {
		t.Fatalf("the first run sent %d dispatches and = exit %d, stderr %q; want the keyed one, the agent's own, and a failure that says the outcome is unknown",
			len(posts), run.code, run.stderr)
	}
	if strings.Contains(run.stdout+run.stderr, "declare request_id") {
		t.Fatalf("the first run's failure = %q; want no word on declaring request_id: no read showed the workflow without it", run.stderr)
	}

	next := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
	lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
	if len(posts) != 1 || len(lists) != 0 || next.code != 0 || !strings.Contains(next.stdout, `"workflow_run_id":906`) {
		t.Fatalf("the next identical dispatch sent %d dispatches, listed %d times and = exit %d, stdout %q; want one dispatch at once, no list and run 906",
			len(posts), len(lists), next.code, next.stdout)
	}
	if id := ghRelayDispatchInputs(t, posts[0])["request_id"]; id == "" || id == refused.ID {
		t.Fatalf("the next dispatch's request_id = %q, want an id of its own, not the refused attempt's %s", id, refused.ID)
	}
}

func TestADispatchDuringAnUnkeyedResendIsJournaledAsNoKeyedAttempt(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true, false)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	resending, release := make(chan struct{}, 1), make(chan struct{})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 422, Body: `{"message":"Unexpected inputs provided: [\"request_id\"]"}`},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":914}`, Arrived: resending, After: release},
		ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":915}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	first := make(chan ghShimRun, 1)
	go func() { first <- ghRelayRun(t, env, args...) }()
	select {
	case <-resending:
	case <-time.After(time.Minute):
		close(release)
		t.Fatal("the refused dispatch's unkeyed resend did not reach GitHub")
	}
	ghRelayRun(t, env, args...)
	close(release)
	if run := testwait.Receive(t, "the refused dispatch's run", first); run.code != 0 || !strings.Contains(run.stdout, `"workflow_run_id":914`) {
		t.Fatalf("the refused dispatch = exit %d, stdout %q; want GitHub's answer to its unkeyed resend, run 914", run.code, run.stdout)
	}
	attempts := ghRelayJournalAttempts(t, env)
	next := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
	if len(posts) != 4 {
		t.Fatalf("the three dispatches sent %d, want four: the keyed one GitHub refused, its unkeyed resend, the one made during it, and the next", len(posts))
	}
	if inputs := ghRelayDispatchInputs(t, posts[2]); inputs["request_id"] != "" {
		t.Fatalf("the dispatch made during the resend carried %v, want the agent's own inputs alone", inputs)
	}
	for _, attempt := range attempts {
		if !attempt.Answered {
			t.Fatalf("the journal holds open attempt %+v after the sends of no key, want every attempt answered: no look can find a run of no key", attempt)
		}
	}
	lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
	if len(lists) != 0 || next.code != 0 || !strings.Contains(next.stdout, `"workflow_run_id":915`) {
		t.Fatalf("the next identical dispatch listed %d times and = exit %d, stdout %q; want no list and run 915", len(lists), next.code, next.stdout)
	}
}
