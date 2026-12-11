package textcheck

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Product tests read these committed extracts rather than the guides and schemas themselves,
// so a guide-only edit does not rebuild the product packages. These tests hold each extract to
// its shipped source: every contract window, the awaiting summary sample and both block passages.
// Markdown must agree as written and as rendered, so HTML comments cannot hide checked text.
// This package imports no daemon product package; its window rule is intentionally independent
// of internal/api's scanner, so the two cannot drift together unnoticed.
const (
	waitingLineContractExtract = "../api/waiting_line_contract_extract.txt"
	awaitingSummaryExtract     = "../../cmd/legion/awaiting_summary_extract.txt"
	waitingLineBlockExtract    = "../../cmd/legion/waiting_line_block_extract.txt"
	runningLegionGuide         = "docs/site/src/content/docs/legion/running-legion.md"
	// The API scanner's window is 220 bytes either side of the whole matched phrase.
	// A single wrapped line may open with one comment marker; a paragraph break is no mention.
	waitingLineNamed  = `(?:contract|below)(?:[ \t]+|[ \t]*\n[ \t]*(?:(?://|\*|#)[ \t]*)?)(\d+)`
	waitingLineWindow = 220
	// api.WaitingLineField, written out to keep this package independent of the API package.
	// The API's shipped-contract test uses the constant and rejects zero coverage after a rename.
	waitingLineField = "waitingLine"
)

// Every matching window of these six external shipped texts must appear in the extract,
// in this order. A file with no matching window has no section, but stays in this source list
// so a new matching passage must be included too.
var waitingLineContractTexts = []string{
	"packages/contracts/src/legion-api.ts",
	runningLegionGuide,
	"docs/site/src/content/docs/legion/troubleshooting.md",
	"packages/contracts/.changes/unreleased/pr2989-Added-20261108-074056.yaml",
	"packages/pi-legion/.changes/unreleased/pr2989-Changed-20261108-074108.yaml",
	"packages/claude-envoy/.changes/unreleased/pr2989-Changed-20261108-074111.yaml",
}

// quotedText is one extract section: its repository-relative source path and its own bytes.
type quotedText struct {
	path, body string
}

// The API's extract must contain every selected window in source order, byte for byte.
// Otherwise a corrected source could leave the product test reading an obsolete number.
func TestTheWaitingLineContractExtractIsEveryWindowOfTheShippedTexts(t *testing.T) {
	want := waitingLineContractWindows(t)
	if len(want) == 0 {
		t.Fatalf("no shipped text names a contract beside %s: the copy %s answers for nothing, and "+
			"internal/api's check of it proves nothing", waitingLineField, waitingLineContractExtract)
	}
	got := quotedSections(t, waitingLineContractExtract, func(marker string) (quotedText, bool) {
		if !slices.Contains(waitingLineContractTexts, marker) {
			return quotedText{}, false
		}
		return quotedText{path: marker}, true
	})
	if !slices.Equal(got, want) {
		differs := waitingLineContractExtract
		for i := range max(len(got), len(want)) {
			if i >= len(got) || i >= len(want) || got[i] != want[i] {
				if i < len(want) {
					differs = want[i].path
				} else {
					differs = got[i].path
				}
				break
			}
		}
		t.Errorf("%s is not what the shipped texts say, from %s on: the windows a text yields are read "+
			"by internal/api's TestTheShippedTextsNameTheWaitingLinesOwnContract out of this copy and "+
			"never out of the text, so the two answer for the texts only while they are equal. Replace "+
			"everything under that file's `#` header with:\n\n%s",
			waitingLineContractExtract, differs, renderQuotedTexts(want))
	}
	named := regexp.MustCompile(waitingLineNamed)
	for _, name := range waitingLineContractTexts {
		if err := contractWindowsShownAsWritten(named, name, shippedText(t, name)); err != nil {
			t.Errorf("%s: %v\nthe copy %s holds its windows as written, which is where internal/api's "+
				"TestTheShippedTextsNameTheWaitingLinesOwnContract reads them, so a window the rendered page "+
				"does not show as written tells its reader nothing the check holds", name, err,
				waitingLineContractExtract)
		}
	}
}

// waitingLineContractWindows independently repeats the API scanner's selection: contract <N>
// or below <N>, with waitingLine within 220 bytes and neither retired nor stranded in that window.
func waitingLineContractWindows(t *testing.T) []quotedText {
	t.Helper()
	named := regexp.MustCompile(waitingLineNamed)
	var windows []quotedText
	for _, name := range waitingLineContractTexts {
		windows = append(windows, waitingLineContractWindowsIn(named, name, shippedText(t, name))...)
	}
	return windows
}

