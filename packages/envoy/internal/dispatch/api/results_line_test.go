package api

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/redact/credentials"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
)

// TestAResultLineKeepsEveryWordOfTheReading: a pull-request body line carries the reading's words
// as written, in the record's line and in its dry run's: issue keys of projects this Dispatch
// holds, a dispatch:// address, a URL, a host below `.internal`, a Tailscale MagicDNS host, this
// Dispatch's own host, a mention, a reference and markup. A word that holds part of a credential
// is the one word it leaves out, each probe of credentialProbes among them. The controls are what
// the line still does to a reading: it joins a reading's lines into one, and cuts a long reading at
// a word boundary, with `…` at the cut.
func TestAResultLineKeepsEveryWordOfTheReading(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "INFRA", "Line", "A spec\n")
	createTestProject(t, handler, "ACME")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	holdRole(t, handler, issue.Key, "implementer", "ses-implementer")

	long := "The rig drove the command against a local Dispatch and the refusal named the flag it wanted, which is the whole of the case."
	agent := credentialstest.SecretOf("a Dispatch agent token")
	github := credentialstest.SecretOf("a GitHub token")
	aws := credentialstest.SecretOf("an AWS access key id")
	rows := append([]struct{ name, reading, want string }{
		{
			"credentials drop, and a host, a key and an address beside them stay",
			"db.prod.internal took " + agent + ", INFRA-4192 took " + github + " and dispatch://INFRA-4192 took " + aws,
			"db.prod.internal took … INFRA-4192 took … and dispatch://INFRA-4192 took …",
		},
		{"issue keys of two projects this Dispatch holds", "fixed in INFRA-4192 and ACME-12", "fixed in INFRA-4192 and ACME-12"},
		{"a dispatch:// address", "Matched dispatch://INFRA-4192 line by line.", "Matched dispatch://INFRA-4192 line by line."},
		{"a URL with a host", "Read https://example.com/x twice.", "Read https://example.com/x twice."},
		{"a host below .internal", "Asked db.prod.internal again.", "Asked db.prod.internal again."},
		{"a Tailscale MagicDNS host", "Asked box.example-tailnet.ts.net again.", "Asked box.example-tailnet.ts.net again."},
		{"this Dispatch's own host", "Opened dispatch.example/runs/7 again.", "Opened dispatch.example/runs/7 again."},
		{"a mention, a reference and markup", "Pinged @alice on #123 about Vec<u8> and ENVOY_TOKEN.", "Pinged @alice on #123 about Vec<u8> and ENVOY_TOKEN."},
		{"control: a reading of two lines reads as one", "first line\nsecond line", "first line second line"},
		{"control: a long reading is cut at a word boundary", long, "The rig drove the command against a local Dispatch and the refusal named the…"},
	}, credentialProbes()...)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			body := resultBody("k1", "pass", headCommit, map[string]any{"observed": row.reading})
			body["actor"] = map[string]any{"kind": "session", "id": "ses-implementer"}
			want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. " + row.want
			dry := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results/dry-run", body)
			if dry.Code != http.StatusOK {
				t.Fatalf("dry-run a result: status=%d body=%s, want 200", dry.Code, dry.Body.String())
			}
			if line := decodeBody[resultDryRun](t, dry).Line; line != want {
				t.Errorf("the dry run's line = %q, want %q", line, want)
			}
			recorded := recordResult(t, handler, issue.Key, body)
			if recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
			}
			if line := decodeBody[recordedResult](t, recorded).Line; line != want {
				t.Errorf("the record's line = %q, want %q", line, want)
			}
		})
	}
}

