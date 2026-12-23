package w3

import (
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestGoIdentifiersNameCodeAndNothingElse(t *testing.T) {
	line := "- x; `Client.refused` and `checkEnvelopePayload` in `api_test.go`, `bus.ErrTooLarge`, label `listener_test`, `CI_ROUTE`, thread `PRRT_kwDOAbc`, commit `0541325980f7`, run `N10`, `Client.refused` again"
	got := GoIdentifiers(line)
	want := []string{"Client.refused", "checkEnvelopePayload", "bus.ErrTooLarge"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("GoIdentifiers = %q, want %q", got, want)
	}
}

func TestACodeIndexResolvesWhatItsCodeHoldsAndNotAStaleName(t *testing.T) {
	src := `package bus

var ErrTooLarge error

type Client struct{ maxPayload int64 }

type window struct{ client *Client }

func (c *Client) refused(err error) error { return err }

func (w *window) checkSend() error { return w.client.refused(ErrTooLarge) }
`
	f, err := parser.ParseFile(token.NewFileSet(), "bus.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	x := &CodeIndex{Names: map[string]bool{}, Pairs: map[string]bool{}}
	indexFile(x, f)
	for _, ident := range []string{"Client.refused", "bus.ErrTooLarge", "Client.maxPayload", "window.checkSend", "ErrTooLarge", "maxPayload"} {
		if !x.Resolves(ident) {
			t.Errorf("%s does not resolve in code that declares it", ident)
		}
	}
	// A planted stale symbol: names main used to hold, which this code does not.
	for _, ident := range []string{"checkEnvelopePayload", "Client.checkEnvelopePayload", "bus.envelopeTooLarge", "window.refused"} {
		if x.Resolves(ident) {
			t.Errorf("%s resolves, but the code holds no such name", ident)
		}
	}
}

func TestAFixClauseNamesItsCommitsAndFilesButNotItsCitationPins(t *testing.T) {
	line := "- `5734/x/blocking-3`; fixing commit `1e3411a725aa`; held on `main` by #8937 `1e3411a725aa` (`docs/architecture.md:224-230` at `1e3411a725aa`); \"before each send\" fixed in this pull request, step 6 commit `0541325980f7` (`docs/architecture.md:287` at `f91b96838092`): dispatch://INFRA-8446/comment/0e19"
	got := PullRequestFixes(line)
	if len(got) != 1 {
		t.Fatalf("found %d fix clauses, want 1: %+v", len(got), got)
	}
	if want := []string{"0541325980f7"}; !reflect.DeepEqual(got[0].Commits, want) {
		t.Errorf("commits %q, want %q (the pin f91b96838092 names no fix)", got[0].Commits, want)
	}
	if want := []string{"docs/architecture.md"}; !reflect.DeepEqual(got[0].Files, want) {
		t.Errorf("files %q, want %q", got[0].Files, want)
	}
	if got := PullRequestFixes("- `5701/x/item-4`; fixed on `main` by #8937 `1e3411a725aa`: dispatch://x"); len(got) != 0 {
		t.Errorf("a line of main's fix gave fix clauses %+v", got)
	}
}

func TestOnlyALineEndingByMainsCopyReadsMain(t *testing.T) {
	for line, want := range map[string]bool{
		"- a; held on `main` by #8530 `9ef6b6aa90f8`: x":             true,
		"- #5701/route-comments-8530, 2 items (`f.go` 1): end 2 (2)": true,
		"- #5701/x, 2 items (`f.go` 1): end 1 (2); symbols `y`":      false,
		"- a; fixed in this pull request, step 6 commit `abc`":       false,
		"- a; does not apply: `main` holds it at `9ef6b6aa`":         true,
	} {
		if got := mainHoldsIt(line); got != want {
			t.Errorf("mainHoldsIt(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestALedgerSymbolKeepsItsFileAndPin(t *testing.T) {
	line := "- #5701/x, 9 items: end 3 (9); symbols `internal/bus/nats.go#Client.refused` at `33b2d15a0860`, `cmd/listener/api.go#refuseTooLargeToPublish`, `docs/architecture.md#file`"
	got := FileSymbols(line)
	want := []FileSymbol{{"internal/bus/nats.go", "Client.refused", "33b2d15a0860"}, {"cmd/listener/api.go", "refuseTooLargeToPublish", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FileSymbols = %+v, want %+v", got, want)
	}
}

func TestTheLedgerLinesLeaveOutTheControlsAndAClauseEndsAtItsSemicolons(t *testing.T) {
	body := "intro\n- not ledger\n## Ledger\n\n### Rows\n\n- row a\n\n### Controls\n\n- `c` (`TestOnlyInTheControlsFiles`): base exit 1.\n\n### Review findings\n\n- finding b\n## After\n- not ledger\n"
	var got []string
	for _, line := range LedgerLines(body) {
		got = append(got, line)
	}
	slices.Sort(got)
	if want := []string{"- finding b", "- row a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LedgerLines = %q, want %q", got, want)
	}
	line := "- 126: end 1; the bound `x`, fixed on `main` by #4343 (merge commit `109477b48717`); evidence owed"
	if got, want := clauseOf(line, strings.Index(line, "`x`")), " the bound `x`, fixed on `main` by #4343 (merge commit `109477b48717`)"; got != want {
		t.Fatalf("clauseOf = %q, want %q", got, want)
	}
}

func TestARowsTestIsPinnedByTheClauseThatSaysMainDeletedIt(t *testing.T) {
	line := "- 950 at `rows-md@v18:818`: `TestGone`; end 2; `main` deleted the test itself in `ff1c3cc0d88d` (#11224), its cover `TestCover` kept here"
	if got := identClause(line, "TestGone"); !strings.Contains(got, "`ff1c3cc0d88d`") {
		t.Fatalf("identClause(TestGone) = %q, want the deletion clause's commit in it", got)
	}
	if got := identClause(line, "TestCover"); got != clauseOf(line, strings.Index(line, "`TestCover`")) {
		t.Fatalf("identClause(TestCover) = %q, want only its own clause", got)
	}
	unpinned := "- 950 at `rows-md@v18:818`: `TestGone`; end 2; evidence owed"
	if got := identClause(unpinned, "TestGone"); strings.Contains(got, "ff1c3cc0d88d") {
		t.Fatalf("identClause(TestGone) = %q on a line that says nothing of a deletion", got)
	}
}
