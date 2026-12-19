package main

//ci:reads packages/envoy/internal/dispatch/api/testdata/cut-request-lines.txt TestTheCountFilterFindsTheServersTokenLineAndCutcountCountsIt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// cutRequestLinesFixture is the request line the server's own handler chain wrote for each shape
// of line the count reads, which api's TestCaptureCutRequestLineFixtures captures and holds the
// file to, from this package.
var cutRequestLinesFixture = filepath.Join("..", "..", "..", "api", "testdata", "cut-request-lines.txt")

// entriesPage is page number of an entries:list answer, as Cloud Logging writes it and the scan
// passes it on: one JSON object on a line, an entry for each of texts, its textPayload, and
// nextPageToken next where next is not empty.
func entriesPage(t *testing.T, number int, texts []string, next string) []byte {
	t.Helper()
	var entries []map[string]string
	for entry, text := range texts {
		entries = append(entries, map[string]string{"insertId": fmt.Sprintf("page%d-entry%d", number, entry+1), "textPayload": text})
	}
	answer := map[string]any{"entries": entries}
	if next != "" {
		answer["nextPageToken"] = next
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode page %d: %v", number, err)
	}
	return append(encoded, '\n')
}

// requestLine is a request line as the server's logger writes it, of method, route, status and
// cut, with no cut field where cut is empty, and the user agent userAgent, quoted as slog quotes
// it where it holds a space.
func requestLine(method, route, status, cut, userAgent string) string {
	line := `time=2026-12-01T09:00:00.250Z level=INFO msg="dispatch: request" method=` + method + ` route=` + route +
		` path=/api/v1/issues/ACME-1 caller_kind=user caller=alice host=example.com address=192.0.2.1 peer=192.0.2.1 user_agent=` + userAgent +
		` status=` + status + ` elapsed_ms=0 bytes=0 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0`
	if cut != "" {
		line += ` cut=` + cut
	}
	return line
}

