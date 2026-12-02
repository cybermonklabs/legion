package textcheck

// This test reads the store's migrations through migrations.All: its import puts their embed
// in the go list closure of the text-check run, which needs no row, so the guide and the rollback
// files are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for phaseEntryList
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for phaseEntryList

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The way back of store migration 20261111225552_phase_entry in docs/kubernetes.md drops six
// columns and deletes that migration's own version row. Each migration recorded above it has an
// entry in its own rollback file that says what that block does to the migration: it holds over
// the migration, or the migration is reversed first. A missing entry leaves an operator without
// that instruction, and an entry for no embedded migration sends them looking for a way back that
// does not exist. Every change that adds a migration of the daemon adds one rollback file, so
// these tests hold the files to the embedded migrations in both directions.
//
// The migrations are read through migrations.All, the set the daemon's binary embeds and its
// Migrate applies, rather than through a copy. That package is the migrations themselves and the
// rule of their names, so importing it puts in this job's filter the files whose change these
// tests must see, and nothing else of the daemon.
//
// The guide points to the rollback directory and immediately names the phase entry identifier.
// That empty span rejects the old inline-list input after the move. The pointer and identifier
// must be visible: a name inside an HTML comment is not a line an operator can read.
//
// A migration entry is read where a reader sees it (visibleMarkdown). It describes the migration
// its first line opens on, alone or joined by "and" to the others it speaks for (entrySubjects).
// A name anywhere else in the entry, a later clause or a parenthesis or another's reference, is a
// mention in passing. The reverse check still holds every visible name in an entry to the embedded
// set.
const (
	// phaseEntryMigration is the migration whose way back the guide gives, by the name the guide
	// (wayBackGuide, way_back_doc_test.go) writes. The migration files begin after it.
	phaseEntryMigration = "20261111225552_phase_entry"
	// phaseEntryListEnd opens the identifier line immediately after the migration-directory pointer.
	phaseEntryListEnd = "The `20261111225552` is the identifier of "
	// phaseEntryListOpening points the reader to the migration files.
	phaseEntryListOpening = "Each migration recorded above the phase entry has its entry in a file of its own in [`docs/rollbacks/`](rollbacks/README.md), named for the migration."
	// migrationName is a migration's name as the guide writes it, the file's name without
	// `.up.sql`: the one rule each pattern below finds a name by.
	migrationName = `\d{14}_\w+`
)

var (
	// migrationNameInGuide finds a migration's name anywhere in an entry.
	migrationNameInGuide = regexp.MustCompile(`\b` + migrationName)
	// entrySubject is one migration an entry opens on, its group holding the name: the first opens
	// the entry and each after it follows " and ", each perhaps followed by the ", of <reference>,"
	// of the change it came with, which holds no subject of its own.
	entrySubject = regexp.MustCompile(`(?:^| and )(` + migrationName + `)(?:, of \S+,)?`)
	// rollbackFileName is a rollback file's page name: rollbackDir/<migration>.md, named for the
	// migration (group 1), by its name as the guide writes it.
	rollbackFileName = regexp.MustCompile(`^` + regexp.QuoteMeta(rollbackDir) + `/(` + migrationName + `)\.md$`)
)

// Every migration above the phase entry has exactly one rollback file that describes it.
func TestTheGuideNamesEveryMigrationAboveThePhaseEntry(t *testing.T) {
	above, _ := embeddedMigrationsAboveThePhaseEntry(t)
	for _, fault := range phaseEntryList(t, shippedPages(t)).forwardCheck(above) {
		t.Error(fault)
	}
}

// Migration entries name no migration but the ones the daemon embeds above the phase entry
// (reverseCheck). A name that no migration has, or one at or below the phase entry, tells the
// operator of a migration the block has nothing to do with, or misspells one it has.
func TestTheGuidesListAboveThePhaseEntryNamesOnlyThoseMigrations(t *testing.T) {
	above, all := embeddedMigrationsAboveThePhaseEntry(t)
	for _, fault := range phaseEntryList(t, shippedPages(t)).reverseCheck(above, all) {
		t.Error(fault)
	}
}

