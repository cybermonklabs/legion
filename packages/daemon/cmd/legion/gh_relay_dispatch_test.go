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
)

// ghRelayDispatchPath is the dispatch route of the workflow the dispatch tests send: by its id, as
// `gh workflow run` names it.
const ghRelayDispatchPath = "/repos/acme/widgets/actions/workflows/4242/dispatches"

// ghRelayWorkflowAt has the fake answer the reads of workflow 4242, whose file is
// .github/workflows/e2e.yaml, and of that file at any ref: a workflow_dispatch that declares
// request_id beside its own input, with a run-name that carries it into the run's title, where
// declares says so, and its own input alone where not. Each read of the file takes the next of
// declares, and the last repeats, so a workflow can change between the relay's reads of it.
func ghRelayWorkflowAt(proxy *captureProxy, declares ...bool) {
	files := make([]string, len(declares))
	for i, takes := range declares {
		files[i] = ghRelayWorkflowText(takes)
	}
	ghRelayWorkflowFile(proxy, files...)
}

// ghRelayWorkflowText is workflow 4242's file (ghRelayWorkflowAt), declaring request_id where
// declares says so.
func ghRelayWorkflowText(declares bool) string {
	inputs, title := "      script:\n        type: string\n", ""
	if declares {
		inputs += "      request_id:\n        type: string\n"
		title = "run-name: ${{ inputs.request_id && format('{0} · {1}', github.workflow, inputs.request_id) || '' }}\n"
	}
	return "name: E2E proofs\n" + title + "on:\n  workflow_dispatch:\n    inputs:\n" + inputs + "jobs: {}\n"
}

// ghRelayWorkflowFile has the fake answer the reads of workflow 4242, whose file is
// .github/workflows/e2e.yaml, and of that file at any ref, with files, one a read and the last
// repeating.
func ghRelayWorkflowFile(proxy *captureProxy, files ...string) {
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242",
		ghRelayReply{Status: 200, Body: `{"id":4242,"path":".github/workflows/e2e.yaml"}`})
	replies := make([]ghRelayReply, len(files))
	for i, file := range files {
		replies[i] = ghRelayFileReply(file)
	}
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml?*", replies...)
}

// ghRelayFileReply is GitHub's answer to a read of file through the contents API.
func ghRelayFileReply(file string) ghRelayReply {
	return ghRelayReply{Status: 200, Body: fmt.Sprintf(`{"content":%q,"encoding":"base64"}`, base64.StdEncoding.EncodeToString([]byte(file)))}
}

// ghRelayDispatchInputs is the inputs of a dispatch the fake was sent.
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

// GitHub's workflow dispatch takes no idempotency key, and a dispatch whose answer never reached
// gh cannot be told from one GitHub never took. Where the workflow declares a request_id input at
// the ref, the relay sends it, an id of the attempt's own, and journals the attempt. The workflow's
// run-name carries that id into its run's title. A dispatch of the same session, workflow, ref and
// inputs whose earlier attempt has no answer lists the workflow's dispatched runs at the ref since
// a minute before that attempt, and binds the lowest run whose title holds the id: it answers gh
// with that run as GitHub answers the send the relay made, which asked for the run, so with the
// run's workflow_run_id, run_url and html_url even where gh's own body, as a `gh api` dispatch
// writes it, asked for none, and it sends nothing again. A relay that answered such a dispatch
// with a 204 would leave the agent to find the run itself. The control: a deliberate second
// dispatch after an answered one goes through, with an id of its own.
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

// A dispatch whose answer was lost may have started its run, so a run of the same dispatch that
// finds its journaled attempt does not send it again. It looks for the run by the attempt's key
// until that send is 3 minutes old. Where no run's title holds the key, or GitHub refuses the read
// of its run list, it fails gh's call with the key, which the agent can look for in run titles, and
// it dispatches nothing. That answer settles the attempt, so the agent's next identical dispatch,
// made knowing the outcome is unknown, goes out at once under an id of its own and lists nothing.
// A relay that dispatched again where its look found no run would start the workflow twice
// wherever GitHub's list lagged past the look.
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

			// The lost send is past the bound of the look, so the run again looks once.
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

