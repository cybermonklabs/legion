package textcheck

//ci:reads docs/rollbacks/README.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads the canonical rollback order for TestRollbackOrderList
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads the targets of rollback-order links for TestRollbackOrderList
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads the targets of rollback-order links for TestRollbackOrderList
//ci:reads docs/rollbacks/sections/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads the section-only targets of rollback-order links for TestRollbackOrderList

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"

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
	rollbackOrderLink  = regexp.MustCompile("^\\[`([^`]+)`\\]\\(([^()[:space:]]+)\\)$")
	rollbackOrderGroup = regexp.MustCompile(`^Group: \[[^\]]+\]\(([^()[:space:]]+)\)$`)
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
// repository root (shippedPages). A check run parses each page (readMarkdownPage), and reads the
// text that each page and anchor reach (reach), once, however many links name them.
type rollbackOrderPages struct {
	text   map[string]string
	parsed map[string]markdownPage
	// reaches is keyed by the page and the anchor as a link joins them: page#anchor.
	reaches map[string]rollbackOrderReach
}

func newRollbackOrderPages(text map[string]string) *rollbackOrderPages {
	return &rollbackOrderPages{text: text, parsed: make(map[string]markdownPage), reaches: make(map[string]rollbackOrderReach)}
}

// rollbackOrderReach is the text that a link reaches, as a reader sees it: the section that its
// anchor's heading opens, from that heading to the next heading of its level or above, or the
// whole page where the link names no anchor. found is false where the page shows no heading with
// that anchor. text is what the page shows of it (markdownPage.shown), which namesMigration reads,
// and blocks the names of each of its declared blocks (declaredBlock).
type rollbackOrderReach struct {
	found  bool
	text   string
	blocks [][]string
}

func (p *rollbackOrderPages) reach(page, anchor string) rollbackOrderReach {
	key := page + "#" + anchor
	if reach, read := p.reaches[key]; read {
		return reach
	}
	parsed, read := p.parsed[page]
	if !read {
		parsed, _ = readMarkdownPage(p.text[page])
		p.parsed[page] = parsed
	}
	start, stop, found := 0, len(parsed.source), true
	if anchor != "" {
		at := slices.IndexFunc(parsed.headings, func(heading pageHeading) bool { return sectionAnchor(heading.words) == anchor })
		if found = at >= 0; found {
			start, stop = parsed.section(at)
		}
	}
	reach := rollbackOrderReach{found: found}
	if found {
		reach.text = parsed.shown(start, stop)
		for _, block := range parsed.blocks {
			if start <= block.at && block.at < stop {
				reach.blocks = append(reach.blocks, block.names)
			}
		}
	}
	p.reaches[key] = reach
	return reach
}

// markdownPage is a Markdown page as a reader sees it, read from the one parse of it that
// readMarkdownPage makes: its source, where each of its lines starts, each run of the source that
// an HTML comment hides (hiddenRanges), each heading it shows among its blocks outside every
// container (pageHeading), and each declared block it shows (declaredBlock), in page order.
type markdownPage struct {
	source   []byte
	starts   []int
	hidden   []byteRange
	headings []pageHeading
	blocks   []declaredBlock
}

// pageHeading is a heading of a markdownPage: where its line starts, its level and its words as
// the page shows them.
type pageHeading struct {
	start, level int
	words        string
}

// declaredBlock is a fenced block of a markdownPage, in any container, that holds an SQL statement
// and stands directly under a wayBackDeclaration (markdownPage.declaration): where it opens, and
// the migrations that line names, in its order. A block that its container never closes runs to
// that container's end, as CommonMark reads it. Indented code, and a fence inside a block of HTML,
// is no fenced block.
type declaredBlock struct {
	at    int
	names []string
}

type byteRange struct{ start, stop int }

// readMarkdownPage parses text, a Markdown page, once, as CommonMark reads it, and reads the page
// from that parse. root is the parsed document, whose nodes keep their places in page.source.
func readMarkdownPage(text string) (page markdownPage, root ast.Node) {
	page.source = []byte(text)
	root = goldmark.DefaultParser().Parse(gmtext.NewReader(page.source))
	page.starts = []int{0}
	for i, char := range page.source {
		if char == '\n' && i+1 < len(page.source) {
			page.starts = append(page.starts, i+1)
		}
	}
	page.hidden = hiddenRanges(root, page.source)
	for node := root.FirstChild(); node != nil; node = node.NextSibling() {
		heading, isHeading := node.(*ast.Heading)
		if !isHeading || page.hides(heading.Pos()) {
			continue
		}
		var words []string
		for _, line := range heading.Lines().Sliced(0, heading.Lines().Len()) {
			words = append(words, page.lineText(line))
		}
		page.headings = append(page.headings, pageHeading{start: page.starts[page.lineOf(heading.Pos())], level: heading.Level, words: strings.Join(words, " ")})
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		fence, isFence := node.(*ast.FencedCodeBlock)
		if !entering || !isFence {
			return ast.WalkContinue, nil
		}
		if names := page.declaration(fence); names != nil && !page.hides(fence.Pos()) && page.holdsStatement(fence) {
			page.blocks = append(page.blocks, declaredBlock{at: fence.Pos(), names: names})
		}
		return ast.WalkSkipChildren, nil
	})
	return page, root
}

