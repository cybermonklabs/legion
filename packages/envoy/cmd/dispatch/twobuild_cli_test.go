//go:build twobuild

// The CLI half of the two-build suite: each build's `dispatch` command against the other build's
// server (twobuild_harness_test.go holds the harness both halves start their builds with).

package main

// The two-build suite's CLI half runs this tree's dispatch command with bun (currentCLI),
// which loads bin/dispatch.ts and its imports: envoy-client's sources and
// cipher-client's with them, which are reads here, and some of contracts' modules, which are
// not: check-ts-filters.sh builds that entry (ci_ts_programs.py, BUNDLES), writes the
// contracts modules its bundle loads into the listed blocks of dispatch_two_builds_go,
// dispatch_two_builds and dispatch_browser and holds those blocks to them, and rule 9's second
// direction passes over those blocks' patterns.
//ci:reads packages/envoy-client/bin/dispatch.ts currentCLI runs `bun ../../../envoy-client/bin/dispatch.ts`, this tree's dispatch command
//ci:reads-set envoy_client_dep packages/envoy-client/bin/dispatch.ts, which currentCLI runs, imports src/dispatch-cli.ts

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── the CLI ──────────────────────────────────────────────────────────────

// cliSession is the session both builds' CLIs act as.
const cliSession = "twobuild-cli"

// cliBuild is one build's `dispatch` command: how it is run, and what a failure calls it.
type cliBuild struct {
	name string
	argv []string
}

func (b *twoBuilds) previousCLI() cliBuild {
	return cliBuild{name: "previous build's CLI", argv: []string{"bun", b.build.path("dispatch.js")}}
}

func currentCLI(t *testing.T) cliBuild {
	t.Helper()
	entry, err := filepath.Abs(filepath.Join("..", "..", "..", "envoy-client", "bin", "dispatch.ts"))
	if err != nil {
		t.Fatalf("resolve the current CLI: %v", err)
	}
	return cliBuild{name: "current build's CLI", argv: []string{"bun", entry}}
}

// cliRun is one run of a CLI.
type cliRun struct {
	code           int
	stdout, stderr string
}