// A session's journal that does not parse holds no attempt the relay can read, so it starts empty,
// and a run of a dispatch whose answer was lost finds no attempt to look for and dispatches again,
// which can start a second run. The relay says so on standard error, naming the journal's file, as
// it does when the journal cannot be written. A relay that reset the journal with no word would
// leave the agent no sign that its retry may have started the workflow twice.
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

// gh can go away while the relay looks for a lost dispatch's run: a tool's time limit, a SIGTERM,
// a pane closing. gh then reads no answer, so the relay sends nothing and settles nothing: the
// attempt stays open, and the next run of the same command looks for the run again and answers
// with it. A relay that settled the attempt of a call gh had left would send that next run as a
// new dispatch, which could start a second run.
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

	// The lost send is past the bound of the look, so the cut run reads once, and GitHub answers
	// that read after gh's own 20 s wait: gh goes away while the relay reads.
	ghRelayAgeJournal(t, env, ghKeyedLag+5*time.Second)
	named := fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":901,"display_title":"E2E proofs · %s",`+
		`"url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}]}`, id)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*",
		ghRelayReply{Status: 200, Body: `{"total_count":0,"workflow_runs":[]}`, Delay: 25 * time.Second}, ghRelayReply{Status: 200, Body: named})
	cut := ghRelayRun(t, env, args...)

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

// GitHub answers a dispatch with the run it started where the dispatch asks for it
// (return_run_details), as gh's own `gh workflow run` does and a `gh api` dispatch need not. So
// the relay asks for it on every keyed dispatch in API version 2022-11-28, which GitHub takes for
// a request that names no version, whatever the agent's body asked, and gh gets the run GitHub
// returned, its workflow_run_id, run_url and html_url, with no read of the workflow's runs. A
// relay that sent the body as the agent wrote it would hand gh GitHub's 204, and leave the agent
// to find its run in a list that lags. A role armed with the airlock sends the relay's own reads
// of the workflow through it, as it sends gh's dispatch (ghKeyedRead); where the airlock refuses
// such a read on its own, before any of it left, the read goes direct with the directory's token,
// and so does the rest of the call.
func TestADispatchGitHubAnswersIsAnsweredWithTheRunGitHubReturned(t *testing.T) {
	t.Parallel()
	const workflow = "/repos/acme/widgets/actions/workflows/4242"
	for name, tc := range map[string]struct {
		body    string
		headers http.Header
		version string
		// route is the call's route where the role is armed with the airlock, "" for a role that
		// is not.
		route string
	}{
		"gh's body asks for nothing":       {body: `{"ref":"main","inputs":{"script":"child-adoption"}}`, version: ghRunDetailsVersion},
		"the request names no API version": {body: `{"ref":"main","inputs":{"script":"child-adoption"}}`, headers: http.Header{"X-Github-Api-Version": nil}},
		"the agent's body asks for no run": {body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":false}`, version: ghRunDetailsVersion},
		"the role is armed with the airlock": {body: `{"ref":"main","inputs":{"script":"child-adoption"}}`, version: ghRunDetailsVersion,
			route: ghRouteAirlockWord},
		"the airlock refuses the relay's read of the workflow": {body: `{"ref":"main","inputs":{"script":"child-adoption"}}`, version: ghRunDetailsVersion,
			route: ghRouteDirectFallbackWord},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			// github is the proxy that answers as GitHub: the airlock's where every request goes
			// through it, else the direct path's.
			github, airlock := proxy, (*captureProxy)(nil)
			if tc.route != "" {
				airlock = ghAirlockArmed(t, env)
			}
			switch tc.route {
			case ghRouteAirlockWord:
				github = airlock
			case ghRouteDirectFallbackWord:
				airlock.relayReplies("api.github.com", "GET", workflow, ghAirlockOwnAnswer(http.StatusServiceUnavailable, "GRANT_UNREADABLE", "false"))
			}
			ghRelayWorkflowAt(github, true)
			ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: tc.body, Headers: tc.headers})
			const run = `{"workflow_run_id":916,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/916","html_url":"https://github.com/acme/widgets/actions/runs/916"}`
			github.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 200, Details: true, Body: run})

			dispatched := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])

			seen := github.relayTake()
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
			if tc.route == "" {
				return
			}
			reads := ghRelayPosts(seen, "GET", workflow)
			want := "token ghs_acme_write"
			if tc.route == ghRouteAirlockWord {
				want = "token " + ghAirlockGrantPlaceholder
				if direct := proxy.relayTake(); len(direct) != 0 {
					t.Errorf("the direct path received %d requests, want none: every request carried the directory's token to GitHub", len(direct))
				}
			} else if refused := ghRelayPosts(airlock.relayTake(), "GET", workflow); len(refused) != 1 || refused[0].auth != "token "+ghAirlockGrantPlaceholder {
				t.Errorf("the airlock received the relay's read of the workflow as %+v, want it once with the grant's placeholder", refused)
			}
			if len(reads) != 1 {
				t.Fatalf("GitHub received the relay's read of the workflow %d times, want once", len(reads))
			}
			for _, request := range seen {
				if request.auth != want {
					t.Errorf("GitHub received %s %s with %q, want %q", request.method, request.uri, request.auth, want)
				}
			}
			lines := dispatched.lines(t)
			fallBacks := 0
			for _, line := range lines {
				fallBacks += max(0, number(line, "fallback_requests"))
			}
			final := lines[len(lines)-1]
			wantFallBacks := map[string]int{ghRouteAirlockWord: 0, ghRouteDirectFallbackWord: 1}[tc.route]
			if final["route"] != tc.route || final["marked"] != true || final["armed"] != true || fallBacks != wantFallBacks {
				t.Errorf("the call's last line = %v with %d fallback requests in all, want route %s, marked and armed, and %d", final, fallBacks, tc.route, wantFallBacks)
			}
		})
	}
}