// The line carries the reading alone: never the command a result ran or its negative control,
// which every reader can read on the issue.
func TestThePullRequestLineCarriesNoRunAndNoNegativeControl(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{
		"run":              "go test -run TestResultLine ./... # on box.example-tailnet.ts.net",
		"negative_control": "Reverted the guard on vm-1.internal.example and the run failed; see https://dispatch.example/issues/RESK-1.",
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

// resultDryRun is the body POST /api/v1/issues/{key}/results/dry-run answers.
type resultDryRun struct {
	Line string `json:"line"`
}

// A result's dry run answers the line the record would answer for the same body, after the
// refusals the record makes before it writes, and records nothing: no row, no event.
func TestAResultsDryRunAnswersTheLineAndRecordsNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	target := "/api/v1/issues/" + issue.Key + "/results/dry-run"
	body := resultBody("k1", "pass", headCommit, map[string]any{
		"run":              "go test ./... # RESK-1",
		"observed":         "vm-1.internal's open-items v14 lists every row.",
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
	want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. vm-1.internal's open-items v14 lists every row."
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

// The line Dispatch writes for a check CI proves carries the check's words in place of a reading,
// as written: a tailnet host, an issue key and a dispatch:// address stay word for word, as the
// check's own text, which the results read answers beside it, holds them. The line is written at
// the read, so a check whose words were written before this rule answers it the same way.
func TestTheCIPullRequestLineKeepsTheChecksWords(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "RESCQ", "acme/widgets", "CI line")
	// The words fit the line's budget, so the line carries them whole.
	words := "box.example-tailnet.ts.net shows " + issue.Key + "'s build, as dispatch://" + issue.Key + " says."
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
	if want := "- Check c1 (before_merge): pass at " + headCommit + ", from CI run " + ciCheckRun + ". " + words; check.CI.Line != want {
		t.Fatalf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
}

// The run a check's ci_check names is text the check's author wrote, and a pull-request line names
// it by its words joined by single blanks, whatever they hold: `_`, parentheses, an issue key, a
// tailnet host. The runs `e2e build` and `e2e  build` read alike, the second with its blanks as
// one. Each row is reported, so a rule that gets several rows wrong shows each.
func TestTheCIPullRequestLineNamesTheRunByEveryWordOfItsName(t *testing.T) {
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
			ciCheckBlock("c6", withControl+`ci_check="e2e  build"`)+"\n"+
			ciCheckBlock("c7", withControl+`ci_check="e2e box.example-tailnet.ts.net"`))

	read := readResults(t, handler, issue.Key)
	for _, want := range []struct{ check, line string }{
		{"c1", "- Check c1 (before_merge): CI run e2e " + issue.Key + " has no result (no_head)"},
		{"c2", "- Check c2 (before_merge): CI run " + issue.Key + " has no result (no_head)"},
		{"c3", "- Check c3 (before_merge): CI run unit_tests (test_build.py, 0) has no result (no_head)"},
		{"c4", "- Check c4 (before_merge): CI run unit_tests (test_build.py, 1) has no result (no_head)"},
		{"c5", "- Check c5 (before_merge): CI run e2e build has no result (no_head)"},
		{"c6", "- Check c6 (before_merge): CI run e2e build has no result (no_head)"},
		{"c7", "- Check c7 (before_merge): CI run e2e box.example-tailnet.ts.net has no result (no_head)"},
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

// A pass or a fail names the run that proved it as a line with no result does, by every word of
// its name, and the check's words follow the run. The run's own name, which the read answers in
// ci.run, stays whole too.
func TestTheCIVerdictLineNamesTheRunThatProvedIt(t *testing.T) {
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
	want := "- Check c1 (before_merge): pass at " + headCommit + ", from CI run " + run + ". The server builds at the head."
	if check.CI.Line != want {
		t.Errorf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
}

// The line reads a text's words only until what it joined passes the cut's budget, because the
// cut reads no further. For a body whose words run on past the cut, the line from that shortened
// reading equals the line from joining the whole body. A stop placed one word too early changes
// the line, which shows the comparison can fail. Each `abcd` adds five runes with its blank, so
// the sixteenth ends at 79 runes, and a budget two runes lower stops there, which the cut then
// leaves whole.
func TestTheLineStopsReadingOnceItsTextPassesTheCut(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("abcd ", 17) + "box.example-tailnet.ts.net dispatch.internal.example/x efgh"
	found := credentials.Spans(body)
	whole := lineCut(strings.Join(strings.Fields(body), " "))
	if got := lineCut(lineWordsThrough(body, found, checkResultReadingRunes)); got != whole {
		t.Fatalf("the line from the shortened reading = %q, want the whole reading's %q", got, whole)
	}
	if early := lineCut(lineWordsThrough(body, found, checkResultReadingRunes-2)); early == whole {
		t.Fatalf("a stop one word too early gave the whole reading's line %q: the comparison cannot fail", early)
	}
}

// TestBlockWordsKeepsAURLAsWritten: a check's or a requirement's text keeps each URL its words
// write, bare, as an autolink, or run on after a dispatch:// address in the same word, as it keeps
// every other word. The control is a markdown link, whose target is an attribute and no text, so
// the text keeps its words alone.
func TestBlockWordsKeepsAURLAsWritten(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, markdown, want string }{
		{"a bare URL", "Read https://example.com/x twice.", "Read https://example.com/x twice."},
		{"an autolink", "See <https://example.org/y> first.", "See https://example.org/y first."},
		{"a URL run on after an address", "See dispatch://CORE-1,https://example.net/z too.", "See dispatch://CORE-1,https://example.net/z too."},
		{"control: a link keeps its text and no target", "Read [the guide](https://example.com/guide) first.", "Read the guide first."},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := pmdoc.Parse(row.markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", row.markdown, err)
			}
			if got := blockWords(tree); got != row.want {
				t.Errorf("blockWords = %q, want %q", got, row.want)
			}
		})
	}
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
// host; the parse reads a bare `www.` address as a link, as GFM does, and blockWords keeps a
// link's text, so the parsed form keeps the `www.` host as the raw form does.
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

// earlyStopTokens are the words a body of TestTheEarlyStopPrintsWhatJoiningTheWholeTextPrints is
// made of: words short and long, hosts, URLs, issue keys, markup, invisible and invalid runes,
// credentials the line leaves out, a literal `…`, and words whose length puts them at the cut's
// edge.
var earlyStopTokens = []string{
	"a", "ab", "abc", "abcd", "abcde", "abcdefgh", "abcdefghijkl", "é", "日本語", "e\u0301",
	"UTF-8", "SHA-256", "kernel-6.8", "Lists", "[1,", "2]", "f(x)", "x\ufe0f",
	strings.Repeat("x", 79), strings.Repeat("y", 80), strings.Repeat("z", 81), strings.Repeat("w", 100),
	strings.Repeat("q", 70) + "a.internalxyz", "a.internalxyz",
	"ACME-12", "acme-3", "(ACME-4)", "dispatch://ACME-5", "dispatch://x/y", "https://dispatch.example/a", "dispatch.example",
	"vm-1.c.proj-1.internal", "vm.internal.", "box.example-tailnet.ts.net", "a->b", "Vec<u8>", "[ACME](#)-12",
	"ACME<!--", "-->-12", "**ACME**-12", "ACME\u034f-12", "ACME&#45;12", "\xff\xfe", "\xff",
	credentialstest.SecretOf("a Dispatch agent token"),
	"(" + credentialstest.SecretOf("a GitHub token") + ")",
	credentialstest.SecretOf("an AWS access key id"),
	"…",
}

// wholeTextKept is text's words joined by single blanks, every word judged, with each run of
// consecutive words that hold part of a span of found, the credentials in text, or are a `…` of
// their own as one `…`: the rule lineWordsThrough follows, without its early stop.
func wholeTextKept(text string, found [][]int) string {
	var kept []string
	for start := 0; start < len(text); {
		r, size := utf8.DecodeRuneInString(text[start:])
		if unicode.IsSpace(r) {
			start += size
			continue
		}
		end := start + size
		for end < len(text) {
			if r, size = utf8.DecodeRuneInString(text[end:]); unicode.IsSpace(r) {
				break
			}
			end += size
		}
		word := text[start:end]
		if word == lineMark || slices.ContainsFunc(found, func(span []int) bool { return span[0] < end && start < span[1] }) {
			word = lineMark
		}
		start = end
		if word == lineMark && len(kept) > 0 && kept[len(kept)-1] == lineMark {
			continue
		}
		kept = append(kept, word)
	}
	return strings.Join(kept, " ")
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

// earlyStopBodies is how many bodies TestTheEarlyStopPrintsWhatJoiningTheWholeTextPrints reads.
const earlyStopBodies = 50000

// earlyStopShards is how many subtests read those bodies beside each other, each a run of 200
// consecutive bodies, so the run stays short under -race while the package runs eight tests at
// once (apiTestParallelism).
const earlyStopShards = 250

// The line reads a text's words only until what it joined passes the cut (lineWordsThrough), and
// the tail it prints, the joined text cut (lineCut), equals the tail of the whole text kept
// (wholeTextKept), over earlyStopBodies random bodies from a seeded generator, so every run reads
// the same bodies. The run counts the bodies where the stop left out a word (a lower bound on the
// bodies where reading stopped early) and the bodies whose tail was cut, and fails on none of
// either, which would mean it tested nothing. Its control stops reading one rune early (budget
// 79, as `runes >= budget` would): that tail must differ from the whole text's on some body, which
// shows the comparison can fail. The bodies are read in earlyStopShards runs beside each other:
// one pass draws every body from the generator and keeps its state where each run begins, and
// each run draws its own bodies again from that state. At most three mismatches are reported.
func TestTheEarlyStopPrintsWhatJoiningTheWholeTextPrints(t *testing.T) {
	t.Parallel()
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

	var stopped, cut, mismatches, controlMismatches atomic.Int64
	t.Run("bodies", func(t *testing.T) {
		for shard, start := range starts {
			t.Run(fmt.Sprintf("shard %03d of %d", shard+1, len(starts)), func(t *testing.T) {
				t.Parallel()
				r := rand.New(&start)
				for range min(perShard, earlyStopBodies-shard*perShard) {
					body := earlyStopBody(r)
					found := credentials.Spans(body)
					wholeJoined := wholeTextKept(body, found)
					whole := lineCut(wholeJoined)
					stoppedJoined := lineWordsThrough(body, found, checkResultReadingRunes)
					if stoppedJoined != wholeJoined {
						stopped.Add(1)
					}
					if utf8.RuneCountInString(wholeJoined) > checkResultReadingRunes {
						cut.Add(1)
					}
					if got := lineCut(stoppedJoined); got != whole {
						if mismatches.Add(1) <= 3 {
							t.Errorf("for %q the early stop prints %q, joining the whole text prints %q", body, got, whole)
						}
					}
					if lineCut(lineWordsThrough(body, found, checkResultReadingRunes-1)) != whole {
						controlMismatches.Add(1)
					}
				}
			})
		}
	})
	t.Logf("bodies %d: the stop left out a word on %d, the tail was cut on %d, mismatches %d; control (budget %d): mismatches %d",
		earlyStopBodies, stopped.Load(), cut.Load(), mismatches.Load(), checkResultReadingRunes-1, controlMismatches.Load())
	if stopped.Load() == 0 || cut.Load() == 0 {
		t.Fatalf("the stop left out a word on %d bodies and the tail was cut on %d: the run tested nothing", stopped.Load(), cut.Load())
	}
	if controlMismatches.Load() == 0 {
		t.Fatalf("a stop one rune early printed the whole text's tail on every body: the comparison cannot fail")
	}
}

// Both line kinds carry the text's words as written, on one line: hosts, a URL, issue keys, a
// dispatch:// address, a mention, a reference and markup stay. The controls are what the lines
// still do: they read lines and runs of blanks as single blanks, and cut a text longer than the
// budget at the last blank within it, or at the limit itself where the budget holds no blank,
// with `…` at the cut.
func TestBothLineKindsCarryTheTextWholeButForTheCut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, reading, want string }{
		{"hosts", "Ran on db.prod.internal and box.example-tailnet.ts.net.", "Ran on db.prod.internal and box.example-tailnet.ts.net."},
		{"a URL, an issue key and an address", "ACME-12 and dispatch://ACME-12 cite https://example.com/x.", "ACME-12 and dispatch://ACME-12 cite https://example.com/x."},
		{"markup, a mention and a reference", "All 41 dispatch-* notes have depends_on; @alice saw #123.", "All 41 dispatch-* notes have depends_on; @alice saw #123."},
		{"control: lines and runs of blanks read as single blanks", "Read\n\tthe  notes", "Read the notes"},
		{"control: a long text is cut at the last blank within the budget", strings.Repeat("a", 70) + " title, more words here", strings.Repeat("a", 70) + " title,…"},
		{"control: a text whose budget holds no blank is cut at the limit", strings.Repeat("/", 73) + "abcdefgh tail words", strings.Repeat("/", 73) + "abcdefg…"},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := resolvedCheck{checkBlockRef: checkBlockRef{BlockID: "k1"}}
			check.Attributes.When = "before_merge"
			result := displaymodel.CheckResult{
				Role: "implementer", Verdict: "pass", CommitSHA: headCommit, Observed: row.reading,
			}
			recordedWant := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. " + row.want
			if recorded := checkResultLine(check, result); recorded != recordedWant {
				t.Errorf("recorded line = %q, want %q", recorded, recordedWant)
			}
			ciCheck := displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: row.reading}
			ciWant := "- Check k1 (before_merge): pass at " + headCommit + ", from CI run checks. " + row.want
			if ci := ciVerdictLine(ciCheck, "checks", "pass", headCommit); ci != ciWant {
				t.Errorf("CI line = %q, want %q", ci, ciWant)
			}
		})
	}
}

