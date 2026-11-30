package textcheck

// This test reads the store's migrations through migrations.All: its import puts their embed
// in the go list closure of the text-check run, which needs no row, so the guide and its pages of
// migrations are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for phaseEntryList, which holds it to the line that sends a reader to the pages of migrations
//ci:reads docs/kubernetes/migrations/*.md `packages/daemon/internal/textcheck/phase_entry_migrations_doc_test.go#shippedPages` reads each under ../../../.. for phaseEntryList

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The way back of store migration 20261111225552_phase_entry in docs/kubernetes.md drops six
// columns and deletes that migration's own version row, and the line after its block sends the
// operator to a page for each migration recorded above it, docs/kubernetes/migrations/<name>.md,
// which says what the block does to it: it holds over the migration, or the migration is reversed
// first. An operator rolls a store back by those pages. A migration no page describes is one
// nobody told them about, and a name a page carries that no migration has sends them looking for
// a way back that does not exist. Every change that adds a migration of the daemon puts one more
// above the phase entry, so these tests hold the pages to the embedded migrations in both
// directions. Each migration has a page of its own, so two changes that each add one touch no
// line in common, and the line that sends the operator there carries no count and no contract
// number: every change that adds a migration would have to edit the one, and every change of the
// daemon API contract the other.
//
// The migrations are read through migrations.All, the set the daemon's binary embeds and its
// Migrate applies, rather than through a copy. That package is the migrations themselves and the
// rule of their names, so importing it puts in this job's filter the files whose change these
// tests must see, and nothing else of the daemon.
//
// The pages are what a reader sees of them (visibleMarkdown): a name inside an HTML comment counts
// for nothing, since the rendered page does not show it, a page whose every name a comment hides
// describes nothing a reader finds, and a line of the guide that sends the reader to the pages is
// none where a comment hides it. A migration the pages describe is one an entry says what the
// block does to: one a line of a page opens on, alone or joined by "and" to the others it speaks
// for (entrySubjects). A name anywhere else in an entry, a later clause or a parenthesis or
// another's reference, is a mention in passing, which tells the operator nothing of what the
// block does to that migration, so it describes nothing; every name of the pages is still held to
// the embedded set. A page is named for the migration its first line opens on, so the name of the
// file an operator opens is the migration it describes.
const (
	// phaseEntryMigration is the migration whose way back the pages follow, by the name the guide
	// (wayBackGuide, way_back_doc_test.go) writes. Their subject is every embedded migration with
	// a higher version.
	phaseEntryMigration = "20261111225552_phase_entry"
	// phaseEntryListPointer is the line of the guide, after the phase entry's block, that sends the
	// operator to the pages of migrationPages: the whole of its line.
	phaseEntryListPointer = "The migrations recorded above this one each have a file of their own in " +
		"[`docs/kubernetes/migrations/`](kubernetes/migrations/), named for the migration, which says what it " +
		"adds or changes and what this block does to it."
	// migrationName is a migration's name as the guide writes it, the file's name without
	// `.up.sql`: the one rule both patterns below find a name by.
	migrationName = `\d{14}_\w+`
)

var (
	// migrationNameInGuide finds a migration's name anywhere in a text.
	migrationNameInGuide = regexp.MustCompile(`\b` + migrationName)
	// entrySubject is one migration an entry opens on, its group holding the name: the first opens
	// the entry and each after it follows " and ", each perhaps followed by the ", of <reference>,"
	// of the change it came with, which holds no subject of its own.
	entrySubject = regexp.MustCompile(`(?:^| and )(` + migrationName + `)(?:, of \S+,)?`)
)

// Every migration the daemon embeds above the phase entry is described in the pages after the
// phase entry's way back. An operator who rolls back by the pages is told nothing of a migration
// they leave out, or name only in passing: neither that the block holds over it nor that it must
// be reversed first.
func TestTheGuideNamesEveryMigrationAboveThePhaseEntry(t *testing.T) {
	above, _ := embeddedMigrationsAboveThePhaseEntry(t)
	if missing := phaseEntryList(t).undescribed(above); len(missing) > 0 {
		t.Errorf("%s's pages of the migrations recorded above %s describe no %s: give each a page "+
			"%s/<name>.md, opening on its name, alone or joined by \"and\" to the others the page speaks "+
			"for, saying what it adds or changes and what the phase entry's block does to it; a name inside "+
			"an HTML comment, or in passing elsewhere in a page, does not count",
			wayBackGuide, phaseEntryMigration, strings.Join(missing, ", "), migrationPages)
	}
}

