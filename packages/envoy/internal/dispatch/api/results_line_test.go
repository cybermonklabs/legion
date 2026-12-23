package api

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lineIssueKeys are the issue keys the tests below write into a reading or a check's words, each
// of a project the test's Dispatch holds: a body line that carries any of them, in any case,
// carries a private reference into a pull request.
var lineIssueKeys = []string{"resk-", "acme-", "rescq-"}

// lineOwnHosts are the hosts of the test server's own that the tests below write into a reading
// or a check's words.
var lineOwnHosts = []string{"dispatch.example"}

// requireNoPrivateReference fails when line carries an issue key of lineIssueKeys, a host of
// lineOwnHosts or `://`.
func requireNoPrivateReference(t *testing.T, line string) {
	t.Helper()
	lowered := strings.ToLower(line)
	for _, reference := range append(slices.Clone(lineIssueKeys), lineOwnHosts...) {
		if strings.Contains(lowered, reference) {
			t.Fatalf("the pull-request line carries a private reference (%s): %q", reference, line)
		}
	}
	if strings.Contains(line, "://") {
		t.Fatalf("the pull-request line carries a link: %q", line)
	}
}

// The pull-request body line goes into a pull request, which can be public, so it keeps only plain
// words of the reading and drops every one that holds `://`, a host of this Dispatch's own, or an
// issue key of a project this Dispatch holds, in any case. Each consecutive dropped run leaves
// one `…`, and the marked text is cut to the budget. A plain hyphenated word that is no such key
// stays: one whose first part names no project, and a project's name followed by a version. A host
// that is not this Dispatch's own stays, one below or ending in `.internal` among them.
func TestThePullRequestLineDropsPrivateReferencesFromTheReading(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	createTestProject(t, handler, "ACME", "KERNEL")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	long := "The rig drove the command against a local Dispatch and the refusal named the flag it wanted, which is the whole of the case."
	for _, row := range []struct {
		name     string
		observed string
		want     string
		// control is a row whose reading holds nothing to drop: it reads the same before the
		// change as after it.
		control bool
	}{
		{
			name:     "an issue key opening the reading",
			observed: "RESK-1's open-items v14 lists every row.",
			want:     "… open-items v14 lists every row.",
		},
		{
			name:     "an issue key in the middle of the reading",
			observed: "All 40 cases passed (ACME-12) on the second run.",
			want:     "All 40 cases passed … on the second run.",
		},
		{
			name:     "a dispatch:// reference",
			observed: "Matched dispatch://RESK-1/spec#b-r1 line by line.",
			want:     "Matched … line by line.",
		},
		{
			name:     "a dashboard URL",
			observed: "Read https://dispatch.example/issues/RESK-1/spec twice.",
			want:     "Read … twice.",
		},
		{
			name:     "an issue key in lower case inside a branch name",
			observed: "The branch fix/resk-1-lines builds clean.",
			want:     "The branch … builds clean.",
		},
		{
			name:     "the cut comes after the drop",
			observed: "RESK-1 ACME-2 ACME-3 RESK-4 " + long,
			want:     "… The rig drove the command against a local Dispatch and the refusal named the…",
		},
		{
			name:     "a reading of nothing but issue keys and links",
			observed: "RESK-1 dispatch://RESK-1/spec ACME-2",
			want:     "The reading holds only words this line leaves out.",
		},
		{
			name:     "a Tailscale MagicDNS host written without a scheme stays",
			observed: "Read logs.example-tailnet.ts.net/issues and it rendered.",
			want:     "Read logs.example-tailnet.ts.net/issues and it rendered.",
		},
		{
			// The control for the row above: a credential-shaped word still leaves the line, by
			// plainWord, as it did before MagicDNS hosts stayed. It is spelled in pieces so no
			// file of this repository holds it whole.
			name:     "a credential-shaped word",
			observed: "Read ghp" + "_" + strings.Repeat("a1", 18) + " and it rendered.",
			want:     "Read … and it rendered.",
		},
		{
			name:     "a host below .internal. written without a scheme stays",
			observed: "curl dispatch.internal.example/api/v1 answered 200.",
			want:     "curl dispatch.internal.example/api/v1 answered 200.",
		},
		{
			name:     "this Dispatch's own host written without a scheme",
			observed: "Opened dispatch.example/projects/RESK/documents/notes again.",
			want:     "Opened … again.",
		},
		{
			name:     "a host ending in .internal stays",
			observed: "vm-1.us-central1-a.c.proj-1.internal answered at once.",
			want:     "vm-1.us-central1-a.c.proj-1.internal answered at once.",
		},
		{
			name:     "an issue key with a non-breaking hyphen",
			observed: "RESK\u20111's open-items v14 lists every row.",
			want:     "… open-items v14 lists every row.",
		},
		{
			name:     "an issue key with an en dash",
			observed: "All 40 cases passed (ACME\u201312) on the second run.",
			want:     "All 40 cases passed … on the second run.",
		},
		{
			name:     "an issue key with a zero-width space",
			observed: "All 40 cases passed (ACME\u200b-12) on the second run.",
			want:     "All 40 cases passed … on the second run.",
		},
		{
			name:     "an issue key with a soft hyphen",
			observed: "All 40 cases passed (AC\u00adME-12) on the second run.",
			want:     "All 40 cases passed … on the second run.",
		},
		{
			name:     "a Unicode dash drops a word whole, one that names no project too",
			observed: "UTF\u20118 output and pages 3\u20134 match.",
			want:     "… output and pages … match.",
		},
		{
			name:     "an issue key behind Markdown and HTML escapes",
			observed: "ACME\\-12, ACME&#45;12 and **ACME**-12 passed; dispatch&#58;//RESK-1/spec matched.",
			want:     "… and … passed; … matched.",
		},
		{
			name:     "an escape drops a word whole, one that names no project too",
			observed: "UTF\\-8 and \\*bold\\* stay.",
			want:     "… and … stay.",
		},
		{
			name:     "a cut that would leave an issue key keeps nothing, and says so",
			observed: strings.Repeat("/", 73) + "ACME-12xyz tail words",
			want:     "The reading holds only words this line leaves out.",
		},
		{
			name:     "a cut inside a word that names no project",
			observed: strings.Repeat("/", 73) + "abcdefgh tail words",
			want:     strings.Repeat("/", 73) + "abcdefg…",
			control:  true,
		},
		{
			name:     "the word internal and a path under internal/ stay",
			observed: "The .internal suffix and internal/dispatch/api stay.",
			want:     "The .internal suffix and internal/dispatch/api stay.",
			control:  true,
		},
		{
			name:     "an issue key behind an inline link or an HTML tag",
			observed: "[ACME](#)-12, ACME-[12](#) and ACME-<span class=x>12</span> passed.",
			want:     "… and … passed.",
		},
		{
			name:     "a key or a link joined across an HTML comment",
			observed: "ACME<!-- x -->-12 and dispatch:<!-- y -->//role/notes read.",
			want:     "… x … and … y … read.",
		},
		{
			name:     "a plain arrow, angle brackets and dollar signs drop too, the cost of dropping markup",
			observed: "a->b and Vec<u8> compile; $PATH and $100 too.",
			want:     "… and … compile; … and … too.",
		},
		{
			name:     "an issue key or a host rebuilt by GitHub's math",
			observed: "$\\text{AC}\\text{ME-12}$ ACME-$12$ $ACME$-12 passed; read $\\text{dispatch}.\\text{example}$ then.",
			want:     "… passed; read … then.",
		},
		{
			name:     "an issue key behind a reference link",
			observed: "[ACME][1]-12 and [ACME][]-12 passed.",
			want:     "… and … passed.",
		},
		{
			name:     "a bracket drops a word, a parenthesis does not",
			observed: "Lists [1, 2] and f(x) stay.",
			want:     "Lists … and f(x) stay.",
		},
		{
			name:     "plain words and plain punctuation stay",
			observed: "Plain words, f(x), a/b; it's \"quoted\": done? yes!",
			want:     "Plain words, f(x), a/b; it's \"quoted\": done? yes!",
			control:  true,
		},
		{
			name:     "a word that holds + stays, so a diff count keeps its additions",
			observed: "Diff: one file, +5 -9, a+b.",
			want:     "Diff: one file, +5 -9, a+b.",
			control:  true,
		},
		{
			name:     "an issue key beside a + still drops",
			observed: "+ACME-12 and ACME-12+ ran, ACME-1+2 too.",
			want:     "… and … ran, … too.",
		},
		{
			name:     "an issue key with an invisible character that is no format character",
			observed: "Ran ACME\u034f-12, ACME\ufe0f-12, ACME\u180b-12 and ACME\u3164-12 again.",
			want:     "Ran … and … again.",
		},
		{
			name:     "an invisible character drops a word whole, one that names no project too",
			observed: "UTF\u034f-8 and x\ufe0f stay.",
			want:     "… and … stay.",
		},
		{
			name:     "a public host written without a scheme stays",
			observed: "github.com/acme/widgets/pull/7 merged cleanly.",
			want:     "github.com/acme/widgets/pull/7 merged cleanly.",
			control:  true,
		},
		{
			name:     "hyphenated words whose first part names no project stay",
			observed: "UTF-8 output, SHA-256 digests, x86-64 builds and TEST-1 all match.",
			want:     "UTF-8 output, SHA-256 digests, x86-64 builds and TEST-1 all match.",
			control:  true,
		},
		{
			name:     "a project's name followed by a version stays",
			observed: "kernel-6.8 and KERNEL-6.8 both boot.",
			want:     "kernel-6.8 and KERNEL-6.8 both boot.",
			control:  true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{"observed": row.observed}))
			if recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
			}
			line := decodeBody[recordedResult](t, recorded).Line
			want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. " + row.want
			if line != want {
				t.Fatalf("line = %q, want %q", line, want)
			}
			if !row.control {
				requireNoPrivateReference(t, line)
			}
		})
	}
}