// GitHub's API version 2026-03-10 removed return_run_details and answers every dispatch with its
// run, so the relay asks for it only in an earlier version: a dispatch gh sends in that version
// goes with the agent's own fields and the key alone. A relay that added a parameter the version
// removed could have GitHub refuse the dispatch for a field the agent never wrote.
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

// A workflow that declares no request_id input at the ref is dispatched as before, with no key:
// GitHub refuses a dispatch that carries an input the workflow does not declare. The relay reads
// the workflow's file at the ref once, and a second dispatch at that ref reads nothing again.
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

// The relay finds a keyed dispatch's run by its title, so a workflow is keyed only where its
// run-name carries inputs.request_id. One that declares the input without such a run-name is
// dispatched as before, with the agent's own inputs alone: a key there could never find its run,
// and a value the agent never asked for would reach an input that may mean something of its own.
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

// Two identical dispatches of one session that run at the same moment are two dispatches: the
// relay holds a lock on an attempt while it is being sent, so the second, finding the first's
// attempt held, gets a request_id of its own and goes out at once, and GitHub starts two runs. A
// relay that took the first's attempt in flight for a lost one would hold the second and answer it
// with the first's run, so an agent asking for two runs would get one.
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
	a, b := <-runs, <-runs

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

// GitHub's run list lags a dispatch it has taken, so a run of a dispatch again whose run the
// first list does not name waits and lists again before it answers. A run that answered on the
// first list that named no run would tell the agent the outcome is unknown of a run GitHub had
// started.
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

// A workflow that lost its request_id input since the relay read it refuses the keyed dispatch
// with 422, and GitHub made no run of it. The relay reads the workflow's file at the ref again,
// finds the key no longer taken, keeps that read, sends the agent's own body once without the key,
// and answers gh with GitHub's answer to that send. A relay that passed the 422 on would refuse
// the agent's dispatch for a key the agent never asked for. A role armed with the airlock sends
// that send through it too, with the grant's placeholder, as it sends every request of the call.
func TestAKeyedDispatchGitHubRefusesIsSentAgainWithoutTheKey(t *testing.T) {
	t.Parallel()
	for _, armed := range []bool{false, true} {
		t.Run(fmt.Sprintf("armed=%t", armed), func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			// github is the proxy that answers as GitHub: the airlock's where the role is armed.
			github := proxy
			if armed {
				github = ghAirlockArmed(t, env)
			}
			ghRelayWorkflowAt(github, true, false)
			ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
			github.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
				ghRelayReply{Status: 422, Body: `{"message":"Unexpected inputs provided: [\"request_id\"]"}`},
				ghRelayReply{Status: 200, Body: `{"workflow_run_id":903}`})

			run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])
			refused := ghRelayJournalAttempt(t, env)
			first := github.relayTake()
			// The relay keeps its read of the workflow made after the refusal, so the dispatch after
			// it reads the workflow's file no more.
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
			if run.code != 0 || !strings.Contains(run.stdout, `"workflow_run_id":903`) {
				t.Fatalf("the dispatch = exit %d, stdout %q, stderr %q; want exit 0 and GitHub's answer to the unkeyed send", run.code, run.stdout, run.stderr)
			}
			if !refused.Answered {
				t.Fatalf("the refused attempt = %+v, want it answered: GitHub made no run of a dispatch it refused", refused)
			}
			seen := github.relayTake()
			reads := len(ghRelayPosts(seen, "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml"))
			lists := len(ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs"))
			nextPosts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
			if reads != 0 || lists != 0 || next.code != 0 || len(nextPosts) != 1 || ghRelayDispatchInputs(t, nextPosts[0])["request_id"] != "" {
				t.Fatalf("the dispatch after the refusal read the workflow's file %d times, listed %d times, sent %d dispatches and exited %d; want no read, no list, one unkeyed dispatch and exit 0",
					reads, lists, len(nextPosts), next.code)
			}
			if !armed {
				return
			}
			for _, request := range append(first, seen...) {
				if request.auth != "token "+ghAirlockGrantPlaceholder {
					t.Errorf("the airlock received %s %s with %q, want the grant's placeholder", request.method, request.uri, request.auth)
				}
			}
			if direct := proxy.relayTake(); len(direct) != 0 {
				t.Errorf("the direct path received %d requests, want none: the send again went through the airlock too", len(direct))
			}
		})
	}
}