// shapedCredential joins parts into one fixture credential, written in pieces so no line of this
// file holds a whole credential shape for a scanner to report. None is a real credential.
func shapedCredential(parts ...string) string { return strings.Join(parts, "") }

// credentialProbes are readings that each quote a credential beside words the line keeps, with
// the text the line keeps of each: a password in a URL, a password in a connection string assigned
// to a name, a bearer JWT and a signed query.
func credentialProbes() []struct{ name, reading, want string } {
	return []struct{ name, reading, want string }{
		{"a password in a clone URL", "cloned " + shapedCredential("https://deploy:", "hunter2", "@db.example/x") + " then ran", "cloned … then ran"},
		{"a password in a connection string", shapedCredential("DATABASE_URL=postgres://dispatch:", "s3cr3tPassw0rd", "@10.0.0.5:5432/dispatch") + " failed", "… failed"},
		{"a bearer JWT", "bearer " + shapedCredential("eyJ", "hbGciOiJIUzI1NiJ9.", "eyJ", "zdWIiOiJOb3RBU2VjcmV0In0.", "Not_A-SecretSig") + " then ran", "bearer … then ran"},
		{"a signed query", "fetched " + shapedCredential("https://storage.example/o?X-Goog-", "Signature=", "0b1f3a5c7e9d2468ace0") + " ok", "fetched … ok"},
	}
}

