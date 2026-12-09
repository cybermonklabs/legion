package textcheck

import (
	"fmt"
	"regexp"
	"testing"
)

// rollbackSectionNamed finds a section that an entry of the migration list names. A link whose text
// opens "Rolling back " or "Rolling out and rolling back " gives its text, the path of the page it
// links, empty for the page it stands on, and its anchor (groups 1, 2 and 3). Such words in double
// quotes give the words alone (group 4).
var rollbackSectionNamed = regexp.MustCompile(
	`\[(Rolling (?:out and rolling )?back [^\]]+)\]\(([^)#]*)#([^)]*)\)|"(Rolling (?:out and rolling )?back [^"]+)"`)

// Each migration entry sends an operator to its release's rollback section. An entry names it by a
// link, or by its words in double quotes. The migration-page checks hold migration names alone.
// So a heading renamed under an entry, or named wrongly in one, would pass them. This test holds
// each section an entry names to the one heading of its words on the one page that holds it, and
// each link to that page and that heading's anchor.
func TestEveryRollbackSectionTheMigrationListNamesIsOnItsPage(t *testing.T) {
	pages := shippedPages(t)
	sections := phaseEntryList(t, pages).rollbackSections()
	if len(sections) == 0 {
		t.Fatalf("UNKNOWN: migration entries above %s name no rollback section, so this test holds nothing",
			phaseEntryMigration)
	}
	for _, section := range sections {
		if err := rollbackSectionIn(pages, section); err != nil {
			t.Errorf("%s's migration entry for %s names a section: %v. Give the page that heading, or name in "+
				"the entry the heading it has, on its page", section.page, section.entry, err)
		}
	}
}

// rollbackSection is a section that a migration entry names, by the heading's words. page is the
// page the entry stands on, and entry the first migration name the entry's line carries, which
// together name the entry in a failure. A link also gives the path of the page it links as the
// entry's page writes it, and the anchor it names.
type rollbackSection struct {
	page, entry, heading, link, anchor string
	linked                             bool
}

// rollbackSections is each rollback section an entry of the migration pages names, in migration
// page order.
func (l migrationList) rollbackSections() []rollbackSection {
	var sections []rollbackSection
	for _, page := range l.pageNames() {
		sections = append(sections, l.pages[page].rollbackSections()...)
	}
	return sections
}

// rollbackSections is each rollback section an entry of the list on one page names
// (rollbackSectionNamed), in the list's order.
func (l phaseEntryListing) rollbackSections() []rollbackSection {
	var sections []rollbackSection
	for _, entry := range l.entries {
		for _, match := range rollbackSectionNamed.FindAllStringSubmatch(entry, -1) {
			section := rollbackSection{page: l.page, entry: migrationNameInGuide.FindString(entry), heading: match[4]}
			if match[1] != "" {
				section.heading, section.link, section.anchor, section.linked = match[1], match[2], match[3], true
			}
			sections = append(sections, section)
		}
	}
	return sections
}

// rollbackSectionIn holds pages, a map of page name to text, to a section an entry names. The one
// page that holds a heading of its words (sectionPage) holds it once in both readings. A link names
// that page from the entry's page (linkedPage), a page that exists, and names that heading's anchor
// (sectionAnchor). Each error quotes the heading.
func rollbackSectionIn(pages map[string]string, section rollbackSection) error {
	linked := linkedPage(section.page, section.link)
	if _, ok := pages[linked]; section.linked && !ok {
		return fmt.Errorf("%q: its link names %s, and no page of that name exists", section.heading, linked)
	}
	page, err := sectionPage(pages, section.heading)
	switch {
	case err != nil:
		return err
	case !section.linked:
		return nil
	case linked != page:
		return fmt.Errorf("%q: its link names %s, where the heading stands in %s", section.heading, linked, page)
	case section.anchor != sectionAnchor(section.heading):
		return fmt.Errorf("%q: its link names #%s, where the heading's anchor is #%s", section.heading,
			section.anchor, sectionAnchor(section.heading))
	}
	return nil
}
