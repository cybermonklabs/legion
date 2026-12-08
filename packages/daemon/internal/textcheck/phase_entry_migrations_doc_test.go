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

	"github.com/sjawhar/envoy/doctext"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The way back of store migration 20261111225552_phase_entry in docs/kubernetes.md drops six
// columns and deletes that migration's own version row, and the lines after its block name each
// migration recorded above it and say what the block does to it: it holds over the migration, or
// the migration is reversed first. An operator rolls a store back by that list. A migration the
// list leaves out is one nobody told them about, and a name it carries that no migration has
// sends them looking for a way back that does not exist. Every change that adds a migration of the
// daemon puts one more above the phase entry, so these tests hold the list to the embedded
// migrations in both directions. The sentence that opens the list carries no count and no
// contract number: every change that adds a migration would have to edit the one, and every
// change of the daemon API contract the other, and the list it opens is held to the migrations
// of the tree it ships in, which is all the sentence says.
//
// The migrations are read through migrations.All, the set the daemon's binary embeds and its
// Migrate applies, rather than through a copy. That package is the migrations themselves and the
// rule of their names, so importing it puts in this job's filter the files whose change these
// tests must see, and nothing else of the daemon.
//
// The list is what a reader sees of it (doctext.VisibleMarkdown): a name inside an HTML comment counts
// for nothing, since the rendered guide does not show it, and a list whose opening sentence or
// ending line a comment hides is no list a reader finds. A migration the list describes is one an
// entry says what the block does to: one the entry opens on, alone or joined by "and" to the
// others it speaks for (entrySubjects). A name anywhere else in an entry, a later clause or a
// parenthesis or another's reference, is a mention in passing, which tells the operator nothing
// of what the block does to that migration, so it describes nothing; the list's every name is
// still held to the embedded set.
//
// The list stands in two places, so that two changes that each add a migration change no line in
// common. The guide's list ends on a fixed line that names its last guide entry
// (phaseEntryListRest), and each migration recorded after that one has its entry in a rollback
// file of its own, docs/rollbacks/<migration>.md, whose first line opens on its name
// (readRollbackFile); sorted by name, those files are the rest of the list. The tests read the two
// places as one list (readMigrationList): each migration above the phase entry is described once,
// in the guide's list if it is at or below the fixed line's migration and in its own file if it is
// after it, and every name the list carries in either place, the guide's list and each file's
// entry, is held to the embedded set. A name in a rollback section counts for nothing, in a file as
// in the guide, and so does a name only an HTML comment holds.
const (
	// phaseEntryMigration is the migration whose way back the list follows, by the name the guide
	// (wayBackGuide, way_back_doc_test.go) writes. The list's subject is every embedded migration
	// with a higher version.
	phaseEntryMigration = "20261111225552_phase_entry"
	// phaseEntryListEnd opens the line after the list, the one that names the identifier of the
	// phase entry's block.
	phaseEntryListEnd = "The `20261111225552` is the identifier of "
	// phaseEntryListOpening is the sentence that opens the list, the whole of its line.
	phaseEntryListOpening = "The migrations recorded above this one are these."
	// migrationName is a migration's name as the guide writes it, the file's name without
	// `.up.sql`: the one rule each pattern below finds a name by.
	migrationName = `\d{14}_\w+`
	// phaseEntryListRestOpening and phaseEntryListRestEnd are the guide list's fixed line, the
	// whole of its line, before and after the migration it names (phaseEntryListRest).
	phaseEntryListRestOpening = "Each migration recorded after "
	phaseEntryListRestEnd     = " has its entry in a file of its own, " +
		"[`docs/rollbacks/<migration>.md`](rollbacks/README.md), and those files, in name order, are the rest of this list."
)