// Both line kinds leave out each word that holds part of a credential the detector finds, with
// one `…` in place of each run of such words: a Dispatch agent token, a GitHub token and an AWS
// access key id, every word of a PEM private key, which spans several words, a word of more than
// the budget that holds a token, and each probe of credentialProbes. A host, an issue key and a
// dispatch:// address in the same text stay. A reading of which only left-out words remain says
// so. The detector reads no further than credentials.ScanBytes: the word that limit runs through is
// left out, and so is every word past it. The control is a word one character short of a GitHub
// token's shape, which stays.
func TestBothLineKindsDropEachCredential(t *testing.T) {
	t.Parallel()
	agent := credentialstest.SecretOf("a Dispatch agent token")
	github := credentialstest.SecretOf("a GitHub token")
	aws := credentialstest.SecretOf("an AWS access key id")
	pem := credentialstest.SecretOf("a PEM private key")
	// Agent tokens to within 128 bytes of the detector's read limit, then a word that runs through
	// the limit, then a word past it.
	filler := strings.Repeat(agent+" ", (credentials.ScanBytes-128)/(len(agent)+1))
	rows := append([]struct{ name, reading, want string }{
		{
			"a Dispatch token, a GitHub token and an AWS key beside a host, a key and an address",
			"db.prod.internal took " + agent + ", INFRA-4192 took " + github + " and dispatch://INFRA-4192 took " + aws,
			"db.prod.internal took … INFRA-4192 took … and dispatch://INFRA-4192 took …",
		},
		{"consecutive credentials leave one mark", "Set " + agent + " " + github + " " + aws + " then.", "Set … then."},
		{"every word of a PEM private key", "key " + pem + " done", "key … done"},
		{"a word of more than the budget that holds a token", strings.Repeat("/", 70) + github, ""},
		{"the word the read's limit runs through, and every word past it", filler + strings.Repeat("z", 200) + " visible", ""},
		{"control: a word one character short of a GitHub token stays", "Saw " + github[:len(github)-1] + " once.", "Saw " + github[:len(github)-1] + " once."},
	}, credentialProbes()...)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			check := resolvedCheck{checkBlockRef: checkBlockRef{BlockID: "k1"}}
			check.Attributes.When = "before_merge"
			result := displaymodel.CheckResult{
				Role: "implementer", Verdict: "pass", CommitSHA: headCommit, Observed: row.reading,
			}
			recordedWant := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. " + row.want
			ciWant := "- Check k1 (before_merge): pass at " + headCommit + ", from CI run checks. " + row.want
			if row.want == "" {
				recordedWant += "The reading holds only words this line leaves out."
				ciWant = strings.TrimSuffix(ciWant, " ")
			}
			if recorded := checkResultLine(check, result); recorded != recordedWant {
				t.Errorf("recorded line = %q, want %q", recorded, recordedWant)
			}
			ciCheck := displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: row.reading}
			if ci := ciVerdictLine(ciCheck, "checks", "pass", headCommit); ci != ciWant {
				t.Errorf("CI line = %q, want %q", ci, ciWant)
			}
		})
	}
	if got, want := ciRunOfLine("e2e "+github), "the CI run the check names"; got != want {
		t.Errorf("a run named with a credential reads %q, want %q", got, want)
	}
}