// TestAResultLineDropsAWordHoldingAServedOrFormerHost: the pull-request body line drops a word
// holding a host of any address of this Dispatch, written without a scheme, in any case: its
// canonical address's, a served address's (DISPATCH_SERVED_ORIGINS) and a former address's
// (DISPATCH_FORMER_ORIGINS), which still names this Dispatch in every link written before the
// address stopped serving. A host that is no address of this Dispatch stays, which is the control.
func TestAResultLineDropsAWordHoldingAServedOrFormerHost(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{
		servedOrigins: []string{"https://b.example.test"}, formerOrigins: []string{"https://old.example.test"},
	})
	issue := createInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	for _, row := range []struct{ name, observed, want string }{
		{"the canonical address's host", "Opened dispatch.example/runs/7 again.", "Opened … again."},
		{"a served address's host", "Opened b.example.test/runs/7 again.", "Opened … again."},
		{"a served address's host in upper case", "Opened B.EXAMPLE.TEST/runs/7 again.", "Opened … again."},
		{"a former address's host", "Opened old.example.test/runs/7 again.", "Opened … again."},
		{"a former address's host in mixed case", "Opened Old.Example.Test/runs/7 again.", "Opened … again."},
		{"a host that is no address of this Dispatch", "Opened other.example.test/runs/7 again.", "Opened other.example.test/runs/7 again."},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{"observed": row.observed}))
			if recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
			}
			line := decodeBody[recordedResult](t, recorded).Line
			if want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. " + row.want; line != want {
				t.Fatalf("line = %q, want %q", line, want)
			}
		})
	}
}

// The line never carries the command a result ran or its negative control, so an issue key in
// either reaches no pull request through it.
func TestThePullRequestLineCarriesNoRunAndNoNegativeControl(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	createTestProject(t, handler, "ACME")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{
		"run":              "go test -run TestResultLine ./... # RESK-1",
		"negative_control": "Reverted ACME-12's guard and the run failed; see dispatch://RESK-1/spec.",
		"observed":         "ok",
	}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	line := decodeBody[recordedResult](t, recorded).Line
	if want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. ok"; line != want {
		t.Fatalf("line = %q, want %q", line, want)
	}
	requireNoPrivateReference(t, line)
}

