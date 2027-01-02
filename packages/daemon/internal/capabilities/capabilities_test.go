package capabilities

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNewRowKeepsADetailWithinItsBoundOnOneLine(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		ok     bool
		detail string
		want   string
	}{
		{name: "cuts a long detail on a rune boundary", detail: strings.Repeat("€", 400), want: strings.Repeat("€", 341)},
		{name: "keeps a detail of exactly the limit, cleaned before the cut", ok: true,
			detail: "\n " + strings.Repeat("a", MaxReportDetail) + "\t", want: strings.Repeat("a", MaxReportDetail)},
		{name: "floors a failing row's empty detail", want: "no detail reported"},
		{name: "floors a failing row's detail that is only whitespace", detail: "  \n\t ", want: "no detail reported"},
		{name: "keeps a passing row's empty detail empty", ok: true},
		{name: "puts a detail on one line with its control characters and sequences out",
			detail: "not connected: evil\nserver\x1b[31m (boom)\x1b", want: "not connected: evil server (boom)"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got, want := NewRow(MCP, testCase.ok, testCase.detail), (Row{Name: MCP, OK: testCase.ok, Detail: testCase.want}); got != want {
				t.Errorf("NewRow = %+v\nwant %+v", got, want)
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

func TestNewRowCleansEachDetailAsTheSharedFixtureSays(t *testing.T) {
	var fixture struct {
		Patterns []redactionCase `json:"patterns"`
	}
	readFixture(t, "capability-redaction.json", &fixture)
	for _, testCase := range fixture.Patterns {
		t.Run(testCase.Pattern+": "+testCase.Name, func(t *testing.T) {
			padding := strings.Repeat("a", testCase.Pad)
			want := padding + testCase.Want
			for _, sent := range []string{padding + testCase.Detail, want} {
				if got := NewRow(GitHub, true, sent).Detail; got != want {
					t.Errorf("NewRow(%q) detail = %q\nwant %q", sent, got, want)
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
