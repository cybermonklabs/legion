//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/checkkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/results"
	"github.com/cybermonklabs/legion/internal/credentialform"

	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/internal/redact/credentials"
	"github.com/cybermonklabs/legion/internal/redact/credentials/credentialstest"
)

func TestResultPublicationKeepsCitationsAndMasksCredentials(t *testing.T) {
	t.Parallel()
	check := *results.NewResolvedCheckForTest(results.ResolvedCheckFieldsForTest{CheckBlockRef: results.CheckBlockRefForTest{BlockID: "c1"}})
	check.Attributes.When = "before_merge"
	const citation = "dispatch://ACME-12/spec"
	secret := "ds" + "p_" + strings.Repeat("abCdEf1", 6) + "z"
	// An AWS access key id is letters and digits alone, so no rule about a word's characters drops it.
	plain := credentialstest.SecretOf("an AWS access key id")
	reading := "ACME-12 " + citation + " " + secret + " " + plain + " passed"
	result := displaymodel.CheckResult{Observed: reading, CommitSHA: apitest.HeadCommit, Verdict: "pass"}
	ciCheck := displaymodel.CheckBlock{BlockID: "c1", When: "before_merge", Text: reading}
	for _, rows := range []struct{ name, line string }{
		{"recorded", results.CheckResultLineForTest(check, result)},
		{"ci", checkkit.CiVerdictLineForTest(ciCheck, "test ACME-12", "pass", apitest.HeadCommit)},
	} {
		t.Run(rows.name, func(t *testing.T) {
			for _, planted := range []string{secret, plain} {
				if strings.Contains(rows.line, planted) {
					t.Errorf("the publication line kept the synthetic credential %q: %q", planted[:4], rows.line)
				}
			}
			if !strings.Contains(rows.line, "ACME-12 "+citation+" … passed") {
				t.Errorf("the publication line did not preserve the issue key, the citation and their surrounding text: %q", rows.line)
			}
		})
	}
	if got := checkkit.CiVerdictLineForTest(ciCheck, "test "+secret, "pass", apitest.HeadCommit); strings.Contains(got, secret) ||
		!strings.Contains(got, "from the CI run the check names.") {
		t.Error("the publication line did not mask the run name")
	}
}

