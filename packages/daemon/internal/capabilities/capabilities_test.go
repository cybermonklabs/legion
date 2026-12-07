package capabilities

//ci:reads packages/daemon/internal/capabilities/testdata/cases/capability-redaction-patterns.json TestNormalizeCleansEachDetailAsTheSharedFixtureSays, TestRedactCredentialsReachesAFixedPointWithinItsBound and TestCleanDetailKeepsWhatCameBeforeTheCutAndIsIdempotent read it through contracttest.Cases
//ci:reads packages/daemon/internal/capabilities/testdata/cases/capability-redaction-long-inputs.json TestCleanDetailKeepsLongNonCredentials reads it through contracttest.Cases
//ci:reads packages/contracts/fixtures/capability-redaction-plugin-report.json readFixture reads it

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/contracttest"
	"github.com/sjawhar/legion/daemon/internal/capabilities/fixturetext"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// every Name constant, so the table is held to the declared names and nothing else.
var names = []Name{
	Subagents, EvalJS, EvalPython, Browser, LSP, CodeGraph, WebSearch, Skills, MCP, RepositoryExtensions,
	DispatchEnvoyTools, GitHub, Secrets, ModelFallback, Toolchain, ClaudeCode, ResourceLimits, PoolCapacity,
	RepositoryCacheRoom, Network, OperatorSetup, ProductionIdentities,
}

// The table is the one declared list: every Name constant appears in it exactly once, and no row
// names anything else.
func TestTableNamesEveryCapabilityOnce(t *testing.T) {
	seen := map[Name]int{}
	for _, row := range Table {
		seen[row.Name]++
		if !slices.Contains(names, row.Name) {
			t.Errorf("Table names %q, which no Name constant declares", row.Name)
		}
		if row.Summary == "" {
			t.Errorf("row %s has no summary", row.Name)
		}
	}
	for _, name := range names {
		if seen[name] != 1 {
			t.Errorf("Table names %s %d times, want once", name, seen[name])
		}
	}
	if len(Table) != len(names) {
		t.Errorf("Table has %d rows, want the %d names", len(Table), len(names))
	}
}

// Every row is checked at one of the four sites.
func TestEveryRowHasASite(t *testing.T) {
	for _, row := range Table {
		if !slices.Contains([]Site{SiteImage, SiteLive, SiteDeployment, SiteWithheld}, row.Site) {
			t.Errorf("row %s is checked at %q, which is no site", row.Name, row.Site)
		}
	}
}

// The deployment rows are what a legion.yaml decided line may name, in the table's order: the
// repository caches' room last, after the pool's capacity.
func TestDecidableIsTheDeploymentRowsInTableOrder(t *testing.T) {
	if got, want := Decidable(), []Name{Secrets, ModelFallback, ResourceLimits, PoolCapacity, RepositoryCacheRoom}; !slices.Equal(got, want) {
		t.Errorf("Decidable() = %v, want %v", got, want)
	}
}

// Every deployment row says what the daemon measures it from, which the probe's table prints in
// its place (CheckImage), and no other row says so: a row added without it would print an empty
// source.
func TestEveryDeploymentRowSaysWhatTheDaemonMeasuresItFrom(t *testing.T) {
	for _, row := range Table {
		if deployment := row.Site == SiteDeployment; deployment != (row.MeasuredFrom != "") {
			t.Errorf("row %s at site %s is measured from %q, want a source on every deployment row and none elsewhere", row.Name, row.Site, row.MeasuredFrom)
		}
	}
}

// The live rows are what each claimed session measures while it runs, in the table's order.
func TestLiveIsTheLiveRowsInTableOrder(t *testing.T) {
	if got, want := Live(), []Name{Subagents, WebSearch, MCP, RepositoryExtensions, DispatchEnvoyTools, GitHub}; !slices.Equal(got, want) {
		t.Errorf("Live() = %v, want %v", got, want)
	}
}

// Every live row cites the Legion issue whose check proves it: the unchecked row's detail names it
// (Deployment.Report), so a row with no citation would print an empty parenthesis.
func TestEveryLiveRowHasACitation(t *testing.T) {
	for _, row := range Table {
		if row.Site != SiteLive {
			continue
		}
		if !strings.HasPrefix(row.Citation, "dispatch://LEGION-") {
			t.Errorf("live row %s cites %q, want the dispatch://LEGION-<n> issue whose check proves it", row.Name, row.Citation)
		}
	}
}