// contractWindowsShownAsWritten requires every Markdown window to survive rendering unchanged.
// Other file types have one reading: HTML comment syntax hides nothing in TypeScript or YAML.
func contractWindowsShownAsWritten(named *regexp.Regexp, name, text string) error {
	if path.Ext(name) != ".md" {
		return nil
	}
	written, shown := waitingLineContractWindowsIn(named, name, text), waitingLineContractWindowsIn(named, name, visibleMarkdown(text))
	for i := range max(len(written), len(shown)) {
		if i < len(written) && i < len(shown) && written[i] == shown[i] {
			continue
		}
		if i < len(written) {
			return fmt.Errorf("the window as written\n%s\nis not one the rendered page shows, its HTML comments "+
				"hidden: %w", written[i].body, errCommented)
		}
		return fmt.Errorf("the rendered page shows the window\n%s\nwhich is none as written: %w", shown[i].body,
			errCommented)
	}
	return nil
}

// The CLI renders awaitingSummary into this extract; this half holds it to the visible guide.
func TestTheAwaitingSummaryExtractIsTheGuidesWaitingLineSample(t *testing.T) {
	sample := quotedBody(t, awaitingSummaryExtract)
	if sample == "" {
		t.Fatalf("%s carries nothing under its `#` header: cmd/legion's check of the sample has "+
			"nothing to find its line in", awaitingSummaryExtract)
	}
	if err := passageHeld(runningLegionGuide, shippedText(t, runningLegionGuide), sample, verbatim); err != nil {
		t.Errorf("%s is no longer in %s (%v), which cmd/legion's TestTheShippedWordsNameTheWaitingLineCount "+
			"reads it for:\n%s\nquote the guide's sample as it prints now, or take out the comment the "+
			"failure names, in the same commit as the edit that changed it", awaitingSummaryExtract,
			runningLegionGuide, err, sample)
	}
}

// The CLI renders the sample's header and one starting member, plus the empty and old-caller
// alternatives. The guide keeps those in separate passages, each held here as written and shown.
func TestTheWaitingLineBlockExtractIsTheGuidesWaitingLineBlock(t *testing.T) {
	guide := shippedText(t, runningLegionGuide)
	for _, passage := range quotedSections(t, waitingLineBlockExtract, func(marker string) (quotedText, bool) {
		if marker != runningLegionGuide {
			return quotedText{}, false
		}
		return quotedText{path: marker}, true
	}) {
		if err := passageHeld(runningLegionGuide, guide, passage.body, verbatim); err != nil {
			t.Errorf("%s is no longer in %s (%v), which cmd/legion's TestTheShippedWordsNameTheWaitingLineBlock "+
				"reads it for:\n%s\nquote the guide's passage as it reads now, or take out the comment the "+
				"failure names, in the same commit as the edit that changed it", waitingLineBlockExtract,
				runningLegionGuide, err, passage.body)
		}
	}
}

// errPassageMissing is why passageHeld refuses a text: the passage does not stand in it.
var errPassageMissing = errors.New("the passage does not stand in it")

// passageHeld requires passage in form(text), using both written and visible readings for
// Markdown. A passage hidden by an HTML comment fails even if it occurs in the source bytes.
func passageHeld(name, text, passage string, form func(string) string) error {
	carries := func(reading string) error {
		if strings.Contains(form(reading), passage) {
			return nil
		}
		return errPassageMissing
	}
	written := carries(text)
	if path.Ext(name) != ".md" {
		return written
	}
	return bothReadings(written, carries(visibleMarkdown(text)))
}

// verbatim keeps every byte when passageHeld checks a quoted sample or passage.
func verbatim(text string) string { return text }

// quotedSections recognizes only the path markers section accepts. Other hash-prefixed lines
// belong to a section's quoted bytes; lines before the first recognized marker are the header.
func quotedSections(t *testing.T, file string, section func(marker string) (quotedText, bool)) []quotedText {
	t.Helper()
	var sections []quotedText
	at := -1
	for _, line := range strings.Split(readExtract(t, file), "\n") {
		if marker, hashed := strings.CutPrefix(line, "# "); hashed {
			if opened, ok := section(strings.TrimSpace(marker)); ok {
				sections, at = append(sections, opened), len(sections)
				continue
			}
		}
		if at < 0 {
			continue
		}
		sections[at].body += line + "\n"
	}
	for i := range sections {
		sections[i].body = strings.TrimRight(sections[i].body, "\n")
	}
	if len(sections) == 0 {
		t.Fatalf("%s holds no section: its copy of the shipped texts is gone, and the daemon's own "+
			"check that reads it is being held to nothing", file)
	}
	return sections
}

// quotedBody is a one-section copy: everything under the run of `#` lines the file opens with.
func quotedBody(t *testing.T, file string) string {
	t.Helper()
	body := readExtract(t, file)
	for strings.HasPrefix(body, "#") {
		_, body, _ = strings.Cut(body, "\n")
	}
	return strings.TrimRight(strings.TrimLeft(body, "\n"), "\n")
}

// readExtract reads a committed copy, which stands beside the package whose test is held to it.
func readExtract(t *testing.T, file string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.FromSlash(file))
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	return string(body)
}

// shippedText reads a text of the repository, four directories above this package.
func shippedText(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(body)
}