func (r cliRun) String() string {
	return fmt.Sprintf("exit %d\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
}

// run runs the CLI against server with args. Its environment is written here, never inherited:
// a Legion pane exports its own Dispatch's URL and token, which the command would otherwise use.
// HOME and DISPATCH_STATE_DIR are home, so it reads no developer's envoy.json.
func (c cliBuild) run(t *testing.T, server *dispatchProcess, home string, args ...string) cliRun {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), c.argv[0], append(slices.Clone(c.argv[1:]), args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		// Bun keeps its runtime transpiler cache under HOME, the test's own directory here, where
		// each run would write every module it transpiles: "0" turns that cache off.
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_STATE_DIR=" + home,
		"DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + cliSession,
		"DISPATCH_URL=" + server.url(""),
		"DISPATCH_TOKEN=shutdown-test-token",
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	run := cliRun{code: 0, stdout: stdout.String(), stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.code = exit.ExitCode()
	case err != nil:
		t.Fatalf("run %s %v: %v", c.name, args, err)
	}
	return run
}

// runOK runs the CLI and fails the test unless it exits 0.
func (c cliBuild) runOK(t *testing.T, server *dispatchProcess, serverName, home string, args ...string) cliRun {
	t.Helper()
	run := c.run(t, server, home, args...)
	if run.code != 0 {
		t.Fatalf("%s against the %s: dispatch %s: %s", c.name, serverName, strings.Join(args, " "), run)
	}
	return run
}

// servedIssue is the part of GET /api/v1/issues/{key} the CLI rows read back.
type servedIssue struct {
	Title             string          `json:"title"`
	Status            string          `json:"status"`
	Labels            []string        `json:"labels"`
	Claim             json.RawMessage `json:"claim"`
	PrimaryArtifactID string          `json:"primary_artifact_id"`
	// DueDate is the member as the answer writes it, nil where the answer has none: a build before
	// due dates answers none.
	DueDate json.RawMessage `json:"due_date"`
}

// servedComment is the part of a comment of GET /api/v1/issues/{key}/comments the reply row reads
// back.
type servedComment struct {
	Body    string  `json:"body"`
	ReplyTo *string `json:"reply_to"`
}

var (
	uuidPattern          = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	postedCommentPattern = regexp.MustCompile(`Posted comment (` + uuidPattern.String() + `)`)
)

// Each build's CLI against the other build's server, which is what a release does to every agent:
// its CLI is the version its plugin shipped, and the load balancer sends each command to either
// build. Each command of a list valid for both CLIs exits 0, and its effect reads back through the
// server of the CLI's own build. A read command reads what the other server wrote just before it.
func TestTwoBuildsAnswerEachOthersCLI(t *testing.T) {
	builds := newTwoBuilds(t)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	for _, direction := range []struct {
		cli           cliBuild
		server, other *dispatchProcess
	}{
		{builds.previousCLI(), builds.current(), builds.previous()},
		{currentCLI(t), builds.previous(), builds.current()},
	} {
		t.Run(direction.cli.name+" against the "+builds.buildName(direction.server), func(t *testing.T) {
			requireCLIRoundTrip(t, direction.cli, direction.server, direction.other,
				builds.buildName(direction.server), builds.buildName(direction.other))
		})
	}
}

// requireCLIRoundTrip runs every command of the list with cli against server, and reads each effect
// back through other.
func requireCLIRoundTrip(t *testing.T, cli cliBuild, server, other *dispatchProcess, serverName, otherName string) {
	home := t.TempDir()
	project := uniqueProjectKey(t, "CLI")
	other.createProject(t, project, "Two builds")
	word := strings.ToLower(uniqueProjectKey(t, "twobuild"))
	run := func(args ...string) cliRun {
		t.Helper()
		return cli.runOK(t, server, serverName, home, args...)
	}
	readBack := func(what, path, want string) {
		t.Helper()
		if answer := getJSON(t, other, path, nil); !strings.Contains(string(answer), want) {
			t.Fatalf("after %s, the %s answers GET %s without %q:\n%s", what, otherName, path, want, answer)
		}
	}

	// issue
	title := "Two builds " + word
	created := run("issue", "--project", project, "--title", title, "--spec", "The first line.\n\nThe edit target.", "--force")
	issueKey := key(t, project, created.stdout)
	readIssue := func() servedIssue {
		t.Helper()
		var read servedIssue
		getJSON(t, other, "/api/v1/issues/"+issueKey, &read)
		return read
	}
	if got := readIssue(); got.Title != title || got.PrimaryArtifactID == "" {
		t.Fatalf("after dispatch issue, the %s reads %s as %+v, want the title %q and a spec", otherName, issueKey, got, title)
	}

	// issue-update with labels and a status
	run("issue-update", "--issue", issueKey, "--label", "alpha", "--label", "beta", "--status", "todo")
	if got := readIssue(); !slices.Equal(got.Labels, []string{"alpha", "beta"}) || got.Status != "todo" {
		t.Fatalf("after dispatch issue-update, the %s reads %s with labels %v and status %q, want [alpha beta] and todo", otherName, issueKey, got.Labels, got.Status)
	}

	// read: what the other server wrote
	retitled := "Retitled on the other build " + word
	other.call(t, http.MethodPatch, "/api/v1/issues/"+issueKey, jsonBody(t, map[string]string{"title": retitled}), http.StatusOK)
	if read := run("read", "--issue", issueKey); !strings.Contains(read.stdout, retitled) {
		t.Fatalf("dispatch read --issue %s does not show the title the %s wrote, %q:\n%s", issueKey, otherName, retitled, read)
	}

	// comment
	commentBody := "A comment " + word
	commented := run("comment", "--issue", issueKey, "--body", commentBody)
	match := postedCommentPattern.FindStringSubmatch(commented.stdout)
	if match == nil {
		t.Fatalf("dispatch comment printed no comment id:\n%s", commented)
	}
	commentID := match[1]
	readBack("dispatch comment", "/api/v1/issues/"+issueKey+"/comments", commentBody)

	// reply
	replyBody := "A reply " + word
	run("comment", "--issue", issueKey, "--reply-to", commentID, "--body", replyBody)
	var comments []servedComment
	getJSON(t, other, "/api/v1/issues/"+issueKey+"/comments", &comments)
	if !slices.ContainsFunc(comments, func(c servedComment) bool {
		return c.Body == replyBody && c.ReplyTo != nil && *c.ReplyTo == commentID
	}) {
		t.Fatalf("after dispatch comment --reply-to, the %s lists no reply %q to %s: %+v", otherName, replyBody, commentID, comments)
	}

	// message
	messageBody := "A message " + word
	run("message", "--issue", issueKey, "--body", messageBody)
	readBack("dispatch message", "/api/v1/issues/"+issueKey+"/messages", messageBody)

	// ask
	question := "Which wave goes first for " + word + "? Recommendation: the quiet one, since it carries the least risk."
	asked := run("ask", "--issue", issueKey, "--question", question, "--option", "Quiet: The quiet region first.", "--option", "Busy: The busy region first.")
	askID := uuidPattern.FindString(asked.stdout)
	if askID == "" {
		t.Fatalf("dispatch ask printed no ask id:\n%s", asked)
	}
	readBack("dispatch ask", "/api/v1/asks/"+askID, word)

	// ask answer: the reply under the question
	answerBody := "The quiet region, " + word
	run("comment", "--issue", issueKey, "--reply-to-ask", askID, "--body", answerBody)
	readBack("dispatch comment --reply-to-ask", "/api/v1/asks/"+askID, answerBody)

	// artifact write
	run("artifact", "--issue", issueKey, "--name", "notes.md", "--content", "# Notes "+word+"\n")
	readBack("dispatch artifact", "/api/v1/issues/"+issueKey+"/artifacts/notes.md/text", "Notes "+word)

	// doc-read: what the other server wrote
	edited := "The first line, edited on the other build."
	other.call(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts/spec/edits",
		jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": "The first line.", "with": edited}}}), http.StatusOK)
	if read := run("doc-read", "--issue", issueKey); !strings.Contains(read.stdout, edited) {
		t.Fatalf("dispatch doc-read --issue %s does not show the edit the %s made, %q:\n%s", issueKey, otherName, edited, read)
	}

	// doc-edit
	run("doc-edit", "--issue", issueKey, "--ops-json", `[{"op":"replace","find":"The edit target.","with":"The edit landed."}]`)
	readBack("dispatch doc-edit", "/api/v1/issues/"+issueKey+"/artifacts/spec/text", "The edit landed.")

	// search: the issue the other server retitled
	if found := run("search", "--query", word); !strings.Contains(found.stdout, issueKey) {
		t.Fatalf("dispatch search --query %s does not find %s:\n%s", word, issueKey, found)
	}

	// claim
	run("claim", "--issue", issueKey)
	if got := readIssue(); !strings.Contains(string(got.Claim), cliSession) {
		t.Fatalf("after dispatch claim, the %s reads %s's claim as %s, want the session %s", otherName, issueKey, got.Claim, cliSession)
	}

	// request-approval
	summary := "The two-build spec for " + word + "."
	run("request-approval", "--issue", issueKey, "--summary", summary)
	readBack("dispatch request-approval", "/api/v1/issues/"+issueKey+"/asks?state=all", summary)
}

// A write of the previous build keeps a due date that this tree set. On
// the database this tree migrated, its server sets an issue's due_date; the previous build's CLI,
// against the previous build's server, retitles the issue and reads it, each exiting 0; and this
// tree's read of the issue still answers the day beside the new title. A previous build that
// predates due dates knows no due_date column, so its write leaves the column as this tree wrote
// it; a later previous build carries the day through its write, so the row holds in every later
// release too. It reads nothing of the day from the previous build's own answers, which carry no
// due_date before due dates and the day after.
func TestThePreviousBuildKeepsADueDateItDoesNotKnow(t *testing.T) {
	// day is the due date as the API writes it, a JSON string.
	const day = `"2026-12-03"`
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "DUE")
	current.createProject(t, project, "Two builds")
	word := strings.ToLower(uniqueProjectKey(t, "twobuild"))
	issueKey, _ := current.createIssueIn(t, project, "Due on the current build "+word, "The spec.")
	path := "/api/v1/issues/" + issueKey
	var set servedIssue
	if answer := current.call(t, http.MethodPatch, path, `{"due_date":`+day+`}`, http.StatusOK); json.Unmarshal(answer, &set) != nil || string(set.DueDate) != day {
		t.Fatalf("the %s answers the PATCH of %s's due date with %s, want due_date %s", builds.currentName(), issueKey, answer, day)
	}

	cli, home := builds.previousCLI(), t.TempDir()
	retitled := "Retitled on the previous build " + word
	cli.runOK(t, previous, builds.previousName(), home, "issue-update", "--issue", issueKey, "--title", retitled)
	if read := cli.runOK(t, previous, builds.previousName(), home, "read", "--issue", issueKey); !strings.Contains(read.stdout, retitled) {
		t.Fatalf("%s against the %s: dispatch read --issue %s does not show the title it wrote, %q:\n%s", cli.name, builds.previousName(), issueKey, retitled, read)
	}

	var got servedIssue
	answer := getJSON(t, current, path, &got)
	if got.Title != retitled || string(got.DueDate) != day {
		t.Fatalf("after the %s retitled %s, the %s reads it with title %q and due_date %s, want %q and %s:\n%s",
			cli.name, issueKey, builds.currentName(), got.Title, got.DueDate, retitled, day, answer)
	}
}

// key is the issue key of project in what a CLI printed.
func key(t *testing.T, project, output string) string {
	t.Helper()
	found := regexp.MustCompile(`\b` + regexp.QuoteMeta(project) + `-[0-9]+\b`).FindString(output)
	if found == "" {
		t.Fatalf("no %s issue key in %q", project, output)
	}
	return found
}

// ───── ask repeats ──────────────────────────────────────────────────────────

// repeatQuestion is the question each ask-repeat row asks a second time. A copy of a question
// whole scores 1.0, above any bar the check is set to.
const repeatQuestion = "Should the nightly weighbridge cache keep the orchard build artifacts for thirty days or for seven days?"

// repeatAnswer is the person's answer to the first ask of repeatQuestion: its first line is what a
// refusal names.
const repeatAnswer = "Keep the orchard artifacts thirty days.\nSeven days lost two bisects in the last quarter."

// answeredRepeat is an answered ask as a refusal of its repeat names it: its id, its reference,
// the first line of its answer and when it was answered, as RFC 3339 in UTC to the second.
type answeredRepeat struct {
	id, ref, firstLine, answeredAt string
}

// askAsAgent opens an ask of question on path (an issue's asks route) through p as the run's agent
// session, forced past the repeat check when force is set, and answers what p answered.
func askAsAgent(t *testing.T, p *dispatchProcess, path, question string, force bool) httpAnswer {
	t.Helper()
	body := map[string]any{"question": question, "actor": map[string]string{"kind": "session", "id": cliSession}}
	if force {
		body["force"] = true
	}
	return p.send(t, http.MethodPost, path, jsonBody(t, body), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
}

// openAnsweredRepeat opens an ask of repeatQuestion on issue through p as the agent session, which
// no earlier answer refuses, and answers it there as the test's person with repeatAnswer.
func openAnsweredRepeat(t *testing.T, p *dispatchProcess, issue string) answeredRepeat {
	t.Helper()
	opened := askAsAgent(t, p, "/api/v1/issues/"+issue+"/asks", repeatQuestion, false)
	var ask struct {
		ID string `json:"id"`
	}
	if opened.status != http.StatusCreated || json.Unmarshal(opened.body, &ask) != nil || ask.ID == "" {
		t.Fatalf("the first ask of the question on %s: status %d: %s", issue, opened.status, opened.body)
	}
	answered := p.call(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
		jsonBody(t, map[string]any{"selected": []string{}, "text": repeatAnswer, "expected_edited_at": nil}), http.StatusOK)
	var read struct {
		Answer struct {
			At time.Time `json:"at"`
		} `json:"answer"`
	}
	if err := json.Unmarshal(answered, &read); err != nil || read.Answer.At.IsZero() {
		t.Fatalf("the answer to %s reads no time: %v: %s", ask.ID, err, answered)
	}
	firstLine, _, _ := strings.Cut(repeatAnswer, "\n")
	return answeredRepeat{
		id: ask.ID, ref: "dispatch://" + issue + "/ask/" + ask.ID, firstLine: firstLine,
		answeredAt: read.Answer.At.UTC().Format(time.RFC3339),
	}
}

// asksOf is the id of each ask of issue, as p lists them to the test's person.
func asksOf(t *testing.T, p *dispatchProcess, issue string) []string {
	t.Helper()
	var asks []struct {
		ID string `json:"id"`
	}
	getJSON(t, p, "/api/v1/issues/"+issue+"/asks", &asks)
	ids := make([]string, len(asks))
	for index, ask := range asks {
		ids[index] = ask.ID
	}
	return ids
}

// requireNamesTheEarlierAnswer fails the test unless what a CLI printed names the earlier ask by its
// reference, the first line of its answer, when it was answered, and `dispatch ask --force`: a
// command built before the check prints the refusal's error text, which names all four, and one
// built after prints its own lines, which name them too.
func requireNamesTheEarlierAnswer(t *testing.T, what string, run cliRun, earlier answeredRepeat) {
	t.Helper()
	printed := run.stdout + run.stderr
	for _, words := range []string{earlier.ref, earlier.firstLine, earlier.answeredAt, "dispatch ask --force"} {
		if !strings.Contains(printed, words) {
			t.Fatalf("%s names no %q:\n%s", what, words, run)
		}
	}
}

// previousHoldsTheRepeatCheck answers whether the previous build refuses a likely repeat, as its
// own route table says (GET /api/v1): from this change on, the description of POST
// /api/v1/issues/{key}/asks names POSSIBLE_REPEAT, and no build before it names that code there.
func previousHoldsTheRepeatCheck(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	var index struct {
		Routes []struct {
			Method      string `json:"method"`
			Path        string `json:"path"`
			Description string `json:"description"`
		} `json:"routes"`
	}
	getJSON(t, builds.previous(), "/api/v1", &index)
	for _, route := range index.Routes {
		if route.Method == http.MethodPost && route.Path == "/api/v1/issues/{key}/asks" {
			return strings.Contains(route.Description, "POSSIBLE_REPEAT")
		}
	}
	t.Fatalf("the %s's GET /api/v1 lists no POST /api/v1/issues/{key}/asks", builds.previousName())
	return false
}

// stampedCommit is the commit go build stamped on binary (vcs.revision), or why it names none.
func stampedCommit(binary string) string {
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return "unread: " + err.Error()
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return "no vcs.revision stamped"
}

// The same repeated question, asked through this tree's command, is refused by this build, and by
// the previous build exactly where that build holds the check, which the row reads from that
// build's own route table: a release from before the check creates the repeat, and in the
// dispatch-two-builds-same lane, whose previous build is this head, both builds refuse it. A refusal
// exits 1, names the earlier ask, its answer's first line and when it was answered, and leaves the
// issue's asks as they were; a create exits 0 and adds one ask.
func TestARepeatIsRefusedByEachBuildThatHoldsTheCheck(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	holds := previousHoldsTheRepeatCheck(t, builds)
	project := uniqueProjectKey(t, "REP")
	current.createProject(t, project, "Ask repeats")
	issue, _ := current.createIssueIn(t, project, "A question asked twice", "The spec.")
	earlier := openAnsweredRepeat(t, current, issue)

	cli, home := currentCLI(t), t.TempDir()
	answered := map[*dispatchProcess]string{}
	for _, server := range []struct {
		process *dispatchProcess
		refuses bool
	}{{current, true}, {previous, holds}} {
		name := builds.buildName(server.process)
		before := len(asksOf(t, current, issue))
		run := cli.run(t, server.process, home, "ask", "--issue", issue, "--question", repeatQuestion)
		after := len(asksOf(t, current, issue))
		answered[server.process] = run.String()
		switch {
		case server.refuses && run.code != 1:
			t.Fatalf("%s against the %s, which holds the repeat check, asked the question %s answered, want exit 1:\n%s", cli.name, name, earlier.ref, run)
		case server.refuses && after != before:
			t.Fatalf("the %s refused the repeat, and %s holds %d asks after it, want the %d before", name, issue, after, before)
		case server.refuses:
			requireNamesTheEarlierAnswer(t, cli.name+"'s refusal by the "+name, run, earlier)
		case run.code != 0 || after != before+1:
			t.Fatalf("%s against the %s, which holds no repeat check, want exit 0 and one ask more than the %d %s held; %s holds %d:\n%s", cli.name, name, before, issue, issue, after, run)
		}
	}
	t.Logf("previous build %s (holds the check: %t) answered:\n%s\ncurrent build %s answered:\n%s",
		builds.build.commit, holds, answered[previous], stampedCommit(builds.binary), answered[current])
}

// This tree's `dispatch ask --force` against the previous build creates the ask: a build without
// the repeat check ignores the member, and one with it takes it as a force, recording on the ask
// the earlier answer it went past.
func TestThisTreesForcedAskIsCreatedByThePreviousBuild(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	holds := previousHoldsTheRepeatCheck(t, builds)
	project := uniqueProjectKey(t, "FRC")
	current.createProject(t, project, "Forced asks")
	issue, _ := current.createIssueIn(t, project, "A question forced past its answer", "The spec.")
	earlier := openAnsweredRepeat(t, current, issue)

	before := asksOf(t, previous, issue)
	cli := currentCLI(t)
	run := cli.run(t, previous, t.TempDir(), "ask", "--issue", issue, "--question", repeatQuestion, "--force")
	if run.code != 0 {
		t.Fatalf("%s against the %s: dispatch ask --force, want exit 0:\n%s", cli.name, builds.previousName(), run)
	}
	var created []string
	for _, id := range asksOf(t, previous, issue) {
		if !slices.Contains(before, id) {
			created = append(created, id)
		}
	}
	if len(created) != 1 {
		t.Fatalf("the %s holds %d new asks on %s after the forced ask, want 1: %v", builds.previousName(), len(created), issue, created)
	}
	var read struct {
		Forced *struct {
			Past []struct {
				Ref string `json:"ref"`
			} `json:"past"`
		} `json:"forced"`
	}
	answer := getJSON(t, previous, "/api/v1/asks/"+created[0], &read)
	switch {
	case holds && (read.Forced == nil || len(read.Forced.Past) != 1 || read.Forced.Past[0].Ref != earlier.ref):
		t.Fatalf("the %s holds the check and reads the forced ask with no forced record of %s: %s", builds.previousName(), earlier.ref, answer)
	case !holds && read.Forced != nil:
		t.Fatalf("the %s holds no check and reads the forced ask with a forced record: %s", builds.previousName(), answer)
	}
	t.Logf("the %s (holds the check: %t) created %s:\n%s", builds.previousName(), holds, created[0], answer)
}

// nearCopyAskRow is the part of one near-copy check row the foreign-match row reads: the ask it
// let in, the parent it names, and each candidate with its score.
type nearCopyAskRow struct {
	ID                   string                         `json:"id"`
	Ask                  *string                        `json:"ask"`
	Parent               *string                        `json:"parent"`
	Candidates           []model.NearCopyCheckCandidate `json:"candidates"`
	RestrictedCandidates []model.NearCopyCheckCandidate `json:"restricted_candidates"`
}

// makeProjectPrivate gives project to owner and makes it private, in one transaction on the
// database both builds serve. No route of either build sets a project's visibility, so the row
// writes it as the API's own tests do (access.SetOwner and access.SetVisibility), and each build
// reads it live, as every request's viewer is read (access.Resolve).
func makeProjectPrivate(t *testing.T, builds *twoBuilds, project, owner string) {
	t.Helper()
	ctx := context.Background()
	tx, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write of %s: %v", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	by := model.Actor{Kind: "user", ID: owner}
	broker := events.NewBroker()
	if _, _, err := access.SetOwner(ctx, tx, broker, project, owner, by); err != nil {
		t.Fatalf("give %s to %s: %v", project, owner, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, broker, project, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write of %s: %v", project, err)
	}
}

// This build records a forced ask past an answer on a parent in another project, a match the check
// keeps out of the ask's own record (restricted_candidates alone, never forced.past), and that
// project is then made private. A person who sees only the child's project reads, through the
// previous build serving the same database, the child's events and the near-copy-check routes that
// build serves, and through this build its four near-copy-check routes: none answers the earlier
// ask's id, reference or first line, or the score of that match, and none names the parent as the
// forced ask's row's parent or in that ask's ask.opened event. The parent's key stands in the
// child's own record of its parent, which is no part of the forced ask, so the row reads the key in
// those two places alone.
func TestThePreviousBuildServesNoForeignMatchOfAForcedAsk(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	parentProject, childProject := uniqueProjectKey(t, "PRV"), uniqueProjectKey(t, "PUB")
	current.createProject(t, parentProject, "A parent project")
	current.createProject(t, childProject, "A child project")
	parent, _ := current.createIssueIn(t, parentProject, "A parent in another project", "The spec.")
	created := current.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": childProject, "title": "A child under that parent", "spec": "The spec.", "parent": parent, "force": true,
	}), http.StatusCreated)
	var child struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &child); err != nil || child.Key == "" {
		t.Fatalf("create the child of %s: %v: %s", parent, err, created)
	}
	earlier := openAnsweredRepeat(t, current, parent)

	// The agent token sees every public project, the parent's among them while it is public, so the
	// check finds the parent's answer; a match of another project is restricted, whoever reads it.
	asksPath := "/api/v1/issues/" + child.Key + "/asks"
	if refused := askAsAgent(t, current, asksPath, repeatQuestion, false); refused.status != http.StatusConflict || !strings.Contains(string(refused.body), earlier.ref) {
		t.Fatalf("the %s's check of the repeat on %s: status %d, want 409 POSSIBLE_REPEAT naming %s: %s", builds.currentName(), child.Key, refused.status, earlier.ref, refused.body)
	}
	forced := askAsAgent(t, current, asksPath, repeatQuestion, true)
	var ask struct {
		ID string `json:"id"`
	}
	if forced.status != http.StatusCreated || json.Unmarshal(forced.body, &ask) != nil || ask.ID == "" {
		t.Fatalf("the forced ask on %s: status %d: %s", child.Key, forced.status, forced.body)
	}
	var written struct {
		Checks []nearCopyAskRow `json:"checks"`
	}
	getJSON(t, current, "/api/v1/near-copy-checks?project="+childProject, &written)
	rowID := ""
	for _, row := range written.Checks {
		if row.Ask != nil && *row.Ask == ask.ID {
			rowID = row.ID
			if len(row.RestrictedCandidates) != 1 || row.RestrictedCandidates[0].Key != earlier.ref {
				t.Fatalf("the forced ask's near-copy row holds restricted candidates %+v, want %s alone", row.RestrictedCandidates, earlier.ref)
			}
		}
	}
	if rowID == "" {
		t.Fatalf("the %s's near-copy record of %s holds no row of the forced ask %s", builds.currentName(), childProject, ask.ID)
	}
	makeProjectPrivate(t, builds, parentProject, dispatchTestLogin)

	const reader = "bob"
	secrets := []string{earlier.id, earlier.ref, earlier.firstLine}
	for _, read := range []struct {
		process *dispatchProcess
		path    string
		// rows reads the near-copy rows of an answer of the route; nil for the events route.
		rows func([]byte) ([]nearCopyAskRow, error)
	}{
		{previous, "/api/v1/issues/" + child.Key + "/events?limit=200", nil},
		{previous, "/api/v1/near-copy-checks?project=" + childProject, nearCopyPageRows("checks")},
		{previous, "/api/v1/near-copy-checks/" + rowID, nearCopyItemRow},
		{current, "/api/v1/near-copy-checks?project=" + childProject, nearCopyPageRows("checks")},
		{current, "/api/v1/near-copy-checks/" + rowID, nearCopyItemRow},
		{current, "/api/v2/projects/" + childProject + "/near-copy-checks", nearCopyPageRows("items")},
		{current, "/api/v2/near-copy-checks/" + rowID, nearCopyItemRow},
	} {
		name := builds.buildName(read.process)
		answer := read.process.send(t, http.MethodGet, read.path, "", asUser(reader))
		if read.process == previous && read.rows != nil && answer.status == http.StatusNotFound {
			t.Logf("the %s answers GET %s 404, a build before that route: %s", name, read.path, answer.body)
			continue
		}
		if answer.status != http.StatusOK {
			t.Fatalf("%s's GET %s through the %s: status %d: %s", reader, read.path, name, answer.status, answer.body)
		}
		for _, secret := range secrets {
			if strings.Contains(string(answer.body), secret) {
				t.Fatalf("%s's GET %s through the %s answers %q of the private parent's answer: %s", reader, read.path, name, secret, answer.body)
			}
		}
		if read.rows == nil {
			requireNoParentInTheForcedEvent(t, name, read.path, answer.body, ask.ID, parent)
			continue
		}
		rows, err := read.rows(answer.body)
		if err != nil {
			t.Fatalf("%s's GET %s through the %s: %v: %s", reader, read.path, name, err, answer.body)
		}
		// The reader sees the child's project, so each route answers the forced ask's row: a route
		// that answered none would prove nothing of what it serves.
		seen := false
		for _, row := range rows {
			if row.ID != rowID {
				continue
			}
			seen = true
			if row.Parent != nil && *row.Parent == parent {
				t.Fatalf("%s's GET %s through the %s names the forced ask's parent %s: %s", reader, read.path, name, parent, answer.body)
			}
			if len(row.Candidates)+len(row.RestrictedCandidates) != 0 {
				t.Fatalf("%s's GET %s through the %s scores a match of the forced ask: %s", reader, read.path, name, answer.body)
			}
		}
		if !seen {
			t.Fatalf("%s's GET %s through the %s answers no row of the forced ask %s: %s", reader, read.path, name, ask.ID, answer.body)
		}
	}
}