// writeFile writes text to a file of the test's own named name, and answers its path.
func writeFile(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// The window the tests count over, and the count's filter over it as the plan's COUNT_FILTER
// writes it, which the scan sends.
const (
	testStart  = "2026-12-01T00:00:00Z"
	testEnd    = "2026-12-02T00:00:00Z"
	testFilter = `resource.type="k8s_container" resource.labels.namespace_name="dispatch" resource.labels.container_name="envoy-dispatch" textPayload:"msg=\"dispatch: request\"" textPayload=~" cut=(as_of|token)( |$)" timestamp>="2026-12-01T00:00:00Z" timestamp<"2026-12-02T00:00:00Z"`
)

// window is the flags that name the tests' window.
var window = []string{"-start", testStart, "-end", testEnd}

// TestCutcountJoinsEachCountedRouteOnTheShadowMapAndPicks runs cutcount on two entries:list pages
// and a shadow map of two files: the test's log, in go test -v's form, and an audit file of the
// same form for the routes that log does not hold. The pages hold two GET lines and a HEAD line
// at a cut on the issue route, a refused line (404) and a client-closed line (499) on the asks
// route, a line on the events route, whose map entry binds only events, an append-only shadow, a
// refused line (403) on a project route seen with no other status, a line at no cut whose quoted
// user agent carries ` cut=as_of`, which the filter finds, and a line at no cut that it does not
// find. cutcount prints the filter first; the count names each row; the HEAD line is a row of its
// own and joins on the GET entry, so its request picks the issue route's entities with the two GET
// lines; the 404 picks nothing and the 499 picks the asks route's entities; the events line counts
// toward no entity; and the project route, which only a refusal reached, picks nothing. The same
// lines read one per line (-lines) print the same. With an audit file that leaves out the project
// route, cutcount exits 1 naming that route, which only a refusal reached, and prints no pick.
// With an audit file whose project line names `project`, no shadowed table, cutcount exits 1
// naming the file's line and the table, and prints no count.
func TestCutcountJoinsEachCountedRouteOnTheShadowMapAndPicks(t *testing.T) {
	t.Parallel()
	const issue, asks = "/api/v1/issues/{key}", "/api/v1/issues/{key}/asks"
	pages := [][]string{
		{
			requestLine("GET", issue, "200", "as_of", `""`),
			requestLine("GET", issue, "200", "as_of", `""`),
			requestLine("HEAD", issue, "200", "as_of", `""`),
			requestLine("GET", asks, "404", "token", `""`),
		},
		{
			requestLine("GET", "/api/v1/events", "200", "token", `""`),
			requestLine("GET", asks, "499", "as_of", `""`),
			requestLine("GET", "/api/v1/projects/{key}", "403", "token", `""`),
			requestLine("GET", issue, "200", "", `"probe cut=as_of decoy"`),
			requestLine("GET", issue, "200", "", `""`),
		},
	}
	var answers bytes.Buffer
	answers.Write(entriesPage(t, 1, pages[0], "the next page"))
	answers.Write(entriesPage(t, 2, pages[1], ""))
	testLog := writeFile(t, "bound-shadows.log", strings.Join([]string{
		"=== RUN   TestAPastTimeStatementReadsNoShadowedTableDirectly",
		`    as_of_relations_test.go:601: bound_shadows route="GET /api/v1/events" tables=events`,
		`    as_of_relations_test.go:601: bound_shadows route="GET /api/v1/issues/{key}" tables=events,issue_links,issues`,
		"--- PASS: TestAPastTimeStatementReadsNoShadowedTableDirectly (41.20s)",
	}, "\n")+"\n")
	auditWithoutProjects := `bound_shadows route="GET /api/v1/issues/{key}/asks" tables=ask_followers,asks,events` + "\n"
	audit := writeFile(t, "audit.log", auditWithoutProjects+`bound_shadows route="GET /api/v1/projects/{key}" tables=projects`+"\n")

	want := strings.Join([]string{
		"filter\t" + testFilter,
		"read\t9 lines; the filter finds 8: 7 at a cut, 1 at no cut, 0 unread",
		"",
		"qualifying rows (status below 400, 499 or 5xx)",
		"method\troute\tcut\tstatus\tlines",
		"GET\t/api/v1/events\ttoken\t200\t1",
		"GET\t/api/v1/issues/{key}\tas_of\t200\t2",
		"HEAD\t/api/v1/issues/{key}\tas_of\t200\t1",
		"GET\t/api/v1/issues/{key}/asks\tas_of\t499\t1",
		"total\t5",
		"",
		"refused rows (status 400 to 498)",
		"method\troute\tcut\tstatus\tlines",
		"GET\t/api/v1/issues/{key}/asks\ttoken\t404\t1",
		"GET\t/api/v1/projects/{key}\ttoken\t403\t1",
		"total\t2",
		"",
		"routes joined on the shadow map",
		"method\troute\tjoined on\ttables",
		"GET\t/api/v1/events\tGET /api/v1/events\tevents",
		"GET\t/api/v1/issues/{key}\tGET /api/v1/issues/{key}\tevents,issue_links,issues",
		"HEAD\t/api/v1/issues/{key}\tGET /api/v1/issues/{key}\tevents,issue_links,issues",
		"GET\t/api/v1/issues/{key}/asks\tGET /api/v1/issues/{key}/asks\task_followers,asks,events",
		"GET\t/api/v1/projects/{key}\tGET /api/v1/projects/{key}\tprojects",
		"",
		"picks of the payload shadows' entities",
		"entity\tqualifying\tpicked",
		"issues\t3\tpicked",
		"issue_links\t3\tpicked",
		"issue_external_links\t0\tnot picked",
		"issue_components\t0\tnot picked",
		"projects\t0\tnot picked",
		"asks\t1\tpicked",
		"ask_followers\t1\tpicked",
		"comments\t0\tnot picked",
		"messages\t0\tnot picked",
		"comment_deliveries\t0\tnot picked",
		"message_deliveries\t0\tnot picked",
		"artifacts\t0\tnot picked",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	if code := run(append(slices.Clone(window), "-shadows", testLog, "-shadows", audit), bytes.NewReader(answers.Bytes()), &stdout, &stderr); code != 0 {
		t.Fatalf("cutcount on the entries:list pages exited %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if stdout.String() != want {
		t.Errorf("cutcount on the entries:list pages printed:\n%s\nwant:\n%s", stdout.String(), want)
	}

	var lines strings.Builder
	for _, page := range pages {
		for _, text := range page {
			lines.WriteString(text + "\n")
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(append(slices.Clone(window), "-lines", "-shadows", testLog, "-shadows", audit), strings.NewReader(lines.String()), &stdout, &stderr); code != 0 {
		t.Fatalf("cutcount -lines exited %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if stdout.String() != want {
		t.Errorf("cutcount -lines printed:\n%s\nwant what it printed from the entries:list pages:\n%s", stdout.String(), want)
	}

	stdout.Reset()
	stderr.Reset()
	partial := writeFile(t, "audit-without-projects.log", auditWithoutProjects)
	if code := run(append(slices.Clone(window), "-shadows", testLog, "-shadows", partial), bytes.NewReader(answers.Bytes()), &stdout, &stderr); code != 1 {
		t.Fatalf("cutcount with a map that lacks a counted route exited %d, want 1; stderr:\n%s", code, stderr.String())
	}
	wantMissing := "cutcount: the shadow map holds no route GET /api/v1/projects/{key}, which the count saw\n"
	if stderr.String() != wantMissing {
		t.Errorf("cutcount with a map that lacks a counted route wrote %q to stderr, want %q", stderr.String(), wantMissing)
	}
	if strings.Contains(stdout.String(), "picks of the payload shadows' entities") {
		t.Errorf("cutcount with a map that lacks a counted route printed a pick:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	misspelt := writeFile(t, "audit-misspelt.log", auditWithoutProjects+`bound_shadows route="GET /api/v1/projects/{key}" tables=project`+"\n")
	if code := run(append(slices.Clone(window), "-shadows", testLog, "-shadows", misspelt), bytes.NewReader(answers.Bytes()), &stdout, &stderr); code != 1 {
		t.Fatalf("cutcount with a map line that names no shadowed table exited %d, want 1; stderr:\n%s", code, stderr.String())
	}
	wantStranger := "cutcount: " + misspelt + `:2: project is no shadowed table: bound_shadows route="GET /api/v1/projects/{key}" tables=project` + "\n"
	if stderr.String() != wantStranger {
		t.Errorf("cutcount with a map line that names no shadowed table wrote %q to stderr, want %q", stderr.String(), wantStranger)
	}
	if stdout.Len() != 0 {
		t.Errorf("cutcount with a map line that names no shadowed table printed a count:\n%s", stdout.String())
	}
}

// TestTheCountFilterFindsTheServersTokenLineAndCutcountCountsIt holds cutcount's filter, the one
// the counting query runs, to the line the server's own handler chain wrote for a read at the
// token's cut (shape 2 of api's TestCaptureCutRequestLineFixtures, line 2 of
// cutRequestLinesFixture): no Legion role can trade a read-only token, so no known read in
// production gives the count's proof that line. -print-filter prints the plan's COUNT_FILTER over
// the window, which the scan sends. Each row then hands cutcount every line of the fixture as one
// entries:list page, as the scan writes it, and cutcount applies its filter to each textPayload.
// The count's filter finds every line but the one with no cut text, and cutcount counts the token
// line under GET /api/v1/issues/{key} at cut token, beside the as_of lines and the decoy, whose
// quoted user agent carries ` cut=as_of` and which it counts at no cut. The filter with token
// dropped from cutTerm, ` cut=(as_of)( |$)`, misses the token line, and cutcount then counts no
// line at the token's cut.
func TestTheCountFilterFindsTheServersTokenLineAndCutcountCountsIt(t *testing.T) {
	t.Parallel()
	var printed, stderr bytes.Buffer
	if code := run(append(slices.Clone(window), "-print-filter"), strings.NewReader(""), &printed, &stderr); code != 0 || printed.String() != testFilter+"\n" {
		t.Errorf("cutcount -print-filter = %d, %q (stderr %q); want 0, %q", code, printed.String(), stderr.String(), testFilter+"\n")
	}
	data, err := os.ReadFile(cutRequestLinesFixture)
	if err != nil {
		t.Fatalf("read %s: %v", cutRequestLinesFixture, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < 2 || !strings.HasSuffix(lines[1], " cut=token") {
		t.Fatalf("line 2 of %s is no line served at the token's cut:\n%s", cutRequestLinesFixture, data)
	}
	withoutToken := strings.Replace(cutTerm, "(as_of|token)", "(as_of)", 1)
	if withoutToken != ` cut=(as_of)( |$)` {
		t.Fatalf("cutTerm %q with token dropped is %q, want ` cut=(as_of)( |$)`", cutTerm, withoutToken)
	}
	page := entriesPage(t, 1, lines, "")

	const tokenRow = "GET\t/api/v1/issues/{key}\ttoken\t200\t1\n"
	refused := strings.Join([]string{
		"",
		"refused rows (status 400 to 498)",
		"method\troute\tcut\tstatus\tlines",
		"GET\t/api/v1/issues/{key}\tas_of\t404\t1",
		"total\t1",
	}, "\n") + "\n"
	for _, row := range []struct {
		name  string
		args  []string
		finds bool
		want  string
	}{
		{name: "the count's filter", finds: true, want: strings.Join([]string{
			"filter\t" + testFilter,
			"read\t9 lines; the filter finds 8: 7 at a cut, 1 at no cut, 0 unread",
			"",
			"qualifying rows (status below 400, 499 or 5xx)",
			"method\troute\tcut\tstatus\tlines",
			"GET\t/api/v1/issues/{key}\tas_of\t200\t1",
			"GET\t/api/v1/issues/{key}\tas_of\t499\t1",
			"GET\t/api/v1/issues/{key}\ttoken\t200\t1",
			"GET\t/api/v1/issues/{key}\ttoken\t500\t1",
			"HEAD\t/api/v1/issues/{key}\tas_of\t200\t1",
			"GET\t/api/v1/issues/{key}/asks\tas_of\t200\t1",
			"total\t6",
		}, "\n") + "\n" + refused},
		{name: "the count's filter with token dropped", args: []string{"-cut", withoutToken}, want: strings.Join([]string{
			"filter\t" + strings.Replace(testFilter, "(as_of|token)", "(as_of)", 1),
			"read\t9 lines; the filter finds 6: 5 at a cut, 1 at no cut, 0 unread",
			"",
			"qualifying rows (status below 400, 499 or 5xx)",
			"method\troute\tcut\tstatus\tlines",
			"GET\t/api/v1/issues/{key}\tas_of\t200\t1",
			"GET\t/api/v1/issues/{key}\tas_of\t499\t1",
			"HEAD\t/api/v1/issues/{key}\tas_of\t200\t1",
			"GET\t/api/v1/issues/{key}/asks\tas_of\t200\t1",
			"total\t4",
		}, "\n") + "\n" + refused},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(append(slices.Clone(window), row.args...), bytes.NewReader(page), &stdout, &stderr); code != 0 {
				t.Fatalf("cutcount %q exited %d, want 0; stderr:\n%s", row.args, code, stderr.String())
			}
			if counted := strings.Contains(stdout.String(), tokenRow); counted != row.finds {
				t.Errorf("cutcount %q counts the server's token line (%s) as %q: %t, want %t:\n%s",
					row.args, lines[1], tokenRow, counted, row.finds, stdout.String())
			}
			if stdout.String() != row.want {
				t.Errorf("cutcount %q printed:\n%s\nwant:\n%s", row.args, stdout.String(), row.want)
			}
		})
	}
}