// resultDryRun is the body POST /api/v1/issues/{key}/results/dry-run answers.
type resultDryRun struct {
	Line string `json:"line"`
}

// A result's dry run answers the line the record would answer for the same body, after the
// refusals the record makes before it writes, and records nothing: no row, no event. The line
// it answers marks the same dropped runs as the record's line.
func TestAResultsDryRunAnswersTheLineAndRecordsNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	target := "/api/v1/issues/" + issue.Key + "/results/dry-run"
	body := resultBody("k1", "pass", headCommit, map[string]any{
		"run":              "go test ./... # RESK-1",
		"observed":         "RESK-1's open-items v14 lists every row.",
		"negative_control": "Broke RESK-1's guard and watched it fail.",
	})
	// The dry run names the role the session holds, as the record does, so the implementer's
	// session holds its role before the issue's events are read.
	holdRole(t, handler, issue.Key, "implementer", "ses-implementer")
	events := issueEventTypes(t, handler, issue.Key)

	body["actor"] = map[string]any{"kind": "session", "id": "ses-implementer"}
	dry := bearerRequest(t, handler, http.MethodPost, target, body)
	if dry.Code != http.StatusOK {
		t.Fatalf("dry-run a result: status=%d body=%s, want 200", dry.Code, dry.Body.String())
	}
	line := decodeBody[resultDryRun](t, dry).Line
	want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. … open-items v14 lists every row."
	if line != want {
		t.Fatalf("the dry run's line = %q, want %q", line, want)
	}
	requireNoPrivateReference(t, line)
	if results := checkOf(t, readResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the dry run recorded %+v, want nothing", results)
	}
	if after := issueEventTypes(t, handler, issue.Key); !slices.Equal(after, events) {
		t.Fatalf("the dry run moved the issue's events from %v to %v, want them unmoved", events, after)
	}

	for _, refused := range []struct {
		name string
		body map[string]any
		code string
	}{
		{"a check no Verification document holds", resultBody("k9", "pass", headCommit, nil), "UNKNOWN_CHECK"},
		{"a verdict that is neither pass nor fail", resultBody("k1", "maybe", headCommit, nil), "RESULT_INPUT"},
		{"a pass that counts a failed case", resultBody("k1", "pass", headCommit, map[string]any{"failed": 1}), "RESULT_CONTRADICTS"},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, target, refused.body, "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code {
			t.Fatalf("the dry run of %s: status=%d body=%s, want 400 %s", refused.name, response.Code, response.Body.String(), refused.code)
		}
	}
	if results := checkOf(t, readResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the refused dry runs recorded %+v, want nothing", results)
	}

	recorded := recordResult(t, handler, issue.Key, body)
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if got := decodeBody[recordedResult](t, recorded).Line; got != line {
		t.Fatalf("the record's line = %q, want the dry run's %q", got, line)
	}
}