// A withheld row cites the Legion issue that withholds it, and only Legion's own keys: the root
// AGENTS.md keeps the deployment repository's project key out of the tree.
func TestWithheldRowsCiteALegionIssue(t *testing.T) {
	for _, row := range Table {
		if row.Site != SiteWithheld {
			continue
		}
		if !strings.HasPrefix(row.Citation, "dispatch://LEGION-") {
			t.Errorf("withheld row %s cites %q, want a dispatch://LEGION-<n> issue", row.Name, row.Citation)
		}
	}
	for _, row := range Table {
		for _, cited := range strings.Split(row.Citation, ",") {
			if cited = strings.TrimSpace(cited); cited != "" && !strings.HasPrefix(cited, "dispatch://LEGION-") {
				t.Errorf("row %s cites %q, which is not a LEGION issue", row.Name, cited)
			}
		}
	}
}

// unreported is a normalised report as Normalize fills one out from a wire that sent nothing:
// every live row in Table order, not OK, saying the session did not report it — with the given
// rows in their names' place.
func unreported(sent ...Row) []Row {
	rows := make([]Row, 0, len(Live()))
	for _, name := range Live() {
		row := Row{Name: name, Detail: "not reported by this session"}
		for _, candidate := range sent {
			if candidate.Name == name {
				row = candidate
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// Normalize turns what a session sent into the rows the daemon keeps: a name Table has no live
// row for is dropped and returned, a detail is one line (newlines, tabs, control characters and
// ANSI control sequences out, whitespace runs collapsed) cut on a rune boundary when longer than
// MaxReportDetail, a failing row with no detail left reads "no detail reported" while a passing
// row's empty detail stays empty, a live row the wire lacks is filled in as not reported, the rows
// come out in Table order whatever order the wire sent them, and a name sent twice keeps the first.
func TestNormalizeKeepsTheLiveRowsInTableOrder(t *testing.T) {
	long := strings.Repeat("€", 400)
	for _, testCase := range []struct {
		name        string
		rows        []claim.CapabilityRow
		wantKept    []Row
		wantDropped []string
	}{
		{
			name:     "nothing sent",
			wantKept: unreported(),
		},
		{
			name: "drops an unknown name",
			rows: []claim.CapabilityRow{
				{Name: "subagents", OK: true, Detail: "4 agents"},
				{Name: "teleport", OK: false, Detail: "no such row"},
				{Name: "eval-js", OK: true, Detail: "an image row, not a live one"},
			},
			wantKept:    unreported(Row{Name: Subagents, OK: true, Detail: "4 agents"}),
			wantDropped: []string{"teleport", "eval-js"},
		},
		{
			name:        "drops an unknown name cleaned, since the log quotes it",
			rows:        []claim.CapabilityRow{{Name: "teleport\nghp_EXAMPLEtoken0123456789abcdefghijklmn", OK: false, Detail: "no such row"}},
			wantKept:    unreported(),
			wantDropped: []string{"teleport ghp_***"},
		},
		{
			name:     "cuts a long detail on a rune boundary",
			rows:     []claim.CapabilityRow{{Name: "web-search", OK: false, Detail: long}},
			wantKept: unreported(Row{Name: WebSearch, Detail: strings.Repeat("€", 341)}),
		},
		{
			name:     "keeps a detail of exactly the limit, cleaned before the cut",
			rows:     []claim.CapabilityRow{{Name: "mcp", OK: true, Detail: "\n " + strings.Repeat("a", MaxReportDetail) + "\t"}},
			wantKept: unreported(Row{Name: MCP, OK: true, Detail: strings.Repeat("a", MaxReportDetail)}),
		},
		{
			name:     "floors a failing row's empty detail",
			rows:     []claim.CapabilityRow{{Name: "github", OK: false, Detail: ""}},
			wantKept: unreported(Row{Name: GitHub, Detail: "no detail reported"}),
		},
		{
			name:     "floors a failing row's detail that is only whitespace",
			rows:     []claim.CapabilityRow{{Name: "github", OK: false, Detail: "  \n\t "}},
			wantKept: unreported(Row{Name: GitHub, Detail: "no detail reported"}),
		},
		{
			name:     "keeps a passing row's empty detail empty",
			rows:     []claim.CapabilityRow{{Name: "github", OK: true, Detail: ""}},
			wantKept: unreported(Row{Name: GitHub, OK: true, Detail: ""}),
		},
		{
			name:     "puts a detail on one line with its control characters and sequences out",
			rows:     []claim.CapabilityRow{{Name: "mcp", OK: false, Detail: "not connected: evil\nserver\x1b[31m (boom)\x1b"}},
			wantKept: unreported(Row{Name: MCP, Detail: "not connected: evil server (boom)"}),
		},
		{
			name: "orders the rows as Table does",
			rows: []claim.CapabilityRow{
				{Name: "github", OK: true, Detail: "gh api user: octocat"},
				{Name: "dispatch-envoy-tools", OK: true, Detail: "dispatch read answered"},
				{Name: "repository-extensions", OK: true, Detail: "2 extensions"},
				{Name: "mcp", OK: true, Detail: "no server configured"},
				{Name: "web-search", OK: true, Detail: "web_search active"},
				{Name: "subagents", OK: true, Detail: "4 agents"},
			},
			wantKept: []Row{
				{Name: Subagents, OK: true, Detail: "4 agents"},
				{Name: WebSearch, OK: true, Detail: "web_search active"},
				{Name: MCP, OK: true, Detail: "no server configured"},
				{Name: RepositoryExtensions, OK: true, Detail: "2 extensions"},
				{Name: DispatchEnvoyTools, OK: true, Detail: "dispatch read answered"},
				{Name: GitHub, OK: true, Detail: "gh api user: octocat"},
			},
		},
		{
			name: "keeps the first of a name sent twice",
			rows: []claim.CapabilityRow{
				{Name: "mcp", OK: true, Detail: "first"},
				{Name: "mcp", OK: false, Detail: "second"},
			},
			wantKept: unreported(Row{Name: MCP, OK: true, Detail: "first"}),
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			kept, dropped := Normalize(testCase.rows)

			if !reflect.DeepEqual(kept, testCase.wantKept) {
				t.Errorf("kept = %+v\nwant   %+v", kept, testCase.wantKept)
			}
			if !slices.Equal(dropped, testCase.wantDropped) {
				t.Errorf("dropped = %q, want %q", dropped, testCase.wantDropped)
			}
			for _, row := range kept {
				if len(row.Detail) > MaxReportDetail {
					t.Errorf("%s: detail is %d bytes, want at most %d", row.Name, len(row.Detail), MaxReportDetail)
				}
				if !utf8.ValidString(row.Detail) {
					t.Errorf("%s: detail %q is not valid UTF-8: the cut split a rune", row.Name, row.Detail)
				}
			}
		})
	}
}

// readFixture decodes one file of packages/contracts/fixtures into into.
func readFixture(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode the fixture %s: %v", name, err)
	}
}

// patternCase is the input of a case of capability-redaction-patterns.json: the credential shape or
// cleanup rule the case is an example of, a detail, and Pad, the letters `a` the detail and the
// case's want are pushed by, where it has one. The want is the detail cleaned, without the letters.
type patternCase struct {
	Pattern string `json:"pattern"`
	Detail  string `json:"detail"`
	Pad     *int   `json:"pad"`
}

// padding is the run of letters the case's detail and want are pushed by.
func (c patternCase) padding() string {
	if c.Pad == nil {
		return ""
	}
	return strings.Repeat("a", *c.Pad)
}

// readCase decodes a case's input into into, and fails the case where the input is not of its
// shape.
func readCase(t *testing.T, input json.RawMessage, into any) {
	t.Helper()
	if err := fixturetext.Decode(input, into); err != nil {
		t.Fatalf("decode the case's input %s: %v", input, err)
	}
}

// Normalize cleans every detail as the cases of capability-redaction-patterns.json say — one line,
// every credential redacted, cut at MaxReportDetail — since a kept detail reaches the
// unauthenticated state route, the log and the store whatever the session sent. Each case's answer
// is the detail Normalize keeps of its padded detail, less its padding. Cleaning is idempotent: a
// daemon cleans a report it reads back from the store again, so what it kept stays as it is.
func TestNormalizeCleansEachDetailAsTheSharedFixtureSays(t *testing.T) {
	normalized := func(sent string) string {
		kept, _ := Normalize([]claim.CapabilityRow{{Name: "github", OK: true, Detail: sent}})
		return kept[slices.IndexFunc(kept, func(row Row) bool { return row.Name == GitHub })].Detail
	}
	answer := fixturetext.Answers(t, "testdata/cases/capability-redaction-patterns.json")
	contracttest.Cases(t, "packages/daemon/internal/capabilities/testdata/cases/capability-redaction-patterns.json", func(t *testing.T, input json.RawMessage) any {
		var c patternCase
		readCase(t, input, &c)
		padding := c.padding()
		kept := normalized(padding + c.Detail)
		if again := normalized(kept); again != kept {
			t.Errorf("Normalize(%q) detail = %q\nwant it as it came", kept, again)
		}
		cleaned, padded := strings.CutPrefix(kept, padding)
		if !padded {
			t.Errorf("Normalize(%q) detail = %q, which lost its padding", padding+c.Detail, kept)
		}
		return answer(t, cleaned)
	})
}

// redactCredentials stops because its passes reach a fixed point, not because it ran out of them:
// every detail of capability-redaction-patterns.json, and what it cleans to, its case's want,
// settles in fewer than maxRedactionPasses passes, the userinfo an Authorization value opens among
// them, which takes a second pass to redact.
func TestRedactCredentialsReachesAFixedPointWithinItsBound(t *testing.T) {
	most := 0
	answer := fixturetext.Answers(t, "testdata/cases/capability-redaction-patterns.json")
	contracttest.Cases(t, "packages/daemon/internal/capabilities/testdata/cases/capability-redaction-patterns.json", func(t *testing.T, input json.RawMessage) any {
		var c patternCase
		readCase(t, input, &c)
		padding := c.padding()
		cleaned := strings.TrimPrefix(cleanDetail(padding+c.Detail), padding)
		for _, text := range []string{c.Detail, cleaned} {
			passes := 0
			for next := redactOnce(text); next != text; next = redactOnce(text) {
				text = next
				passes++
			}
			if passes >= maxRedactionPasses {
				t.Errorf("%q takes %d changing passes, the bound is %d", text, passes, maxRedactionPasses)
			}
			most = max(most, passes)
		}
		return answer(t, cleaned)
	})
	if most < 2 {
		t.Errorf("no case took a second changing pass (most %d), so nothing shows the passes repeat", most)
	}
}

// cutBoundaryPads are the lengths of the run of letters a case whose cleaned text is `cleaned`
// bytes long is pushed by, so that the MaxReportDetail cut lands at each boundary of that text in
// turn. A sweep of every length between them cleans each case ten thousand times over and reads
// nothing these eight do not. In order, each is: no letters at all, the case cleaned on its own;
// the start of the window a sweep covers, sixteen bytes short of the first cut; the longest pad
// that still leaves the case whole; the shortest pad whose cut takes the case's last byte, and one
// past it; the pad whose cut lands in the middle of the case, where a label can be parted from its
// value; the pad whose cut lands on the case's first byte, so all of its own text goes; and the end
// of that window, where the cut lands inside the letters themselves. Each is clamped into the
// window and the list de-duplicated, so a case as long as the cut answers fewer than eight.
func cutBoundaryPads(cleaned int) []int {
	first := MaxReportDetail - cleaned
	pads := []int{0, first - 16, first - 1, first, first + 1, MaxReportDetail - cleaned/2, MaxReportDetail - 1, MaxReportDetail + 8}
	for i, pad := range pads {
		pads[i] = min(max(pad, 0), MaxReportDetail+8)
	}
	slices.Sort(pads)
	return slices.Compact(pads)
}

// At the cut, cleaning keeps what came before it and is idempotent: every case of
// capability-redaction-patterns.json, pushed by a run of letters so that the cut at MaxReportDetail
// lands at each boundary of its cleaned text (cutBoundaryPads), still starts with those letters (as
// many as fit), is — for a case with no pad of its own — a prefix of the letters and the case
// cleaned whole, and comes back from a second cleaning as the first left it. A label the cut parts
// from its value is dropped, not redacted only by the daemon's pass, and nothing before it goes
// with it. Each case's answer is its padded detail cleaned, less its padding.
func TestCleanDetailKeepsWhatCameBeforeTheCutAndIsIdempotent(t *testing.T) {
	cases, pushes := 0, 0
	answer := fixturetext.Answers(t, "testdata/cases/capability-redaction-patterns.json")
	contracttest.Cases(t, "packages/daemon/internal/capabilities/testdata/cases/capability-redaction-patterns.json", func(t *testing.T, input json.RawMessage) any {
		var c patternCase
		readCase(t, input, &c)
		cases++
		whole := cleanDetail(c.Detail)
		for _, letters := range cutBoundaryPads(len(whole)) {
			pushes++
			padding := strings.Repeat("a", letters)
			once := cleanDetail(padding + " " + c.Detail)
			label := fmt.Sprintf("pushed by %d letters", letters)
			if twice := cleanDetail(once); twice != once {
				t.Errorf("%s: cleaned again\n %q\nwant\n %q", label, twice, once)
			}
			if !strings.HasPrefix(once, padding[:min(letters, MaxReportDetail)]) {
				t.Errorf("%s: lost its padding: %q", label, once)
			}
			// With no letters there is no space before the case either: cleaning drops that one
			// separator, so what the push cleans to is the case cleaned whole.
			pushed := strings.TrimPrefix(padding+" "+whole, " ")
			if c.padding() == "" && !strings.HasPrefix(pushed, once) {
				t.Errorf("%s: %q is not a prefix of the case cleaned whole, %q", label, once, whole)
			}
		}
		padding := c.padding()
		return answer(t, strings.TrimPrefix(cleanDetail(padding+c.Detail), padding))
	})
	t.Logf("%d cases, %d pushed cases in all", cases, pushes)
}

// longInput is the input of a case of capability-redaction-long-inputs.json: a unit, and the
// fewest UTF-8 bytes the text that repeats it holds.
type longInput struct {
	Unit         string `json:"unit"`
	MinimumBytes int    `json:"minimum_bytes"`
}

// Each case of capability-redaction-long-inputs.json, its unit repeated to at least its minimum
// bytes, cleans to its want, the answer the Go cleaner gave when the case was captured: valid
// UTF-8 within MaxReportDetail, with no redaction marker, since no unit holds a credential, and a
// second cleaning gives it back unchanged. A unit, repeated, would make a backtracking engine read
// a run once per start in it; Go's regexp matches in time linear in its input, so no count of work
// is asserted here, and TestRedactCredentialsReachesAFixedPointWithinItsBound holds the bound on
// the passes.
func TestCleanDetailKeepsLongNonCredentials(t *testing.T) {
	contracttest.Cases(t, "packages/daemon/internal/capabilities/testdata/cases/capability-redaction-long-inputs.json", func(t *testing.T, input json.RawMessage) any {
		var c longInput
		readCase(t, input, &c)
		if c.Unit == "" || c.MinimumBytes <= 0 {
			t.Fatalf("the case's input %s names no unit or no length", input)
		}
		text := strings.Repeat(c.Unit, (c.MinimumBytes+len(c.Unit)-1)/len(c.Unit))
		cleaned := cleanDetail(text)
		if !utf8.ValidString(cleaned) {
			t.Errorf("%d bytes cleaned to %q, which is no valid UTF-8", len(text), cleaned)
		}
		if len(cleaned) > MaxReportDetail {
			t.Errorf("%d bytes cleaned to %d, past MaxReportDetail (%d)", len(text), len(cleaned), MaxReportDetail)
		}
		if strings.Contains(cleaned, "***") {
			t.Errorf("%d bytes of no credential cleaned to %q, which redacts something", len(text), cleaned)
		}
		if again := cleanDetail(cleaned); again != cleaned {
			t.Errorf("cleaned again\n %q\nwant\n %q", again, cleaned)
		}
		return cleaned
	})
}

// truncate cuts where a character starts, looking back no further than one character, as
// redact.Bytes does: under a bound shorter than a character it keeps none of it, and a run of bytes
// that start no character keeps the bound's bytes rather than emptying the detail.
func TestTruncateCutsWhereACharacterStartsAndNoFurtherBack(t *testing.T) {
	for _, tc := range []struct {
		text string
		max  int
		want string
	}{
		{"😀x", 2, ""},
		{"a😀x", 3, "a"},
		{"ab😀", 5, "ab"},
		{strings.Repeat("\x80", 10), 9, strings.Repeat("\x80", 9)},
		{"short", 9, "short"},
	} {
		if got := truncate(tc.text, tc.max); got != tc.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.text, tc.max, got, tc.want)
		}
	}
}

// What the session's plugin sends —
// packages/contracts/fixtures/capability-redaction-plugin-report.json, which the plugin's test
// holds to what it sends, each row's detail as its check found it — Normalize keeps one row per
// live row, drops none, and keeps each detail as the daemon's own cleanDetail cleans it.
func TestNormalizeKeepsThePluginsReportAsItIs(t *testing.T) {
	var sent struct {
		Rows []claim.CapabilityRow `json:"rows"`
	}
	readFixture(t, "capability-redaction-plugin-report.json", &sent)
	if len(sent.Rows) != len(Live()) {
		t.Fatalf("the plugin's report has %d rows, want one per live row (%d)", len(sent.Rows), len(Live()))
	}

	kept, dropped := Normalize(sent.Rows)

	if len(dropped) > 0 {
		t.Fatalf("dropped %q, want every row of the plugin's report kept", dropped)
	}
	for _, row := range sent.Rows {
		want := Row{Name: Name(row.Name), OK: row.OK, Detail: cleanDetail(row.Detail)}
		if got := kept[slices.IndexFunc(kept, func(k Row) bool { return k.Name == want.Name })]; got != want {
			t.Errorf("kept %+v\nwant %+v", got, want)
		}
	}
}
