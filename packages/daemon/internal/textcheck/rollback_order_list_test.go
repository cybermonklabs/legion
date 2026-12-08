package textcheck

//ci:reads docs/rollbacks/README.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads the canonical rollback order for TestRollbackOrderList
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads the targets of rollback-order links for TestRollbackOrderList
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads the targets of rollback-order links for TestRollbackOrderList

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const (
	// migrationsDir is the directory of the embedded migrations, by its path from the repository root.
	migrationsDir = "packages/daemon/internal/store/migrations"
	// notWayBackMark opens the line of an entry whose way back migrations.WayBack does not return.
	notWayBackMark = "Not returned by `migrations.WayBack`"
	// orderMark opens the line of an entry or a group that stands above an entry of higher version.
	orderMark = "Out of version order: "
)

// rollbackOrderEntry is one migration of the list: a numbered item of its own, or a member of a
// group. NotWayBack is whether it carries notWayBackMark.
type rollbackOrderEntry struct {
	Name, Link string
	Line       int
	NotWayBack bool
}

// rollbackOrderUnit is one numbered item of the list: one entry, or a group whose entries stand in
// the order of its block. Group is the link of a group's block, empty for an entry, and Reason the
// text of its orderMark line, empty where it has none.
type rollbackOrderUnit struct {
	Group, Reason string
	Line          int
	Entries       []rollbackOrderEntry
}

var (
	numberedRollbackItem = regexp.MustCompile(`^[0-9]+[.)][ \t]+(.*)$`)
	rollbackOrderLink    = regexp.MustCompile("^\\[`([^`]+)`\\]\\(([^()[:space:]]+)\\)$")
	rollbackOrderGroup   = regexp.MustCompile(`^Group: \[[^\]]+\]\(([^()[:space:]]+)\)$`)
	// wayBackDeclaration is the line directly above a fenced block that names the migrations whose
	// way back the block holds, in the order the block runs them.
	wayBackDeclaration = regexp.MustCompile("^Way back of (`[^`]+`(?:(?:, | and )`[^`]+`)*):$")
	backquoted         = regexp.MustCompile("`([^`]+)`")
	sqlStatementLine   = regexp.MustCompile(`(?i)^(alter|begin|commit|create|delete|drop|insert|select|truncate|update|with)\b`)
)

// Membership comes from the embedded reader, not a second expected list. An entry whose way back
// the reader does not return links a block whose declaration line names it, or a header that
// deletes its own version row. Ordering exceptions must be visible and necessary at their places.
func TestRollbackOrderList(t *testing.T) {
	units, err := readRollbackOrderList(shippedText(t, rollbackReadme))
	if err != nil {
		t.Fatal(err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]migrations.Migration, len(all))
	withWayBack := make(map[string]bool, len(all))
	for _, migration := range all {
		name := strings.TrimSuffix(migration.Name, ".up.sql")
		byName[name] = migration
		_, err := migrations.WayBack(migration.Version)
		withWayBack[name] = err == nil
	}

	pages := shippedPages(t)
	sections := make(map[string]string)
	for _, section := range phaseEntryList(t, pages).rollbackSections() {
		if withWayBack[section.entry] {
			sections[section.entry] = section.heading
		}
	}
	linked := newRollbackOrderPages(pages)

	seen := make(map[string]bool)
	versions := make([]int, len(units))
	for i, unit := range units {
		for _, entry := range unit.Entries {
			where := fmt.Sprintf("%s:%d: %s", rollbackReadme, entry.Line, entry.Name)
			if seen[entry.Name] {
				t.Errorf("%s: duplicate rollback-order entry", where)
			}
			seen[entry.Name] = true
			migration, exists := byName[entry.Name]
			if !exists {
				t.Errorf("%s: no embedded migration has this name", where)
				continue
			}
			versions[i] = max(versions[i], migration.Version)
			switch {
			case withWayBack[entry.Name] && entry.NotWayBack:
				t.Errorf("%s: carries %q, but migrations.WayBack(%d) returns its way back", where, notWayBackMark, migration.Version)
			case !withWayBack[entry.Name] && !entry.NotWayBack:
				t.Errorf("%s: migrations.WayBack(%d) refuses this migration, so its entry needs %q", where, migration.Version, notWayBackMark)
			}
			if err := rollbackOrderEntryLink(linked, sections, entry, migration, unit.Group != ""); err != nil {
				t.Errorf("%s: %v", where, err)
			}
		}
		if unit.Group != "" {
			if err := rollbackOrderGroupBlock(linked, unit); err != nil {
				t.Errorf("%s:%d: %v", rollbackReadme, unit.Line, err)
			}
		}
	}
	for _, migration := range all {
		name := strings.TrimSuffix(migration.Name, ".up.sql")
		if withWayBack[name] && !seen[name] {
			t.Errorf("%s#rollback-order: missing required migration %s; add its name and rollback-page link", rollbackReadme, name)
		}
	}

	// A group counts as one entry with the version of its highest member.
	var higher int
	var higherName string
	for i := len(units) - 1; i >= 0; i-- {
		unit := units[i]
		if versions[i] == 0 {
			continue // an unknown name, refused above
		}
		name := unit.Entries[0].Name
		if unit.Group != "" {
			name = "the group of " + name
		}
		marked := unit.Reason != ""
		outOfOrder := versions[i] < higher
		if outOfOrder && !marked {
			t.Errorf("%s:%d: %s stands above %s, of higher version %d, without an %q line", rollbackReadme, unit.Line, name, higherName, higher, strings.TrimSpace(orderMark))
		}
		if marked && !outOfOrder {
			t.Errorf("%s:%d: %s has an %q line but stands above no entry of higher version", rollbackReadme, unit.Line, name, strings.TrimSpace(orderMark))
		}
		if versions[i] > higher {
			higher, higherName = versions[i], name
		}
	}
}

