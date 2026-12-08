package textcheck

//ci:reads packages/daemon/cmd/legion/awaiting_summary_extract.txt readExtract reads it as ../../cmd/legion/awaiting_summary_extract.txt
//ci:reads packages/daemon/cmd/legion/waiting_line_block_extract.txt readExtract reads it as ../../cmd/legion/waiting_line_block_extract.txt
//ci:reads docs/site/src/content/docs/legion/running-legion.md shippedText reads it under ../../../..

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// These checks keep rendered waiting-line CLI samples aligned with the product tests' extracts.
// A Markdown sample must remain visible on the rendered page, not only in an HTML comment.
const (
	awaitingSummaryExtract  = "../../cmd/legion/awaiting_summary_extract.txt"
	waitingLineBlockExtract = "../../cmd/legion/waiting_line_block_extract.txt"
	runningLegionGuide      = "docs/site/src/content/docs/legion/running-legion.md"
)

// quotedText is one section of a committed copy: the repository-relative path it was taken from
// and its body, the bytes under the section's own `#` line.
type quotedText struct {
	path, body string
}

// The guide still prints the `legion state` sample cmd/legion's awaitingSummary is held to. That
// test finds its rendered line in the committed copy; what keeps the copy the guide's is this.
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

// The guide still carries both passages cmd/legion's waiting-line block is held to: the block of
// its `legion state` sample, and the sentence naming the two lines the block takes instead.
// cmd/legion's TestTheShippedWordsNameTheWaitingLineBlock renders those four lines and finds
// them in the committed copy; what keeps the copy the guide's is this. The copy quotes two
// passages the guide keeps thirty lines apart, so it carries a section per passage and each is
// held to the guide on its own.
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

// passageHeld holds text, the file called name, to carry passage in form: its prose on one line
// (onOneLine), or the text as it is (verbatim). A Markdown file is held in both its readings
// (bothReadings), as written and as the rendered page shows it (visibleMarkdown), so that a
// passage only an HTML comment holds, fenced or not, fails for the comment; any other file is held
// as written, since an HTML comment hides nothing there.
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

// verbatim is a text as it is: the form passageHeld holds a passage quoted byte for byte in.
func verbatim(text string) string { return text }

// quotedSections reads a committed copy into its sections. A line that opens with `# ` is a
// section marker when section says it is one, and every line under it, to the next marker, is
// that section's body; the lines before the first marker are the file's `#` header. A `# ` line
// inside a section that no marker rule claims is that section's own byte, since a body is the
// quoted file's bytes and a quotation may open a line with a hash.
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

// CLI samples must remain visible on the rendered Markdown page.
// An HTML comment inside a fenced sample is text.
func TestAWaitingLineTextIsHeldWhereAReaderSeesIt(t *testing.T) {
	const sample = "  waiting line: 2\n    WIDGETS-14 1 of 2, returned: Its work came back."
	fencedSample := func(name, text string) error { return passageHeld(name, text, sample, verbatim) }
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
	} {
		if err := text.check(text.name, text.text); !errors.Is(err, text.err) {
			t.Errorf("%s: the check answers the error %v, want %v: %q", text.shape, err, text.err, text.text)
		}
	}
}