// lineTails are the readings the two line kinds write of text: the recorded result's line and the
// CI line, each after its fixed head.
func lineTails(t *testing.T, text string) []string {
	t.Helper()
	check := resolvedCheck{checkBlockRef: checkBlockRef{BlockID: "k1"}}
	check.Attributes.When = "before_merge"
	recorded := checkResultLine(check, displaymodel.CheckResult{Role: "implementer", Verdict: "pass", CommitSHA: headCommit, Observed: text})
	ci := ciVerdictLine(displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: text}, "checks", "pass", headCommit)
	var tails []string
	for _, line := range []struct{ line, head string }{
		{recorded, "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. "},
		{ci, "- Check k1 (before_merge): pass at " + headCommit + ", from CI run checks. "},
	} {
		// A CI line whose text leaves only marks ends at its head's full stop.
		tail, ok := strings.CutPrefix(line.line+" ", line.head)
		if !ok {
			t.Fatalf("the line %q does not open with %q", line.line, line.head)
		}
		tails = append(tails, strings.TrimSuffix(tail, " "))
	}
	return tails
}

// Both line kinds leave out every word that holds part of a credential, for each shape of
// credentialstest: no piece of any of its secrets reaches either line. Each near miss stays whole,
// so the line leaves out none of its words and marks only a cut at its end.
func TestBothLineKindsLeaveOutEachShapeOfCredential(t *testing.T) {
	t.Parallel()
	for _, shape := range credentialstest.Shapes() {
		t.Run(shape.Name, func(t *testing.T) {
			for _, tail := range lineTails(t, shape.Text) {
				for _, piece := range shape.Pieces() {
					if strings.Contains(tail, piece) {
						t.Errorf("the line %q holds the secret's piece %q", tail, piece)
					}
				}
			}
			if shape.NearMiss == "" {
				return
			}
			whole := strings.Join(strings.Fields(shape.NearMiss), " ")
			for _, tail := range lineTails(t, shape.NearMiss) {
				kept := strings.TrimSuffix(tail, lineMark)
				if strings.Contains(kept, lineMark) || !strings.HasPrefix(whole, kept) || kept == "" {
					t.Errorf("the near miss's line %q left out a word of %q", tail, whole)
				}
			}
		})
	}
}