// rollbackOrderEntryLink is nil where entry's link leads to its own migration's way back. An entry
// that carries notWayBackMark links a section or a page that holds a fenced SQL block under a
// declaration naming it, or its migration file where the header deletes its own version row. A
// member of a group that migrations.WayBack returns links its migration file, the way back a
// rollback that crosses only some members runs. Each other entry links its rollback section where
// the migration list names one, else its page, else the guide or its migration file. A link to the
// guide names the anchor of a heading outside a fenced block: a link with no anchor, or with an
// empty one after its "#", reaches no section of the guide.
func rollbackOrderEntryLink(pages *rollbackOrderPages, sections map[string]string, entry rollbackOrderEntry, migration migrations.Migration, member bool) error {
	path, anchor, hasAnchor := strings.Cut(entry.Link, "#")
	page := linkedPage(rollbackReadme, path)
	if page == migrationsDir+"/"+migration.Name {
		_, hasRollbackPage := pages.text[rollbackFile(entry.Name)]
		switch {
		case hasAnchor:
			return fmt.Errorf("link %q: a migration file has no anchor", entry.Link)
		case entry.NotWayBack && !headerDeletesItsVersion(migration):
			return fmt.Errorf("link %q: its header holds no `delete from schema_version where version = %d;`", entry.Link, migration.Version)
		case !entry.NotWayBack && !member && (hasRollbackPage || sections[entry.Name] != ""):
			return fmt.Errorf("link %q: link its rollback section or page, not its migration file", entry.Link)
		}
		return nil
	}
	if member && !entry.NotWayBack {
		return fmt.Errorf("link %q must name %s, the header way back of this member", entry.Link, migrationsDir+"/"+migration.Name)
	}
	if _, exists := pages.text[page]; !exists {
		return fmt.Errorf("link %q names %s, which is no page of %s or %s and not its migration file", entry.Link, page, wayBackGuide, rollbackDir)
	}
	if page == wayBackGuide && anchor == "" {
		return fmt.Errorf("link %q needs the anchor of a section of %s", entry.Link, wayBackGuide)
	}
	reach := pages.reach(page, anchor)
	if !reach.found {
		return fmt.Errorf("link %q names no visible heading on %s", entry.Link, page)
	}
	if !namesMigration(reach.text, migration) {
		return fmt.Errorf("link %q: the text it reaches on %s does not name %s", entry.Link, page, entry.Name)
	}
	if entry.NotWayBack {
		if !slices.ContainsFunc(reach.blocks, func(names []string) bool { return slices.Contains(names, entry.Name) }) {
			return fmt.Errorf("link %q: the text it reaches on %s holds no fenced SQL block directly under a `Way back of` line naming %s", entry.Link, page, entry.Name)
		}
		return nil
	}
	if member {
		return nil
	}
	if heading, exists := sections[entry.Name]; exists {
		wantPage, err := sectionPage(pages.text, heading)
		if err != nil {
			return err
		}
		if page != wantPage || !hasAnchor || anchor != sectionAnchor(heading) {
			return fmt.Errorf("link %q must name the anchor of %q on %s", entry.Link, heading, wantPage)
		}
		return nil
	}
	if _, hasRollbackPage := pages.text[rollbackFile(entry.Name)]; hasRollbackPage && page != rollbackFile(entry.Name) {
		return fmt.Errorf("link %q must name rollback page %s", entry.Link, rollbackFile(entry.Name))
	}
	return nil
}