// hiddenRanges is each run of source, which root was parsed from, that an HTML comment hides: from
// a "<!--" that the page passes on as raw HTML, in a block of HTML or inside a line, to the next
// "-->" it passes on so, wherever that is, or to the end of the page where none follows. The page
// escapes its text and code, a "-->" among them, so a comment hides each block between its two
// ends. A "<!--" that the page escapes, in code or in a paragraph that closes no comment it opens,
// hides nothing. "<!-->" and "<!--->" close the comment they open, as HTML reads them.
func hiddenRanges(root ast.Node, source []byte) []byteRange {
	var hidden []byteRange
	open := -1 // where the comment being read opens, -1 outside one
	read := func(raw gmtext.Segment) {
		for at := raw.Start; at < raw.Stop; {
			if open < 0 {
				found := bytes.Index(source[at:raw.Stop], []byte("<!--"))
				if found < 0 {
					return
				}
				// The search for its "-->" starts at its "--", which "<!-->" and "<!--->" end with.
				open = at + found
				at = open + len("<!")
				continue
			}
			found := bytes.Index(source[at:raw.Stop], []byte("-->"))
			if found < 0 {
				return
			}
			at += found + len("-->")
			hidden, open = append(hidden, byteRange{open, at}), -1
		}
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.HTMLBlock:
			for _, line := range node.Lines().Sliced(0, node.Lines().Len()) {
				read(line)
			}
			if node.HasClosure() {
				read(node.ClosureLine)
			}
		case *ast.RawHTML:
			for _, segment := range node.Segments.Sliced(0, node.Segments.Len()) {
				read(segment)
			}
		}
		return ast.WalkContinue, nil
	})
	if open >= 0 {
		hidden = append(hidden, byteRange{open, len(source)})
	}
	return hidden
}

func (p markdownPage) lineOf(offset int) int {
	return sort.SearchInts(p.starts, offset+1) - 1
}

func (p markdownPage) hiddenFrom(offset int) int {
	return sort.Search(len(p.hidden), func(i int) bool { return p.hidden[i].stop > offset })
}

func (p markdownPage) hides(offset int) bool {
	i := p.hiddenFrom(offset)
	return i < len(p.hidden) && p.hidden[i].start <= offset
}

// shown is the page's bytes from start up to stop that no comment hides. Each line feed of a hidden
// run stays, so every line keeps its number.
func (p markdownPage) shown(start, stop int) string {
	var text strings.Builder
	for _, hidden := range p.hidden[p.hiddenFrom(start):] {
		if hidden.start >= stop {
			break
		}
		if start < hidden.start {
			text.Write(p.source[start:hidden.start])
			start = hidden.start
		}
		end := min(stop, hidden.stop)
		text.WriteString(strings.Repeat("\n", bytes.Count(p.source[start:end], []byte("\n"))))
		start = end
	}
	text.Write(p.source[start:stop])
	return text.String()
}

// lineText is what the page shows of line, a line of a block, without its indent or line ending.
// It reads the page's own bytes: a segment's Value may write a line feed into them.
func (p markdownPage) lineText(line gmtext.Segment) string {
	return strings.TrimSpace(p.shown(line.Start, line.Stop))
}

// section is where the section that heading at of the page opens starts and stops: from that
// heading's line up to the line of the next heading of its level or above, or to the page's end.
func (p markdownPage) section(at int) (start, stop int) {
	heading := p.headings[at]
	for _, next := range p.headings[at+1:] {
		if next.level <= heading.level {
			return heading.start, next.start
		}
	}
	return heading.start, len(p.source)
}