func TestRecordedLineKeepsReferencesAndMasksCredentials(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	token := credentialstest.SecretOf("a GitHub token")
	for _, tc := range []struct{ reading, want string }{
		{"Read dispatch://RESK-1/spec#b-r1 then https://example.com/x.", "Read dispatch://RESK-1/spec#b-r1 then https://example.com/x."},
		{"Ran build_job on box.internal for RESK-1.", "Ran build_job on box.internal for RESK-1."},
		{"Ran " + token + " on dispatch.example at RESK-1.", "Ran … on dispatch.example at RESK-1."},
		{token, "The reading holds only words this line leaves out."},
		{"Read\n\tthe  notes", "Read the notes"},
		{strings.Repeat("a", 70) + " title, more words here", strings.Repeat("a", 70) + " title,…"},
	} {
		recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": tc.reading}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. " + tc.want
		if got := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line; got != want {
			t.Errorf("recorded line did not match %q", want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAResultLineKeepsServedAndFormerHosts(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		ServedOrigins: []string{"https://b.example.test"}, FormerOrigins: []string{"https://old.example.test"},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	for _, row := range []struct{ name, observed, want string }{
		{"the canonical address's host", "Opened dispatch.example/runs/7 again.", "Opened dispatch.example/runs/7 again."},
		{"a served address's host", "Opened b.example.test/runs/7 again.", "Opened b.example.test/runs/7 again."},
		{"a served address's host in upper case", "Opened B.EXAMPLE.TEST/runs/7 again.", "Opened B.EXAMPLE.TEST/runs/7 again."},
		{"a former address's host", "Opened old.example.test/runs/7 again.", "Opened old.example.test/runs/7 again."},
		{"a former address's host in mixed case", "Opened Old.Example.Test/runs/7 again.", "Opened Old.Example.Test/runs/7 again."},
		{"a host that is no address of this Dispatch", "Opened other.example.test/runs/7 again.", "Opened other.example.test/runs/7 again."},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": row.observed}))
			if recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
			}
			line := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line
			if want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. " + row.want; line != want {
				t.Fatalf("line = %q, want %q", line, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestThePullRequestLineCarriesNoRunAndNoNegativeControl(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	apitest.CreateTestProject(t, handler, "ACME")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{
		"run":              "go test -run TestResultLine ./... # RESK-1",
		"negative_control": "Reverted ACME-12's guard and the run failed; see dispatch://RESK-1/spec.",
		"observed":         "ok",
	}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	line := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line
	if want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. ok"; line != want {
		t.Fatalf("line = %q, want %q", line, want)
	}
}

func TestAResultsDryRunAnswersTheLineAndRecordsNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	target := "/api/v1/issues/" + issue.Key + "/results/dry-run"
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{
		"run":              "go test ./... # RESK-1",
		"observed":         "RESK-1's open-items v14 lists every row.",
		"negative_control": "Broke RESK-1's guard and watched it fail.",
	})
	testserver.HoldRole(t, handler, issue.Key, "implementer", "ses-implementer")
	events := apitest.IssueEventTypes(t, handler, issue.Key)

	body["actor"] = map[string]any{"kind": "session", "id": "ses-implementer"}
	dry := apitest.BearerRequest(t, handler, http.MethodPost, target, body)
	if dry.Code != http.StatusOK {
		t.Fatalf("dry-run a result: status=%d body=%s, want 200", dry.Code, dry.Body.String())
	}
	line := apitest.DecodeBody[apitest.ResultDryRun](t, dry).Line
	want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. RESK-1's open-items v14 lists every row."
	if line != want {
		t.Fatalf("the dry run's line = %q, want %q", line, want)
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the dry run recorded %+v, want nothing", results)
	}
	if after := apitest.IssueEventTypes(t, handler, issue.Key); !slices.Equal(after, events) {
		t.Fatalf("the dry run moved the issue's events from %v to %v, want them unmoved", events, after)
	}

	for _, refused := range []struct {
		name string
		body map[string]any
		code string
	}{
		{"a check no Verification document holds", apitest.ResultBody("k9", "pass", apitest.HeadCommit, nil), "UNKNOWN_CHECK"},
		{"a verdict that is neither pass nor fail", apitest.ResultBody("k1", "maybe", apitest.HeadCommit, nil), "RESULT_INPUT"},
		{"a pass that counts a failed case", apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"failed": 1}), "RESULT_CONTRADICTS"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, target, refused.body, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code {
			t.Fatalf("the dry run of %s: status=%d body=%s, want 400 %s", refused.name, response.Code, response.Body.String(), refused.code)
		}
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the refused dry runs recorded %+v, want nothing", results)
	}

	recorded := testserver.RecordResult(t, handler, issue.Key, body)
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if got := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line; got != line {
		t.Fatalf("the record's line = %q, want the dry run's %q", got, line)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCIPullRequestLineKeepsCitationsAndDropsCredentials(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCQ", "acme/widgets", "CI line")
	secret := "ds" + "p_" + strings.Repeat("abCdEf1", 6) + "z"
	citation := issue.Key + " https://example.com/checks"
	words := citation + " " + secret + " passed"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#c1 "+apitest.CiCheckKept+"}\n"+words+"\n:::\n")
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(31, apitest.CiCheckRun, "success")})

	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if check.Text != words {
		t.Fatalf("c1's text = %q, want its words whole, %q", check.Text, words)
	}
	if check.CI == nil {
		t.Fatalf("c1 carries no ci")
	}
	want := "- Check c1 (before_merge): pass at " + apitest.HeadCommit + ", from CI run " + apitest.CiCheckRun + ". " + citation + " … passed"
	if check.CI.Line != want {
		t.Fatalf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCIPullRequestLineKeepsIssueKeysInTheRunName(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESCQ", "CI run name", "A spec\n")
	withControl := `negative_control="` + apitest.CiCheckNegativeControl + `" `
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", withControl+`ci_check="e2e `+issue.Key+`"`)+"\n"+
			apitest.CiCheckBlock("c2", withControl+`ci_check="`+issue.Key+`"`)+"\n"+
			apitest.CiCheckBlock("c3", withControl+`ci_check="unit_tests (test_build.py, 0)"`)+"\n"+
			apitest.CiCheckBlock("c4", withControl+`ci_check="unit_tests (test_build.py, 1)"`)+"\n"+
			apitest.CiCheckBlock("c5", withControl+`ci_check="e2e build"`)+"\n"+
			apitest.CiCheckBlock("c6", withControl+`ci_check="e2e  build"`))

	read := apitest.ReadResults(t, handler, issue.Key)
	for _, want := range []struct{ check, line string }{
		{"c1", "- Check c1 (before_merge): CI run e2e " + issue.Key + " has no result (no_head)"},
		{"c2", "- Check c2 (before_merge): CI run " + issue.Key + " has no result (no_head)"},
		{"c3", "- Check c3 (before_merge): CI run unit_tests (test_build.py, 0) has no result (no_head)"},
		{"c4", "- Check c4 (before_merge): CI run unit_tests (test_build.py, 1) has no result (no_head)"},
		{"c5", "- Check c5 (before_merge): CI run e2e build has no result (no_head)"},
		{"c6", "- Check c6 (before_merge): CI run e2e build has no result (no_head)"},
	} {
		check := apitest.CheckOf(t, read, want.check)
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
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCQ", "acme/widgets", "CI verdict line")
	const run = "unit_tests (test_build.py, 0)"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+run+`"`))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(31, run, "success")})

	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if check.CI == nil {
		t.Fatalf("c1 carries no ci")
	}
	if check.CI.Run != run {
		t.Errorf("c1's ci.run = %q, want the name whole, %q", check.CI.Run, run)
	}
	want := "- Check c1 (before_merge): pass at " + apitest.HeadCommit + ", from CI run " + run + ". The server builds at the head."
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
				want := checkkit.LineCutForTest(checkkit.LineWordsThroughForTest(body, found, len(body)))
				if got := checkkit.LineCutForTest(checkkit.LineWordsThroughForTest(body, found, checkkit.CheckResultReadingRunesForTest)); got != want {
					t.Errorf("bounded join loses a word for %d copies of %q", count, word)
				}
			}
		}
	}
	body := strings.Repeat("abcd ", 17)
	if checkkit.LineCutForTest(checkkit.LineWordsThroughForTest(body, nil, checkkit.CheckResultReadingRunesForTest-2)) == checkkit.LineText(body) {
		t.Fatal("control: an early stop two runes short must change the cut")
	}
}