// rollbackOrderGroupBlock is nil where the section or page a group links holds a fenced SQL block
// directly under a declaration that names the group's members, all of them and in their order. A
// link to the guide names the anchor of a section, as an entry's link does.
func rollbackOrderGroupBlock(pages *rollbackOrderPages, unit rollbackOrderUnit) error {
	path, anchor, _ := strings.Cut(unit.Group, "#")
	page := linkedPage(rollbackReadme, path)
	if _, exists := pages.text[page]; !exists {
		return fmt.Errorf("group link %q names %s, which is no page of %s or %s", unit.Group, page, wayBackGuide, rollbackDir)
	}
	if page == wayBackGuide && anchor == "" {
		return fmt.Errorf("group link %q needs the anchor of a section of %s", unit.Group, wayBackGuide)
	}
	reach := pages.reach(page, anchor)
	if !reach.found {
		return fmt.Errorf("group link %q names no visible heading on %s", unit.Group, page)
	}
	var members []string
	for _, entry := range unit.Entries {
		members = append(members, entry.Name)
	}
	if !slices.ContainsFunc(reach.blocks, func(names []string) bool { return slices.Equal(names, members) }) {
		return fmt.Errorf("group link %q: the text it reaches on %s holds no fenced SQL block directly under a `Way back of` line naming %s, in that order",
			unit.Group, page, strings.Join(members, ", "))
	}
	return nil
}

// rollbackOrderPages is the pages that rollback-order links name, by their paths from the
// repository root (shippedPages). A check run reads each page as a reader sees it (readShownPage),
// and the text that each page and anchor reach (reach), once, however many links name them.
type rollbackOrderPages struct {
	text  map[string]string
	shown map[string]shownPage
	// reaches is keyed by the page and the anchor as a link joins them: page#anchor.
	reaches map[string]rollbackOrderReach
}

// newRollbackOrderPages holds text, each page's text by its path, with nothing of it read yet.
func newRollbackOrderPages(text map[string]string) *rollbackOrderPages {
	return &rollbackOrderPages{text: text, shown: make(map[string]shownPage), reaches: make(map[string]rollbackOrderReach)}
}

// rollbackOrderReach is the text that a link reaches, as a reader sees it: the section that its
// anchor's heading opens, from that heading to the next heading of its level or above, or the
// whole page where the link names no anchor. found is false where no heading outside a fenced
// block has that anchor. text is its lines joined, which namesMigration reads, and blocks its
// declared blocks (declaredBlocks).
type rollbackOrderReach struct {
	found  bool
	text   string
	blocks [][]string
}

// reach is the text that a link to page, one of the pages, and to anchor reaches.
func (p *rollbackOrderPages) reach(page, anchor string) rollbackOrderReach {
	key := page + "#" + anchor
	if reach, read := p.reaches[key]; read {
		return reach
	}
	shown, read := p.shown[page]
	if !read {
		shown = readShownPage(p.text[page])
		p.shown[page] = shown
	}
	lines, found := shown.lines, true
	if anchor != "" {
		at := slices.IndexFunc(shown.headings, func(heading shownHeading) bool { return sectionAnchor(heading.words) == anchor })
		if found = at >= 0; found {
			lines = shown.section(at)
		}
	}
	reach := rollbackOrderReach{found: found}
	if found {
		reach.text, reach.blocks = strings.Join(lines, "\n"), declaredBlocks(lines)
	}
	p.reaches[key] = reach
	return reach
}

