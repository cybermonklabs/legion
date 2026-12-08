package textcheck

//ci:reads docs/rollbacks/README.md `shippedText` reads the canonical rollback order for TestRollbackOrderList
//ci:reads docs/kubernetes.md `shippedPages` reads the targets of rollback-order links for TestRollbackOrderList
//ci:reads docs/rollbacks/*.md `shippedPages` reads the targets of rollback-order links for TestRollbackOrderList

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
			if err := rollbackOrderEntryLink(pages, sections, entry, migration, unit.Group != ""); err != nil {
				t.Errorf("%s: %v", where, err)
			}
		}
		if unit.Group != "" {
			if err := rollbackOrderGroupBlock(pages, unit); err != nil {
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
// the migration list names one, else its page, else the guide or its migration file.
func rollbackOrderEntryLink(pages, sections map[string]string, entry rollbackOrderEntry, migration migrations.Migration, member bool) error {
	path, anchor, hasAnchor := strings.Cut(entry.Link, "#")
	page := linkedPage(rollbackReadme, path)
	if page == migrationsDir+"/"+migration.Name {
		_, hasRollbackPage := pages[rollbackFile(entry.Name)]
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
	text, exists := pages[page]
	if !exists {
		return fmt.Errorf("link %q names %s, which is no page of %s or %s and not its migration file", entry.Link, page, wayBackGuide, rollbackDir)
	}
	if page == wayBackGuide && !hasAnchor {
		return fmt.Errorf("link %q needs the anchor of a section of %s", entry.Link, wayBackGuide)
	}
	scope, found := rollbackOrderScope(text, anchor)
	if !found {
		return fmt.Errorf("link %q names no visible heading on %s", entry.Link, page)
	}
	if !namesMigration(scope, migration) {
		return fmt.Errorf("link %q: the text it reaches on %s does not name %s", entry.Link, page, entry.Name)
	}
	if entry.NotWayBack {
		if !slices.ContainsFunc(declaredBlocks(scope), func(names []string) bool { return slices.Contains(names, entry.Name) }) {
			return fmt.Errorf("link %q: the text it reaches on %s holds no fenced SQL block directly under a `Way back of` line naming %s", entry.Link, page, entry.Name)
		}
		return nil
	}
	if member {
		return nil
	}
	if heading, exists := sections[entry.Name]; exists {
		wantPage, err := sectionPage(pages, heading)
		if err != nil {
			return err
		}
		if page != wantPage || !hasAnchor || anchor != sectionAnchor(heading) {
			return fmt.Errorf("link %q must name the anchor of %q on %s", entry.Link, heading, wantPage)
		}
		return nil
	}
	if _, hasRollbackPage := pages[rollbackFile(entry.Name)]; hasRollbackPage && page != rollbackFile(entry.Name) {
		return fmt.Errorf("link %q must name rollback page %s", entry.Link, rollbackFile(entry.Name))
	}
	return nil
}

// rollbackOrderGroupBlock is nil where the section or page a group links holds a fenced SQL block
// directly under a declaration that names the group's members, all of them and in their order.
func rollbackOrderGroupBlock(pages map[string]string, unit rollbackOrderUnit) error {
	path, anchor, _ := strings.Cut(unit.Group, "#")
	page := linkedPage(rollbackReadme, path)
	text, exists := pages[page]
	if !exists {
		return fmt.Errorf("group link %q names %s, which is no page of %s or %s", unit.Group, page, wayBackGuide, rollbackDir)
	}
	scope, found := rollbackOrderScope(text, anchor)
	if !found {
		return fmt.Errorf("group link %q names no visible heading on %s", unit.Group, page)
	}
	var members []string
	for _, entry := range unit.Entries {
		members = append(members, entry.Name)
	}
	if !slices.ContainsFunc(declaredBlocks(scope), func(names []string) bool { return slices.Equal(names, members) }) {
		return fmt.Errorf("group link %q: the text it reaches on %s holds no fenced SQL block directly under a `Way back of` line naming %s, in that order",
			unit.Group, page, strings.Join(members, ", "))
	}
	return nil
}

// rollbackOrderScope is the text a link reaches, as a reader sees it: the lines of the section its
// anchor opens, from that heading to the next heading of its level or above, or the whole page
// where the link names no anchor. found is false where no visible heading has that anchor.
func rollbackOrderScope(text, anchor string) (scope []string, found bool) {
	lines := strings.Split(visibleMarkdown(text), "\n")
	if anchor == "" {
		return lines, true
	}
	start, level, fenced := -1, 0, false
	for i, line := range lines {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
			continue
		}
		heading := markdownHeading.FindStringSubmatch(line)
		switch {
		case fenced || heading == nil:
		case start >= 0 && len(heading[1]) <= level:
			return lines[start:i], true
		case start < 0 && sectionAnchor(heading[2]) == anchor:
			start, level = i, len(heading[1])
		}
	}
	if start < 0 {
		return nil, false
	}
	return lines[start:], true
}

// declaredBlocks is, for each fenced block of lines that holds an SQL statement and stands directly
// under a wayBackDeclaration, the migrations that line names, in its order.
func declaredBlocks(lines []string) [][]string {
	var declared [][]string
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
			continue
		}
		var names []string
		if i > 0 {
			if line := wayBackDeclaration.FindStringSubmatch(strings.TrimSpace(lines[i-1])); line != nil {
				for _, name := range backquoted.FindAllStringSubmatch(line[1], -1) {
					names = append(names, name[1])
				}
			}
		}
		statement := false
		for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
			statement = statement || sqlStatementLine.MatchString(strings.TrimSpace(lines[i]))
		}
		if names != nil && statement {
			declared = append(declared, names)
		}
	}
	return declared
}

