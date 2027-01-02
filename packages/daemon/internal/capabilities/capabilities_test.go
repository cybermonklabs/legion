package capabilities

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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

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

type redactionCase struct {
	Pattern string `json:"pattern"`
	Name    string `json:"name"`
	Pad     int    `json:"pad"`
	Detail  string `json:"detail"`
	Want    string `json:"want"`
}

func TestNormalizeCleansEachDetailAsTheSharedFixtureSays(t *testing.T) {
	var fixture struct {
		Patterns []redactionCase `json:"patterns"`
	}
	readFixture(t, "capability-redaction.json", &fixture)
	for _, testCase := range fixture.Patterns {
		t.Run(testCase.Pattern+": "+testCase.Name, func(t *testing.T) {
			padding := strings.Repeat("a", testCase.Pad)
			want := padding + testCase.Want
			for _, sent := range []string{padding + testCase.Detail, want} {
				kept, _ := Normalize([]claim.CapabilityRow{{Name: "github", OK: true, Detail: sent}})
				if got := kept[slices.IndexFunc(kept, func(row Row) bool { return row.Name == GitHub })].Detail; got != want {
					t.Errorf("Normalize(%q) detail = %q\nwant %q", sent, got, want)
				}
			}
		})
	}
}

func TestRedactCredentialsReachesAFixedPointWithinItsBound(t *testing.T) {
	var fixture struct {
		Patterns []redactionCase `json:"patterns"`
	}
	readFixture(t, "capability-redaction.json", &fixture)
	most := 0
	for _, testCase := range fixture.Patterns {
		for _, text := range []string{testCase.Detail, testCase.Want} {
			passes := 0
			for next := redactOnce(text); next != text; next = redactOnce(text) {
				text = next
				passes++
			}
			if passes >= maxRedactionPasses {
				t.Errorf("%s: %s: %q takes %d changing passes, the bound is %d", testCase.Pattern, testCase.Name, text, passes, maxRedactionPasses)
			}
			most = max(most, passes)
		}
	}
	if most < 2 {
		t.Errorf("no case took a second changing pass (most %d), so nothing shows the passes repeat", most)
	}
}

func cutBoundaryPads(cleaned int) []int {
	first := MaxReportDetail - cleaned
	pads := []int{0, first - 16, first - 1, first, first + 1, MaxReportDetail - cleaned/2, MaxReportDetail - 1, MaxReportDetail + 8}
	for i, pad := range pads {
		pads[i] = min(max(pad, 0), MaxReportDetail+8)
	}
	slices.Sort(pads)
	return slices.Compact(pads)
}

func TestCleanDetailKeepsWhatCameBeforeTheCutAndIsIdempotent(t *testing.T) {
	var fixture struct {
		Patterns []redactionCase `json:"patterns"`
	}
	readFixture(t, "capability-redaction.json", &fixture)
	pushes := 0
	for _, testCase := range fixture.Patterns {
		whole := cleanDetail(testCase.Detail)
		for _, letters := range cutBoundaryPads(len(whole)) {
			pushes++
			padding := strings.Repeat("a", letters)
			once := cleanDetail(padding + " " + testCase.Detail)
			label := fmt.Sprintf("%s: %s, pushed by %d letters", testCase.Pattern, testCase.Name, letters)
			if twice := cleanDetail(once); twice != once {
				t.Errorf("%s: cleaned again\n %q\nwant\n %q", label, twice, once)
			}
			if !strings.HasPrefix(once, padding[:min(letters, MaxReportDetail)]) {
				t.Errorf("%s: lost its padding: %q", label, once)
			}
			pushed := strings.TrimPrefix(padding+" "+whole, " ")
			if testCase.Pad == 0 && !strings.HasPrefix(pushed, once) {
				t.Errorf("%s: %q is not a prefix of the case cleaned whole, %q", label, once, whole)
			}
		}
	}
	t.Logf("%d cases, %d pushed cases in all", len(fixture.Patterns), pushes)
}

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
		want := Row{Name: Name(row.Name), OK: row.OK, Detail: row.Detail}
		if got := kept[slices.IndexFunc(kept, func(k Row) bool { return k.Name == want.Name })]; got != want {
			t.Errorf("kept %+v\nwant %+v", got, want)
		}
	}
}