// The guide's rollback-directory pointer is immediately followed by the phase-entry identifier.
// A visible or hidden line between them is an old inline entry or other retained list text, so the
// guide reader refuses it rather than treating the guide as a second entry source.
func TestTheGuideRefusesLinesBetweenTheRollbackPointerAndPhaseIdentifier(t *testing.T) {
	const (
		listed      = "20990101000001_listed"
		filed       = "20990101000002_filed"
		listedPage  = rollbackDir + "/" + listed + ".md"
		filedPage   = rollbackDir + "/" + filed + ".md"
		listedEntry = listed + " adds a column and touches none of the six.\n"
		filedEntry  = filed + " adds a table and touches none of the six.\n"
	)
	for _, tc := range []struct {
		shape, guide string
		reject       bool
		cause        error
	}{
		{"the pointer directly before the identifier", phaseEntryListText("", ""), false, nil},
		{"a same-line comment before the pointer", phaseEntryListText("<!-- note -->", ""), false, nil},
		{"a hidden entry after a same-line comment pointer", phaseEntryListText("<!-- note -->", "<!-- "+filedEntry+" -->"), true, nil},
		{"a legacy inline entry", phaseEntryListText("", filedEntry), true, nil},
		{"a legacy inline entry inside an HTML comment", phaseEntryListText("", "<!-- "+filedEntry+" -->"), true, nil},
		{"a hidden rollback-directory pointer", phaseEntryListText("<!--\n", "-->"), true, errHidden},
	} {
		list, err := readMigrationList(map[string]string{
			wayBackGuide: tc.guide, listedPage: listedEntry, filedPage: filedEntry,
		})
		if (err != nil) != tc.reject || (tc.cause != nil && !errors.Is(err, tc.cause)) {
			t.Errorf("%s: reading the guide answers %v, want rejection %t with cause %v", tc.shape, err, tc.reject, tc.cause)
		}
		if !tc.reject && err == nil && !slices.Equal(list.pageNames(), []string{listedPage, filedPage}) {
			t.Errorf("%s: loaded pages %v, want %v", tc.shape, list.pageNames(), []string{listedPage, filedPage})
		}
	}
}

