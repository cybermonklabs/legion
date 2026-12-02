package textcheck

// This file reads the migrations recorded above the phase entry and the rollback pages they name.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestEveryRollbackSectionTheMigrationListNamesIsInTheGuide (through phaseEntryList)
//ci:reads docs/kubernetes/migrations/*.md `packages/daemon/internal/textcheck/phase_entry_migrations_doc_test.go#shippedPages` reads each under ../../../.. for TestEveryRollbackSectionTheMigrationListNamesIsInTheGuide (through phaseEntryList)
//ci:reads docs/kubernetes/rollback/*.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads the page of each section a migration's page names under ../../../.. for TestEveryRollbackSectionTheMigrationListNamesIsInTheGuide

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// rollbackSectionNamed finds a section that an entry of a migration's page names. A link whose
// text opens "Rolling back " gives its text and its target (groups 1 and 2). Such words in
// double quotes give the words alone (group 3).
var rollbackSectionNamed = regexp.MustCompile(`\[(Rolling back [^\]]+)\]\(([^)]*)\)|"(Rolling back [^"]+)"`)

// Each entry of the pages of the migrations recorded above the phase entry sends an operator to
// its release's rollback section. An entry names it by a link, or by its words in double quotes.
// The pages' own checks hold the names of migrations alone. So a heading renamed under its entries,
// or named wrongly in one, would pass them. This test holds each section an entry names to the one
// heading of its words on that section's page (sectionPage), and each link to that page.
func TestEveryRollbackSectionTheMigrationListNamesIsInTheGuide(t *testing.T) {
	sections := phaseEntryList(t).rollbackSections()
	if len(sections) == 0 {
		t.Fatalf("UNKNOWN: %s's pages of the migrations recorded above %s name no rollback section, so "+
			"this test holds nothing", wayBackGuide, phaseEntryMigration)
	}
	for _, section := range sections {
		page := sectionPage(section.heading)
		text, err := os.ReadFile(filepath.Join("..", "..", "..", "..", filepath.FromSlash(page)))
		if err == nil {
			err = rollbackSectionIn(string(text), section)
		}
		if err != nil {
			t.Errorf("%s's pages of the migrations recorded above %s: the entry of %s names a section, whose "+
				"page is %s: %v. Give that page the heading, or name in the entry the heading it has", wayBackGuide,
				phaseEntryMigration, section.entry, page, err)
		}
	}
}

// The section check reads both forms in which an entry names a section, and holds each to the
// section's page. A link and quoted words of a heading the page has pass. A heading the page lacks,
// a link to another heading's page, and a heading only an HTML comment holds are refused. A link
// whose text opens no "Rolling back " names no rollback section.
func TestTheSectionCheckHoldsEachRollbackSectionAnEntryNames(t *testing.T) {
	const (
		heading = "Rolling back the release that records each step"
		link    = "[" + heading + "](../rollback/rolling-back-the-release-that-records-each-step.md)"
		entry   = "20990101000001_recorded touches none of the six, so the block holds over it"
		page    = "# " + heading + "\n\nThis release adds one outbox kind.\n"
	)
	for _, tc := range []struct {
		shape, page, entry string
		named              int
		refused            bool
	}{
		{"a link to a heading the page has", page, entry + ", and " + link + " comes first.", 1, false},
		{"quoted words of a heading the page has", page, entry + " (\"" + heading + "\" above).", 1, false},
		{"a link to a heading the page lacks", "# Rolling back the release that rates each plan\n",
			entry + ", and " + link + " comes first.", 1, true},
		{"quoted words of a heading the page lacks", "", entry + " (\"" + heading + "\" above).", 1, true},
		{"a link to another heading's page", page,
			entry + ", and [" + heading + "](../rollback/rolling-back-the-release-that-rates-each-plan.md) comes first.", 1, true},
		{"a link to a heading only an HTML comment holds", "<!--\n" + page + "-->\n",
			entry + ", and " + link + " comes first.", 1, true},
		{"a link of other words", page, entry + " ([The memory guard](#the-memory-guard)).", 0, false},
	} {
		sections := phaseEntryListing{entries: []string{tc.entry}}.rollbackSections()
		if len(sections) != tc.named {
			t.Errorf("%s: the entry names %d rollback sections, want %d", tc.shape, len(sections), tc.named)
			continue
		}
		for _, section := range sections {
			if section.entry != "20990101000001_recorded" {
				t.Errorf("%s: the section is read as named by the entry of %q, want 20990101000001_recorded",
					tc.shape, section.entry)
			}
			if err := rollbackSectionIn(tc.page, section); (err != nil) != tc.refused {
				t.Errorf("%s: rollbackSectionIn = %v, want refused %t", tc.shape, err, tc.refused)
			}
		}
	}
}

// rollbackSection is a section that an entry of a migration's page names, by the heading's words.
// entry is the first migration name the entry's line carries, which names the entry in a failure.
// A link also gives the target it names.
type rollbackSection struct {
	entry, heading, target string
	linked                 bool
}

// rollbackSections is each rollback section an entry of the pages names (rollbackSectionNamed), in
// the pages' order.
func (l phaseEntryListing) rollbackSections() []rollbackSection {
	var sections []rollbackSection
	for _, entry := range l.entries {
		for _, match := range rollbackSectionNamed.FindAllStringSubmatch(entry, -1) {
			section := rollbackSection{entry: migrationNameInGuide.FindString(entry), heading: match[3]}
			if match[1] != "" {
				section.heading, section.target, section.linked = match[1], match[2], true
			}
			sections = append(sections, section)
		}
	}
	return sections
}

// rollbackSectionIn holds text, the page of a section an entry names, to that section. The page
// has one heading of its words in both readings (sectionHeadingIn). A link names that page from a
// page of migrationPages (sectionLinkFrom). Each error quotes the heading.
func rollbackSectionIn(text string, section rollbackSection) error {
	if err := sectionHeadingIn(text, section.heading); err != nil {
		return err
	}
	if want := sectionLinkFrom(migrationPages, section.heading); section.linked && section.target != want {
		return fmt.Errorf("%q: its link names %s, where the heading's page is %s", section.heading,
			section.target, want)
	}
	return nil
}