// The guide sends an operator to the file named for a migration, so every migration above the
// phase entry has one, even where another file's entry speaks for it too: an operator who opens
// docs/kubernetes/migrations/<name>.md finds what the block does to that migration there.
func TestEveryMigrationAboveThePhaseEntryHasAPageOfItsOwn(t *testing.T) {
	above, _ := embeddedMigrationsAboveThePhaseEntry(t)
	pages := shippedPages(t)
	for _, name := range above {
		if !slices.ContainsFunc(pages, func(page phaseEntryPage) bool { return page.migration == name }) {
			t.Errorf("%s holds no page %s, which the guide names as the file of each migration recorded "+
				"above %s: write it, opening on the migration's name", migrationPages, migrationPage(name),
				phaseEntryMigration)
		}
	}
}

// The pages name no migration but the ones the daemon embeds above the phase entry. A name that
// no migration has, or one at or below the phase entry, tells the operator of a migration the
// block has nothing to do with, or misspells one it has.
func TestTheGuidesListAboveThePhaseEntryNamesOnlyThoseMigrations(t *testing.T) {
	above, all := embeddedMigrationsAboveThePhaseEntry(t)
	for _, name := range phaseEntryList(t).strays(above) {
		if slices.Contains(all, name) {
			t.Errorf("%s's pages of the migrations recorded above %s name %s, which is not above it",
				wayBackGuide, phaseEntryMigration, name)
			continue
		}
		t.Errorf("%s's pages of the migrations recorded above %s name %s, and the daemon embeds no "+
			"migration of that name", wayBackGuide, phaseEntryMigration, name)
	}
}

// A migration a page names only inside an HTML comment is one the operator never reads: the
// rendered page shows nothing of it. So the pages count no name a comment holds, whether the
// comment fills a line, follows an entry, spans lines or is never closed, and still count every
// name of an entry the reader sees. A page whose every name a comment holds describes nothing a
// reader sees, and a guide whose line to the pages a comment holds sends no reader there, so each
// is refused as hidden rather than read. A "<!--" inside a fenced block hides nothing. A page is
// refused where its first line opens on another migration than the one it is named for. Each case
// is a guide that sends the reader to the pages (phaseEntryListPointer) and the pages it sends
// them to, each named for the migration it describes unless the case says otherwise.
func TestTheListCountsNoMigrationNamedOnlyInAnHTMLComment(t *testing.T) {
	const seen, also = "20990101000001_seen", "20990101000003_seen_with_it"
	for _, list := range []struct {
		shape, guide string
		pages        []phaseEntryPage
		want         []string
		err          error
	}{
		{"a comment on a line of its own", "",
			[]phaseEntryPage{{seen, seen + " adds a column.\n<!-- 20990101000002_hidden adds a table. -->\n"}},
			[]string{seen}, nil},
		{"a comment after an entry", "",
			[]phaseEntryPage{{seen, seen + " adds a column. <!-- 20990101000002_hidden adds a table. -->\n"}},
			[]string{seen}, nil},
		{"a comment across lines", "",
			[]phaseEntryPage{{seen, seen + " adds a column.\n<!--\n20990101000002_hidden adds a table.\n-->\n"}},
			[]string{seen}, nil},
		{"a comment never closed", "",
			[]phaseEntryPage{{seen, seen + " adds a column.\n<!-- 20990101000002_hidden adds a table.\n"}},
			[]string{seen}, nil},
		{"one visible entry for two migrations", "",
			[]phaseEntryPage{{seen, seen + " and " + also + " touch none of the six.\n"}},
			[]string{seen, also}, nil},
		{"a comment closed before the page's first entry", "",
			[]phaseEntryPage{{seen, "<!--\n20990101000002_hidden adds a table.\n-->\n" + seen + " adds a column.\n"}},
			[]string{seen}, nil},
		{"a comment opened inside a fenced block after the first entry", "",
			[]phaseEntryPage{{seen, seen + " adds a column.\n\n```\n<!--\n```\n\n" + also + " adds an index.\n"}},
			[]string{seen, also}, nil},
		{"a page inside a comment", "",
			[]phaseEntryPage{{seen, seen + " adds a column.\n"}, {"20990101000002_hidden", "<!--\n20990101000002_hidden adds a table.\n-->\n"}},
			nil, errHidden},
		{"the guide's line to the pages inside a comment", "<!--\n" + phaseEntryListPointer + "\n-->\n",
			[]phaseEntryPage{{seen, seen + " adds a column.\n"}},
			nil, errHidden},
		{"a page named for another migration", "",
			[]phaseEntryPage{{"20990101000002_other", seen + " adds a column.\n"}},
			nil, errPageName},
	} {
		guide := list.guide
		if guide == "" {
			guide = phaseEntryListPointer + "\n"
		}
		listing, err := readPhaseEntryList(guide, list.pages)
		if !errors.Is(err, list.err) {
			t.Errorf("%s: reading the pages answers the error %v, want %v: %q", list.shape, err, list.err,
				list.pages)
			continue
		}
		if !slices.Equal(listing.described, list.want) || !slices.Equal(listing.named, list.want) {
			t.Errorf("%s: the pages describe %v and name %v, want %v for both: %q", list.shape,
				listing.described, listing.named, list.want, list.pages)
		}
	}
}

