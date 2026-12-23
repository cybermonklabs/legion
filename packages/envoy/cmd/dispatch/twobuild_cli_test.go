//go:build twobuild

// The CLI half of the two-build suite: each build's `dispatch` command against the other build's
// server (twobuild_harness_test.go holds the harness both halves start their builds with).

package main

import (
	"bytes"
	"encoding/base64"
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
	"sync"
	"testing"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── the CLI ──────────────────────────────────────────────────────────────

// cliSession is the session both builds' CLIs act as.
const cliSession = "twobuild-cli"

// cliBuild is one build's `dispatch` command: how it is run, and what a failure calls it.
type cliBuild struct {
	name  string
	argv  []string
	input twoBuildInput
}

func (b *twoBuilds) previousCLI() cliBuild {
	return cliBuild{name: "previous build's CLI", argv: []string{"bun", b.build.path("dispatch.js")},
		input: b.build.executable().input}
}

var twoBuildCLI struct {
	sync.Once
	path string
	err  error
}

// currentCLI is this tree's `dispatch` command: the bundle the target declares
// (currentCLIVariable), or else the one build-dispatch-cli.sh bundles once from the checkout.
func (b *twoBuilds) currentCLI(t *testing.T) cliBuild {
	t.Helper()
	checkout := b.executable.input.Directory
	builder, directory := "build-dispatch-cli.sh", checkout
	if path, declared := declaredCurrentFile(t, currentCLIVariable); declared {
		twoBuildCLI.Do(func() { twoBuildCLI.path = path })
		builder, directory = bazelBuilder, filepath.Dir(path)
	}
	twoBuildCLI.Do(func() {
		// testtmp can end the row; a completed Once must still leave later rows an error.
		twoBuildCLI.err = errors.New("the current CLI build did not finish")
		// Bun interprets '?' and '\\' in module paths.
		base := filepath.Dir(testtmp.Without(t, "", "?\\"))
		script := filepath.Join(checkout, "..", "..", "..", "envoy-client", "scripts", "build-dispatch-cli.sh")
		ctx := testwait.Context(t)
		// A sibling survives the selecting row's cleanup; TestMain removes it after all rows.
		dir, err := os.MkdirTemp(base, "twobuild-cli-")
		if err != nil {
			twoBuildCLI.err = err
			return
		}
		twoBuildCLIDir = dir
		cmd := exec.CommandContext(ctx, "bash", script, dir)
		cmd.Dir = checkout
		if output, err := cmd.CombinedOutput(); err != nil {
			twoBuildCLI.err = fmt.Errorf("bundle the current CLI: %w\n%s", err, output)
			return
		}
		twoBuildCLI.path = filepath.Join(dir, "dispatch.js")
		twoBuildCLI.err = nil
	})
	if twoBuildCLI.err != nil {
		t.Fatal(twoBuildCLI.err)
	}
	keepTwoBuildCurrentBuild(t, "dispatch.js", twoBuildCLI.path, builder, directory, b.executable.input.CheckoutCommit)
	// The bundle is no control, whichever server this pair runs: its input takes the server's
	// source and commit, never the server's Control.
	input := twoBuildInput{Directory: checkout, CheckoutCommit: b.executable.input.CheckoutCommit}
	return cliBuild{name: "current build's CLI", argv: []string{"bun", twoBuildCLI.path}, input: input}
}

// cliRun is one run of a CLI.
type cliRun struct {
	code           int
	stdout, stderr string
}

func (r cliRun) String() string {
	return fmt.Sprintf("exit %d\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
}

// program is the program a run of the CLI starts: argv's first as hosttool.Path names it.
func (c cliBuild) program(t *testing.T) string {
	t.Helper()
	program, err := hosttool.Path(c.argv[0])
	if err != nil {
		t.Fatalf("%s runs under %s: %v", c.name, c.argv[0], err)
	}
	return program
}

// run runs the CLI against server with args. Its environment is written here, never inherited:
// a Legion pane exports its own Dispatch's URL and token, which the command would otherwise use.
// HOME and DISPATCH_STATE_DIR are home, so it reads no developer's envoy.json.
func (c cliBuild) run(t *testing.T, server *dispatchProcess, home string, args ...string) cliRun {
	t.Helper()
	component, err := twoBuildDigests.open(c.argv[1])
	if err != nil {
		t.Fatalf("measure %s's bundle: %v", c.name, err)
	}
	component.requirePath(t, c.argv[1])
	cmd := exec.CommandContext(testwait.Context(t), c.program(t), append(slices.Clone(c.argv[1:]), args...)...)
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
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", c.name, err)
	}
	err = cmd.Wait()
	component.requirePath(t, c.argv[1])
	run := cliRun{code: 0, stdout: stdout.String(), stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.code = exit.ExitCode()
	case err != nil:
		t.Fatalf("run %s %v: %v", c.name, args, err)
	}
	path, err := filepath.Abs(c.argv[1])
	if err != nil {
		t.Fatal(err)
	}
	keepTwoBuildConsumption(t, twoBuildConsumption{Kind: "cli", Input: c.input,
		Component: "dispatch.js", Path: path, SHA256: component.sha256, Measurement: "pre-post-path-identity",
		PID: cmd.Process.Pid, Address: server.url(""), ServerPID: server.Cmd.Process.Pid, ExitCode: &run.code})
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
	t.Parallel()
	builds := newTwoBuilds(t)
	// Finish the shared lane template before taking the two slots the running pair needs.
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	for _, direction := range []struct {
		cli           cliBuild
		server, other *dispatchProcess
	}{
		{builds.previousCLI(), builds.current(), builds.previous()},
		{builds.currentCLI(t), builds.previous(), builds.current()},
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
	t.Parallel()
	// day is the due date as the API writes it, a JSON string.
	const day = `"2026-12-03"`
	builds := newTwoBuilds(t)
	// The lane template is resolved; reserve the two slots the running pair needs.
	dispatchSlots.reserve(t, 2)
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

// servedRelative is the part of GET /api/v1/issues/{key} the close rows read back.
type servedRelative struct {
	Status string  `json:"status"`
	Parent *string `json:"parent"`
}

// A close that moves the open issues under the issue with it (`dispatch issue-update --status done
// --reason ... --include-children`) posts its reason as a message before it sends the status
// change. A build whose status change refuses that close to a token (403 BROWSER_SIGN_IN_REQUIRED)
// must leave no reason behind, so each CLI's close leaves the reason on the issue exactly where the
// issue and its child closed, and exits 0 exactly there.
//
// Whether the previous build takes the close from a token is read from that build itself, by the
// status change sent straight to it, so the row holds where the previous build is a release that
// refuses it and where it is this tree, which takes it. This build's CLI must then close the issue
// against the previous build exactly where that build takes it. The controls are closes every build
// takes: against the previous build, this build's CLI's close with --unlink-children posts the
// reason, closes the issue and leaves its child without a parent; against this build, its close
// with --include-children posts the reason and closes the issue and its child.
func TestACloseWithItsChildrenLeavesItsReasonOnlyWhereTheIssueClosed(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	// The lane template is resolved; reserve the two slots the running pair needs.
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "CLS")
	current.createProject(t, project, "Two builds")
	word := strings.ToLower(uniqueProjectKey(t, "twobuild"))
	home := t.TempDir()

	// family makes, through this build, an issue and one open child under it.
	family := func(name string) (parent, child string) {
		t.Helper()
		parent, _ = current.createIssueIn(t, project, name+" parent "+word, "The spec.")
		child, _ = current.createIssueIn(t, project, name+" child "+word, "The spec.")
		current.call(t, http.MethodPatch, "/api/v1/issues/"+child, jsonBody(t, map[string]string{"parent": parent}), http.StatusOK)
		return parent, child
	}
	read := func(key string) servedRelative {
		t.Helper()
		var issue servedRelative
		getJSON(t, current, "/api/v1/issues/"+key, &issue)
		return issue
	}
	reasonPosted := func(key, reason string) bool {
		t.Helper()
		return strings.Contains(string(getJSON(t, current, "/api/v1/issues/"+key+"/messages", nil)), reason)
	}
	// closeWithChildren runs cli's close of a new family with --include-children against server,
	// requires the reason, the exit and both statuses to agree, and answers whether it closed.
	closeWithChildren := func(cli cliBuild, server *dispatchProcess) bool {
		t.Helper()
		parent, child := family(cli.name)
		reason := "Closed with its children by the " + cli.name + " " + word
		run := cli.run(t, server, home, "issue-update", "--issue", parent, "--status", "done", "--reason", reason, "--include-children")
		closed, childClosed, posted := read(parent).Status == "done", read(child).Status == "done", reasonPosted(parent, reason)
		if (run.code == 0) != closed || childClosed != closed || posted != closed {
			t.Fatalf("%s against the %s: dispatch issue-update --status done --include-children left %s closed %t, its child %s closed %t and the reason posted %t:\n%s",
				cli.name, builds.buildName(server), parent, closed, child, childClosed, posted, run)
		}
		return closed
	}

	probeParent, _ := family("Probe")
	probe := previous.send(t, http.MethodPost, "/api/v1/issues/"+probeParent+"/status-change",
		jsonBody(t, map[string]any{"status": "done", "include_children": true, "actor": map[string]string{"kind": "session", "id": cliSession}}),
		agentBearer())
	var previousTakes bool
	switch {
	case probe.status == http.StatusOK:
		previousTakes = true
	case probe.status == http.StatusForbidden && probe.code() == "BROWSER_SIGN_IN_REQUIRED":
		previousTakes = false
	default:
		t.Fatalf("the %s answers a token's close of %s with its children %s, want 200 or 403 BROWSER_SIGN_IN_REQUIRED", builds.previousName(), probeParent, probe)
	}
	t.Logf("the %s takes a token's close with the issue's children: %t", builds.previousName(), previousTakes)

	currentCLI := builds.currentCLI(t)
	if closed := closeWithChildren(currentCLI, previous); closed != previousTakes {
		t.Fatalf("%s against the %s closed the issue with its children %t, want %t, as that build answers the status change", currentCLI.name, builds.previousName(), closed, previousTakes)
	}
	if !closeWithChildren(currentCLI, current) {
		t.Fatalf("%s against the %s did not close the issue with its children", currentCLI.name, builds.currentName())
	}
	closeWithChildren(builds.previousCLI(), current)

	parent, child := family("Unlinked")
	reason := "Closed without its child " + word
	currentCLI.runOK(t, previous, builds.previousName(), home, "issue-update", "--issue", parent, "--status", "done", "--reason", reason, "--unlink-children")
	if got, orphan := read(parent), read(child); got.Status != "done" || orphan.Parent != nil || !reasonPosted(parent, reason) {
		t.Fatalf("after %s's close of %s with --unlink-children against the %s, %s is %q and %s's parent is %v; the reason posted: %t",
			currentCLI.name, parent, builds.previousName(), parent, got.Status, child, orphan.Parent, reasonPosted(parent, reason))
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

const retryRollbackCommit = "6cece6d2631cdcae657df24b08c873a9acc6e08d"
const retryRecipientPreference = `return=representation; include="dispatch-recipients"`

func TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback(t *testing.T) {
	t.Parallel()
	build := openBuild(t, "DISPATCH_RETRY_ROLLBACK_BUILD", "--commit "+retryRollbackCommit)
	if build.commit != retryRollbackCommit {
		t.Fatalf("rollback build is %s, want %s", build.commit, retryRollbackCommit)
	}
	database := soloDatabase(t, build.executable())
	builds := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: currentTwoBuildExecutable(t)}
	// The rollback build alone migrated the database (soloDatabase), which its boot recorded.
	requireEarlierBuildAlone(t, database, build.commit)
	// The rollback build's template and database are resolved; reserve the two slots the
	// previous and current processes run on at once.
	dispatchSlots.reserve(t, 2)
	const commit = "1111111111111111111111111111111111111111"
	const component = "---\ntitle: API\n---\nThe API.\n"
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/arch/installation":
			_, _ = w.Write([]byte(`{"id":77,"app_slug":"twobuild","permissions":{"contents":"read"}}`))
		case r.URL.Path == "/app/installations/77/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_twobuild","expires_at":"2030-01-01T00:00:00Z"}`))
		case r.URL.Path == "/repos/acme/arch":
			// This build reads the default branch, whose map the source on main takes.
			_, _ = w.Write([]byte(`{"full_name":"acme/arch","default_branch":"main"}`))
		case strings.HasPrefix(r.URL.Path, "/repos/acme/arch/commits/"):
			if r.Header.Get("Accept") == "application/vnd.github.sha" {
				_, _ = w.Write([]byte(commit))
			} else {
				_, _ = fmt.Fprintf(w, `{"sha":%q}`, commit)
			}
		case strings.HasPrefix(r.URL.Path, "/repos/acme/arch/git/trees/") && strings.HasSuffix(r.URL.Path, ":.dispatch"):
			// This build lists .dispatch first, and the rollback build reads the subtree alone.
			_, _ = w.Write([]byte(`{"sha":"dispatch-retry","truncated":false,"tree":[{"path":"architecture","mode":"040000","type":"tree","sha":"tree-retry"}]}`))
		case strings.HasPrefix(r.URL.Path, "/repos/acme/arch/git/trees/"):
			_, _ = fmt.Fprintf(w, `{"sha":"tree-retry","truncated":false,"tree":[{"path":"api.md","mode":"100644","type":"blob","sha":"blob-retry","size":%d}]}`, len(component))
		case r.URL.Path == "/repos/acme/arch/git/blobs/blob-retry":
			_, _ = fmt.Fprintf(w, `{"content":%q,"encoding":"base64"}`, base64.StdEncoding.EncodeToString([]byte(component)))
		default:
			_, _ = w.Write([]byte("[]"))
		}
	}})
	env := githubAppEnv(t, github.URL)
	previous := builds.startPrevious(t, env)
	if _, err := database.Pool.Exec(t.Context(), `
		create table retry_wire_syncs (project text);
		create function retry_wire_sync_observed() returns trigger language plpgsql as $$
		begin
		    if new.last_sync_at is distinct from old.last_sync_at then
		        insert into retry_wire_syncs values (new.project_key);
		    end if;
		    return new;
		end;
		$$;
		create trigger retry_wire_sync_observed after update on architecture_sources
		for each row execute function retry_wire_sync_observed()
	`); err != nil {
		t.Fatal(err)
	}
	type intent struct {
		name, key, method, path, project, ask, link string
		status                                      int
		wire                                        []byte
		audience                                    string
		legacy                                      string
	}
	var intents []*intent
	send := func(process *dispatchProcess, in *intent, preferred bool) httpAnswer {
		header := asKeyed(dispatchTestLogin, in.key)
		header.Set("Accept-Encoding", "identity")
		if preferred {
			header.Set("Prefer", retryRecipientPreference)
		}
		return process.send(t, in.method, in.path, "", header)
	}
	check := func(process *dispatchProcess, in *intent, preferred, replayed, newer bool, first ...httpAnswer) {
		t.Helper()
		var answer httpAnswer
		if len(first) > 0 {
			answer = first[0]
		} else {
			answer = send(process, in, preferred)
		}
		wantStatus, wantBody := in.status, in.wire
		if newer && preferred {
			wantStatus = http.StatusOK
			wantValue := bytes.TrimSuffix(in.wire, []byte("\n"))
			if in.status == http.StatusNoContent {
				wantValue = []byte("null")
			}
			audience := in.audience
			if audience == "" {
				audience = `{"known":false,"items":[],"event_ids":[]}`
			}
			wantBody = []byte(`{"value":` + string(wantValue) + `,"write_recipients":` + audience + "}\n")
			if answer.header.Get("Preference-Applied") != retryRecipientPreference {
				t.Fatalf("%s: preferred response did not apply its preference: %v", in.name, answer.header)
			}
		} else if answer.header.Get("Preference-Applied") != "" {
			t.Fatalf("%s: unnegotiated answer applies a preference: %v", in.name, answer.header)
		}
		if answer.status != wantStatus || !bytes.Equal(answer.body, wantBody) ||
			(answer.header.Get("Idempotency-Replayed") == "?1") != replayed ||
			answer.header.Get("Idempotency-Key") != in.key || answer.header.Get("Dispatch-Canonical-Write-Value") != "" {
			t.Fatalf("%s on %s preferred=%t: %d %q %v; want status=%d body=%q replayed=%t",
				in.name, builds.buildName(process), preferred, answer.status, answer.body, answer.header, wantStatus, wantBody, replayed)
		}
		if in.link != "" && answer.header.Get("Link") != in.link {
			t.Fatalf("%s changed Link: %q -> %q", in.name, in.link, answer.header.Get("Link"))
		}
		wantType := "application/json"
		if wantStatus == http.StatusNoContent {
			wantType = ""
		}
		if answer.header.Get("Content-Type") != wantType {
			t.Fatalf("%s Content-Type=%q, want %q", in.name, answer.header.Get("Content-Type"), wantType)
		}
		vary := map[string]int{}
		for _, line := range answer.header.Values("Vary") {
			for _, member := range strings.Split(line, ",") {
				vary[strings.ToLower(strings.TrimSpace(member))]++
			}
		}
		for _, member := range []string{"accept-encoding", "dispatch-trees"} {
			if vary[member] != 1 {
				t.Fatalf("%s loses or duplicates Vary %s: %v", in.name, member, answer.header)
			}
		}
		if (newer || in.audience != "") && vary["prefer"] != 1 {
			t.Fatalf("%s Vary Prefer count=%d: %v", in.name, vary["prefer"], answer.header)
		}
		for name := range answer.header {
			if strings.HasPrefix(name, "successor value ") {
				t.Fatalf("%s exposes private metadata %q", in.name, name)
			}
		}
		var sideEffects int
		if in.ask != "" {
			if err := database.Pool.QueryRow(t.Context(), `
				select count(*) from events where type = 'ask.follower_removed' and payload->>'ask_id' = $1
			`, in.ask).Scan(&sideEffects); err != nil {
				t.Fatal(err)
			}
		} else if err := database.Pool.QueryRow(t.Context(), `select count(*) from retry_wire_syncs where project = $1`, in.project).Scan(&sideEffects); err != nil {
			t.Fatal(err)
		}
		if sideEffects != 1 {
			t.Fatalf("%s performed its side effect %d times, want once", in.name, sideEffects)
		}
	}
	create := func(process *dispatchProcess, phase, shape string, preferred, newer bool) *intent {
		t.Helper()
		project := uniqueProjectKey(t, "WIRE")
		process.createProject(t, project, "Keyed wire answers")
		in := &intent{name: fmt.Sprintf("%s/%s/preferred=%t", phase, shape, preferred), key: "wire-" + project, project: project}
		if shape == "204" {
			issue, _ := process.createIssueIn(t, project, "An ask followed once", "The spec.")
			body := process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"Which route?"}`, http.StatusCreated)
			var ask struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(body, &ask); err != nil || ask.ID == "" {
				t.Fatalf("create ask: %s (%v)", body, err)
			}
			in.ask = ask.ID
			process.call(t, http.MethodPut, "/api/v1/asks/"+in.ask+"/followers/wire-session", "", http.StatusNoContent)
			in.method, in.path, in.status = http.MethodDelete, "/api/v2/asks/"+in.ask+"/followers/wire-session", http.StatusNoContent
			in.wire = []byte{}
		} else {
			if _, err := database.Pool.Exec(t.Context(), `
				insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
				values ($1, 'acme/arch', 'main', false, 77, '{"kind":"user","id":"alice"}')
			`, project); err != nil {
				t.Fatal(err)
			}
			in.method, in.path, in.status = http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/sync", http.StatusOK
		}
		first := send(process, in, preferred)
		if first.status < 200 || first.status >= 300 || first.header.Get("Idempotency-Replayed") != "" {
			t.Fatalf("%s first write: %s", in.name, first)
		}
		in.link = first.header.Get("Link")
		if shape == "array" {
			in.wire = previous.call(t, http.MethodGet, "/api/v1/projects/"+project+"/architecture-sources", "", http.StatusOK)
			if len(in.wire) < 3 || in.wire[0] != '[' || in.wire[len(in.wire)-1] != '\n' {
				t.Fatalf("old reader's array is not newline-terminated: %q", in.wire)
			}
		}
		if newer {
			if err := database.Pool.QueryRow(t.Context(), `
				select headers -> 'successor value write recipients' ->> 0 from request_keys where idempotency_key = $1
			`, in.key).Scan(&in.audience); err != nil || !json.Valid([]byte(in.audience)) {
				t.Fatalf("%s stored no recipient metadata: %q (%v)", in.name, in.audience, err)
			}
		}
		check(process, in, preferred, false, newer, first)
		check(process, in, preferred, true, newer)
		intents = append(intents, in)
		return in
	}
	envelope := func(in *intent) {
		t.Helper()
		value, marker := json.RawMessage(in.wire), "OK"
		if in.status == http.StatusNoContent {
			value, marker = json.RawMessage("null"), "No Content"
		}
		body, err := json.Marshal(struct {
			Value      json.RawMessage `json:"value"`
			Recipients json.RawMessage `json:"write_recipients"`
		}{value, json.RawMessage(`{"known":true,"items":[],"event_ids":[]}`)})
		if err != nil {
			t.Fatal(err)
		}
		headers := http.Header{
			"Content-Type": {"application/json"}, "Vary": {"Prefer"},
			"Dispatch-Canonical-Write-Value": {marker},
		}
		if _, err := database.Pool.Exec(t.Context(), `
			update request_keys set status = 200, headers = $2, response = $3
			where idempotency_key = $1
		`, in.key, headers, append(body, '\n')); err != nil {
			t.Fatal(err)
		}
		in.audience = `{"known":true,"items":[],"event_ids":[]}`
	}
	for _, shape := range []string{"204", "array"} {
		for _, preferred := range []bool{false, true} {
			legacy := create(previous, "legacy", shape, preferred, false)
			if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(k)::text from request_keys k where idempotency_key = $1`, legacy.key).Scan(&legacy.legacy); err != nil {
				t.Fatal(err)
			}
			envelope(create(previous, "already-envelope", shape, preferred, false))
		}
	}
	// The candidate's migrate step runs while the rollback build serves, after its writes, as a
	// rollout's step does; the candidate then serves once its readiness opens.
	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, env)
	for _, in := range intents {
		if in.legacy != "" {
			var after string
			if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(k)::text from request_keys k where idempotency_key = $1`, in.key).Scan(&after); err != nil || after != in.legacy {
				t.Fatalf("%s legacy row changed during migration: %s -> %s (%v)", in.name, in.legacy, after, err)
			}
		}
		for _, preferred := range []bool{false, true} {
			check(current, in, preferred, true, true)
			check(previous, in, preferred, true, false)
		}
	}
	for _, shape := range []string{"204", "array"} {
		for _, preferred := range []bool{false, true} {
			in := create(current, "new-writer", shape, preferred, true)
			for _, retryPrefers := range []bool{!preferred, preferred} {
				check(previous, in, retryPrefers, true, false)
				check(current, in, retryPrefers, true, true)
			}
			late := create(previous, "concurrent-envelope-writer", shape, preferred, false)
			envelope(late)
			for _, retryPrefers := range []bool{false, true} {
				check(previous, late, retryPrefers, true, false)
				check(current, late, retryPrefers, true, true)
			}
		}
	}
	stop(t, current)
	for _, in := range intents {
		for _, preferred := range []bool{false, true} {
			check(previous, in, preferred, true, false)
		}
	}
	for _, shape := range []string{"204", "array"} {
		for _, preferred := range []bool{false, true} {
			in := create(previous, "rollback-writer", shape, preferred, false)
			check(previous, in, !preferred, true, false)
		}
	}
	t.Logf("rollback %s: %d intents retained exact 204/array bytes; old-to-new, new-to-old, preference changes, existing/concurrent envelopes and old-only rollback; each side effect once",
		build.commit, len(intents))
}