// shownPage is a Markdown page as a reader sees it: its lines (shownLines), and each heading among
// them that stands outside a fenced block (codeFence), in page order.
type shownPage struct {
	lines    []string
	headings []shownHeading
}

// shownHeading is a heading of a shownPage: the index of its line, its level and its words.
type shownHeading struct {
	line, level int
	words       string
}

// readShownPage reads text, a Markdown page, as a reader sees it.
func readShownPage(text string) shownPage {
	page := shownPage{lines: shownLines(text)}
	var fence codeFence
	for i, line := range page.lines {
		if fence.read(line) != outsideFence {
			continue
		}
		if heading := markdownHeading.FindStringSubmatch(line); heading != nil {
			page.headings = append(page.headings, shownHeading{line: i, level: len(heading[1]), words: heading[2]})
		}
	}
	return page
}

// section is the lines of the section that heading at of the page opens: from that heading to the
// next heading of its level or above, or to the end of the page.
func (p shownPage) section(at int) []string {
	heading, end := p.headings[at], len(p.lines)
	for _, next := range p.headings[at+1:] {
		if next.level <= heading.level {
			end = next.line
			break
		}
	}
	return p.lines[heading.line:end]
}

// shownLines is text's lines as the rendered page shows them, each at its own number. It is
// visibleMarkdown's reading, read a second time with the lines of each fenced block (codeFence)
// blanked. visibleMarkdown takes only a line that opens "```" for a fence line. So after a block
// of tildes, or of a longer run of backticks, that holds such a line, it reads the lines that
// follow as a block, and shows a comment among them. The second reading holds no fence line, so
// it hides that comment. The lines of each block stay as the first reading shows them.
func shownLines(text string) []string {
	lines := strings.Split(visibleMarkdown(text), "\n")
	outside := make([]string, len(lines))
	var fence codeFence
	for i, line := range lines {
		if fence.read(line) == outsideFence {
			outside[i] = line
		}
	}
	for i, line := range strings.Split(visibleMarkdown(strings.Join(outside, "\n")), "\n") {
		if line != outside[i] {
			lines[i] = line
		}
	}
	return lines
}

// fenceLine is what a line of a Markdown text is to the text's fenced blocks (codeFence).
type fenceLine int

const (
	outsideFence fenceLine = iota // a line of no fenced block
	openingFence                  // the fence line that opens a block
	insideFence                   // a line between a block's fence lines
	closingFence                  // the fence line that closes a block
)

// codeFence reads the fenced blocks of a Markdown text one line at a time. A fence line is a run
// of three or more backticks, or of three or more tildes, after any indent. A fence line opens a
// block, whatever follows its run. The block closes at the next line that holds only a run of the
// same character, at least as long, or at the end of the text. A shorter run, a run of the other
// character, and a run with text after it are lines of the block. CommonMark allows an indent of
// at most three spaces outside a list item, and a run of backticks that a backtick follows on its
// line opens no block there. This reader allows any indent, so it reads a block inside a list
// item. It takes every run for a fence line, so no line that opens "```" stands outside a block
// (shownLines).
type codeFence struct {
	opening string // the run of the open block's opening fence line, empty where no block is open
}

// read reads the text's next line.
func (f *codeFence) read(line string) fenceLine {
	trimmed := strings.TrimSpace(line)
	if f.opening != "" {
		if strings.HasPrefix(trimmed, f.opening) && strings.TrimLeft(trimmed, f.opening[:1]) == "" {
			f.opening = ""
			return closingFence
		}
		return insideFence
	}
	for _, char := range []string{"`", "~"} {
		if run := len(trimmed) - len(strings.TrimLeft(trimmed, char)); run >= 3 {
			f.opening = trimmed[:run]
			return openingFence
		}
	}
	return outsideFence
}