// A migration counts as described only where an entry says what the block does to it: in the
// subjects the entry opens on, one migration or several joined by "and", each perhaps followed by
// the ", of <reference>," of the change it came with. A name anywhere else in an entry is a
// mention in passing, which tells the operator nothing of what the block does to that migration,
// so it describes nothing, while the list still names it and the other test still holds that name
// to the embedded set: a name after the entry's predicate, one after ", and" in a later clause or
// in parentheses, and a name that stands as another's reference. The cases are the shapes the
// guide's entries take, and those mentions in passing. Each case also runs the guide tests' two
// checks over its list: where a list names a migration only in passing, the forward check finds
// that migration undescribed among every name the list carries, and the reverse check finds it
// outside the described ones, so a check that read the other's names fails here.
func TestTheListDescribesOnlyTheMigrationsThatOpenAnEntry(t *testing.T) {
	for _, list := range []struct {
		shape, entry        string
		described, mentions []string
	}{
		{"one migration opening its entry",
			"20990101000001_alone adds a column and touches none of the six.",
			[]string{"20990101000001_alone"}, nil},
		{"one migration and the change it came with",
			"20990101000001_alone, of owner/repo#1, adds a column and touches none of the six.",
			[]string{"20990101000001_alone"}, nil},
		{"several migrations joined by and",
			"20990101000001_first and 20990101000002_second, of owner/repo#2, and 20990101000003_third, " +
				"of owner/repo#3, touch none of the six either.",
			[]string{"20990101000001_first", "20990101000002_second", "20990101000003_third"}, nil},
		{"a mention opening a later clause after \", and\"",
			"20990101000001_first writes into three of the six, and 20990101000002_passing adds the table " +
				"it marks, so the block above reverses both first.",
			[]string{"20990101000001_first"}, []string{"20990101000002_passing"}},
		{"a mention in parentheses",
			"20990101000001_alone adds a column. (The same release also includes 20990101000002_passing.)",
			[]string{"20990101000001_alone"}, []string{"20990101000002_passing"}},
		{"a mention after \", and\" in parentheses",
			"20990101000001_alone adds a column. (The same release also includes an outbox check, and " +
				"20990101000002_passing.)",
			[]string{"20990101000001_alone"}, []string{"20990101000002_passing"}},
		{"a mention after and inside a clause",
			"20990101000001_alone adds a column and 20990101000002_passing reads it.",
			[]string{"20990101000001_alone"}, []string{"20990101000002_passing"}},
		{"a mention as the reference of another's change",
			"20990101000001_alone, of 20990101000002_passing, adds a column.",
			[]string{"20990101000001_alone"}, []string{"20990101000002_passing"}},
	} {
		listing, err := readPhaseEntryList(phaseEntryListPointer+"\n",
			[]phaseEntryPage{{list.described[0], list.entry + "\n"}})
		if err != nil {
			t.Errorf("%s: %v", list.shape, err)
			continue
		}
		want := append(slices.Clone(list.described), list.mentions...)
		if !slices.Equal(listing.described, list.described) || !slices.Equal(listing.named, want) {
			t.Errorf("%s: the list describes %v and names %v, want %v described and %v named: %q", list.shape,
				listing.described, listing.named, list.described, want, list.entry)
		}
		if missing := listing.undescribed(want); !slices.Equal(missing, list.mentions) {
			t.Errorf("%s: the forward check finds %v of %v undescribed, want %v: %q", list.shape, missing, want,
				list.mentions, list.entry)
		}
		if strays := listing.strays(list.described); !slices.Equal(strays, list.mentions) {
			t.Errorf("%s: the reverse check finds %v outside %v, want %v: %q", list.shape, strays,
				list.described, list.mentions, list.entry)
		}
	}
}

// phaseEntryPage is a page of migrationPages: the migration it is named for, its file's name
// without `.md`, and its text.
type phaseEntryPage struct{ migration, text string }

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

// phaseEntryList is the pages of the migrations above the phase entry, as the guide sends a reader
// to them (readPhaseEntryList). A guide or pages it cannot read stop the test.
func phaseEntryList(t *testing.T) phaseEntryListing {
	t.Helper()
	listing, err := readPhaseEntryList(shippedText(t, wayBackGuide), shippedPages(t))
	if err != nil {
		t.Fatal(err)
	}
	return listing
}