// namesMigration is whether lines name migration: its name, or its version as a number of its own.
func namesMigration(lines []string, migration migrations.Migration) bool {
	text := strings.Join(lines, "\n")
	name := strings.TrimSuffix(migration.Name, ".up.sql")
	prefix, _, _ := strings.Cut(name, "_")
	version := regexp.MustCompile(`\b(` + regexp.QuoteMeta(prefix) + `|` + strconv.Itoa(migration.Version) + `)\b`)
	return strings.Contains(text, name) || version.MatchString(text)
}

// headerDeletesItsVersion is whether the header of migration holds the delete of its own version
// row, which a way back of the header runs.
func headerDeletesItsVersion(migration migrations.Migration) bool {
	statement := regexp.MustCompile(`delete from schema_version where version = ` + strconv.Itoa(migration.Version) + `;`)
	for _, line := range strings.Split(migration.SQL, "\n") {
		comment, isComment := strings.CutPrefix(line, "--")
		if !isComment {
			break
		}
		if statement.MatchString(comment) {
			return true
		}
	}
	return false
}

// Only numbered items in the visible section are units. Commented examples, fenced examples and
// other sections cannot fill a missing migration's place. An indented line belongs to the item
// above it, and to a group's member where it is indented past that member's bullet.
func readRollbackOrderList(text string) ([]rollbackOrderUnit, error) {
	const heading = "Rollback order"
	if err := sectionHeadingIn(text, heading); err != nil {
		return nil, fmt.Errorf("%s: %w", rollbackReadme, err)
	}
	visible := visibleMarkdown(text)
	start := headingLines(visible, heading)[0] - 1
	lines := strings.Split(visible, "\n")
	level := len(markdownHeading.FindStringSubmatch(lines[start])[1])
	var units []rollbackOrderUnit
	current, bullet := -1, -1
	fenced := false
	for i := start + 1; i < len(lines); i++ {
		line, number := lines[i], i+1
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			fenced, current = !fenced, -1
			continue
		}
		if fenced || trimmed == "" {
			continue
		}
		if next := markdownHeading.FindStringSubmatch(line); next != nil {
			if len(next[1]) <= level {
				break
			}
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
		{name: "other section", text: "## Rollback order\n## Example\n" + entry},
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
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := declaredBlocks(strings.Split(tt.text, "\n")); !slices.EqualFunc(got, tt.want, slices.Equal[[]string]) {
				t.Fatalf("declared %q, want %q", got, tt.want)
			}
		})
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