// declaredBlocks is, for each fenced block of lines (codeFence) that holds an SQL statement and
// stands directly under a wayBackDeclaration, the migrations that line names, in its order. A block
// that lines never close runs to their end.
func declaredBlocks(lines []string) [][]string {
	var declared [][]string
	var names []string
	var fence codeFence
	statement := false
	for i, line := range lines {
		switch fence.read(line) {
		case openingFence:
			names, statement = nil, false
			if i > 0 {
				if declaration := wayBackDeclaration.FindStringSubmatch(strings.TrimSpace(lines[i-1])); declaration != nil {
					for _, name := range backquoted.FindAllStringSubmatch(declaration[1], -1) {
						names = append(names, name[1])
					}
				}
			}
		case insideFence:
			statement = statement || sqlStatementLine.MatchString(strings.TrimSpace(line))
		case closingFence:
			if names != nil && statement {
				declared = append(declared, names)
			}
		}
	}
	if fence.opening != "" && names != nil && statement {
		declared = append(declared, names)
	}
	return declared
}

// namesMigration is whether text names migration: its name, or its version as a number of its own.
func namesMigration(text string, migration migrations.Migration) bool {
	name := strings.TrimSuffix(migration.Name, ".up.sql")
	prefix, _, _ := strings.Cut(name, "_")
	version := regexp.MustCompile(`\b(` + regexp.QuoteMeta(prefix) + `|` + strconv.Itoa(migration.Version) + `)\b`)
	return strings.Contains(text, name) || version.MatchString(text)
}

// headerDeletesItsVersion is whether the header of migration holds the delete of its own version
// row, which a way back of the header runs.
func headerDeletesItsVersion(migration migrations.Migration) bool {
	statement := "delete from schema_version where version = " + strconv.Itoa(migration.Version) + ";"
	for _, line := range strings.Split(migration.SQL, "\n") {
		comment, isComment := strings.CutPrefix(line, "--")
		if !isComment {
			break
		}
		if strings.Contains(comment, statement) {
			return true
		}
	}
	return false
}