// declaration is the migrations that the wayBackDeclaration directly above fence names, in its
// order: the last line of the paragraph that stands before fence in its container, on the line
// above fence's opening line, as the page shows it. It is nil where no such line stands there.
func (p markdownPage) declaration(fence *ast.FencedCodeBlock) []string {
	lines := paragraphLines(fence.PreviousSibling())
	if len(lines) == 0 {
		return nil
	}
	last := lines[len(lines)-1]
	if p.lineOf(last.Start)+1 != p.lineOf(fence.Pos()) {
		return nil
	}
	declaration := wayBackDeclaration.FindStringSubmatch(p.lineText(last))
	if declaration == nil {
		return nil
	}
	var names []string
	for _, name := range backquoted.FindAllStringSubmatch(declaration[1], -1) {
		names = append(names, name[1])
	}
	return names
}

// holdsStatement is whether a line of fence's code opens an SQL statement, whatever its info string.
func (p markdownPage) holdsStatement(fence *ast.FencedCodeBlock) bool {
	return slices.ContainsFunc(fence.Lines().Sliced(0, fence.Lines().Len()), func(line gmtext.Segment) bool {
		return sqlStatementLine.Match(bytes.TrimSpace(p.source[line.Start:line.Stop]))
	})
}

// paragraphLines is the lines of node where it is a paragraph, which goldmark makes a text block in
// a tight list, and nil where it is not.
func paragraphLines(node ast.Node) []gmtext.Segment {
	switch node.(type) {
	case *ast.Paragraph, *ast.TextBlock:
		return node.Lines().Sliced(0, node.Lines().Len())
	}
	return nil
}

// namesMigration is whether text names migration: its name, or its version as a number of its own.
func namesMigration(text string, migration migrations.Migration) bool {
	name := strings.TrimSuffix(migration.Name, ".up.sql")
	prefix, _, _ := strings.Cut(name, "_")
	version := regexp.MustCompile(`\b(` + regexp.QuoteMeta(prefix) + `|` + strconv.Itoa(migration.Version) + `)\b`)
	return strings.Contains(text, name) || version.MatchString(text)
}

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

// Only numbered items that the section shows are units: the items of each ordered list among the
// section's blocks outside every container, as CommonMark reads the page (readMarkdownPage). An
// item in a comment, in a fenced block of either fence character, or in another section is none,
// and a heading in a fenced block or a comment ends no section. Each other line of an item's
// paragraphs is the item's, and each item of a list inside a group's item is a member, whose own
// paragraphs' lines are the member's.
func readRollbackOrderList(text string) ([]rollbackOrderUnit, error) {
	const heading = "Rollback order"
	if err := sectionHeadingIn(text, heading); err != nil {
		return nil, fmt.Errorf("%s: %w", rollbackReadme, err)
	}
	page, root := readMarkdownPage(text)
	at := slices.IndexFunc(page.headings, func(shown pageHeading) bool { return shown.words == heading })
	if at < 0 {
		return nil, fmt.Errorf("%s: %q: the rendered page shows no heading of it outside a fenced block", rollbackReadme, heading)
	}
	start, stop := page.section(at)
	var units []rollbackOrderUnit
	for node := root.FirstChild(); node != nil; node = node.NextSibling() {
		list, isList := node.(*ast.List)
		if !isList || !list.IsOrdered() || list.Pos() < start || list.Pos() >= stop {
			continue
		}
		for _, item := range page.shownItems(list) {
			unit, err := page.readRollbackOrderUnit(item)
			if err != nil {
				return nil, err
			}
			units = append(units, unit)
		}
	}
	for _, unit := range units {
		if unit.Group != "" && len(unit.Entries) < 2 {
			return nil, fmt.Errorf("%s:%d: a group holds %d members, and a group holds two or more", rollbackReadme, unit.Line, len(unit.Entries))
		}
	}
	return units, nil
}

func (p markdownPage) readRollbackOrderUnit(item ast.Node) (rollbackOrderUnit, error) {
	opening, lines, members, err := p.readListItem(item)
	if err != nil {
		return rollbackOrderUnit{}, err
	}
	unit := rollbackOrderUnit{Line: p.lineOf(item.Pos()) + 1}
	if group := rollbackOrderGroup.FindStringSubmatch(opening); group != nil {
		unit.Group = group[1]
	} else if entry, err := readRollbackOrderEntry(opening, unit.Line); err != nil {
		return unit, p.malformed(item.Pos(), err.Error())
	} else if len(members) > 0 {
		return unit, p.malformed(members[0].Pos(), "a bullet stands under an entry; only a group has members")
	} else {
		unit.Entries = []rollbackOrderEntry{entry}
	}
	for _, line := range lines {
		switch text := p.lineText(line); {
		case strings.HasPrefix(text, orderMark):
			if unit.Reason != "" || strings.TrimSpace(strings.TrimPrefix(text, orderMark)) == "" {
				return unit, p.malformed(line.Start, "an item carries one order mark, with its reason")
			}
			unit.Reason = strings.TrimPrefix(text, orderMark)
		case strings.HasPrefix(text, notWayBackMark):
			if unit.Group != "" {
				return unit, p.malformed(line.Start, "a group carries no mark of migrations.WayBack; each member carries its own")
			}
			unit.Entries[0].NotWayBack = true
		}
	}
	for _, member := range members {
		entry, err := p.readRollbackOrderMember(member)
		if err != nil {
			return unit, err
		}
		unit.Entries = append(unit.Entries, entry)
	}
	return unit, nil
}