// onOneLine collapses prose and comment markers for the text readers in this package.
// every removes all leading markers, including both columns of a commented YAML example.
func onOneLine(text string, every bool) string {
	var words []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimLeft(line, " \t")
		for cut := true; cut; {
			cut = false
			for _, marker := range []string{"//", "*", "#"} {
				if rest, found := strings.CutPrefix(line, marker); found {
					line, cut = strings.TrimLeft(rest, " \t"), every
					break
				}
			}
		}
		words = append(words, strings.Fields(line)...)
	}
	return strings.Join(words, " ")
}

// renderQuotedTexts prints replacement sections in the extract's own format.
func renderQuotedTexts(sections []quotedText) string {
	var out strings.Builder
	for _, section := range sections {
		out.WriteString("# " + section.path + "\n" + section.body + "\n\n")
	}
	return out.String()
}

// waitingLineContractWindowsIn applies the window rule to supplied bytes, so controls exercise
// wrapping and rendering without depending on which layouts the current source files use.
func waitingLineContractWindowsIn(named *regexp.Regexp, name, text string) []quotedText {
	var windows []quotedText
	for _, at := range named.FindAllStringSubmatchIndex(text, -1) {
		near := text[max(0, at[0]-waitingLineWindow):min(len(text), at[1]+waitingLineWindow)]
		if !strings.Contains(near, waitingLineField) ||
			strings.Contains(near, "retired") || strings.Contains(near, "stranded") {
			continue
		}
		windows = append(windows, quotedText{name, strings.TrimRight(near, "\n")})
	}
	return windows
}

// Each supported single-line wrap yields its contract window; a paragraph break yields none.
// The API package separately proves that its scanner holds and rejects stale wrapped numbers.
func TestAContractNumberWrappedOntoTheNextLineYieldsItsWindow(t *testing.T) {
	named := regexp.MustCompile(waitingLineNamed)
	for _, wrapped := range []struct {
		shape, text string
		windows     int
	}{
		{"a Markdown sentence", "`handoff_complete` takes no `ready`), after contract\n85's `why` and the\n`waitingLine` fields beside it\n", 1},
		{"a Go line comment", "// A caller below\n// 58 is served no waitingLine.\n", 1},
		{"a TypeScript block comment", "  /** Where the issue stands in `admission.waiting` (contract\n   * 58): a daemon before contract\n   * 58 writes none. */\n  waitingLine: legionWaitingLineView.optional(),\n", 2},
		{"a YAML scalar", "body: 'Declares daemon API contract\n  58, which adds `waitingLine` to each issue the state''s `admission.waiting` names.'\n", 1},
		{"a paragraph break", "The `waitingLine` passage ends on the word contract\n\n58 opens the next paragraph.\n", 0},
	} {
		got := waitingLineContractWindowsIn(named, wrapped.shape, wrapped.text)
		if len(got) != wrapped.windows {
			t.Errorf("%s yields %d windows under %s, want %d: %q", wrapped.shape, len(got), waitingLineNamed,
				wrapped.windows, wrapped.text)
		}
	}
}

// Fenced samples and contract windows must remain visible to the guide's reader. A comment
// outside a window can hide it, and one inside can change its bytes. A fenced comment opening
// hides no later sample, and HTML comment syntax in YAML is ordinary text.
func TestAWaitingLineTextIsHeldWhereAReaderSeesIt(t *testing.T) {
	named := regexp.MustCompile(waitingLineNamed)
	const sample = "  waiting line: 1\n    WIDGETS-15 1 of 1, starting: It has not started."
	const mention = "A daemon older than contract 58 serves no `waitingLine`, so that count reads 0."
	filler := strings.Repeat("A sentence that names nothing. ", 10)
	fencedSample := func(name, text string) error { return passageHeld(name, text, sample, verbatim) }
	windows := func(name, text string) error { return contractWindowsShownAsWritten(named, name, text) }
	for _, text := range []struct {
		shape, name, text string
		check             func(name, text string) error
		err               error
	}{
		{"a fenced sample a reader sees", "guide.md",
			"- **What is it doing?**\n\n  ```text\n  legion WIDGETS\n" + sample + "\n  ```\n", fencedSample, nil},
		{"a comment around the fenced sample", "guide.md",
			"- **What is it doing?**\n\n  <!--\n  ```text\n  legion WIDGETS\n" + sample + "\n  ```\n  -->\n", fencedSample,
			errCommented},
		{"a fenced sample after a fenced block holding a comment's opening", "guide.md",
			"```html\n<!--\n```\n\n  ```text\n" + sample + "\n  ```\n", fencedSample, nil},
		{"a mention a reader sees", "guide.md", filler + mention + filler, windows, nil},
		{"a mention inside a comment beyond its window", "guide.md",
			"<!--\n" + filler + mention + filler + "\n-->\n", windows, errCommented},
		{"a comment within a mention's window", "guide.md", mention + " <!-- a note -->", windows, errCommented},
		{"a mention of YAML inside a \"<!--\"", "change.yaml", "body: '<!-- " + mention + " -->'\n", windows, nil},
	} {
		if err := text.check(text.name, text.text); !errors.Is(err, text.err) {
			t.Errorf("%s: the check answers the error %v, want %v: %q", text.shape, err, text.err, text.text)
		}
	}
}