// Only numbered items in the visible section are units. Commented examples, fenced examples of
// either fence character and other sections cannot fill a missing migration's place, and a heading
// inside a fenced block ends no section. An indented line belongs to the item above it, and to a
// group's member where it is indented past that member's bullet.
func readRollbackOrderList(text string) ([]rollbackOrderUnit, error) {
	const heading = "Rollback order"
	if err := sectionHeadingIn(text, heading); err != nil {
		return nil, fmt.Errorf("%s: %w", rollbackReadme, err)
	}
	page := readShownPage(text)
	at := slices.IndexFunc(page.headings, func(shown shownHeading) bool { return shown.words == heading })
	if at < 0 {
		return nil, fmt.Errorf("%s: %q: the rendered page shows no heading of it outside a fenced block", rollbackReadme, heading)
	}
	start, lines := page.headings[at].line, page.section(at)
	var units []rollbackOrderUnit
	current, bullet := -1, -1
	var fence codeFence
	for i := 1; i < len(lines); i++ {
		line, number := lines[i], start+i+1
		if fence.read(line) != outsideFence {
			current = -1
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if markdownHeading.MatchString(line) {
			current = -1
			continue
		}
		malformed := func(why string) error {
			return fmt.Errorf("%s:%d: %s: %q", rollbackReadme, number, why, line)
		}
		if indent := len(line) - len(strings.TrimLeft(line, " \t")); indent == 0 {
			current, bullet = -1, -1
			item := numberedRollbackItem.FindStringSubmatch(line)
			if item == nil {
				continue
			}
			unit := rollbackOrderUnit{Line: number}
			if group := rollbackOrderGroup.FindStringSubmatch(item[1]); group != nil {
				unit.Group = group[1]
			} else if entry, err := readRollbackOrderEntry(item[1], number); err != nil {
				return nil, malformed(err.Error())
			} else {
				unit.Entries = []rollbackOrderEntry{entry}
			}
			units, current = append(units, unit), len(units)
			continue
		} else if current < 0 {
			continue
		} else if rest, isBullet := strings.CutPrefix(trimmed, "- "); isBullet {
			if units[current].Group == "" {
				return nil, malformed("a bullet stands under an entry; only a group has members")
			}
			entry, err := readRollbackOrderEntry(rest, number)
			if err != nil {
				return nil, malformed(err.Error())
			}
			units[current].Entries, bullet = append(units[current].Entries, entry), indent
			continue
		} else if unit := &units[current]; unit.Group != "" && bullet >= 0 && indent > bullet {
			if strings.HasPrefix(trimmed, orderMark) {
				return nil, malformed("a member carries an order mark; the group's line carries it")
			}
			if strings.HasPrefix(trimmed, notWayBackMark) {
				unit.Entries[len(unit.Entries)-1].NotWayBack = true
			}
		} else if strings.HasPrefix(trimmed, orderMark) {
			if unit.Reason != "" || strings.TrimSpace(strings.TrimPrefix(trimmed, orderMark)) == "" {
				return nil, malformed("an item carries one order mark, with its reason")
			}
			unit.Reason = strings.TrimPrefix(trimmed, orderMark)
		} else if strings.HasPrefix(trimmed, notWayBackMark) {
			if unit.Group != "" {
				return nil, malformed("a group carries no mark of migrations.WayBack; each member carries its own")
			}
			unit.Entries[0].NotWayBack = true
		}
	}
	for _, unit := range units {
		if unit.Group != "" && len(unit.Entries) < 2 {
			return nil, fmt.Errorf("%s:%d: a group holds %d members, and a group holds two or more", rollbackReadme, unit.Line, len(unit.Entries))
		}
	}
	return units, nil
}

// readRollbackOrderEntry reads the link that opens an entry or a member: the migration's name in
// backquotes, linked to its way back.
func readRollbackOrderEntry(text string, line int) (rollbackOrderEntry, error) {
	link := rollbackOrderLink.FindStringSubmatch(text)
	if link == nil {
		return rollbackOrderEntry{}, fmt.Errorf("malformed rollback-order entry")
	}
	version, _, ok := strings.Cut(link[1], "_")
	if _, err := strconv.Atoi(version); !ok || err != nil {
		return rollbackOrderEntry{}, fmt.Errorf("invalid migration name %q", link[1])
	}
	return rollbackOrderEntry{Name: link[1], Link: link[2], Line: line}, nil
}

func TestRollbackOrderListReadsVisibleEntries(t *testing.T) {
	const entry = "1. [`20990101000001_example`](example.md)\n"
	const group = "2. Group: [the block](example.md)\n   - [`20990101000002_one`](example.md)\n" +
		"     " + notWayBackMark + ".\n   - [`20990101000001_two`](example.md)\n"
	for _, tt := range []struct {
		name, text     string
		units, entries int
		notWayBack     int
		wantErr        bool
	}{
		{name: "visible", text: "## Rollback order\n" + entry, units: 1, entries: 1},
		{name: "comment", text: "## Rollback order\n<!--\n" + entry + "-->\n"},
		{name: "fence", text: "## Rollback order\n```md\n" + entry + "```\n"},
		{name: "tilde fence", text: "## Rollback order\n~~~md\n" + entry + "~~~\n"},
		{name: "indented fence", text: "## Rollback order\n   ```md\n" + entry + "   ```\n"},
		{name: "shorter fence inside a fence", text: "## Rollback order\n````md\n```\n" + entry + "````\n"},
		{name: "backtick fence inside a tilde fence", text: "## Rollback order\n~~~md\n```\n```\n" + entry + "~~~\n"},
		{name: "closing fence with text after it", text: "## Rollback order\n```md\n```sql\n" + entry + "```\n"},
		{name: "entry after a tilde fence that holds a backtick fence", text: "## Rollback order\n~~~md\n```\n~~~\n" + entry, units: 1, entries: 1},
		{name: "comment after a tilde fence that holds a backtick fence", text: "## Rollback order\n~~~md\n```\n~~~\n<!--\n" + entry + "-->\n"},
		{name: "comment after a fence that holds a shorter fence", text: "## Rollback order\n````md\n```\n````\n<!--\n" + entry + "-->\n"},
		{name: "other section", text: "## Rollback order\n## Example\n" + entry},
		{name: "heading in a fence", text: "## Rollback order\n~~~md\n## Example\n~~~\n" + entry, units: 1, entries: 1},
		{name: "list heading only in a fence", text: "~~~md\n## Rollback order\n" + entry + "~~~\n", wantErr: true},
		{name: "hidden example beside entry", text: "## Rollback order\n<!--\n" + entry + "-->\n" + entry, units: 1, entries: 1},
		{name: "subsection", text: "## Rollback order\n### The list\n" + entry, units: 1, entries: 1},
		{name: "group", text: "## Rollback order\n" + group, units: 1, entries: 2, notWayBack: 1},
		{name: "marked entry", text: "## Rollback order\n" + entry + "   " + notWayBackMark + ".\n", units: 1, entries: 1, notWayBack: 1},
		{name: "bullet under an entry", text: "## Rollback order\n" + entry + "   - [`20990101000002_one`](example.md)\n", wantErr: true},
		{name: "group of one", text: "## Rollback order\n2. Group: [the block](example.md)\n   - [`20990101000002_one`](example.md)\n", wantErr: true},
		{name: "order mark on a member", text: "## Rollback order\n" + group + "     " + orderMark + "why.\n", wantErr: true},
		{name: "mark on a group", text: "## Rollback order\n2. Group: [the block](example.md)\n   " + notWayBackMark + ".\n" +
			"   - [`20990101000002_one`](example.md)\n   - [`20990101000001_two`](example.md)\n", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			units, err := readRollbackOrderList(tt.text)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("read %d units, want an error", len(units))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			entries, notWayBack := 0, 0
			for _, unit := range units {
				for _, entry := range unit.Entries {
					entries++
					if entry.NotWayBack {
						notWayBack++
					}
				}
			}
			if len(units) != tt.units || entries != tt.entries || notWayBack != tt.notWayBack {
				t.Fatalf("read %d units, %d entries and %d marked, want %d, %d and %d", len(units), entries, notWayBack, tt.units, tt.entries, tt.notWayBack)
			}
		})
	}
}