func (p markdownPage) readRollbackOrderMember(member ast.Node) (rollbackOrderEntry, error) {
	opening, lines, items, err := p.readListItem(member)
	if err != nil {
		return rollbackOrderEntry{}, err
	}
	entry, err := readRollbackOrderEntry(opening, p.lineOf(member.Pos())+1)
	if err != nil {
		return entry, p.malformed(member.Pos(), err.Error())
	}
	if len(items) > 0 {
		return entry, p.malformed(items[0].Pos(), "a bullet stands under a member; a group's members stand in one list")
	}
	for _, line := range lines {
		text := p.lineText(line)
		if strings.HasPrefix(text, orderMark) {
			return entry, p.malformed(line.Start, "a member carries an order mark; the group's line carries it")
		}
		entry.NotWayBack = entry.NotWayBack || strings.HasPrefix(text, notWayBackMark)
	}
	return entry, nil
}

// readListItem reads item, a list item, as the page shows it: the words of the line that opens it,
// the first line of its first block, which is a paragraph; each other line of its paragraphs; and
// each item of each list it holds that no comment hides.
func (p markdownPage) readListItem(item ast.Node) (opening string, lines []gmtext.Segment, items []ast.Node, err error) {
	first := paragraphLines(item.FirstChild())
	if len(first) == 0 {
		return "", nil, nil, p.malformed(item.Pos(), "malformed rollback-order entry")
	}
	opening = p.lineText(first[0])
	lines = append(lines, first[1:]...)
	for child := item.FirstChild().NextSibling(); child != nil; child = child.NextSibling() {
		if list, isList := child.(*ast.List); isList {
			items = append(items, p.shownItems(list)...)
		} else {
			lines = append(lines, paragraphLines(child)...)
		}
	}
	return opening, lines, items, nil
}

func (p markdownPage) shownItems(list *ast.List) []ast.Node {
	var items []ast.Node
	for item := list.FirstChild(); item != nil; item = item.NextSibling() {
		if !p.hides(item.Pos()) {
			items = append(items, item)
		}
	}
	return items
}

func (p markdownPage) malformed(offset int, why string) error {
	line := p.lineOf(offset)
	start, stop := p.starts[line], len(p.source)
	if feed := bytes.IndexByte(p.source[start:], '\n'); feed >= 0 {
		stop = start + feed
	}
	return fmt.Errorf("%s:%d: %s: %q", rollbackReadme, line+1, why, p.shown(start, stop))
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
		{name: "bullet under a member", text: "## Rollback order\n" + group + "       - [`20990101000003_three`](example.md)\n", wantErr: true},
		// A line indented four spaces closes no fence, and a line whose info string holds a backtick
		// opens none. A "<!--" in a paragraph that a fence ends opens no comment, and one that a block
		// of HTML opens and never closes hides the rest of the page.
		{name: "indented pseudo-closer", text: "## Rollback order\n```md\n    ```\n" + entry},
		{name: "backtick in an info string", text: "## Rollback order\n```a`b\n```\n" + entry + "```\n"},
		{name: "tilde fence after a paragraph's unclosed comment", text: "## Rollback order\nintro <!-- n\n~~~\n-->\n" + entry},
		{name: "comment a block of HTML leaves open", text: "## Rollback order\n<div><!--\n\n" + entry},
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
		{name: "unlabeled fence", text: "Way back of `20990101000001_example`:\n```\ndelete from outbox where kind = 'example';\n```",
			want: [][]string{{"20990101000001_example"}}},
		{name: "never closed", text: "Way back of `20990101000001_example`:\n```sql\ndelete from outbox where kind = 'example';",
			want: [][]string{{"20990101000001_example"}}},
		// Indented four spaces, fence text under a paragraph is a line of that paragraph, but in a
		// list item whose text stands at that indent it is a fence.
		{name: "four-space fence text", text: "Way back of `20990101000001_example`:\n    " + strings.ReplaceAll(block, "\n", "\n    ")},
		{name: "four-space fence in an ordered item", text: "1. Step.\n\n    Way back of `20990101000001_example`:\n    " + strings.ReplaceAll(block, "\n", "\n    "),
			want: [][]string{{"20990101000001_example"}}},
		{name: "four-space fence in a nested item", text: "- Step.\n  - Step.\n\n    Way back of `20990101000001_example`:\n    " + strings.ReplaceAll(block, "\n", "\n    "),
			want: [][]string{{"20990101000001_example"}}},
		{name: "fence text in a block of HTML", text: "<div>\nWay back of `20990101000001_example`:\n" + block + "\n</div>"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			page, _ := readMarkdownPage(tt.text)
			var got [][]string
			for _, declared := range page.blocks {
				got = append(got, declared.names)
			}
			if !slices.EqualFunc(got, tt.want, slices.Equal[[]string]) {
				t.Fatalf("declared %q, want %q", got, tt.want)
			}
		})
	}
}

