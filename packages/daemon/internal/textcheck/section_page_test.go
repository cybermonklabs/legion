package textcheck

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// A way back's section stands on the one page of the pages the guide's readers read, the guide or
// a rollback file, that holds the section's one heading. These checks hold that heading where a
// reader finds it, in both readings of each page (sectionPage, sectionHeadingIn).

var (
	// errNotOneSection is why headingOf refuses a reading: no heading of the section's text stands
	// outside a fenced block, or more than one does, so the section is no one section.
	errNotOneSection = errors.New("no one heading of it stands outside a fenced block, so its anchor names no one section")
	// errSectionPages is why sectionPage refuses a heading: more than one page holds it.
	errSectionPages = errors.New("more than one page holds it, so its words name no one section")
)

// The heading check holds a section's heading in both readings of a page: the one heading of its
// text, at any level, passes; a page without it, with it twice, or with it only as a line of a fenced
// block, a shell comment of a command, is refused for it; and a heading only an HTML comment holds
// makes the two readings disagree, and is refused for the comment.
func TestTheSectionHeadingCheckReadsTheHeadingAReaderSees(t *testing.T) {
	t.Parallel()
	const (
		heading = "Rolling back the release that records each step"
		section = "This release adds one outbox kind.\n"
	)
	for _, page := range []struct {
		shape, text string
		err         error
	}{
		{"the heading", "#### " + heading + "\n\n" + section, nil},
		{"the heading at another level", "## " + heading + "\n\n" + section, nil},
		{"the heading renamed", "#### Rolling back the release that records each run\n\n" + section,
			errNotOneSection},
		{"the heading twice", "#### " + heading + "\n\n" + section + "#### " + heading + "\n\n" + section,
			errNotOneSection},
		{"the heading only as a line of a fenced block", "```sh\n# " + heading + "\n```\n\n" + section,
			errNotOneSection},
		{"the heading inside an HTML comment", "<!--\n#### " + heading + "\n-->\n\n" + section, errCommented},
	} {
		err := sectionHeadingIn(page.text, heading)
		if !errors.Is(err, page.err) {
			t.Errorf("%s: holding the heading answers the error %v, want %v: %q", page.shape, err, page.err, page.text)
		}
	}
}

// The page finder answers the one page that holds a heading, the guide or a rollback file. A
// heading no page holds, one that two pages hold, one that a page holds twice and one that a page
// holds only inside an HTML comment are refused, and the refusal names each page that holds it.
func TestThePageFinderFindsTheOnePageOfASection(t *testing.T) {
	t.Parallel()
	const (
		heading = "Rolling back the release that records each step"
		section = "#### " + heading + "\n\nRun this block first.\n"
		other   = "#### Rolling back the release that rates each plan\n\nRun this one too.\n"
	)
	file := rollbackFile("20990101000001_recorded")
	for _, pages := range []struct {
		shape  string
		pages  map[string]string
		page   string
		err    error
		places []string
	}{
		{"the heading in the guide", map[string]string{wayBackGuide: section, file: other}, wayBackGuide, nil, nil},
		{"the heading in a rollback file", map[string]string{wayBackGuide: other, file: section}, file, nil, nil},
		{"the heading in no page", map[string]string{wayBackGuide: other, file: other}, "", errNotOneSection, nil},
		{"the heading in the guide and a rollback file", map[string]string{wayBackGuide: section, file: section}, "",
			errSectionPages, []string{wayBackGuide, file}},
		{"the heading twice in a rollback file", map[string]string{wayBackGuide: other, file: section + section}, "",
			errNotOneSection, []string{file}},
		{"the heading only inside an HTML comment of a rollback file",
			map[string]string{wayBackGuide: other, file: "<!--\n" + section + "-->\n"}, "", errCommented, []string{file}},
	} {
		page, err := sectionPage(pages.pages, heading)
		if page != pages.page || !errors.Is(err, pages.err) {
			t.Errorf("%s: the finder answers %q and the error %v, want %q and %v", pages.shape, page, err, pages.page,
				pages.err)
			continue
		}
		for _, place := range pages.places {
			if !strings.Contains(err.Error(), place) {
				t.Errorf("%s: the refusal %q names no %s, which holds the heading", pages.shape, err, place)
			}
		}
	}
}

// sectionPage is the one page of pages, a map of page name to text, that holds the section heading
// opens: the guide or a rollback file. That page holds one heading of its words in both readings
// (sectionHeadingIn). A heading no page holds, one that two pages hold (errSectionPages), and one
// that a page holds twice or only inside an HTML comment are refused, and the refusal names each
// page that holds it and the lines it stands at there.
func sectionPage(pages map[string]string, heading string) (string, error) {
	names := slices.Sorted(maps.Keys(pages))
	var holding, places []string
	for _, name := range names {
		if lines := headingLines(pages[name], heading); len(lines) > 0 {
			holding = append(holding, name)
			places = append(places, fmt.Sprintf("%s at lines %v", name, lines))
		}
	}
	switch len(holding) {
	case 0:
		return "", fmt.Errorf("%q: none of %s holds it: %w", heading, strings.Join(names, ", "), errNotOneSection)
	case 1:
		if err := sectionHeadingIn(pages[holding[0]], heading); err != nil {
			return "", fmt.Errorf("%s: %w", places[0], err)
		}
		return holding[0], nil
	}
	return "", fmt.Errorf("%q: %s: %w", heading, strings.Join(places, " and "), errSectionPages)
}

// sectionHeadingIn holds text, a Markdown page, to the one heading of heading's text that a reader
// finds the section by, in both readings of the page (bothReadings): a reader finds no section
// where the page has no such heading, or shows it only inside an HTML comment.
func sectionHeadingIn(text, heading string) error {
	return bothReadings(headingOf(text, heading), headingOf(visibleMarkdown(text), heading))
}

// headingOf holds one reading of a page: it has one heading line of heading's words (headingLines).
// A reading with none or with more than one is refused (errNotOneSection).
func headingOf(text, heading string) error {
	if headings := len(headingLines(text, heading)); headings != 1 {
		return fmt.Errorf("%q: %d headings of it: %w", heading, headings, errNotOneSection)
	}
	return nil
}

// headingLines is the number of each heading line (markdownHeading) of one reading of a page whose
// words are heading, outside a fenced block, from a line opening "```" to the next, where a `#` line
// is a shell comment and no heading.
func headingLines(text, heading string) []int {
	fenced := false
	var lines []int
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
			continue
		}
		if match := markdownHeading.FindStringSubmatch(line); !fenced && match != nil && match[2] == heading {
			lines = append(lines, i+1)
		}
	}
	return lines
}