func TestRollbackOrderListReadsDeclaredBlocks(t *testing.T) {
	const block = "```sql\ndelete from outbox where kind = 'example';\n```"
	for _, tt := range []struct {
		name, text string
		want       [][]string
	}{
		{name: "one", text: "Way back of `20990101000001_example`:\n" + block, want: [][]string{{"20990101000001_example"}}},
		{name: "several in order", text: "Way back of `20990101000002_one`, `20990101000001_two` and `0001_three`:\n" + block,
			want: [][]string{{"20990101000002_one", "20990101000001_two", "0001_three"}}},
		{name: "indented", text: "  Way back of `20990101000001_example`:\n  " + strings.ReplaceAll(block, "\n", "\n  "), want: [][]string{{"20990101000001_example"}}},
		{name: "blank line between", text: "Way back of `20990101000001_example`:\n\n" + block},
		{name: "no declaration", text: "Run this:\n" + block},
		{name: "comment alone", text: "Way back of `20990101000001_example`:\n```sql\n-- delete from schema_version where version = 20990101000001;\n```"},
		{name: "another line form", text: "The way back of `20990101000001_example`:\n" + block},
		{name: "tilde fence", text: "Way back of `20990101000001_example`:\n~~~sql\ndelete from outbox where kind = 'example';\n~~~",
			want: [][]string{{"20990101000001_example"}}},
		{name: "example in a tilde fence", text: "~~~md\nWay back of `20990101000001_example`:\n" + block + "\n~~~"},
		{name: "example in a longer fence", text: "````md\n```\nWay back of `20990101000001_example`:\n" + block + "\n````"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := declaredBlocks(strings.Split(tt.text, "\n")); !slices.EqualFunc(got, tt.want, slices.Equal[[]string]) {
				t.Fatalf("declared %q, want %q", got, tt.want)
			}
		})
	}
}

