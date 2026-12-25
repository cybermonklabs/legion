package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/redact/credentials"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
)

func TestResultPublicationKeepsCitationsAndMasksCredentials(t *testing.T) {
	t.Parallel()
	check := resolvedCheck{checkBlockRef: checkBlockRef{BlockID: "c1"}}
	check.Attributes.When = "before_merge"
	const citation = "dispatch://ACME-12/spec"
	secret := "ds" + "p_" + strings.Repeat("abCdEf1", 6) + "z"
	reading := "ACME-12 " + citation + " " + secret + " passed"
	result := displaymodel.CheckResult{Observed: reading, CommitSHA: headCommit, Verdict: "pass"}
	ciCheck := displaymodel.CheckBlock{BlockID: "c1", When: "before_merge", Text: reading}
	for _, rows := range []struct{ name, line string }{
		{"recorded", checkResultLine(check, result)},
		{"ci", ciVerdictLine(ciCheck, "test ACME-12", "pass", headCommit)},
	} {
		t.Run(rows.name, func(t *testing.T) {
			if strings.Contains(rows.line, secret) {
				t.Error("the publication line kept the synthetic credential")
			}
			if !strings.Contains(rows.line, "ACME-12 "+citation+" … passed") {
				t.Error("the publication line did not preserve the citation and its surrounding text")
			}
		})
	}
	if got := ciVerdictLine(ciCheck, "test "+secret, "pass", headCommit); strings.Contains(got, secret) ||
		!strings.Contains(got, "from the CI run the check names.") {
		t.Error("the publication line did not mask the run name")
	}
}