func TestTheCutShortensNoIssueKey(t *testing.T) {
	t.Parallel()
	token := credentialstest.SecretOf("a Dispatch agent token")
	for _, lead := range []string{"", token + " "} {
		// The pads move the cut through every rune of ACME-1234, and before and after it.
		for pad := 40; pad <= 65; pad++ {
			url := "https://example.com/" + strings.Repeat("a", pad) + "/ACME-1234"
			line := checkkit.LineText(lead + url + " passed")
			if !strings.HasPrefix(strings.TrimPrefix(line, "… "), "https://example.com/") {
				t.Errorf("pad %d, lead %d bytes: the line lost the link's start: %q", pad, len(lead), line)
			}
			if strings.Contains(line, "ACME") && !strings.Contains(line, "ACME-1234") {
				t.Errorf("pad %d, lead %d bytes: the cut made a shorter word of the issue key: %q", pad, len(lead), line)
			}
		}
	}
	if line := checkkit.LineText("https://example.com/" + strings.Repeat("a", 40) + "/ACME-1234 passed"); !strings.Contains(line, "ACME-1234") {
		t.Fatalf("control: a link inside the limit keeps its issue key: %q", line)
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
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	ciIssue := testserver.IssueInRepository(t, handler, "RESWC", "acme/widgets", "CI hosts")
	var document strings.Builder
	for index, host := range hostTexts {
		fmt.Fprintf(&document, ":::check{#c%d %s}\n%s\n:::\n\n", index+1, apitest.CiCheckKept, host.text)
	}
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+ciIssue.Key, "verification.md", document.String())
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", ciIssue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(31, apitest.CiCheckRun, "success")})
	read := apitest.ReadResults(t, handler, ciIssue.Key)

	issue := apitest.CreateInteractionIssue(t, handler, "RESW", "Hosts", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	recordedPrefix := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. "
	recordedLine := func(observed string) string {
		t.Helper()
		recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": observed}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line
	}

	for index, host := range hostTexts {
		check := apitest.CheckOf(t, read, fmt.Sprintf("c%d", index+1))
		if check.CI == nil {
			t.Fatalf("%s carries no ci", check.BlockID)
		}
		ciPrefix := "- Check " + check.BlockID + " (before_merge): pass at " + apitest.HeadCommit + ", from CI run " + apitest.CiCheckRun + ". "
		raw := displaymodel.CheckBlock{BlockID: check.BlockID, When: check.When, Text: host.text}
		for _, pairing := range []struct{ line, parse, got, want string }{
			{"recorded", "unparsed", recordedLine(host.text), recordedPrefix + host.text},
			{"recorded", "parsed", recordedLine(check.Text), recordedPrefix + host.parsed},
			{"CI", "parsed", check.CI.Line, ciPrefix + host.parsed},
			{"CI", "unparsed", checkkit.CiVerdictLineForTest(raw, apitest.CiCheckRun, "pass", apitest.HeadCommit), ciPrefix + host.text},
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
		{"a word whose normal form differs stays as written", "The \ufb01le passed.", "The \ufb01le passed."},
		{"cut ends at a mark", strings.Repeat("a", 76) + " " + token + " ok", strings.Repeat("a", 76) + " …"},
		// A cut inside a word goes back past the letters, digits, - and _ it would end in.
		{"a long word after a mark", token + " " + strings.Repeat("a", 90), ""},
		{"no part of a long credential word", strings.Repeat("/", 73) + token, ""},
		{"cut inside an ordinary word", strings.Repeat("/", 73) + "abcdefgh tail", strings.Repeat("/", 73) + "…"},
		{"cut inside 81 bytes that are not UTF-8", strings.Repeat("\xff", 81), strings.Repeat("\uFFFD", 80) + "…"},
		{"scan boundary hides the tail", strings.Repeat(token+" ", (credentials.ScanBytes-128)/(len(token)+1)) +
			strings.Repeat("z", 200) + " visible", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := *results.NewResolvedCheckForTest(results.ResolvedCheckFieldsForTest{CheckBlockRef: results.CheckBlockRefForTest{BlockID: "k1"}})
			check.Attributes.When = "before_merge"
			result := displaymodel.CheckResult{
				Role: "implementer", Verdict: "pass", CommitSHA: apitest.HeadCommit, Observed: row.reading,
			}
			recordedWant := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. "
			if row.want == "" {
				recordedWant += "The reading holds only words this line leaves out."
			} else {
				recordedWant += row.want
			}
			recorded := results.CheckResultLineForTest(check, result)
			if recorded != recordedWant {
				t.Errorf("recorded line = %q, want %q", recorded, recordedWant)
			}
			ciCheck := displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: row.reading}
			// The routes that answer ci's line promise one … for each run of dropped words, so a
			// check whose every word is dropped ends its line with one.
			ciWant := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", from CI run checks. "
			if row.want == "" {
				ciWant += "…"
			} else {
				ciWant += row.want
			}
			ci := checkkit.CiVerdictLineForTest(ciCheck, "checks", "pass", apitest.HeadCommit)
			if ci != ciWant {
				t.Errorf("CI line = %q, want %q", ci, ciWant)
			}
		})
	}
}

