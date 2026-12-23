package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
)

// goldenRecordCommand is the command, run from the repository's root, that recorded both goldens
// at goldenRecorderCommit, each naming base as the commit whose server answered it: the
// collaborators parity golden, which TestRecordTheCollaboratorsParityGoldens recorded, and the
// agents list golden, which TestTheAgentsListAnswersTheSameBytes recorded. Each recorder is
// deleted once its golden is committed: run at any later head, it would record that head's own
// answers under a base that did not answer them. The run needs a test database
// (DISPATCH_TEST_DATABASE_URL), as every test of this package does.
func goldenRecordCommand(base string) string {
	return "cd packages/envoy && DISPATCH_RECORD_GOLDENS=1 DISPATCH_RECORD_BASE=" + base +
		" go test -count=1 -v -run '^(TestRecordTheCollaboratorsParityGoldens|TestTheAgentsListAnswersTheSameBytes)$' ./internal/dispatch/api/"
}

// goldenRecorderCommit is the commit the goldens were recorded at (goldenRecordCommand): the base
// 5da5c22c plus the two recorders. It is an ancestor of the pull request's head, so after the
// squash merge `git fetch origin pull/6804/head` reaches it.
const goldenRecorderCommit = "6d15ed3e7f87"

// readGolden decodes the golden at path into golden, failing t when there is none: a golden is
// recorded at goldenRecorderCommit (goldenRecordCommand) and committed, so a missing one is a test
// that cannot compare anything.
func readGolden(t *testing.T, path string, golden any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s is missing: it is recorded at commit %s, the base plus the recorders (`git fetch origin pull/6804/head` reaches it), with %s, and committed",
			path, goldenRecorderCommit, goldenRecordCommand("5da5c22c384523dc03c95239debba563dee69f17"))
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(raw, golden); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

// readGoldenBodies reads each target of targets through handler as alice, failing t unless it
// answers 200, and answers each body byte for byte under its key, the route a golden names it by.
func readGoldenBodies(t *testing.T, handler http.Handler, targets map[string]string) map[string]string {
	t.Helper()
	bodies := make(map[string]string, len(targets))
	for route, target := range targets {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		bodies[route] = response.Body.String()
	}
	return bodies
}

// bodyDifference says how the body got differs from the body want, both JSON: the first line
// where the two part once each is indented, and then both, indented, so a reader sees which key
// moved.
func bodyDifference(got, want string) string {
	gotText, wantText := indentedJSONBody(got), indentedJSONBody(want)
	gotLines, wantLines := strings.Split(gotText, "\n"), strings.Split(wantText, "\n")
	line := 0
	for line < len(gotLines) && line < len(wantLines) && gotLines[line] == wantLines[line] {
		line++
	}
	lineOf := func(lines []string) string {
		if line < len(lines) {
			return strconv.Quote(lines[line])
		}
		return "the end of the body"
	}
	parting := fmt.Sprintf("they part at indented line %d: got %s, want %s", line+1, lineOf(gotLines), lineOf(wantLines))
	if gotText == wantText {
		parting = "they hold the same JSON, spaced or ended differently"
	}
	return parting + "\ngot:\n" + gotText + "\nwant:\n" + wantText
}

// indentedJSONBody is body indented two spaces a level, or body itself where it is not JSON.
func indentedJSONBody(body string) string {
	var indented bytes.Buffer
	if err := json.Indent(&indented, []byte(body), "", "  "); err != nil {
		return body
	}
	return indented.String()
}