// A keyed dispatch GitHub refuses with 422 for the agent's own input, at a ref where the workflow
// still takes the key, is the agent's own fault: the relay reads the workflow's file again, finds
// request_id still declared, and hands gh GitHub's 422 as it is, sending nothing without the key.
// A relay that sent the agent's body again would dispatch twice for a refusal it cannot change.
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

// The relay keys a dispatch only where the workflow declares request_id as a string input, its
// type left out or string: the attempt's id is a string, and an input of another type (a choice,
// a number) would make GitHub refuse the dispatch with a 422 that names request_id, an input the
// agent never wrote. Such a workflow is dispatched as before, with the agent's own inputs alone.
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

// A request_id declared with no type is a string, as GitHub takes an input with none, so its
// workflow is keyed.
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

// GitHub answers a dispatch it refused below 500 — 401, 403, 404, and a 422 for a missing input of
// the workflow's own — and it made no run of it. That settles the attempt, so the same command
// again dispatches at once, under an id of its own, and lists no runs: a relay that left the
// attempt open would hold the agent's gh for minutes, reading a list GitHub cannot fill.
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

// A dispatch refused for a key its workflow no longer takes goes out again as the agent wrote it,
// with no request_id, so its run's title carries no id and no look could tell its run from another
// agent's. Where that resend's answer is lost, or GitHub answers it with a 5xx, the call that sent
// it fails with an answer of the relay's: the outcome is unknown, a run may have started, where to
// look (gh run list --workflow <w> --event workflow_dispatch), and GitHub's 422, which names the
// request_id input the workflow would need. The relay records nothing that holds the next identical
// dispatch, which goes out at once.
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
			// The new read showed the workflow no longer takes the key, so the message tells the
			// agent what the workflow would need to have its dispatches keyed.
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

// A 422 to a keyed dispatch whose workflow the relay cannot read again may be the key's fault, so
// the dispatch goes again without the key, and that send's lost answer fails the call as above. No
// read showed the workflow without the key, so the message does not tell the agent to declare
// request_id: the workflow may declare it already, and the 422 be the agent's own. The workflow
// still takes the key, so the next identical dispatch is keyed: it takes an id of its own and goes
// out at once. A relay that left the refused attempt open would have that dispatch look for a run
// of that id, which no send made, for up to 3 minutes, and then answer that its outcome is unknown
// rather than dispatch.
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

// An identical dispatch made while a refused dispatch's unkeyed resend is in flight finds the
// workflow's fresh read, which takes no key, and goes out as the agent wrote it with nothing
// journaled: the relay records no keyed attempt for a send that carried no key, whose run's title
// no look could find. Its lost answer then leaves no attempt open, and the next identical dispatch
// goes out at once. A relay that journaled it as keyed would have a later run of it look for a
// title that cannot exist, for up to 3 minutes.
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
	if run := <-first; run.code != 0 || !strings.Contains(run.stdout, `"workflow_run_id":914`) {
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