// TestResultLinesKeepAWordThatHoldsAnAtAsWritten: a word that holds @ and no part of a credential
// stays as written in the recorded line and in ci's line: a GitHub login or team after @, an email
// address and a Dispatch person reference. The routes promise the reading's words as written but
// for each word that holds part of a credential (checkkit.ResultLineText), and #13316 kept
// addresses and references on purpose; Dispatch answers the line to its caller and writes it to
// GitHub nowhere. The controls: a credential after the same mention is dropped, and so is a URL
// whose user and password stand before its @, which is one word with its credential.
func TestResultLinesKeepAWordThatHoldsAnAtAsWritten(t *testing.T) {
	t.Parallel()
	check := *results.NewResolvedCheckForTest(results.ResolvedCheckFieldsForTest{CheckBlockRef: results.CheckBlockRefForTest{BlockID: "k1"}})
	check.Attributes.When = "before_merge"
	token := credentialstest.SecretOf("a Dispatch agent token")
	for _, row := range []struct{ reading, want string }{
		{"Asked @alice to rerun it.", "Asked @alice to rerun it."},
		{"Mailed alice@example.com and @legion/contracts.", "Mailed alice@example.com and @legion/contracts."},
		{"Owner dispatch://person/alice@example.com agreed.", "Owner dispatch://person/alice@example.com agreed."},
		{"Asked @alice for " + token + " today.", "Asked @alice for … today."},
		{"Cloned https://me:pw1@example.com as @alice.", "Cloned … as @alice."},
	} {
		recorded := results.CheckResultLineForTest(check, displaymodel.CheckResult{
			Role: "implementer", Verdict: "pass", CommitSHA: apitest.HeadCommit, Observed: row.reading,
		})
		if want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. " + row.want; recorded != want {
			t.Errorf("recorded line = %q, want %q", recorded, want)
		}
		ciCheck := displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: row.reading}
		ci := checkkit.CiVerdictLineForTest(ciCheck, "checks", "pass", apitest.HeadCommit)
		if want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", from CI run checks. " + row.want; ci != want {
			t.Errorf("CI line = %q, want %q", ci, want)
		}
	}
}