// shippedPages is every page of migrationPages, in the order of their names, which is the order
// of the migrations' versions. A directory with no page stops the test: pages held to nothing
// would pass.
func shippedPages(t *testing.T) []phaseEntryPage {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("..", "..", "..", "..", filepath.FromSlash(migrationPages)))
	if err != nil {
		t.Fatalf("read %s: %v", migrationPages, err)
	}
	var pages []phaseEntryPage
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".md")
		if !ok || entry.IsDir() {
			t.Errorf("%s holds %s, which is no page of a migration: give each migration a file "+
				"<name>.md there and nothing else", migrationPages, entry.Name())
			continue
		}
		pages = append(pages, phaseEntryPage{name, shippedText(t, migrationPage(name))})
	}
	if len(pages) == 0 {
		t.Fatalf("UNKNOWN: %s holds no page, so the migrations above %s are held to nothing", migrationPages,
			phaseEntryMigration)
	}
	return pages
}

// phaseEntryListing is the list as a reader sees it. It holds the migrations its entries describe,
// every migration name it carries, described or not, and its entries, one to a line. Each guide
// test reads it only through the method that is its check, so no check reads another's fields.
type phaseEntryListing struct{ described, named, entries []string }

// undescribed is every migration of above that no entry of the list describes, in above's order:
// what TestTheGuideNamesEveryMigrationAboveThePhaseEntry reports.
func (l phaseEntryListing) undescribed(above []string) []string {
	var missing []string
	for _, name := range above {
		if !slices.Contains(l.described, name) {
			missing = append(missing, name)
		}
	}
	return missing
}

// strays is every name the list carries that above does not hold, sorted, each once: what
// TestTheGuidesListAboveThePhaseEntryNamesOnlyThoseMigrations reports.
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

// errHidden is why a check refuses a line it reads the guide by: only an HTML comment holds it.
var errHidden = errors.New("only an HTML comment holds it, and the rendered guide shows none of it")

// errPageName is why readPhaseEntryList refuses a page: its first line opens on another migration
// than the one the page is named for, or on none.
var errPageName = errors.New("its first line opens on another migration than the one it is named for")

// readPhaseEntryList reads the pages of the migrations above the phase entry where a reader sees
// them (visibleMarkdown), after the guide's line that sends the reader there
// (phaseEntryListPointer). It answers the migrations the pages describe, every migration name
// they carry, and their visible lines, one entry to a line. A guide without that line, a page
// that names no migration and a page whose first line opens on another migration than the one it
// is named for (errPageName) are refused, the first two since each would otherwise read as pages
// that name nothing, which TestTheGuidesListAboveThePhaseEntryNamesOnlyThoseMigrations passes. A
// line of the guide or a page whose every name only an HTML comment holds is refused as hidden
// (errHidden).
func readPhaseEntryList(guide string, pages []phaseEntryPage) (phaseEntryListing, error) {
	if !slices.Contains(strings.Split(visibleMarkdown(guide), "\n"), phaseEntryListPointer) {
		if slices.Contains(strings.Split(guide, "\n"), phaseEntryListPointer) {
			return phaseEntryListing{}, fmt.Errorf("%s's line %q, which sends a reader to the pages of the "+
				"migrations recorded above %s: %w", wayBackGuide, phaseEntryListPointer, phaseEntryMigration, errHidden)
		}
		return phaseEntryListing{}, fmt.Errorf("%s carries no line %q: that line, which carries no count "+
			"and no contract number, sends a reader to the pages of the migrations recorded above %s after that "+
			"migration's way back", wayBackGuide, phaseEntryListPointer, phaseEntryMigration)
	}
	var listing phaseEntryListing
	for _, page := range pages {
		name := migrationPage(page.migration)
		visible := visibleMarkdown(page.text)
		named := migrationNameInGuide.FindAllString(visible, -1)
		switch {
		case len(named) == 0 && migrationNameInGuide.MatchString(page.text):
			return phaseEntryListing{}, fmt.Errorf("%s's migrations: %w", name, errHidden)
		case len(named) == 0:
			return phaseEntryListing{}, fmt.Errorf("%s names no migration", name)
		}
		// A page's lines a reader sees, a blank line or one a comment blanked left out.
		var entries []string
		for _, line := range strings.Split(visible, "\n") {
			if strings.TrimSpace(line) != "" {
				entries = append(entries, line)
			}
		}
		if first := entrySubjects(entries[0]); len(first) == 0 || first[0] != page.migration {
			return phaseEntryListing{}, fmt.Errorf("%s opens on %q: %w", name, entries[0], errPageName)
		}
		listing.named = append(listing.named, named...)
		listing.entries = append(listing.entries, entries...)
		for _, entry := range entries {
			listing.described = append(listing.described, entrySubjects(strings.TrimLeft(entry, " \t"))...)
		}
	}
	return listing, nil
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