func TestAResultPinMustNameTheChecksCurrentWords(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESP", "Pinned result", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded+"\nOnly the document changed here.\n")
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1"

	readRows := func(t *testing.T) (count, version int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), coalesce(max(check_version), 0) from check_results where issue_key = $1
		`, issue.Key).Scan(&count, &version); err != nil {
			t.Fatalf("read result rows: %v", err)
		}
		return count, version
	}
	for _, row := range []struct {
		name, suffix string
		accepted     bool
	}{
		{"old words", "@v1", false},
		{"missing version", "@v2147483647", false},
		{"unpinned", "", true},
		{"version that wrote current words", "@v2", true},
		{"current version with unchanged words", "@v3", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := ref + row.suffix
			body := resultBody(check, "pass", headCommit, nil)
			before, _ := readRows(t)
			preview := dispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", body, "alice")
			if row.accepted {
				if preview.Code != http.StatusOK {
					t.Errorf("preview %s: status=%d body=%s, want 200", check, preview.Code, preview.Body)
				}
			} else if code, _ := refusalOf(t, preview); preview.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
				t.Errorf("preview %s: status=%d body=%s, want 400 UNKNOWN_CHECK", check, preview.Code, preview.Body)
			}
			if count, _ := readRows(t); count != before {
				t.Errorf("preview %s changed the row count from %d to %d", check, before, count)
			}

			written := dispatchRequest(t, handler, http.MethodPost, owner+"/results", body, "alice")
			count, version := readRows(t)
			if !row.accepted {
				if code, _ := refusalOf(t, written); written.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" || count != before {
					t.Errorf("write %s: status=%d code=%q, added %d result rows (highest check_version=%d), want 400 UNKNOWN_CHECK and no new rows",
						check, written.Code, code, count-before, version)
				}
				return
			}
			if written.Code != http.StatusCreated || count != before+1 || version != 2 {
				t.Fatalf("write %s: status=%d body=%s, added %d result rows (highest check_version=%d), want 201 and one new row at v2",
					check, written.Code, written.Body, count-before, version)
			}
			if got := decodeBody[recordedResult](t, written).Result.CheckVersion; got != 2 {
				t.Errorf("result of %s: check_version=%d, want 2", check, got)
			}
		})
	}
}

func TestAResultPinWritesAfterTheBlockIndexCatchesUp(t *testing.T) {
	t.Parallel()
	t.Run("reworded check", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", false) })
	t.Run("new check", func(t *testing.T) { resultPinWaitsForIndex(t, "k9", false) })
	t.Run("save races with the post-wait read", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", true) })
}

func resultPinWaitsForIndex(t *testing.T, blockID string, saveDuringRead bool) {
	t.Helper()
	const blockBound = 20
	clock := clocktest.New(time.Time{})
	options := testServerOptions{clock: clock, deferBlockIndexBlocks: blockBound}
	var read *heldResultVersionRead
	if saveDuringRead {
		read = &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
		options.tracer = read
	}
	handler, database, deps := newTestServer(t, options)
	issue := createInteractionIssue(t, handler, "RESP", "Pinned result waits for the index", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	uploadDocument(t, handler, owner, "verification.md",
		siblingChecksReworded+"\n:::check{#k9}\nThe new check runs.\n:::\n\n"+strings.Repeat("- A list item.\n", blockBound))
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-" + blockID + "@v2"
	request := newDispatchRequest(t, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice").WithContext(t.Context())
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		recorded <- response
	}()
	retryAt := clock.Now().Add(time.Duration(checkContendedRetryAfter) * time.Second)
	clock.AwaitArmedAt(t, "the result's retry while the index is owed", retryAt)
	wantVersion := 2
	if read == nil {
		reconcileBlockIndexPass(t, deps)
		requireIndexedAt(t, database, document, 2)
		clock.Set(retryAt)
	} else {
		// V3 indexes different words. The save of v4 must not be combined with v3's index stamp.
		uploadDocument(t, handler, owner, "verification.md", siblingChecks)
		requireIndexedAt(t, database, document, 3)
		read.armed.Store(true)
		clock.Set(retryAt)
		testwait.Receive(t, "the retry to read the current document version", read.held)
		uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
		requireIndexedAt(t, database, document, 4)
		wantVersion = 4
		close(read.release)
	}
	response := testwait.Receive(t, "the result after reconciliation", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s after the index caught up: status=%d body=%s, want 201", ref, response.Code, response.Body)
	}
	if got := decodeBody[recordedResult](t, response).Result.CheckVersion; got != wantVersion {
		t.Errorf("result of %s: check_version=%d, want %d", ref, got, wantVersion)
	}
}

type heldResultVersionRead struct {
	armed   atomic.Bool
	held    chan struct{}
	release chan struct{}
}

func (h *heldResultVersionRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from artifact_versions") && strings.Contains(data.SQL, "max(") &&
		h.armed.CompareAndSwap(true, false) {
		close(h.held)
		_ = awaitCheckGate(h.release, ctx.Done())
	}
	return ctx
}

func (*heldResultVersionRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAResultPinCanNameCurrentWordsAcrossADeferredIndexPass(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	handler, database, deps := newTestServer(t, testServerOptions{deferBlockIndexBlocks: blockBound})
	issue := createInteractionIssue(t, handler, "RESP", "Check words indexed in one pass", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	large := siblingChecksReworded + "\n" + strings.Repeat("- A list item.\n", blockBound)
	uploadDocument(t, handler, owner, "verification.md", large)
	uploadDocument(t, handler, owner, "verification.md", large+"\nOnly the document changed here.\n")
	uploadDocument(t, handler, owner, "verification.md", large+"\nAnother edit outside the check.\n")
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	stale := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	for _, path := range []string{owner + "/results/dry-run", owner + "/results"} {
		response := dispatchRequest(t, handler, http.MethodPost, path, resultBody(stale, "pass", headCommit, nil), "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
			t.Errorf("%s before reconciliation: status=%d body=%s, want 400 UNKNOWN_CHECK", path, response.Code, response.Body)
		}
	}
	current := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v4"
	for _, path := range []string{owner + "/results/dry-run", owner + "/results"} {
		response := dispatchRequest(t, handler, http.MethodPost, path, resultBody(current, "pass", headCommit, nil), "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "BLOCK_INDEX_OWED" {
			t.Errorf("%s with the current pin before reconciliation: status=%d body=%s, want 409 BLOCK_INDEX_OWED", path, response.Code, response.Body)
		}
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("pins before reconciliation: %d result rows (%v), want none", rows, err)
	}
	reconcileBlockIndexPass(t, deps)
	requireIndexedAt(t, database, document, 4)

	for _, pin := range []int{2, 3, 4} {
		ref := fmt.Sprintf("dispatch://%s/artifact/verification-md#b-k1@v%d", issue.Key, pin)
		response := dispatchRequest(t, handler, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice")
		if response.Code != http.StatusCreated {
			t.Errorf("write %s: status=%d body=%s, want 201", ref, response.Code, response.Body)
			continue
		}
		if got := decodeBody[recordedResult](t, response).Result.CheckVersion; got != 2 {
			t.Errorf("result of %s: check_version=%d, want 2", ref, got)
		}
	}
	retyped := ":::requirement{#k1}\nA requirement now holds this ID.\n:::\n\n" + strings.Repeat("- A list item.\n", blockBound)
	uploadDocument(t, handler, owner, "verification.md", retyped)
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v5"
	response := dispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", resultBody(ref, "pass", headCommit, nil), "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
		t.Errorf("preview a requirement before the index catches up: status=%d body=%s, want 400 UNKNOWN_CHECK", response.Code, response.Body)
	}
}

func TestAResultPinStillMatchesAfterOnlyTheChecksBranchesChange(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESP", "Branches changed", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(siblingChecks, `surface="cli"`, `surface="cli"`+wordsMovedBranch, 1))
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	response := dispatchRequest(t, handler, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s after a branch-only edit: status=%d body=%s, want 201", ref, response.Code, response.Body)
	}
}

// The line Dispatch writes for a check CI proves carries the check's words in place of a reading,
// and marks each dropped run of issue keys as a recorded line marks them in its reading. The
// check's own text, which the results read answers beside it, keeps them: only the line goes into
// a pull request. The line is written at the read, so a check whose words were written before
// this rule answers it the same way.
func TestTheCIPullRequestLineDropsIssueKeysFromTheChecksWords(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "RESCQ", "acme/widgets", "CI line")
	words := "logs.example-tailnet.ts.net/runs shows " + issue.Key + "'s build passing at the head."
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#c1 "+ciCheckKept+"}\n"+words+"\n:::\n")
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	fake.set(headCommit, completedRun(31, ciCheckRun, "success"))

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	if check.Text != words {
		t.Fatalf("c1's text = %q, want its words whole, %q", check.Text, words)
	}
	if check.CI == nil {
		t.Fatalf("c1 carries no ci")
	}
	want := "- Check c1 (before_merge): pass at " + headCommit + ", from CI run " + ciCheckRun + ". logs.example-tailnet.ts.net/runs shows … build passing at the head."
	if check.CI.Line != want {
		t.Fatalf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
	requireNoPrivateReference(t, check.CI.Line)
}

// The run a check's ci_check names is text the check's author wrote. A pull-request line names the
// run only when it keeps every word of the name, and otherwise reads `the CI run the check names`:
// the words left of a name that lost some are a run nobody can find, as `0)` is of
// `unit_tests (test_build.py, 0)`, whose `_` words the plain-word rule drops, and the legs of a
// matrix job would read alike. A name holding an issue key loses that word, so it reads the same.
// The runs `e2e build` and `e2e  build`, every word of which the line keeps, are named, the second
// with its blanks as one. Each row is reported, so a rule that gets several rows wrong shows each.
func TestTheCIPullRequestLineDropsIssueKeysFromTheRunName(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESCQ", "CI run name", "A spec\n")
	withControl := `negative_control="` + ciCheckNegativeControl + `" `
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("c1", withControl+`ci_check="e2e `+issue.Key+`"`)+"\n"+
			ciCheckBlock("c2", withControl+`ci_check="`+issue.Key+`"`)+"\n"+
			ciCheckBlock("c3", withControl+`ci_check="unit_tests (test_build.py, 0)"`)+"\n"+
			ciCheckBlock("c4", withControl+`ci_check="unit_tests (test_build.py, 1)"`)+"\n"+
			ciCheckBlock("c5", withControl+`ci_check="e2e build"`)+"\n"+
			ciCheckBlock("c6", withControl+`ci_check="e2e  build"`))

	read := readResults(t, handler, issue.Key)
	for _, want := range []struct{ check, line string }{
		{"c1", "- Check c1 (before_merge): the CI run the check names has no result (no_head)"},
		{"c2", "- Check c2 (before_merge): the CI run the check names has no result (no_head)"},
		{"c3", "- Check c3 (before_merge): the CI run the check names has no result (no_head)"},
		{"c4", "- Check c4 (before_merge): the CI run the check names has no result (no_head)"},
		{"c5", "- Check c5 (before_merge): CI run e2e build has no result (no_head)"},
		{"c6", "- Check c6 (before_merge): CI run e2e build has no result (no_head)"},
	} {
		check := checkOf(t, read, want.check)
		if check.CI == nil {
			t.Errorf("%s carries no ci", want.check)
			continue
		}
		if check.CI.Line != want.line {
			t.Errorf("%s's pull-request line = %q, want %q", want.check, check.CI.Line, want.line)
		}
		requireNoPrivateReference(t, check.CI.Line)
	}
}

// A pass or a fail names the run that proved it as a line with no result does: a name the line
// keeps only part of reads `the CI run the check names`, and the check's words follow the run. The
// run's own name, which the read answers in ci.run, stays whole.
func TestTheCIVerdictLineNamesTheRunOnlyWhenItKeepsEveryWordOfIt(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "RESCQ", "acme/widgets", "CI verdict line")
	const run = "unit_tests (test_build.py, 0)"
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="`+run+`"`))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	fake.set(headCommit, completedRun(31, run, "success"))

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	if check.CI == nil {
		t.Fatalf("c1 carries no ci")
	}
	if check.CI.Run != run {
		t.Errorf("c1's ci.run = %q, want the name whole, %q", check.CI.Run, run)
	}
	want := "- Check c1 (before_merge): pass at " + headCommit + ", from the CI run the check names. The server builds at the head."
	if check.CI.Line != want {
		t.Errorf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
}