// Exercise the canonical migration-page layout with missing, misplaced and hidden entries.
func TestTheMigrationPagesRequireOneRollbackFilePerMigration(t *testing.T) {
	const (
		listed      = "20990101000001_listed"
		filed       = "20990101000002_filed"
		gone        = "20990101000003_gone"
		listedEntry = listed + " adds a column and touches none of the six.\n"
		filedEntry  = filed + " adds a table and touches none of the six.\n"
	)
	above, listedPage, filedPage := []string{listed, filed}, rollbackFile(listed), rollbackFile(filed)
	guide := phaseEntryListText("", "")
	for _, tc := range []struct {
		shape string
		pages map[string]string
		fault []string
	}{
		// A refusal must identify the guide or migration data involved, not use exact prose.
		{"one file per migration and a separate procedure", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filedEntry,
			rollbackSectionsDir + "/control.md": "# Rolling back the control\n\nReverse " + gone + " first.\n",
		}, nil},
		{"an entry mentioning another real migration", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filedEntry + "Reverse " + listed + " first.\n",
		}, nil},
		{"an entry naming an unknown migration only in a comment", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filedEntry + "<!-- " + gone + " adds a table. -->\n",
		}, nil},
		{"a procedure naming an unrelated migration", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filedEntry + "\n# Rolling back it\n\nReverse " + gone + " first.\n",
		}, nil},
		{"an entry left inline in the guide", map[string]string{
			wayBackGuide: phaseEntryListText("", filedEntry), listedPage: listedEntry, filedPage: filedEntry,
		}, []string{wayBackGuide}},
		{"a missing migration", map[string]string{wayBackGuide: guide, listedPage: listedEntry}, []string{filedPage}},
		{"an unknown migration file", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filedEntry, rollbackFile(gone): gone + " adds a table.\n",
		}, []string{rollbackFile(gone), gone}},
		{"a file for the phase entry itself", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filedEntry,
			rollbackFile(phaseEntryMigration): phaseEntryMigration + " adds columns.\n",
		}, []string{rollbackFile(phaseEntryMigration), phaseEntryMigration}},
		{"an entry in another migration's file", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: listedEntry,
		}, []string{filedPage, listed}},
		{"a file with two entry subjects", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filed + " and " + listed + " add tables.\n",
		}, []string{filedPage, listedPage}},
		{"a hidden entry", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: "<!-- " + strings.TrimSuffix(filedEntry, "\n") + " -->\n",
		}, []string{filedPage}},
		{"an unrelated page in the migration directory", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filedEntry, rollbackDir + "/notes.md": "Notes.\n",
		}, []string{rollbackDir + "/notes.md"}},
		{"an unknown migration named in the entry", map[string]string{
			wayBackGuide: guide, listedPage: listedEntry, filedPage: filedEntry + "Reverse " + gone + " first.\n",
		}, []string{filedPage, gone}},
		{"a missing directory pointer", map[string]string{
			wayBackGuide: phaseEntryListEnd, listedPage: listedEntry, filedPage: filedEntry,
		}, []string{wayBackGuide}},
		{"two directory pointers", map[string]string{
			wayBackGuide: phaseEntryListText("", phaseEntryListOpening), listedPage: listedEntry, filedPage: filedEntry,
		}, []string{wayBackGuide}},
		{"a hidden directory pointer", map[string]string{
			wayBackGuide: phaseEntryListText("<!--\n", "-->"), listedPage: listedEntry, filedPage: filedEntry,
		}, []string{wayBackGuide}},
	} {
		var faults []string
		list, err := readMigrationList(tc.pages)
		if err != nil {
			faults = []string{err.Error()}
		} else {
			faults = append(list.forwardCheck(above), list.reverseCheck(above, append(slices.Clone(above), phaseEntryMigration))...)
		}
		got := strings.Join(faults, "\n")
		if len(tc.fault) == 0 && got != "" {
			t.Errorf("%s: the list is refused: %s", tc.shape, got)
		}
		for _, subject := range tc.fault {
			if !strings.Contains(got, subject) {
				t.Errorf("%s: the list answers %q, want a refusal about %q", tc.shape, got, subject)
			}
		}
	}
}

// phaseEntryListText is a guide that holds the rollback-directory pointer followed immediately by
// the phase entry identifier. Entries is non-empty only in malformed-guide tests.
func phaseEntryListText(before, entries string) string {
	if entries != "" && !strings.HasSuffix(entries, "\n") {
		entries += "\n"
	}
	return before + phaseEntryListOpening + "\n" + entries + phaseEntryListEnd +
		"`20261111225552_phase_entry.up.sql`.\n"
}

// embeddedMigrationsAboveThePhaseEntry is every migration the daemon embeds above the phase entry,
// and every migration it embeds, each by the name the guide writes, in version order. A set
// without the phase entry stops the test, since the list it is held to follows that
// migration's way back.
func embeddedMigrationsAboveThePhaseEntry(t *testing.T) (above, all []string) {
	t.Helper()
	embedded, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range embedded {
		all = append(all, strings.TrimSuffix(migration.Name, ".up.sql"))
	}
	// migrations.All answers in ascending version order, one migration to a version, so the
	// migrations above the phase entry are the ones after it.
	at := slices.Index(all, phaseEntryMigration)
	if at < 0 {
		t.Fatalf("the daemon embeds no %s, whose way back the list in %s follows", phaseEntryMigration,
			wayBackGuide)
	}
	return all[at+1:], all
}