// nearCopyPageRows reads the rows of a page of near-copy checks under member: /api/v1's `checks`,
// /api/v2's `items`.
func nearCopyPageRows(member string) func([]byte) ([]nearCopyAskRow, error) {
	return func(body []byte) ([]nearCopyAskRow, error) {
		var page map[string]json.RawMessage
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		var rows []nearCopyAskRow
		err := json.Unmarshal(page[member], &rows)
		return rows, err
	}
}

// nearCopyItemRow reads the one row of GET /api/v1/near-copy-checks/{id} and its /api/v2 twin.
func nearCopyItemRow(body []byte) ([]nearCopyAskRow, error) {
	var row nearCopyAskRow
	err := json.Unmarshal(body, &row)
	return []nearCopyAskRow{row}, err
}

// requireNoParentInTheForcedEvent fails the test unless the forced ask's ask.opened event, among
// the events answered, names no parent key.
func requireNoParentInTheForcedEvent(t *testing.T, name, path string, body []byte, askID, parent string) {
	t.Helper()
	var events []struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(body, &events); err != nil {
		t.Fatalf("GET %s through the %s: %v: %s", path, name, err, body)
	}
	found := false
	for _, event := range events {
		if event.Type != "ask.opened" || !strings.Contains(string(event.Payload), askID) {
			continue
		}
		found = true
		if strings.Contains(string(event.Payload), parent) {
			t.Fatalf("GET %s through the %s: the forced ask's ask.opened names %s: %s", path, name, parent, event.Payload)
		}
	}
	if !found {
		t.Fatalf("GET %s through the %s holds no ask.opened of the forced ask %s: %s", path, name, askID, body)
	}
}