// The line judges a text's words only until what it kept passes the cut's budget, because the cut
// reads no further. For each body the line from that shortened reading equals the line from
// reading the whole body: one body whose private words sit just past the cut, and one whose
// dropped words come before it, so later words move in. A stop placed one word too early changes
// the line, which shows the comparison can fail. Each kept `abcd` adds five runes with its blank.
// The first body's sixteenth `abcd` ends at 79 runes; the second's `… ab` prefix and fifteenth
// `abcd` do too. A budget two runes lower stops there, which the cut then leaves whole.
func TestTheLineStopsJudgingOnceItsKeptTextPassesTheCut(t *testing.T) {
	t.Parallel()
	words := lineWordsFor([]string{"ACME"}, testOrigins)
	lineOf := func(body string, budget int) string { return words.cut(words.keepThrough(body, budget)) }
	for _, row := range []struct{ name, body string }{
		{
			name: "private words just past the cut",
			body: strings.Repeat("abcd ", 17) + "ACME-12 dispatch.example/x efgh",
		},
		{
			name: "dropped words before the cut, so later words move in",
			body: "ACME-1 dispatch://ACME-2/spec dispatch.example. ab " + strings.Repeat("abcd ", 20) + "ACME-3",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			whole := words.cut(words.keep(row.body))
			if got := lineOf(row.body, checkResultReadingRunes); got != whole {
				t.Fatalf("the line from the shortened reading = %q, want the whole reading's %q", got, whole)
			}
			if early := lineOf(row.body, checkResultReadingRunes-2); early == whole {
				t.Fatalf("a stop one word too early gave the whole reading's line %q: the comparison cannot fail", early)
			}
			requireNoPrivateReference(t, whole)
		})
	}
}

// keptKeyFormingWords is every word the rule and the control each keep of those built around the
// issue key ACME-12 with one rune from first through last that is neither a letter, a digit nor
// plain punctuation (and no blank, which ends a word): that rune at the key's start, in its middle
// and at its end, and beside a plain punctuation rune, each rune beside the next one of the set in
// turn. The runes it visits and the words it builds read plainPunctuation, not the rule's or the
// control's punctuation, so each word is built once and judged by both. Each kept word is named by
// its rune, in the order of the runes.
func keptKeyFormingWords(rule, control lineWords, first, last rune) (ruleKept, controlKept []string) {
	const key = "ACME-12"
	punctuation := []rune(plainPunctuation)
	for r := first; r <= last; r++ {
		if !utf8.ValidRune(r) || unicode.IsSpace(r) || plainWord(string(r), plainPunctuation) {
			continue
		}
		s, p := string(r), string(punctuation[int(r)%len(punctuation)])
		for _, form := range []string{s + key, key[:4] + s + key[4:], key + s, key + p + s, s + p + key} {
			if !rule.drops(form) {
				ruleKept = append(ruleKept, fmt.Sprintf("U+%04X in %q", r, form))
			}
			if !control.drops(form) {
				controlKept = append(controlKept, fmt.Sprintf("U+%04X in %q", r, form))
			}
		}
	}
	return ruleKept, controlKept
}