// phaseEntryList is the migration entries among pages the repository ships (shippedPages). It
// first verifies the guide's rollback-directory pointer; a malformed guide stops the test.
func phaseEntryList(t *testing.T, pages map[string]string) migrationList {
	t.Helper()
	list, err := readMigrationList(pages)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// phaseEntryListing separates the entry subjects from migration names mentioned in passing.
// The forward check reads subjects. The reverse check reads all migration names in the entry.
type phaseEntryListing struct {
	page                      string
	described, named, entries []string
}

// strays is every name the list carries that above does not hold, sorted, each once: what the
// reverse check (reverseCheck) reports of each page's list.
func (l phaseEntryListing) strays(above []string) []string {
	var strays []string
	for _, name := range l.named {
		if !slices.Contains(above, name) {
			strays = append(strays, name)
		}
	}
	slices.Sort(strays)
	return slices.Compact(strays)
}

// migrationList holds the migration entries in their rollback files.
type migrationList struct {
	pages map[string]phaseEntryListing
}

// pageNames is the name of each migration page, in migration order.
func (l migrationList) pageNames() []string { return slices.Sorted(maps.Keys(l.pages)) }

// forwardCheck requires each migration's own entry and rejects entries on any other migration page.
func (l migrationList) forwardCheck(above []string) []string {
	var faults []string
	for _, name := range above {
		page := rollbackFile(name)
		if !slices.Contains(l.pages[page].described, name) {
			faults = append(faults, fmt.Sprintf("no rollback file describes %s: write its entry in %s", name, page))
		}
	}
	for _, page := range l.pageNames() {
		described := l.pages[page].described
		for i, name := range described {
			place := rollbackFile(name)
			switch {
			case !slices.Contains(above, name):
			case place != page:
				faults = append(faults, fmt.Sprintf("%s describes %s, whose entry stands in %s", page, name, place))
			case slices.Index(described, name) < i:
				faults = append(faults, fmt.Sprintf("%s describes %s twice: give it one entry", page, name))
			}
		}
	}
	return faults
}

// reverseCheck rejects names in a migration entry that are not embedded migrations above the phase
// entry.
func (l migrationList) reverseCheck(above, all []string) []string {
	var faults []string
	for _, page := range l.pageNames() {
		for _, name := range l.pages[page].strays(above) {
			if slices.Contains(all, name) {
				faults = append(faults, fmt.Sprintf("%s's entries name %s, which is not above it", page, name))
				continue
			}
			faults = append(faults, fmt.Sprintf("%s's entries name %s, and the daemon embeds no migration of that name",
				page, name))
		}
	}
	return faults
}

// errHidden is why a check refuses a guide pointer or identifier only an HTML comment holds.
var errHidden = errors.New("only an HTML comment holds it, and the rendered guide shows none of it")

// readMigrationGuide checks the guide's pointer to the migration files. The span from that
// pointer to the phase-entry identifier is empty, so the guide cannot become a second source of
// migration entries after the split.
func readMigrationGuide(text string) error {
	written, lines := strings.Split(text, "\n"), strings.Split(visibleMarkdown(text), "\n")
	start := -1
	for i, line := range lines {
		if line != phaseEntryListOpening {
			continue
		}
		if start >= 0 {
			return fmt.Errorf("%s opens the migration directory twice, at lines %d and %d", wayBackGuide, start+1, i+1)
		}
		start = i
	}
	if start < 0 && slices.Contains(written, phaseEntryListOpening) {
		return fmt.Errorf("%s's migration-directory pointer %q: %w", wayBackGuide, phaseEntryListOpening, errHidden)
	}
	if start < 0 {
		return fmt.Errorf("%s carries no migration-directory pointer %q", wayBackGuide, phaseEntryListOpening)
	}
	isEnd := func(line string) bool { return strings.HasPrefix(line, phaseEntryListEnd) }
	end := slices.IndexFunc(lines[start+1:], isEnd)
	rawStart := -1
	for i, line := range written {
		if !strings.Contains(line, phaseEntryListOpening) {
			continue
		}
		visiblePrefix := visibleMarkdown(strings.Join(written[:i+1], "\n"))
		if slices.Contains(strings.Split(visiblePrefix, "\n"), phaseEntryListOpening) {
			rawStart = i
			break
		}
	}
	if rawStart < 0 {
		return fmt.Errorf("%s cannot locate its visible migration-directory pointer in the written guide", wayBackGuide)
	}
	rawEnd := slices.IndexFunc(written[rawStart+1:], isEnd)
	if end < 0 && rawEnd >= 0 {
		return fmt.Errorf("%s's phase-entry identifier opening %q: %w", wayBackGuide, phaseEntryListEnd, errHidden)
	}
	if end < 0 {
		return fmt.Errorf("%s carries no phase-entry identifier opening %q after its migration-directory pointer",
			wayBackGuide, phaseEntryListEnd)
	}
	if rawEnd != 0 {
		return fmt.Errorf("%s carries %d lines between its migration-directory pointer and phase-entry identifier; "+
			"write each migration entry in its rollback file", wayBackGuide, rawEnd)
	}
	return nil
}

// readMigrationList reads the guide's pointer and the migration files, not the section-only pages.
func readMigrationList(pages map[string]string) (migrationList, error) {
	if err := readMigrationGuide(pages[wayBackGuide]); err != nil {
		return migrationList{}, err
	}
	list := migrationList{pages: make(map[string]phaseEntryListing)}
	for _, name := range slices.Sorted(maps.Keys(pages)) {
		if name == wayBackGuide || strings.HasPrefix(name, rollbackSectionsDir+"/") {
			continue
		}
		entry, err := readRollbackFile(name, pages[name])
		if err != nil {
			return migrationList{}, err
		}
		list.pages[name] = entry
	}
	return list, nil
}

// readRollbackFile reads text, the rollback file called name, where a reader sees it
// (visibleMarkdown). It opens with the entry of the migration it is named for (rollbackFileName),
// from its first line to its first blank line, and its first line opens on that migration's name.
// It answers the migrations that first line describes (entrySubjects), every migration name the
// entry carries, described or not, and the entry's lines, which can link to a rollback procedure.
// A rollback section after the entry is not part of the entry, so a name there counts for nothing.
// A page whose name is no rollback file's, and a file whose first line opens on another name or on
// none, a first line only an HTML comment holds among them, are refused.
func readRollbackFile(name, text string) (phaseEntryListing, error) {
	file := rollbackFileName.FindStringSubmatch(name)
	if file == nil {
		return phaseEntryListing{}, fmt.Errorf("%s is no rollback file: a page beside the guide is %s/<migration>.md, "+
			"named for the migration recorded above %s whose entry it opens with", name, rollbackDir, phaseEntryMigration)
	}
	visible := visibleMarkdown(text)
	lines := strings.Split(visible, "\n")
	described := entrySubjects(strings.TrimLeft(lines[0], " \t"))
	if len(described) == 0 || described[0] != file[1] {
		opens := "no migration's name"
		if len(described) > 0 {
			opens = described[0]
		}
		return phaseEntryListing{}, fmt.Errorf("%s's first line opens on %s where a reader sees it, and a rollback file "+
			"opens on the entry of the migration it is named for, %s; a name inside an HTML comment does not count",
			name, opens, file[1])
	}
	end := slices.IndexFunc(lines, func(line string) bool { return strings.TrimSpace(line) == "" })
	if end < 0 {
		end = len(lines)
	}
	entry := lines[:end]
	return phaseEntryListing{page: name, described: described,
		named: migrationNameInGuide.FindAllString(strings.Join(entry, "\n"), -1), entries: entry}, nil
}

// entrySubjects is the migrations entry opens on, in order (entrySubject): the first opens the
// entry and each after it joins the one before. A name that does neither is past the subjects,
// and so is every name after it.
func entrySubjects(entry string) []string {
	var subjects []string
	at := 0
	for _, match := range entrySubject.FindAllStringSubmatchIndex(entry, -1) {
		if match[0] != at {
			break
		}
		subjects, at = append(subjects, entry[match[2]:match[3]]), match[1]
	}
	return subjects
}