// A heading inside a fenced block is a line of the block and opens no section, whatever the fence:
// backticks or tildes, indented or not, with a shorter run or the other character inside it, or
// with a run inside it that text follows or that four spaces indent, which closes nothing. So is a
// heading in a block that the text never closes, one in the block that a backtick fence opens after
// a line whose info string holds a backtick, which opens none, and one in a comment after a block.
// So is a heading in a tilde fence after a "<!--" that the fence's paragraph never closes.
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
		{name: "indented run inside", text: "```md\n    ```\n## Example\n```\n## Shown"},
		{name: "backtick in an info string", text: "```a`b\n```\n## Example\n```\n## Shown"},
		{name: "tilde fence after a paragraph's unclosed comment", text: "intro <!-- n\n~~~\n-->\n## Example\n~~~\n## Shown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			page, _ := readMarkdownPage(tt.text)
			for _, heading := range page.headings {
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

// A continuation line still belongs to its migration's entry. Its own rollback can stand on a
// section-only page, while a link that only gives a prerequisite leaves the entry at its own page.
// Retained guide pointers are not the procedures they link.
func TestRollbackOrderListLinksMovedSections(t *testing.T) {
	const (
		name    = "20990101000002_one"
		heading = "Rolling back one"
		anchor  = "rolling-back-one"
		moved   = rollbackSectionsDir + "/" + name + ".md"
		link    = "sections/" + name + ".md#" + anchor
	)
	migration := migrations.Migration{Version: 20990101000002, Name: name + ".up.sql"}
	own := "Run [" + heading + "](" + link + ")."
	prerequisite := "Keep [the prerequisite](" + link + "). Run this migration's header."
	for _, tt := range []struct {
		label, entry, link  string
		hasSection, refused bool
	}{
		{label: "section on a continuation line", entry: own, link: link, hasSection: true, refused: false},
		{label: "page instead of its own section", entry: own, link: name + ".md", hasSection: true, refused: true},
		{label: "historical guide pointer", entry: own, link: "../kubernetes.md#" + anchor, hasSection: true, refused: true},
		{label: "own header with a prerequisite", entry: prerequisite, link: name + ".md", hasSection: false, refused: false},
		{label: "prerequisite instead of its own rollback", entry: prerequisite, link: link, hasSection: false, refused: true},
	} {
		t.Run(tt.label, func(t *testing.T) {
			pages := map[string]string{
				wayBackGuide: phaseEntryListText("", "") + "\n# " + heading + "\n\n" +
					"This section is a file of its own: [`" + moved + "`](rollbacks/" + link + ").\n",
				rollbackFile(name): name + " adds a column.\n" + tt.entry + "\n",
				moved:              "# " + heading + "\n\nThis procedure mentions " + name + ".\n",
			}
			list, err := readMigrationList(pages)
			if err != nil {
				t.Fatal(err)
			}
			sections := make(map[string]string)
			for _, section := range list.rollbackSections() {
				sections[section.entry] = section.heading
			}
			if got := sections[name]; (got == heading) != tt.hasSection {
				t.Fatalf("entry's rollback section = %q, want present %t", got, tt.hasSection)
			}
			entry := rollbackOrderEntry{Name: name, Link: tt.link}
			err = rollbackOrderEntryLink(newRollbackOrderPages(pages), sections, entry, migration, false)
			if (err != nil) != tt.refused {
				t.Fatalf("link %q: %v, want refused %t", tt.link, err, tt.refused)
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