var (
	// migrationNameInGuide finds a migration's name anywhere in a text.
	migrationNameInGuide = regexp.MustCompile(`\b` + migrationName)
	// entrySubject is one migration an entry opens on, its group holding the name: the first opens
	// the entry and each after it follows " and ", each perhaps followed by the ", of <reference>,"
	// of the change it came with, which holds no subject of its own.
	entrySubject = regexp.MustCompile(`(?:^| and )(` + migrationName + `)(?:, of \S+,)?`)
	// phaseEntryListRest is the guide list's fixed line, its last: it names the list's last guide
	// entry (group 1), and says that each migration recorded after that one has its entry in a
	// rollback file of its own, and that those files are the rest of the list. It opens on no
	// migration name, so it describes none.
	phaseEntryListRest = regexp.MustCompile(`^` + regexp.QuoteMeta(phaseEntryListRestOpening) + `(` + migrationName + `)` +
		regexp.QuoteMeta(phaseEntryListRestEnd) + `$`)
	// rollbackFileName is a rollback file's page name: rollbackDir/<migration>.md, named for the
	// migration (group 1), by its name as the guide writes it.
	rollbackFileName = regexp.MustCompile(`^` + regexp.QuoteMeta(rollbackDir) + `/(` + migrationName + `)\.md$`)
)

// Every migration the daemon embeds above the phase entry is described once in the list after the
// phase entry's way back, in its place: the guide's list for one at or below the migration its
// fixed line names, and its own rollback file for one after it (forwardCheck). An operator who
// rolls back by the list is told nothing of a migration it leaves out, or names only in passing:
// neither that the block holds over it nor that it must be reversed first.
func TestTheGuideNamesEveryMigrationAboveThePhaseEntry(t *testing.T) {
	above, _ := embeddedMigrationsAboveThePhaseEntry(t)
	for _, fault := range phaseEntryList(t, shippedPages(t)).forwardCheck(above) {
		t.Error(fault)
	}
}

// The list, in the guide and in the rollback files, names no migration but the ones the daemon
// embeds above the phase entry (reverseCheck). A name that no migration has, or one at or below
// the phase entry, tells the operator of a migration the block has nothing to do with, or
// misspells one it has.
func TestTheGuidesListAboveThePhaseEntryNamesOnlyThoseMigrations(t *testing.T) {
	above, all := embeddedMigrationsAboveThePhaseEntry(t)
	for _, fault := range phaseEntryList(t, shippedPages(t)).reverseCheck(above, all) {
		t.Error(fault)
	}
}