// unicodePlanes is how many planes of 65,536 code points hold every code point, U+0000 through
// unicode.MaxRune.
const unicodePlanes = (unicode.MaxRune + 1) >> 16

// Every rune outside the plain set drops a word built around an issue key, wherever it stands in
// the word, so no rune can split, join, hide or forge a key. The control lets one rune, the
// zero-width space, back into the set: the property then fails, and names that rune. One sweep of
// every code point judges each word by the rule and by the control (keptKeyFormingWords), a plane
// to a subtest, and the subtests run beside each other, since the sweep costs seconds under -race;
// the rule's kept words and the control's are each joined in plane order, the order one sweep of
// every code point keeps them in.
func TestEveryRuneOutsidePlainWordsDropsAKeyFormingWord(t *testing.T) {
	t.Parallel()
	words := lineWordsFor([]string{"ACME"}, testOrigins)
	widened := words
	widened.punctuation += "\u200b"
	var rule, control [unicodePlanes][]string
	t.Run("planes", func(t *testing.T) {
		for plane := range unicodePlanes {
			first, last := plane<<16, plane<<16|0xFFFF
			t.Run(fmt.Sprintf("plane %02d", plane), func(t *testing.T) {
				t.Parallel()
				rule[plane], control[plane] = keptKeyFormingWords(words, widened, first, last)
			})
		}
	})
	if kept := slices.Concat(rule[:]...); len(kept) != 0 {
		t.Fatalf("the rule keeps %d key-forming words, the first %v", len(kept), kept[:min(len(kept), 5)])
	}
	kept := slices.Concat(control[:]...)
	if len(kept) == 0 {
		t.Fatalf("with U+200B let back in the property still holds: it cannot fail")
	}
	for _, word := range kept {
		if !strings.HasPrefix(word, "U+200B ") {
			t.Fatalf("with U+200B let back in the property fails on %s, which names another rune", word)
		}
	}
	t.Logf("control: with U+200B let back in, the property fails on %v", kept)
}

// hostTexts are a reading or a check's words that hold a host written with no scheme: a bare
// `www.` address and a schemeless host and path. parsed is what the markdown parse and blockWords
// leave of text, as measured: the parse reads a bare `www.` address as a link, and blockWords keeps
// a link's text (R10 of dispatch://INFRA-4071/spec).
var hostTexts = []struct{ name, text, parsed string }{
	{"a bare www. address", "see www.example.com for logs", "see www.example.com for logs"},
	{"a schemeless host and path", "example.com/logs", "example.com/logs"},
}

