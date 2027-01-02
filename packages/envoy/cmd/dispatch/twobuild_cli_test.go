//go:build twobuild

package main

import (
	"bytes"
	"context"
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
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const cliSession = "twobuild-cli"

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

func (b *twoBuilds) currentCLI(t *testing.T) cliBuild {
	t.Helper()
	checkout := b.executable.input.Directory
	builder, directory := "build-dispatch-cli.sh", checkout
	if path, declared := declaredCurrentFile(t, currentCLIVariable); declared {
		twoBuildCLI.Do(func() { twoBuildCLI.path = path })
		builder, directory = bazelBuilder, filepath.Dir(path)
	}
	twoBuildCLI.Do(func() {
		twoBuildCLI.err = errors.New("the current CLI build did not finish")
		base := filepath.Dir(testtmp.Without(t, "", "?\\"))
		script := filepath.Join(checkout, "..", "..", "..", "envoy-client", "scripts", "build-dispatch-cli.sh")
		ctx := testwait.Context(t)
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
	input := twoBuildInput{Directory: checkout, CheckoutCommit: b.executable.input.CheckoutCommit}
	return cliBuild{name: "current build's CLI", argv: []string{"bun", twoBuildCLI.path}, input: input}
}

type cliRun struct {
	code           int
	stdout, stderr string
	pid            int
}

func (r cliRun) String() string {
	return fmt.Sprintf("exit %d\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
}

func (c cliBuild) program(t *testing.T) string {
	t.Helper()
	program, err := hosttool.Path(c.argv[0])
	if err != nil {
		t.Fatalf("%s runs under %s: %v", c.name, c.argv[0], err)
	}
	return program
}

func (c cliBuild) run(t *testing.T, server *dispatchProcess, home string, args ...string) cliRun {
	t.Helper()
	return c.runAll(t, server, []string{home}, [][]string{args})[0]
}

func (c cliBuild) runAll(t *testing.T, server *dispatchProcess, homes []string, calls [][]string) []cliRun {
	t.Helper()
	component, err := twoBuildDigests.open(c.argv[1])
	if err != nil {
		t.Fatalf("measure %s's bundle: %v", c.name, err)
	}
	component.requirePath(t, c.argv[1])
	ctx, program := testwait.Context(t), c.program(t)
	type attempt struct {
		run cliRun
		err error
	}
	attempts := make([]attempt, len(calls))
	next := make(chan int)
	var workers sync.WaitGroup
	for _, home := range homes {
		workers.Go(func() {
			for index := range next {
				run, err := c.exec(ctx, program, server, home, calls[index])
				attempts[index] = attempt{run: run, err: err}
			}
		})
	}
	for index := range calls {
		next <- index
	}
	close(next)
	workers.Wait()
	component.requirePath(t, c.argv[1])
	path, err := filepath.Abs(c.argv[1])
	if err != nil {
		t.Fatal(err)
	}
	runs := make([]cliRun, len(attempts))
	for index, attempt := range attempts {
		if attempt.err != nil {
			t.Fatal(attempt.err)
		}
		runs[index] = attempt.run
		keepTwoBuildConsumption(t, twoBuildConsumption{Kind: "cli", Input: c.input,
			Component: "dispatch.js", Path: path, SHA256: component.sha256, Measurement: "pre-post-path-identity",
			PID: runs[index].pid, Address: server.url(""), ServerPID: server.Cmd.Process.Pid, ExitCode: &runs[index].code})
	}
	return runs
}

func (c cliBuild) exec(ctx context.Context, program string, server *dispatchProcess, home string, args []string) (cliRun, error) {
	cmd := exec.CommandContext(ctx, program, append(slices.Clone(c.argv[1:]), args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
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
		return cliRun{}, fmt.Errorf("start %s: %w", c.name, err)
	}
	err := cmd.Wait()
	run := cliRun{code: 0, stdout: stdout.String(), stderr: stderr.String(), pid: cmd.Process.Pid}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		run.code = exit.ExitCode()
	case err != nil:
		return run, fmt.Errorf("run %s %v: %w\nstdout:\n%s\nstderr:\n%s", c.name, args, err, run.stdout, run.stderr)
	}
	return run, nil
}

func (c cliBuild) runOK(t *testing.T, server *dispatchProcess, serverName, home string, args ...string) cliRun {
	t.Helper()
	run := c.run(t, server, home, args...)
	if run.code != 0 {
		t.Fatalf("%s against the %s: dispatch %s: %s", c.name, serverName, strings.Join(args, " "), run)
	}
	return run
}

type servedIssue struct {
	Title             string          `json:"title"`
	Status            string          `json:"status"`
	Labels            []string        `json:"labels"`
	Claim             json.RawMessage `json:"claim"`
	PrimaryArtifactID string          `json:"primary_artifact_id"`
	DueDate           json.RawMessage `json:"due_date"`
}

type servedComment struct {
	Body    string  `json:"body"`
	ReplyTo *string `json:"reply_to"`
}

var (
	uuidPattern          = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	postedCommentPattern = regexp.MustCompile(`Posted comment (` + uuidPattern.String() + `)`)
)

func TestTwoBuildsAnswerEachOthersCLI(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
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
	previous, head := builds.previousCLI(), builds.current()
	t.Run(previous.name+" reads the task records of the "+builds.buildName(head), func(t *testing.T) {
		requireCLITaskRecords(t, previous, head, builds.buildName(head))
	})
}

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

	run("issue-update", "--issue", issueKey, "--label", "alpha", "--label", "beta", "--status", "todo")
	if got := readIssue(); !slices.Equal(got.Labels, []string{"alpha", "beta"}) || got.Status != "todo" {
		t.Fatalf("after dispatch issue-update, the %s reads %s with labels %v and status %q, want [alpha beta] and todo", otherName, issueKey, got.Labels, got.Status)
	}

	retitled := "Retitled on the other build " + word
	other.call(t, http.MethodPatch, "/api/v1/issues/"+issueKey, jsonBody(t, map[string]string{"title": retitled}), http.StatusOK)
	if read := run("read", "--issue", issueKey); !strings.Contains(read.stdout, retitled) {
		t.Fatalf("dispatch read --issue %s does not show the title the %s wrote, %q:\n%s", issueKey, otherName, retitled, read)
	}

	commentBody := "A comment " + word
	commented := run("comment", "--issue", issueKey, "--body", commentBody)
	match := postedCommentPattern.FindStringSubmatch(commented.stdout)
	if match == nil {
		t.Fatalf("dispatch comment printed no comment id:\n%s", commented)
	}
	commentID := match[1]
	readBack("dispatch comment", "/api/v1/issues/"+issueKey+"/comments", commentBody)

	replyBody := "A reply " + word
	run("comment", "--issue", issueKey, "--reply-to", commentID, "--body", replyBody)
	var comments []servedComment
	getJSON(t, other, "/api/v1/issues/"+issueKey+"/comments", &comments)
	if !slices.ContainsFunc(comments, func(c servedComment) bool {
		return c.Body == replyBody && c.ReplyTo != nil && *c.ReplyTo == commentID
	}) {
		t.Fatalf("after dispatch comment --reply-to, the %s lists no reply %q to %s: %+v", otherName, replyBody, commentID, comments)
	}

	messageBody := "A message " + word
	run("message", "--issue", issueKey, "--body", messageBody)
	readBack("dispatch message", "/api/v1/issues/"+issueKey+"/comments", messageBody)

	question := "Which wave goes first for " + word + "? Recommendation: the quiet one, since it carries the least risk."
	asked := run("ask", "--issue", issueKey, "--question", question, "--option", "Quiet: The quiet region first.", "--option", "Busy: The busy region first.")
	askID := uuidPattern.FindString(asked.stdout)
	if askID == "" {
		t.Fatalf("dispatch ask printed no ask id:\n%s", asked)
	}
	readBack("dispatch ask", "/api/v1/asks/"+askID, word)

	answerBody := "The quiet region, " + word
	run("comment", "--issue", issueKey, "--reply-to-ask", askID, "--body", answerBody)
	readBack("dispatch comment --reply-to-ask", "/api/v1/asks/"+askID, answerBody)

	run("artifact", "--issue", issueKey, "--name", "notes.md", "--content", "# Notes "+word+"\n")
	readBack("dispatch artifact", "/api/v1/issues/"+issueKey+"/artifacts/notes.md/text", "Notes "+word)

	edited := "The first line, edited on the other build."
	var specs struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	getJSON(t, other, "/api/v2/issues/"+issueKey+"/artifacts?slug=spec", &specs)
	if len(specs.Items) != 1 {
		t.Fatalf("the %s lists %d documents of %s at the slug spec, want one", otherName, len(specs.Items), issueKey)
	}
	other.call(t, http.MethodPost, "/api/v2/artifacts/"+specs.Items[0].ID+"/edits",
		jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": "The first line.", "with": edited}}}), http.StatusOK)
	if read := run("doc-read", "--issue", issueKey); !strings.Contains(read.stdout, edited) {
		t.Fatalf("dispatch doc-read --issue %s does not show the edit the %s made, %q:\n%s", issueKey, otherName, edited, read)
	}

	run("doc-edit", "--issue", issueKey, "--ops-json", `[{"op":"replace","find":"The edit target.","with":"The edit landed."}]`)
	readBack("dispatch doc-edit", "/api/v1/issues/"+issueKey+"/artifacts/spec/text", "The edit landed.")

	if found := run("search", "--query", word); !strings.Contains(found.stdout, issueKey) {
		t.Fatalf("dispatch search --query %s does not find %s:\n%s", word, issueKey, found)
	}

	run("claim", "--issue", issueKey)
	if got := readIssue(); !strings.Contains(string(got.Claim), cliSession) {
		t.Fatalf("after dispatch claim, the %s reads %s's claim as %s, want the session %s", otherName, issueKey, got.Claim, cliSession)
	}

	summary := "The two-build spec for " + word + "."
	run("request-approval", "--issue", issueKey, "--summary", summary)
	readBack("dispatch request-approval", "/api/v1/issues/"+issueKey+"/asks?state=all", summary)
}

func TestThePreviousBuildKeepsADueDateItDoesNotKnow(t *testing.T) {
	t.Parallel()
	const day = `"2026-12-03"`
	builds := newTwoBuilds(t)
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

type servedRelative struct {
	Status string  `json:"status"`
	Parent *string `json:"parent"`
}

func TestACloseWithItsChildrenLeavesItsReasonOnlyWhereTheIssueClosed(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "CLS")
	current.createProject(t, project, "Two builds")
	word := strings.ToLower(uniqueProjectKey(t, "twobuild"))
	home := t.TempDir()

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
		return strings.Contains(string(getJSON(t, current, "/api/v1/issues/"+key+"/comments", nil)), reason)
	}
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

func key(t *testing.T, project, output string) string {
	t.Helper()
	found := regexp.MustCompile(`\b` + regexp.QuoteMeta(project) + `-[0-9]+\b`).FindString(output)
	if found == "" {
		t.Fatalf("no %s issue key in %q", project, output)
	}
	return found
}