// Both line kinds keep each text of credentialstest.Readable whole, a commit SHA among them: the
// line leaves out none of its words.
func TestBothLineKindsKeepReadableText(t *testing.T) {
	t.Parallel()
	for _, text := range credentialstest.Readable() {
		for _, tail := range lineTails(t, text) {
			if tail != text {
				t.Errorf("the line of %q is %q, want the text whole", text, tail)
			}
		}
	}
}

// The lines of a reading of 1 MiB, the most a request's body holds, are written in well under a
// second, for a reading made to cost a scan the most: one run of short Slack-shaped words. They
// are written in a goroutine, so a line that takes far longer fails at the second, not at the
// package's deadline.
func TestTheLineOfAMebibyteReadingTakesWellUnderASecond(t *testing.T) {
	t.Parallel()
	unit := strings.Join([]string{"xo", "xb-a."}, "")
	crafted := strings.Repeat(unit, (1<<20)/len(unit)+1)[:1<<20]
	done := make(chan struct{})
	go func() {
		checkResultLine(resolvedCheck{}, displaymodel.CheckResult{Role: "implementer", Verdict: "pass", Observed: crafted})
		ciVerdictLine(displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: crafted}, "checks", "pass", headCommit)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("the lines of a 1 MiB crafted reading took more than a second")
	}
}