func TestPublicationTextRedactsEachCredentialShape(t *testing.T) {
	t.Parallel()
	for _, shape := range credentialstest.Shapes() {
		t.Run(shape.Name, func(t *testing.T) {
			body := checkkit.LineText(shape.Text)
			for _, piece := range shape.Pieces() {
				if strings.Contains(body, piece) {
					t.Error("publication contains a piece of a synthetic credential")
				}
			}
			if shape.NearMiss != "" {
				want := checkkit.LineCutForTest(strings.Join(strings.Fields(shape.NearMiss), " "))
				body := checkkit.LineText(shape.NearMiss)
				// credentialform's forms go by a token's prefix and length alone, so a near miss of
				// the detector's rule can still be one, and then the line leaves it out.
				if credentialform.Spans(shape.NearMiss) != nil {
					if body == want {
						t.Errorf("publication kept a credential of a form of credentialform: got %q", body)
					}
				} else if body != want {
					t.Errorf("publication changed a non-credential: got %q", body)
				}
			}
		})
	}
	for _, readable := range credentialstest.Readable() {
		if got := checkkit.LineText(readable); got != readable {
			t.Errorf("publication changed %q to %q", readable, got)
		}
	}
	// A token that a comma, a full stop or a bracket follows: most of gitleaks' rules end a token at
	// a blank, a quote, a ; or the text's end alone.
	for _, name := range []string{"an npm token", "a Hugging Face token", "a Stripe live key", "a Google API key", "a Groq API key"} {
		token := credentialstest.SecretOf(name)
		for _, after := range []string{",", ".", ")", "]"} {
			reading := "The rig used " + token + after + " and the registry refused it."
			if got, want := checkkit.LineText(reading), "The rig used … and the registry refused it."; got != want {
				t.Errorf("publication of %s before %q = %q, want %q", name, after, got, want)
			}
		}
	}
	// Tokens of credentialform's forms that no rule of the detector names whole: a Claude session
	// key and a Slack refresh token.
	for _, token := range []string{"sk-" + "ant-sid01-" + strings.Repeat("Qx7Lm2", 12), "xo" + "xe-1-" + strings.Repeat("KQ7M2", 10)} {
		if got, want := checkkit.LineText("used "+token+" then"), "used … then"; got != want {
			t.Errorf("publication of a token of a form of credentialform = %q, want %q", got, want)
		}
	}
}