// A host written with no scheme, through both lines, with and without the markdown parse a
// check's words go through. On the real paths a reading reaches the recorded line unparsed
// (checkResultLine, through the record route), and a check's words reach the CI line through the
// document's markdown parse and blockWords (ciVerdictLine, through the results read). The other
// two pairings run the same line builders on the other form of the text: the record route given
// the parsed words as its reading, and ciVerdictLine given the raw words. Neither line drops a
// public host by lineWords; the parse reads a bare `www.` address as a link, as GFM does, and
// blockWords keeps a link's text, so the parsed form keeps the `www.` host as the raw form does.
func TestALineKeepsAPublicHostWithNoSchemeAsTheParseLeavesIt(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	ciIssue := issueInRepository(t, handler, "RESWC", "acme/widgets", "CI hosts")
	var document strings.Builder
	for index, host := range hostTexts {
		fmt.Fprintf(&document, ":::check{#c%d %s}\n%s\n:::\n\n", index+1, ciCheckKept, host.text)
	}
	uploadDocument(t, handler, "/api/v1/issues/"+ciIssue.Key, "verification.md", document.String())
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", ciIssue.Key)
	fake.set(headCommit, completedRun(31, ciCheckRun, "success"))
	read := readResults(t, handler, ciIssue.Key)

	// The results are recorded on the same server, on an issue of another project in no
	// repository, created after the read so the CI lines are read as the server stood without it.
	// The recorded line drops issue keys of RESWC as well as of RESW, and no host text holds
	// either, so it reads as it would on a server of its own.
	issue := createInteractionIssue(t, handler, "RESW", "Hosts", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	recordedPrefix := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. "
	recordedLine := func(observed string) string {
		t.Helper()
		recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{"observed": observed}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		return decodeBody[recordedResult](t, recorded).Line
	}

	for index, host := range hostTexts {
		check := checkOf(t, read, fmt.Sprintf("c%d", index+1))
		if check.CI == nil {
			t.Fatalf("%s carries no ci", check.BlockID)
		}
		ciPrefix := "- Check " + check.BlockID + " (before_merge): pass at " + headCommit + ", from CI run " + ciCheckRun + ". "
		raw := displaymodel.CheckBlock{BlockID: check.BlockID, When: check.When, Text: host.text}
		for _, pairing := range []struct{ line, parse, got, want string }{
			{"recorded", "unparsed", recordedLine(host.text), recordedPrefix + host.text},
			{"recorded", "parsed", recordedLine(check.Text), recordedPrefix + host.parsed},
			{"CI", "parsed", check.CI.Line, ciPrefix + host.parsed},
			{"CI", "unparsed", ciVerdictLine(raw, ciCheckRun, "pass", headCommit, lineWordsFor(nil, testOrigins)), ciPrefix + host.text},
		} {
			t.Logf("%s | %s line | %s -> %q", host.name, pairing.line, pairing.parse, pairing.got)
			if pairing.got != pairing.want {
				t.Errorf("%s, %s line, %s: got %q, want %q", host.name, pairing.line, pairing.parse, pairing.got, pairing.want)
			}
		}
	}
}

// earlyStopTokens are the words a body of TestTheEarlyStopPrintsWhatWholeTextJudgingPrints is
// made of: plain words short and long, words the line drops (keys, links, hosts, markup, invisible
// and invalid runes), and words whose length puts them at the cut's edge.
var earlyStopTokens = []string{
	"a", "ab", "abc", "abcd", "abcde", "abcdefgh", "abcdefghijkl", "é", "日本語", "e\u0301",
	"UTF-8", "SHA-256", "kernel-6.8", "Lists", "[1,", "2]", "f(x)", "x\ufe0f",
	strings.Repeat("x", 79), strings.Repeat("y", 80), strings.Repeat("z", 81), strings.Repeat("w", 100),
	strings.Repeat("q", 75) + "ACME-12xyz", "ACME-12xyz",
	"ACME-12", "acme-3", "(ACME-4)", "dispatch://x/y", "https://dispatch.example/a", "dispatch.example",
	"vm-1.c.proj-1.internal", "vm.internal.", "box.example-tailnet.ts.net", "a->b", "Vec<u8>", "[ACME](#)-12",
	"ACME<!--", "-->-12", "**ACME**-12", "ACME\u034f-12", "ACME&#45;12", "\xff\xfe", "\xff",
	"…",
}

// earlyStopSeparators are the blanks between the words of such a body.
var earlyStopSeparators = []string{" ", " ", " ", "  ", "\t", "\n", "\u00a0", "\u3000"}

// earlyStopBody is one body of up to 44 words of earlyStopTokens, drawn from r.
func earlyStopBody(r *rand.Rand) string {
	var body strings.Builder
	if r.IntN(4) == 0 {
		body.WriteString(earlyStopSeparators[r.IntN(len(earlyStopSeparators))])
	}
	for index := range r.IntN(45) {
		if index > 0 {
			body.WriteString(earlyStopSeparators[r.IntN(len(earlyStopSeparators))])
		}
		body.WriteString(earlyStopTokens[r.IntN(len(earlyStopTokens))])
	}
	if r.IntN(4) == 0 {
		body.WriteString(earlyStopSeparators[r.IntN(len(earlyStopSeparators))])
	}
	return body.String()
}

// wholeTextKept is what lineWords keeps of text when every word is judged: kept words and one
// `…` per consecutive dropped run, joined by single blanks. drops is the line's verdict on a word
// (lineWords.drops); it is all wholeTextKept shares with keepThrough, so it reads the whole text
// whatever the early stop does.
func wholeTextKept(drops func(word string) bool, text string) string {
	var kept []string
	for _, word := range strings.Fields(text) {
		if drops(word) {
			word = "…"
			if len(kept) > 0 && kept[len(kept)-1] == word {
				continue
			}
		}
		kept = append(kept, word)
	}
	return strings.Join(kept, " ")
}

// earlyStopBodies is how many bodies TestTheEarlyStopPrintsWhatWholeTextJudgingPrints judges.
const earlyStopBodies = 50000

// earlyStopShards is how many subtests judge those bodies beside each other, each a run of 200
// consecutive bodies. Judging every body costs about a minute of CPU under -race, and the package
// runs eight tests at once (apiTestParallelism), so on four CPUs each runs at about half a CPU: a
// run of 200 bodies takes about half a second there.
const earlyStopShards = 250

// The line judges a text's words only until its kept text passes the cut (keepThrough), and the
// tail it prints, the kept text cut (cut), equals the tail judging the whole text prints
// (wholeTextKept), over earlyStopBodies random bodies from a seeded generator, so every run judges
// the same bodies. With nothing kept both tails are empty, since cut of an empty text is empty and
// keepThrough keeps a word before it can stop. The run counts the bodies where the stop left out a
// word that whole-text judging keeps (a lower bound on the bodies where judging stopped early) and
// the bodies whose tail was cut, and fails on none of either, which would mean it tested nothing.
// Its control stops judging one rune early (budget 79, as `runes >= budget` would): that tail must
// differ from the whole text's on some body, which shows the comparison can fail.
//
// Whole-text judging reads each word's verdict from a table of drops's verdicts on the tokens of
// earlyStopTokens, judged once. Every word of a body is one of those tokens, since every separator
// is blanks alone and no token holds a blank, which the test checks first; and drops reads nothing
// but the word and the lineWords it is called on, so the table answers what drops would. A word
// the table lacks is judged by drops and fails the test, since that claim would then be wrong. The
// bodies are judged in earlyStopShards runs beside each other: one pass draws every body from the
// generator and keeps its state where each run begins, and each run draws its own bodies again
// from that state. The counts are totalled once every run is judged, and at most three mismatches
// are reported across all the runs.
func TestTheEarlyStopPrintsWhatWholeTextJudgingPrints(t *testing.T) {
	t.Parallel()
	words := lineWordsFor([]string{"ACME", "RESK"}, testOrigins)
	for _, separator := range earlyStopSeparators {
		if separator == "" || strings.ContainsFunc(separator, func(r rune) bool { return !unicode.IsSpace(r) }) {
			t.Fatalf("the separator %q is not blanks alone, so a body's words need not be its tokens", separator)
		}
	}
	verdicts := make(map[string]bool, len(earlyStopTokens))
	for _, token := range earlyStopTokens {
		if token == "" || strings.ContainsFunc(token, unicode.IsSpace) {
			t.Fatalf("the token %q is empty or holds a blank, so a body's words need not be its tokens", token)
		}
		verdicts[token] = words.drops(token)
	}

	source := rand.NewPCG(4517, 50)
	r := rand.New(source)
	perShard := (earlyStopBodies + earlyStopShards - 1) / earlyStopShards
	var starts []rand.PCG
	for index := range earlyStopBodies {
		if index%perShard == 0 {
			starts = append(starts, *source)
		}
		earlyStopBody(r)
	}

	var stopped, cut, mismatches, controlMismatches, unjudged atomic.Int64
	t.Run("bodies", func(t *testing.T) {
		for shard, start := range starts {
			t.Run(fmt.Sprintf("shard %03d of %d", shard+1, len(starts)), func(t *testing.T) {
				t.Parallel()
				r := rand.New(&start)
				judged := func(word string) bool {
					if drops, ok := verdicts[word]; ok {
						return drops
					}
					if unjudged.Add(1) <= 3 {
						t.Errorf("a body holds the word %q, which is no token of earlyStopTokens: the table holds no verdict on it", word)
					}
					return words.drops(word)
				}
				for range min(perShard, earlyStopBodies-shard*perShard) {
					body := earlyStopBody(r)
					wholeKept := wholeTextKept(judged, body)
					whole := words.cut(wholeKept)
					stoppedKept := words.keepThrough(body, checkResultReadingRunes)
					if stoppedKept != wholeKept {
						stopped.Add(1)
					}
					if utf8.RuneCountInString(wholeKept) > checkResultReadingRunes {
						cut.Add(1)
					}
					if got := words.cut(stoppedKept); got != whole {
						if mismatches.Add(1) <= 3 {
							t.Errorf("for %q the early stop prints %q, judging the whole text prints %q", body, got, whole)
						}
					}
					if words.cut(words.keepThrough(body, checkResultReadingRunes-1)) != whole {
						controlMismatches.Add(1)
					}
				}
			})
		}
	})
	t.Logf("bodies %d: the stop left out a kept word on %d, the tail was cut on %d, mismatches %d; control (budget %d): mismatches %d",
		earlyStopBodies, stopped.Load(), cut.Load(), mismatches.Load(), checkResultReadingRunes-1, controlMismatches.Load())
	if stopped.Load() == 0 || cut.Load() == 0 {
		t.Fatalf("the stop left out a kept word on %d bodies and the tail was cut on %d: the run tested nothing", stopped.Load(), cut.Load())
	}
	if controlMismatches.Load() == 0 {
		t.Fatalf("a stop one rune early printed the whole text's tail on every body: the comparison cannot fail")
	}
}

// The line of a check CI proves ends at its run when the cut keeps nothing of the check's words,
// as it does when the words keep nothing before the cut: a text whose only word is longer than the
// budget and whose cut part holds an issue key the whole word did not. A word whose cut part holds
// no key is printed cut, which is the control.
func TestTheCILineEndsAtTheRunWhenTheCutKeepsNothing(t *testing.T) {
	t.Parallel()
	words := lineWordsFor([]string{"ACME"}, testOrigins)
	prefix := "- Check c1 (before_merge): pass at " + headCommit + ", from CI run " + ciCheckRun + "."
	for _, row := range []struct{ name, text, want string }{
		{"a cut that would leave an issue key", strings.Repeat("/", 73) + "ACME-12xyz tail words", prefix},
		{"only dropped words", "ACME-12 dispatch-* depends_on", prefix},
		{"a cut inside a word that names no project", strings.Repeat("/", 73) + "abcdefgh tail words",
			prefix + " " + strings.Repeat("/", 73) + "abcdefg…"},
	} {
		check := displaymodel.CheckBlock{BlockID: "c1", When: "before_merge", Text: row.text}
		if got := ciVerdictLine(check, ciCheckRun, "pass", headCommit, words); got != row.want {
			t.Errorf("%s: the CI line = %q, want %q", row.name, got, row.want)
		}
	}
}

// Both line kinds mark each dropped run without changing the words they refuse. Marks survive the
// cut's second judging, count toward its budget and never form the whole tail.
func TestResultLinesMarkDroppedWordRuns(t *testing.T) {
	t.Parallel()
	words := lineWordsFor([]string{"ACME"}, testOrigins)
	for _, row := range []struct{ name, reading, want string }{
		{
			"separate dropped runs",
			"All 41 dispatch-* notes have exactly title, parent, depends_on, paths",
			"All 41 … notes have exactly title, parent, … paths",
		},
		{"consecutive dropped words", "Read dispatch-* depends_on paths", "Read … paths"},
		{"leading and trailing drops", "dispatch-* notes depends_on", "… notes …"},
		{"literal marks join a dropped run", "Read … dispatch-* … paths", "Read … paths"},
		{"only dropped words", "dispatch-* depends_on", ""},
		{"only literal marks", "… …", ""},
		{
			"a cut immediately after a mark",
			strings.Repeat("a", 70) + " title, dispatch-* paths",
			strings.Repeat("a", 70) + " title, …",
		},
		{
			"a mark survives re-keeping the cut",
			"dispatch-* " + strings.Repeat("a", 70) + " title, paths",
			"… " + strings.Repeat("a", 70) + " title,…",
		},
		{
			"a mark counts as one rune and its blank",
			strings.Repeat("a", 76) + " dispatch-* ok",
			strings.Repeat("a", 76) + " …",
		},
		{
			"a cut keeps a long word after a leading mark",
			"dispatch-* " + strings.Repeat("a", 90),
			"… " + strings.Repeat("a", 78) + "…",
		},
		{
			"an issue key drops and a host below .internal. stays",
			"ACME-12 ran on dispatch.internal.example and passed.",
			"… ran on dispatch.internal.example and passed.",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := resolvedCheck{checkBlockRef: checkBlockRef{BlockID: "k1"}}
			check.Attributes.When = "before_merge"
			result := displaymodel.CheckResult{
				Role: "implementer", Verdict: "pass", CommitSHA: headCommit, Observed: row.reading,
			}
			recordedWant := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. "
			if row.want == "" {
				recordedWant += "The reading holds only words this line leaves out."
			} else {
				recordedWant += row.want
			}
			recorded := checkResultLine(check, result, words)
			if recorded != recordedWant {
				t.Errorf("recorded line = %q, want %q", recorded, recordedWant)
			}
			ciCheck := displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: row.reading}
			ciWant := "- Check k1 (before_merge): pass at " + headCommit + ", from CI run checks."
			if row.want != "" {
				ciWant += " " + row.want
			}
			ci := ciVerdictLine(ciCheck, "checks", "pass", headCommit, words)
			if ci != ciWant {
				t.Errorf("CI line = %q, want %q", ci, ciWant)
			}
			for _, line := range []string{recorded, ci} {
				requireNoPrivateReference(t, line)
			}
		})
	}
}