// A migration the list names only inside an HTML comment is one the operator never reads: the
// rendered guide shows nothing of it. So the list counts no name a comment holds, whether the
// comment fills a line, follows an entry or spans lines, and still counts every name of an entry
// the reader sees. A comment that hides the sentence opening the list, opened before it or around
// it alone, or one never closed, which hides the line that ends the list, leaves no list a reader
// sees, so the list is refused as hidden rather than read. A comment closed before the sentence,
// and a "<!--" inside a fenced block, hide nothing of it. Each case is a list as the guide writes
// one (phaseEntryListText), after the text before it.
func TestTheListCountsNoMigrationNamedOnlyInAnHTMLComment(t *testing.T) {
	for _, list := range []struct {
		shape, before, entries string
		want                   []string
		err                    error
	}{
		{"a comment on a line of its own", "",
			"20990101000001_seen adds a column.\n<!-- 20990101000002_hidden adds a table. -->",
			[]string{"20990101000001_seen"}, nil},
		{"a comment after an entry", "",
			"20990101000001_seen adds a column. <!-- 20990101000002_hidden adds a table. -->",
			[]string{"20990101000001_seen"}, nil},
		{"a comment across lines", "",
			"20990101000001_seen adds a column.\n<!--\n20990101000002_hidden adds a table.\n-->",
			[]string{"20990101000001_seen"}, nil},
		{"a comment never closed", "",
			"20990101000001_seen adds a column.\n<!-- 20990101000002_hidden adds a table.",
			nil, errHidden},
		{"one visible entry for two migrations", "",
			"20990101000001_seen and 20990101000003_seen_with_it touch none of the six.",
			[]string{"20990101000001_seen", "20990101000003_seen_with_it"}, nil},
		{"a comment opened before the opening sentence and closed inside the list", "<!--\n",
			"20990101000002_hidden adds a table.\n-->\n20990101000001_seen adds a column.",
			nil, errHidden},
		{"the whole list inside a comment", "<!--\n",
			"20990101000001_seen adds a column.\n-->",
			nil, errHidden},
		{"the opening sentence alone inside a comment", "<!--\n",
			"-->\n20990101000001_seen adds a column.",
			nil, errHidden},
		{"a comment closed before the opening sentence", "<!--\n20990101000002_hidden adds a table.\n-->\n",
			"20990101000001_seen adds a column.",
			[]string{"20990101000001_seen"}, nil},
		{"a comment opened inside a fenced block before the list", "```\n<!--\n```\n",
			"20990101000001_seen adds a column.",
			[]string{"20990101000001_seen"}, nil},
	} {
		listing, err := readPhaseEntryList(list.shape, phaseEntryListText(list.before, list.entries))
		if !errors.Is(err, list.err) {
			t.Errorf("%s: reading the list answers the error %v, want %v: %q", list.shape, err, list.err,
				list.before+list.entries)
			continue
		}
		if !slices.Equal(listing.described, list.want) || !slices.Equal(listing.named, list.want) {
			t.Errorf("%s: the list describes %v and names %v, want %v for both: %q", list.shape,
				listing.described, listing.named, list.want, list.entries)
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
		listing, err := readPhaseEntryList(list.shape, phaseEntryListText("", list.entry))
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

// The list stands in two places, and its checks read them as one (readMigrationList). A migration
// recorded after the one the guide list's fixed line names is described by its own rollback file,
// whose first line opens on it, and by nothing else. A guide entry of it, beside its file or not,
// and no file of it are refused; so are a file named for no migration the daemon embeds or for one
// at or below the fixed line's, a file whose first line opens on another name or only inside an
// HTML comment, a page beside the guide named for no migration, a name in a file's entry, its
// first paragraph, that no migration has, and a guide list without its fixed line, with it twice
// or with it only inside a comment. A file's entry may run on past its first line; a name only an
// HTML comment holds counts for nothing in a file, as in the guide; and a name in the rollback
// section after the entry counts for nothing, as a name in a section of the guide does, so the
// section may name the phase entry or a migration below the fixed line's. Each case is the
// guide's list (phaseEntryListText) and the rollback files beside it, as pages, and runs the guide
// tests' two checks over the list they make.
func TestTheListIsTheGuidesListAndTheRollbackFilesAsOne(t *testing.T) {
	const (
		listed      = "20990101000001_listed"
		filed       = "20990101000002_filed"
		gone        = "20990101000003_gone"
		listedEntry = listed + " adds a column and touches none of the six, so the block holds over it."
		filedEntry  = filed + " adds a table and touches none of the six, so the block holds over it.\n"
		fixed       = phaseEntryListRestOpening + listed + phaseEntryListRestEnd
		strayed     = "names " + gone + ", and the daemon embeds no migration of that name"
	)
	above, filedPage := []string{listed, filed}, rollbackFile(filed)
	guide := phaseEntryListText("", listedEntry+"\n"+fixed)
	for _, tc := range []struct {
		shape   string
		pages   map[string]string
		refusal string
	}{
		{"a migration after the fixed line's described by its file alone",
			map[string]string{wayBackGuide: guide, filedPage: filedEntry}, ""},
		{"a file whose entry runs on past its first line", map[string]string{wayBackGuide: guide,
			filedPage: filedEntry + "Its way back reverses " + listed + " first.\n\n#### Rolling back it\n"}, ""},
		{"a name only an HTML comment holds in a file",
			map[string]string{wayBackGuide: guide, filedPage: filedEntry + "<!-- " + gone + " adds a table. -->\n"}, ""},
		{"a file whose rollback section names the phase entry and a migration below the fixed line's",
			map[string]string{wayBackGuide: guide, filedPage: filedEntry + "\n#### Rolling back it\n\nIts block runs " +
				"after the block of " + phaseEntryMigration + " and puts back the check of 20990101000000_older.\n"}, ""},
		{"a migration after the fixed line's described by a guide entry",
			map[string]string{wayBackGuide: phaseEntryListText("", listedEntry+"\n"+filedEntry+fixed)},
			"write its entry in " + filedPage},
		{"a migration after the fixed line's described by a guide entry beside its file", map[string]string{
			wayBackGuide: phaseEntryListText("", listedEntry+"\n"+filedEntry+fixed), filedPage: filedEntry},
			"write its entry in " + filedPage},
		{"a migration after the fixed line's described by no file", map[string]string{wayBackGuide: guide},
			"no rollback file describes " + filed},
		{"a file named for no migration the daemon embeds", map[string]string{wayBackGuide: guide,
			filedPage: filedEntry, rollbackFile(gone): gone + " adds a table.\n"}, strayed},
		{"a file named for the fixed line's migration", map[string]string{wayBackGuide: guide,
			filedPage: filedEntry, rollbackFile(listed): listedEntry + "\n"}, "whose entry stands in " + wayBackGuide},
		{"a file whose first line opens on another name",
			map[string]string{wayBackGuide: guide, filedPage: listedEntry + "\n"}, "opens on " + listed},
		{"a file whose first line only an HTML comment holds", map[string]string{wayBackGuide: guide,
			filedPage: "<!-- " + strings.TrimSuffix(filedEntry, "\n") + " -->\n"}, "opens on no migration's name"},
		{"a page beside the guide named for no migration", map[string]string{wayBackGuide: guide,
			filedPage: filedEntry, rollbackDir + "/notes.md": "Notes.\n"}, "is no rollback file"},
		{"a name on a later line of a file's entry that no migration has", map[string]string{wayBackGuide: guide,
			filedPage: filedEntry + "Its way back reverses " + gone + " first.\n\n#### Rolling back it\n"}, strayed},
		{"a name on a file's first line that no migration has", map[string]string{wayBackGuide: guide,
			filedPage: filed + " adds a table and reverses " + gone + " first.\n"}, strayed},
		{"the fixed line missing",
			map[string]string{wayBackGuide: phaseEntryListText("", listedEntry), filedPage: filedEntry},
			"fixed line 0 times"},
		{"the fixed line twice", map[string]string{
			wayBackGuide: phaseEntryListText("", listedEntry+"\n"+fixed+"\n"+fixed), filedPage: filedEntry},
			"fixed line 2 times"},
		{"the fixed line only inside an HTML comment", map[string]string{
			wayBackGuide: phaseEntryListText("", listedEntry+"\n<!-- "+fixed+" -->"), filedPage: filedEntry},
			"fixed line 0 times"},
	} {
		var faults []string
		list, err := readMigrationList(tc.pages)
		if err != nil {
			faults = []string{err.Error()}
		} else {
			faults = append(list.forwardCheck(above), list.reverseCheck(above, above)...)
		}
		switch got := strings.Join(faults, "\n"); {
		case tc.refusal == "" && got != "":
			t.Errorf("%s: the list is refused: %s", tc.shape, got)
		case tc.refusal != "" && !strings.Contains(got, tc.refusal):
			t.Errorf("%s: the list answers %q, want a refusal saying %q", tc.shape, got, tc.refusal)
		}
	}
}

// phaseEntryListText is a text that holds a list as the guide writes one: before, then the
// sentence that opens the list, its entries (one or several lines, no newline after the last),
// and the line that ends it.
func phaseEntryListText(before, entries string) string {
	return before + phaseEntryListOpening + "\n" + entries + "\n" + phaseEntryListEnd +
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

// phaseEntryList is the list of the migrations recorded above the phase entry among pages, the
// pages the repository ships (shippedPages), in both its places (readMigrationList). A list it
// cannot read stops the test.
func phaseEntryList(t *testing.T, pages map[string]string) migrationList {
	t.Helper()
	list, err := readMigrationList(pages)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// phaseEntryListing is the list as a reader sees it on one page: the guide's list, or a rollback
// file's entry. page is the page it stands on. described is the migrations its entries describe,
// which the forward check reads (forwardCheck, and undescribed for the guide's list). named is every
// migration name it carries, described or not, which the reverse check reads (reverseCheck, through
// strays). entries is its lines, one entry to a line, which the section check reads
// (rollbackSections) and readMigrationList reads the guide's fixed line from. Neither the forward
// nor the reverse check reads the other's field.
type phaseEntryListing struct {
	page                      string
	described, named, entries []string
}

// undescribed is every migration of above that no entry of the list describes, in above's order,
// read from described alone: what the forward check (forwardCheck) reports of the guide's list.
func (l phaseEntryListing) undescribed(above []string) []string {
	var missing []string
	for _, name := range above {
		if !slices.Contains(l.described, name) {
			missing = append(missing, name)
		}
	}
	return missing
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

// migrationList is the list of the migrations recorded above the phase entry in both its places
// (readMigrationList): the list on each page, the guide's and each rollback file's, by the page's
// name, and after, the migration the guide list's fixed line names, the last whose entry stands in
// the guide. Each guide test reads it only through the method that is its check.
type migrationList struct {
	after string
	pages map[string]phaseEntryListing
}

// pageNames is the name of each page of the list, sorted: the guide's first, since rollbackDir
// sorts after it, and then each rollback file's, in its migration's order.
func (l migrationList) pageNames() []string { return slices.Sorted(maps.Keys(l.pages)) }

// placeOf is the page whose list describes migration: the guide's for one at or below after, and
// its own rollback file (rollbackFile) for one after it. A name opens on its migration's 14-digit
// version, so two names sort as their versions do.
func (l migrationList) placeOf(migration string) string {
	if migration <= l.after {
		return wayBackGuide
	}
	return rollbackFile(migration)
}

// forwardCheck is what TestTheGuideNamesEveryMigrationAboveThePhaseEntry reports, a sentence to a
// fault: each migration of above that its place (placeOf) does not describe, and each description
// of a migration of above on a page that is not its place, or a second one on its place. A name
// outside above is the reverse check's.
func (l migrationList) forwardCheck(above []string) []string {
	var faults, listed []string
	for _, name := range above {
		switch place := l.placeOf(name); {
		case place == wayBackGuide:
			listed = append(listed, name)
		case !slices.Contains(l.pages[place].described, name):
			faults = append(faults, fmt.Sprintf("no rollback file describes %s, which is recorded after %s, the "+
				"migration the fixed line of %s's list names: write its entry in %s, its first line opening on "+
				"its name and saying what it adds or changes and what the phase entry's block does to it",
				name, l.after, wayBackGuide, place))
		}
	}
	if missing := l.pages[wayBackGuide].undescribed(listed); len(missing) > 0 {
		faults = append([]string{fmt.Sprintf("%s's list of the migrations recorded above %s describes no %s: "+
			"give each an entry beside the one it belongs with, opening on its name, alone or joined by \"and\" "+
			"to the others the entry speaks for, saying what it adds or changes and what the phase entry's "+
			"block does to it; a name inside an HTML comment, or in passing elsewhere in an entry, does not "+
			"count", wayBackGuide, phaseEntryMigration, strings.Join(missing, ", "))}, faults...)
	}
	for _, page := range l.pageNames() {
		described := l.pages[page].described
		for i, name := range described {
			switch place := l.placeOf(name); {
			case !slices.Contains(above, name):
			case page == wayBackGuide && place != page:
				faults = append(faults, fmt.Sprintf("%s's list of the migrations recorded above %s describes %s, "+
					"which is recorded after %s, the migration its fixed line names: write its entry in %s, not "+
					"in the guide", page, phaseEntryMigration, name, l.after, place))
			case place != page:
				faults = append(faults, fmt.Sprintf("%s describes %s, whose entry stands in %s: a rollback file "+
					"opens on the entry of its own migration, one recorded after %s, and describes no other",
					page, name, place, l.after))
			case slices.Index(described, name) < i:
				faults = append(faults, fmt.Sprintf("%s describes %s twice: give it one entry", page, name))
			}
		}
	}
	return faults
}

// reverseCheck is what TestTheGuidesListAboveThePhaseEntryNamesOnlyThoseMigrations reports, a
// sentence to a fault: each name a page's list carries that above does not hold (strays), one that
// all, every migration the daemon embeds, holds at or below the phase entry, or one no migration
// has. The fixed line's name is among them, so a fixed line naming no migration above is refused.
func (l migrationList) reverseCheck(above, all []string) []string {
	var faults []string
	for _, page := range l.pageNames() {
		for _, name := range l.pages[page].strays(above) {
			if slices.Contains(all, name) {
				faults = append(faults, fmt.Sprintf("%s's list of the migrations recorded above %s names %s, "+
					"which is not above it", page, phaseEntryMigration, name))
				continue
			}
			faults = append(faults, fmt.Sprintf("%s's list of the migrations recorded above %s names %s, and "+
				"the daemon embeds no migration of that name", page, phaseEntryMigration, name))
		}
	}
	return faults
}

// errHidden is why a check refuses a line it reads the guide by: only an HTML comment holds it.
var errHidden = errors.New("only an HTML comment holds it, and the rendered guide shows none of it")

// readPhaseEntryList reads the list in text, the guide called name, where a reader sees it
// (doctext.VisibleMarkdown): the lines after its opening sentence, up to the line phaseEntryListEnd opens.
// It answers the migrations the list describes, every migration name it carries, and its visible
// lines, one entry to a line. A text with no such sentence or with two, with no such line after
// it, or whose list names no migration is refused: each would otherwise read as a list that names
// nothing, which
// TestTheGuidesListAboveThePhaseEntryNamesOnlyThoseMigrations passes. A sentence or line that only
// an HTML comment holds is refused as hidden (errHidden), a comment opened before the sentence
// among them: that comment hides the sentence and whatever of the list it runs over.
func readPhaseEntryList(name, text string) (phaseEntryListing, error) {
	written, lines := strings.Split(text, "\n"), strings.Split(doctext.VisibleMarkdown(text), "\n")
	start := -1
	for i, line := range lines {
		if line != phaseEntryListOpening {
			continue
		}
		if start >= 0 {
			return phaseEntryListing{}, fmt.Errorf("%s opens the list of the migrations above %s twice, at "+
				"lines %d and %d", name, phaseEntryMigration, start+1, i+1)
		}
		start = i
	}
	if start < 0 && slices.Contains(written, phaseEntryListOpening) {
		return phaseEntryListing{}, fmt.Errorf("%s's line %q, which opens the list of the migrations "+
			"recorded above %s: %w", name, phaseEntryListOpening, phaseEntryMigration, errHidden)
	}
	if start < 0 {
		return phaseEntryListing{}, fmt.Errorf("%s carries no line %q: that sentence, which carries no "+
			"count and no contract number, opens the list of the migrations recorded above %s after that "+
			"migration's way back", name, phaseEntryListOpening, phaseEntryMigration)
	}
	isEnd := func(line string) bool { return strings.HasPrefix(line, phaseEntryListEnd) }
	end := slices.IndexFunc(lines[start+1:], isEnd)
	if end < 0 && slices.ContainsFunc(written[start+1:], isEnd) {
		return phaseEntryListing{}, fmt.Errorf("%s's line opening %q after line %d, which ends the list of "+
			"the migrations above %s: %w", name, phaseEntryListEnd, start+1, phaseEntryMigration, errHidden)
	}
	if end < 0 {
		return phaseEntryListing{}, fmt.Errorf("%s carries no line opening %q after line %d, which ends the "+
			"list of the migrations above %s", name, phaseEntryListEnd, start+1, phaseEntryMigration)
	}
	listing := phaseEntryListing{page: name}
	visible := strings.Join(lines[start+1:start+1+end], "\n")
	listing.named = migrationNameInGuide.FindAllString(visible, -1)
	if len(listing.named) == 0 {
		return phaseEntryListing{}, fmt.Errorf("%s's list after line %d names no migration", name, start+1)
	}
	listing.entries = strings.Split(visible, "\n")
	for _, entry := range listing.entries {
		listing.described = append(listing.described, entrySubjects(strings.TrimLeft(entry, " \t"))...)
	}
	return listing, nil
}

// readMigrationList reads the list of the migrations recorded above the phase entry in both its
// places among pages, a map of page name to text: the guide's list, in the page wayBackGuide
// (readPhaseEntryList), and each other page as a rollback file (readRollbackFile). The guide's
// list carries its fixed line (phaseEntryListRest) once, as a reader sees it, and the migration
// that line names is the list's after. A guide whose list it cannot read, a list without the fixed
// line or with it twice, and a rollback file it cannot read are refused: each would otherwise read
// as a list whose migrations stand nowhere a check looks, or in two places.
func readMigrationList(pages map[string]string) (migrationList, error) {
	guide, err := readPhaseEntryList(wayBackGuide, pages[wayBackGuide])
	if err != nil {
		return migrationList{}, err
	}
	var after []string
	for _, entry := range guide.entries {
		if fixed := phaseEntryListRest.FindStringSubmatch(entry); fixed != nil {
			after = append(after, fixed[1])
		}
	}
	if len(after) != 1 {
		return migrationList{}, fmt.Errorf("%s's list of the migrations recorded above %s carries its fixed line "+
			"%d times, where a reader sees it once, ending the list and naming its last guide entry: %q",
			wayBackGuide, phaseEntryMigration, len(after), phaseEntryListRestOpening+"<migration>"+phaseEntryListRestEnd)
	}
	list := migrationList{after: after[0], pages: map[string]phaseEntryListing{wayBackGuide: guide}}
	for _, name := range slices.Sorted(maps.Keys(pages)) {
		if name == wayBackGuide {
			continue
		}
		if list.pages[name], err = readRollbackFile(name, pages[name]); err != nil {
			return migrationList{}, err
		}
	}
	return list, nil
}

// readRollbackFile reads text, the rollback file called name, where a reader sees it
// (doctext.VisibleMarkdown). It opens with the entry of the migration it is named for (rollbackFileName),
// from its first line to its first blank line, and its first line opens on that migration's name,
// as an entry of the guide's list does. It answers the migrations that first line describes
// (entrySubjects), every migration name the entry carries, described or not, and the entry's
// lines, which name its release's rollback section. The rollback section after the entry is no
// part of the list, as the guide's sections are not, so a name there counts for nothing. A page
// whose name is no rollback file's, and a file whose first line opens on another name or on none,
// a first line only an HTML comment holds among them, are refused.
func readRollbackFile(name, text string) (phaseEntryListing, error) {
	file := rollbackFileName.FindStringSubmatch(name)
	if file == nil {
		return phaseEntryListing{}, fmt.Errorf("%s is no rollback file: a page beside the guide is %s/<migration>.md, "+
			"named for the migration recorded above %s whose entry it opens with", name, rollbackDir, phaseEntryMigration)
	}
	visible := doctext.VisibleMarkdown(text)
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