func TestRecordedLineKeepsReferencesAndMasksCredentials(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	token := credentialstest.SecretOf("a GitHub token")
	for _, tc := range []struct{ reading, want string }{
		{"Read dispatch://RESK-1/spec#b-r1 then https://example.com/x.", "Read dispatch://RESK-1/spec#b-r1 then https://example.com/x."},
		{"Ran build_job on box.internal for RESK-1.", "Ran build_job on box.internal for RESK-1."},
		{"Ran " + token + " on dispatch.example at RESK-1.", "Ran … on dispatch.example at RESK-1."},
		{token, "The reading holds only words this line leaves out."},
		{"Read\n\tthe  notes", "Read the notes"},
		{strings.Repeat("a", 70) + " title, more words here", strings.Repeat("a", 70) + " title,…"},
	} {
		recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{"observed": tc.reading}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. " + tc.want
		if got := decodeBody[recordedResult](t, recorded).Line; got != want {
			t.Errorf("recorded line did not match %q", want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAResultLineKeepsServedAndFormerHosts(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{
		servedOrigins: []string{"https://b.example.test"}, formerOrigins: []string{"https://old.example.test"},
	})
	issue := createInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	for _, row := range []struct{ name, observed, want string }{
		{"the canonical address's host", "Opened dispatch.example/runs/7 again.", "Opened dispatch.example/runs/7 again."},
		{"a served address's host", "Opened b.example.test/runs/7 again.", "Opened b.example.test/runs/7 again."},
		{"a served address's host in upper case", "Opened B.EXAMPLE.TEST/runs/7 again.", "Opened B.EXAMPLE.TEST/runs/7 again."},
		{"a former address's host", "Opened old.example.test/runs/7 again.", "Opened old.example.test/runs/7 again."},
		{"a former address's host in mixed case", "Opened Old.Example.Test/runs/7 again.", "Opened Old.Example.Test/runs/7 again."},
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

// If this test fails because it is brittle, delete it.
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
}

type resultDryRun struct {
	Line string `json:"line"`
}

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
	holdRole(t, handler, issue.Key, "implementer", "ses-implementer")
	events := issueEventTypes(t, handler, issue.Key)

	body["actor"] = map[string]any{"kind": "session", "id": "ses-implementer"}
	dry := bearerRequest(t, handler, http.MethodPost, target, body)
	if dry.Code != http.StatusOK {
		t.Fatalf("dry-run a result: status=%d body=%s, want 200", dry.Code, dry.Body.String())
	}
	line := decodeBody[resultDryRun](t, dry).Line
	want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. RESK-1's open-items v14 lists every row."
	if line != want {
		t.Fatalf("the dry run's line = %q, want %q", line, want)
	}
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

// If this test fails because it is brittle, delete it.
func TestTheCIPullRequestLineKeepsCitationsAndDropsCredentials(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESCQ", "acme/widgets", "CI line")
	secret := "ds" + "p_" + strings.Repeat("abCdEf1", 6) + "z"
	citation := issue.Key + " https://example.com/checks"
	words := citation + " " + secret + " passed"
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#c1 "+ciCheckKept+"}\n"+words+"\n:::\n")
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(31, ciCheckRun, "success")})

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	if check.Text != words {
		t.Fatalf("c1's text = %q, want its words whole, %q", check.Text, words)
	}
	if check.CI == nil {
		t.Fatalf("c1 carries no ci")
	}
	want := "- Check c1 (before_merge): pass at " + headCommit + ", from CI run " + ciCheckRun + ". " + citation + " … passed"
	if check.CI.Line != want {
		t.Fatalf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCIPullRequestLineKeepsIssueKeysInTheRunName(t *testing.T) {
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
		{"c1", "- Check c1 (before_merge): CI run e2e " + issue.Key + " has no result (no_head)"},
		{"c2", "- Check c2 (before_merge): CI run " + issue.Key + " has no result (no_head)"},
		{"c3", "- Check c3 (before_merge): CI run unit_tests (test_build.py, 0) has no result (no_head)"},
		{"c4", "- Check c4 (before_merge): CI run unit_tests (test_build.py, 1) has no result (no_head)"},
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
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCIVerdictLineNamesTheRunOnlyWhenItKeepsEveryWordOfIt(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESCQ", "acme/widgets", "CI verdict line")
	const run = "unit_tests (test_build.py, 0)"
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="`+run+`"`))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(31, run, "success")})

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	if check.CI == nil {
		t.Fatalf("c1 carries no ci")
	}
	if check.CI.Run != run {
		t.Errorf("c1's ci.run = %q, want the name whole, %q", check.CI.Run, run)
	}
	want := "- Check c1 (before_merge): pass at " + headCommit + ", from CI run " + run + ". The server builds at the head."
	if check.CI.Line != want {
		t.Errorf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
}

func TestLineCutKeepsTheSameWordsAfterEarlyStop(t *testing.T) {
	t.Parallel()
	token := credentialstest.SecretOf("a Dispatch agent token")
	for _, start := range []string{"", token + " ", "RESK-1 " + token + "\t"} {
		for _, word := range []string{"abcd", "日本語", "https://example.com/checks"} {
			for count := 5; count <= 28; count++ {
				body := start + strings.Repeat(word+" ", count) + "done"
				found := credentials.Spans(body)
				want := lineCut(lineWordsThrough(body, found, len(body)))
				if got := lineCut(lineWordsThrough(body, found, checkResultReadingRunes)); got != want {
					t.Errorf("bounded join loses a word for %d copies of %q", count, word)
				}
			}
		}
	}
	body := strings.Repeat("abcd ", 17)
	if lineCut(lineWordsThrough(body, nil, checkResultReadingRunes-2)) == lineText(body) {
		t.Fatal("control: an early stop two runes short must change the cut")
	}
}

var hostTexts = []struct{ name, text, parsed string }{
	{"a bare www. address", "see www.example.com for logs", "see www.example.com for logs"},
	{"a schemeless host and path", "example.com/logs", "example.com/logs"},
	{"a plain URL", "https://example.com/logs?page=2", "https://example.com/logs?page=2"},
}

// If this test fails because it is brittle, delete it.
func TestALineKeepsAPublicHostWithNoSchemeAsTheParseLeavesIt(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := resultsGitHubCI(t)
	ciIssue := issueInRepository(t, handler, "RESWC", "acme/widgets", "CI hosts")
	var document strings.Builder
	for index, host := range hostTexts {
		fmt.Fprintf(&document, ":::check{#c%d %s}\n%s\n:::\n\n", index+1, ciCheckKept, host.text)
	}
	uploadDocument(t, handler, "/api/v1/issues/"+ciIssue.Key, "verification.md", document.String())
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", ciIssue.Key)
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(31, ciCheckRun, "success")})
	read := readResults(t, handler, ciIssue.Key)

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
			{"CI", "unparsed", ciVerdictLine(raw, ciCheckRun, "pass", headCommit), ciPrefix + host.text},
		} {
			t.Logf("%s | %s line | %s -> %q", host.name, pairing.line, pairing.parse, pairing.got)
			if pairing.got != pairing.want {
				t.Errorf("%s, %s line, %s: got %q, want %q", host.name, pairing.line, pairing.parse, pairing.got, pairing.want)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestResultLinesMarkDroppedWordRuns(t *testing.T) {
	t.Parallel()
	token := credentialstest.SecretOf("a Dispatch agent token")
	for _, row := range []struct{ name, reading, want string }{
		{"separate runs", "Read " + token + " then " + token + " paths", "Read … then … paths"},
		{"consecutive runs", "Read " + token + " " + token + " paths", "Read … paths"},
		{"leading and trailing drops", token + " notes " + token, "… notes …"},
		{"literal marks join a dropped run", "Read … " + token + " … paths", "Read … paths"},
		{"only credential words", token + " " + token, ""},
		{"only literal marks", "… …", ""},
		{"cut ends at a mark", strings.Repeat("a", 76) + " " + token + " ok", strings.Repeat("a", 76) + " …"},
		{"cut a long word after a mark", token + " " + strings.Repeat("a", 90), "… " + strings.Repeat("a", 78) + "…"},
		{"no part of a long credential word", strings.Repeat("/", 73) + token, ""},
		{"cut inside an ordinary word", strings.Repeat("/", 73) + "abcdefgh tail", strings.Repeat("/", 73) + "abcdefg…"},
		{"scan boundary hides the tail", strings.Repeat(token+" ", (credentials.ScanBytes-128)/(len(token)+1)) +
			strings.Repeat("z", 200) + " visible", ""},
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
			recorded := checkResultLine(check, result)
			if recorded != recordedWant {
				t.Errorf("recorded line = %q, want %q", recorded, recordedWant)
			}
			ciCheck := displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: row.reading}
			ciWant := "- Check k1 (before_merge): pass at " + headCommit + ", from CI run checks."
			if row.want != "" {
				ciWant += " " + row.want
			}
			ci := ciVerdictLine(ciCheck, "checks", "pass", headCommit)
			if ci != ciWant {
				t.Errorf("CI line = %q, want %q", ci, ciWant)
			}
		})
	}
}

func TestPublicationTextRedactsEachCredentialShape(t *testing.T) {
	t.Parallel()
	for _, shape := range credentialstest.Shapes() {
		t.Run(shape.Name, func(t *testing.T) {
			body := lineText(shape.Text)
			for _, piece := range shape.Pieces() {
				if strings.Contains(body, piece) {
					t.Error("publication contains a piece of a synthetic credential")
				}
			}
			if shape.NearMiss != "" {
				want := strings.Join(strings.Fields(shape.NearMiss), " ")
				if body := lineText(shape.NearMiss); body != lineCut(want) {
					t.Errorf("publication changed a non-credential: got %q", body)
				}
			}
		})
	}
	for _, readable := range credentialstest.Readable() {
		if got := lineText(readable); got != readable {
			t.Errorf("publication changed %q to %q", readable, got)
		}
	}
}