// A heading inside a fenced block is a line of the block and opens no section, whatever the fence:
// backticks or tildes, indented or not, with a shorter run or the other character inside it, or
// with a run inside it that text follows, which closes nothing. So is a heading in a block that
// the text never closes, and one in a comment after a block that visibleMarkdown reads otherwise.
func TestRollbackOrderListReadsHeadingsOutsideFencedBlocks(t *testing.T) {
	for _, tt := range []struct{ name, text string }{
		{name: "backticks", text: "```sh\n# a shell comment\n```\n## Shown"},
		{name: "tildes", text: "~~~md\n## Example\n~~~\n## Shown"},
		{name: "indented", text: "   ```md\n## Example\n   ```\n## Shown"},
		{name: "longer closing run", text: "```md\n## Example\n````\n## Shown"},
		{name: "shorter run inside", text: "````md\n```\n## Example\n```\n````\n## Shown"},
		{name: "other character inside", text: "~~~md\n```\n```\n## Example\n~~~\n## Shown"},
		{name: "closing run with text after it", text: "```md\n```sql\n## Example\n```\n## Shown"},
		{name: "never closed", text: "## Shown\n```\n## Example"},
		{name: "comment after a tilde fence that holds a backtick fence", text: "~~~md\n```\n~~~\n<!--\n## Example\n-->\n## Shown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, heading := range readShownPage(tt.text).headings {
				got = append(got, heading.words)
			}
			if !slices.Equal(got, []string{"Shown"}) {
				t.Fatalf("read headings %q, want only %q", got, "Shown")
			}
		})
	}
}

// A link to the guide names the anchor of a heading outside a fenced block. A link with no anchor,
// or with an empty one, names no heading and is refused for an entry and for a group, as is the
// anchor of a heading that only a fenced block holds. A heading inside a fenced block ends no
// section. A link to a rollback page may name no anchor.
func TestRollbackOrderListLinksAGuideHeading(t *testing.T) {
	const (
		one   = "20990101000002_one"
		two   = "20990101000001_two"
		block = "Way back of `" + one + "` and `" + two + "`:\n```sql\ndelete from outbox where kind = 'example';\n```\n"
	)
	pages := newRollbackOrderPages(map[string]string{
		wayBackGuide:      "## Rolling back the example\n\n~~~md\n## Inside a fence\n\n" + block + "~~~\n\n" + block + "\n## Another section\n\nText.\n",
		rollbackFile(one): "# Rolling back one\n\n" + block,
	})
	migration := migrations.Migration{Version: 20990101000002, Name: one + ".up.sql"}
	for _, tt := range []struct {
		link    string
		refused bool
	}{
		{link: "../kubernetes.md#rolling-back-the-example"},
		{link: one + ".md"},
		{link: "../kubernetes.md#", refused: true},
		{link: "../kubernetes.md", refused: true},
		{link: "../kubernetes.md#inside-a-fence", refused: true},
		{link: "../kubernetes.md#another-section", refused: true},
	} {
		entry := rollbackOrderEntry{Name: one, Link: tt.link, NotWayBack: true}
		if err := rollbackOrderEntryLink(pages, nil, entry, migration, false); (err != nil) != tt.refused {
			t.Errorf("entry link %q: %v, want refused %t", tt.link, err, tt.refused)
		}
		unit := rollbackOrderUnit{Group: tt.link, Entries: []rollbackOrderEntry{{Name: one}, {Name: two}}}
		if err := rollbackOrderGroupBlock(pages, unit); (err != nil) != tt.refused {
			t.Errorf("group link %q: %v, want refused %t", tt.link, err, tt.refused)
		}
	}
}

func TestRollbackOrderListHeaderDeletesItsVersion(t *testing.T) {
	const versionDelete = "-- delete from schema_version where version = 20990101000001;\n"
	for _, tt := range []struct {
		name, sql string
		want      bool
	}{
		{name: "leading header", sql: "-- Roll back:\n" + versionDelete + "--\n-- Further notes.\nselect 1;\n", want: true},
		{name: "body comment", sql: "-- Migration header.\nselect 1;\n" + versionDelete},
		{name: "wrong version", sql: "-- delete from schema_version where version = 20990101000002;\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := headerDeletesItsVersion(migrations.Migration{Version: 20990101000001, SQL: tt.sql}); got != tt.want {
				t.Fatalf("headerDeletesItsVersion = %t, want %t", got, tt.want)
			}
		})
	}
}
