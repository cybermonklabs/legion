package api

// premortem_convert.go is the pre-mortem conversion (spec requirement
// r-premortem-nodes): it turns a pre-mortem document of an issue into one lens of kind pre-mortem
// under the issue and one risk under that lens for each risk the document holds, retires the
// document and moves its address to the lens. RunPremortemConversion is the shared entry for
// POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert and `envoy-dispatch premortem-convert`
// (cmd/dispatch/premortem_convert.go), answering the same report. ConvertPremortem is its
// one-transaction body.
//
// The conversion lives in this package because it writes through writeReasoningNodes and
// writeReasoningPointer, the one write path of the reasoning kinds, and the route here calls it:
// a package of its own would make the import cycle api -> premortem -> api, which Go refuses. The
// command reaches it as cmd/dispatch reaches the rest of api.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// PremortemConverter is the actor `envoy-dispatch premortem-convert` writes as: the server's own
// credential. It proves an author, itself, by the id it carries (graphstore.ProvesAuthor), so it
// reads the checks it names as an author no node is reserved for; and it names no person or
// session (graphstore.AuthorOf), so what it converts holds no authored_by tuple and the conversion
// writes no author's node, as the catalogue command's writer (graphstore.AddLensKind) writes none.
// The conversion asks for no visibility, so every node it writes is project-visible.
var PremortemConverter = model.Actor{Kind: "system", ID: "premortem-convert"}

// PremortemEntry is one entry of the map from each risk of a pre-mortem to the checks that prevent
// it: one line of the file `envoy-dispatch premortem-convert --prevented-by` reads, and one member
// of the route's prevented_by.
type PremortemEntry struct {
	// Risk is the risk's number as the document numbers it: 0 for risk 0, 1 to 10 for the
	// numbered risks.
	Risk int `json:"risk" required:"true"`
	// Checks are the dispatch:// addresses of the check blocks that prevent the risk, each a
	// prevented_by tuple from the risk; empty where no check does.
	Checks []string `json:"checks" required:"true"`
	// Reason is why those checks prevent the risk, or why none does.
	Reason string `json:"reason" required:"true"`
}

// PremortemReport is what one conversion did, or with dry_run would do: the document it reads, the
// lens and the risks it writes, each risk with the checks its prevented_by tuples point at and the
// reason its entry gave. A conversion of a document converted already writes nothing and names the
// lens the document's moved_to tuple points at, with no risk.
type PremortemReport struct {
	Document PremortemDocument `json:"document"`
	// DryRun is a call that wrote nothing: every write ran and was rolled back.
	DryRun bool `json:"dry_run"`
	// AlreadyConverted is a document whose address moved to a lens already, so the call wrote
	// nothing.
	AlreadyConverted bool            `json:"already_converted"`
	Lens             PremortemLens   `json:"lens"`
	Risks            []PremortemRisk `json:"risks"`
	// Summary says in one sentence what the call did.
	Summary string `json:"summary"`
}

// PremortemDocument is the document a conversion reads and retires: its address, its id, the
// version read, and the lens its address moves to, null on a dry run.
type PremortemDocument struct {
	Address string  `json:"address"`
	ID      string  `json:"id"`
	Version int     `json:"version"`
	MovedTo *string `json:"moved_to"`
}

// PremortemLens is the lens a conversion writes: its address, null on a dry run, its kind, the
// issue it stands under, and its verdict - the document's verdict followed by its two closing
// sections - null for a document converted already, with the verdict's display tree for a caller
// of the route that sent `Dispatch-Trees: 1` (PremortemReport.shape).
type PremortemLens struct {
	Address     *string                  `json:"address"`
	Kind        string                   `json:"kind"`
	On          string                   `json:"on"`
	Verdict     *string                  `json:"verdict"`
	VerdictTree displaymodel.DisplayTree `json:"verdict_tree,omitempty"`
}

// PremortemRisk is one risk a conversion writes under the lens: its number in the document, its
// address (null on a dry run), its heading, early warning and prevention word for word, each with
// its display tree for a caller of the route that sent `Dispatch-Trees: 1` (riskTexts,
// PremortemReport.shape), the addresses of the checks its prevented_by tuples point at, and the
// reason its entry gave. A report without the header, the command's among them, keeps its bytes.
type PremortemRisk struct {
	Number  int     `json:"number"`
	Address *string `json:"address"`
	riskTexts
	PreventedBy []string `json:"prevented_by"`
	Reason      string   `json:"reason"`
}

// texts walks the lens's verdict, where the report holds one, and the three texts of each risk of
// the report (riskTexts.texts), each beside its tree field, in the report's order (textVisit):
// the one list its shape registers and a conversion that committed its writes stores
// (convertPremortemRoute).
func (report *PremortemReport) texts(visit textVisit) {
	visitTreeTextOf(visit, &report.Lens.VerdictTree, report.Lens.Verdict)
	for index := range report.Risks {
		report.Risks[index].texts(visit)
	}
}

// shape registers the report's texts (texts) with reader, as the lens read registers a lens's own
// (lensRead.shape).
func (report *PremortemReport) shape(reader *displayTreeReader) {
	report.texts(reader.text)
}

// PremortemMapError is a map the conversion refuses, naming the entry: its position in the map,
// from 1, and the risk it names, or, with Entry 0, the risk the document holds that no entry names.
// The route answers it 400 ARTIFACT_INPUT, and the command names the line of its file that entry
// came from. An entry naming a check of another project than the issue's, a check of a retired
// document, or a check of the document the conversion retires, is refused by the store's rule
// (graphstore's pointerRules) once the conversion writes: refusal is that refusal, naming the
// check, which Problem words and the error wraps, so the route answers it 400 INVALID_POINTER. An
// entry naming a check of a document whose block index is owed is refused before anything is
// written: refusal is its 409 BLOCK_INDEX_OWED (owedBlock), which Problem words and the error
// wraps, so the route answers it 409 BLOCK_INDEX_OWED with that refusal's Retry-After. refusal is
// nil for every other refusal.
type PremortemMapError struct {
	Entry   int
	Risk    int
	Problem string
	refusal error
}

func (e *PremortemMapError) Error() string {
	if e.Entry == 0 {
		return fmt.Sprintf("risk %d has no entry in prevented_by: %s", e.Risk, e.Problem)
	}
	return fmt.Sprintf("prevented_by entry %d (risk %d): %s", e.Entry, e.Risk, e.Problem)
}

func (e *PremortemMapError) Unwrap() error { return e.refusal }

// PremortemDocumentError is a document the conversion cannot read as a pre-mortem: no document of
// the issue at that slug (Missing), a document its delete marked (it wraps the refusal
// artifactDeletedError answers, which the route answers 410 ARTIFACT_DELETED with the mark), a file
// that holds no markdown, or markdown that lacks a section a pre-mortem holds. The route answers a
// missing one 404 ARTIFACT_NOT_FOUND and any other 400 ARTIFACT_INPUT.
type PremortemDocumentError struct {
	Missing bool
	Problem string
	deleted error
}

func (e *PremortemDocumentError) Error() string { return e.Problem }

func (e *PremortemDocumentError) Unwrap() error { return e.deleted }

// The sections a pre-mortem holds, by the words of their headings (the capture of the graph
// pre-mortem of cybermonklabs/legion#3142, packages/dispatch/e2e/fixtures/
// acme-1098-premortem.json): a verdict, risk 0, the numbered risks under one heading, and the two
// closing sections that go into the lens's verdict after the document's own. Each risk carries an
// early warning and a prevention, each a list item that opens with its label in bold.
const (
	premortemVerdictHeading    = "Verdict"
	premortemRisksHeading      = "The ten ways it goes wrong"
	premortemWorldClassHeading = "What a world-class implementation looks like"
	premortemFirstSliceHeading = "The smallest first slice that proves the model"
	premortemEarlyWarningLabel = "Early warning:"
	premortemPreventionLabel   = "Prevention:"
)

var (
	// premortemRiskZero is the heading of a risk the document numbers in words, "Risk 0, ...".
	premortemRiskZero = regexp.MustCompile(`^Risk (\d+)\b`)
	// premortemNumberedRisk is the heading of a numbered risk, "1\. Live-data migration: ...".
	premortemNumberedRisk = regexp.MustCompile(`^(\d+)\\?[.)][ \t]`)
	// premortemListItem is a line that opens a list item.
	premortemListItem = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d+[.)])[ \t]`)
)

// premortemRisk is one risk a pre-mortem holds: its number, its heading as the document writes it,
// and the text of its early warning and its prevention.
type premortemRisk struct {
	number                            int
	heading, earlyWarning, prevention string
}

// premortem is what a pre-mortem document holds: its verdict, its risks in the order of their
// numbers, and its two closing sections, each word for word.
type premortem struct {
	verdict, worldClass, firstSlice string
	risks                           []premortemRisk
}

// lensVerdict is the verdict of the lens a conversion writes: the document's verdict, then each
// closing section under its own heading, word for word.
func (p premortem) lensVerdict() string {
	return p.verdict + "\n\n## " + premortemWorldClassHeading + "\n\n" + p.worldClass +
		"\n\n## " + premortemFirstSliceHeading + "\n\n" + p.firstSlice
}

// held is the numbers of the risks the document holds, as a refusal names them: "0 to 10", or each
// number where they are not one run.
func (p premortem) held() string {
	numbers := make([]string, len(p.risks))
	run := true
	for index, risk := range p.risks {
		numbers[index] = strconv.Itoa(risk.number)
		run = run && risk.number == p.risks[0].number+index
	}
	if run && len(p.risks) > 1 {
		return numbers[0] + " to " + numbers[len(numbers)-1]
	}
	return strings.Join(numbers, ", ")
}

// risk is the risk the document numbers number, and false where it holds none.
func (p premortem) risk(number int) (premortemRisk, bool) {
	index := slices.IndexFunc(p.risks, func(risk premortemRisk) bool { return risk.number == number })
	if index < 0 {
		return premortemRisk{}, false
	}
	return p.risks[index], true
}

// documentHeading is one heading of a document: its line, its level and its text.
type documentHeading struct {
	line, level int
	text        string
}

// codeFence is the fence a line opens or closes a fenced code block with (three or more
// backticks or tildes, at most three spaces in), else "". A heading inside such a block is the
// code's own text.
func codeFence(line string) string {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return ""
	}
	for _, marker := range []string{"```", "~~~"} {
		if strings.HasPrefix(trimmed, marker) {
			run := 0
			for run < len(trimmed) && trimmed[run] == marker[0] {
				run++
			}
			return trimmed[:run]
		}
	}
	return ""
}

// fenceAfter is the fence a fenced code block stands open under once line is read, where fenced is
// the one it stood open under before ("" for none), and whether line is a fence line, which is the
// block's own and no text of the document's: a fence line opens a block where none is open, and
// closes the open one where it is a fence of the same marker at least as long.
func fenceAfter(fenced, line string) (string, bool) {
	fence := codeFence(line)
	switch {
	case fence == "":
		return fenced, false
	case fenced == "":
		return fence, true
	case strings.HasPrefix(fence, fenced[:1]) && len(fence) >= len(fenced):
		return "", true
	}
	return fenced, true
}

// markdownHeading is a line's ATX heading level and title, or level 0 for a line that is no
// heading: one to six `#` and a space, the title being the rest of the line trimmed, closing
// hashes and all.
func markdownHeading(line string) (int, string) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, ""
	}
	return level, strings.TrimSpace(line[level:])
}

// parsePremortem reads a pre-mortem's markdown: the verdict, under the level-2 heading that opens
// with "Verdict"; risk 0, under the level-2 heading "Risk 0, ..."; each numbered risk, under a
// level-3 heading "<n>\. ..." beneath "The ten ways it goes wrong"; and the two closing sections,
// each under its level-2 heading. A section runs to the next heading of its level or above, and its
// text is its lines word for word, without the blank lines around them. Headings and fenced code
// blocks are read line by line (markdownHeading, fenceAfter), so a heading inside a fenced code
// block is the code's own text. A byte order mark the markdown starts with is dropped before its
// first line is read, as the browser's reader drops it, so a heading or a fence on that line opens
// what it opens without the mark; a second mark is that line's first character. A section
// missing, a risk numbered twice, and a risk without its early warning or its prevention are
// refused, naming what is wrong.
func parsePremortem(markdown string) (premortem, error) {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	lines := strings.Split(strings.ReplaceAll(unmarked, "\r\n", "\n"), "\n")
	var headings []documentHeading
	fenced := ""
	for index, line := range lines {
		var fenceLine bool
		if fenced, fenceLine = fenceAfter(fenced, line); fenceLine || fenced != "" {
			continue
		}
		if level, title := markdownHeading(line); level > 0 {
			headings = append(headings, documentHeading{line: index, level: level, text: title})
		}
	}
	// section is the text under the heading at headings[at], to the next heading of its level or
	// above.
	section := func(at int) []string {
		end := len(lines)
		for _, next := range headings[at+1:] {
			if next.level <= headings[at].level {
				end = next.line
				break
			}
		}
		return lines[headings[at].line+1 : end]
	}

	var document premortem
	var found struct{ verdict, worldClass, firstSlice bool }
	// inRisks is whether the heading read is under "The ten ways it goes wrong", which a heading
	// of its level or above closes.
	inRisks := false
	addRisk := func(number int, heading string, body []string) error {
		if _, held := document.risk(number); held {
			return fmt.Errorf("it numbers two risks %d", number)
		}
		earlyWarning, held := listItemText(body, premortemEarlyWarningLabel)
		if !held {
			return fmt.Errorf("risk %d (%s) holds no list item opening with **%s**", number, heading, premortemEarlyWarningLabel)
		}
		prevention, held := listItemText(body, premortemPreventionLabel)
		if !held {
			return fmt.Errorf("risk %d (%s) holds no list item opening with **%s**", number, heading, premortemPreventionLabel)
		}
		document.risks = append(document.risks, premortemRisk{
			number: number, heading: heading, earlyWarning: earlyWarning, prevention: prevention,
		})
		return nil
	}
	for at, heading := range headings {
		if heading.level <= 2 {
			inRisks = false
		}
		switch {
		case heading.level == 2 && strings.HasPrefix(heading.text, premortemVerdictHeading):
			document.verdict, found.verdict = sectionText(section(at)), true
		case heading.level == 2 && heading.text == premortemWorldClassHeading:
			document.worldClass, found.worldClass = sectionText(section(at)), true
		case heading.level == 2 && heading.text == premortemFirstSliceHeading:
			document.firstSlice, found.firstSlice = sectionText(section(at)), true
		case heading.level == 2 && heading.text == premortemRisksHeading:
			inRisks = true
		case heading.level == 2 && premortemRiskZero.MatchString(heading.text):
			number, err := strconv.Atoi(premortemRiskZero.FindStringSubmatch(heading.text)[1])
			if err != nil {
				return premortem{}, fmt.Errorf("the heading %q numbers no risk: %w", heading.text, err)
			}
			if err := addRisk(number, heading.text, section(at)); err != nil {
				return premortem{}, err
			}
		case heading.level == 3 && inRisks && premortemNumberedRisk.MatchString(heading.text):
			number, err := strconv.Atoi(premortemNumberedRisk.FindStringSubmatch(heading.text)[1])
			if err != nil {
				return premortem{}, fmt.Errorf("the heading %q numbers no risk: %w", heading.text, err)
			}
			if err := addRisk(number, heading.text, section(at)); err != nil {
				return premortem{}, err
			}
		}
	}
	switch {
	case !found.verdict || blankText(document.verdict):
		return premortem{}, fmt.Errorf("it holds no section under a heading opening with %q", "## "+premortemVerdictHeading)
	case !found.worldClass || blankText(document.worldClass):
		return premortem{}, fmt.Errorf("it holds no section under %q", "## "+premortemWorldClassHeading)
	case !found.firstSlice || blankText(document.firstSlice):
		return premortem{}, fmt.Errorf("it holds no section under %q", "## "+premortemFirstSliceHeading)
	case len(document.risks) == 0:
		return premortem{}, errors.New(`it holds no risk: neither a "## Risk 0, ..." section nor a numbered risk under "## ` + premortemRisksHeading + `"`)
	}
	slices.SortFunc(document.risks, func(a, b premortemRisk) int { return a.number - b.number })
	return document, nil
}

// sectionText is the lines of a section word for word, joined, without the blank lines that open
// and close it.
func sectionText(lines []string) string {
	start, end := 0, len(lines)
	for start < end && blankText(lines[start]) {
		start++
	}
	for end > start && blankText(lines[end-1]) {
		end--
	}
	return strings.Join(lines[start:end], "\n")
}

// listItemText is the text of the list item in lines that opens with label in bold - `- **Early
// warning:** text` - after the label, with the lines that continue the item beneath it, each
// without its indent; false where no item opens with label.
func listItemText(lines []string, label string) (string, bool) {
	for index, line := range lines {
		marker := premortemListItem.FindString(line)
		if marker == "" {
			continue
		}
		item := strings.TrimLeft(line[len(marker):], " \t")
		var rest string
		switch {
		case strings.HasPrefix(item, "**"+label+"**"):
			rest = item[len("**"+label+"**"):]
		case strings.HasPrefix(item, "__"+label+"__"):
			rest = item[len("__"+label+"__"):]
		default:
			continue
		}
		text := []string{strings.TrimSpace(rest)}
		for _, next := range lines[index+1:] {
			if level, _ := markdownHeading(next); level > 0 || blankText(next) || premortemListItem.MatchString(next) {
				break
			}
			text = append(text, strings.TrimSpace(next))
		}
		return strings.Join(text, "\n"), true
	}
	return "", false
}

// premortemSource is the document a conversion reads: its id, its store address (the ref_key a
// tuple names it by), its dispatch:// address, whether it is retired, and its newest version's
// number and markdown.
type premortemSource struct {
	id, refKey, address string
	retired             bool
	version             int
	markdown            string
}

// readPremortemSource reads the newest version of the document slug of the issue key. A document
// an earlier build's delete marked is refused as every route keyed by the document refuses it
// (artifactDeletedError), wrapped in a PremortemDocumentError, before its text is read for
// anything. No route of this build writes or clears the mark, so the mark read is the one that
// stands as the conversion runs.
func readPremortemSource(ctx context.Context, tx pgx.Tx, key, slug string) (premortemSource, error) {
	source := premortemSource{refKey: graphstore.ArtifactRefKey(key, "", "", slug)}
	var markdown *string
	var kind string
	var primary bool
	var document model.Artifact
	var deletedAt *time.Time
	var deletedBy []byte
	err := tx.QueryRow(ctx, `
		select a.id::text, a.kind, a.is_primary, a.slug, a.name, ad.deleted_at, ad.deleted_by,
		       exists (select 1 from artifact_retirements r where r.artifact_id = a.id),
		       v.number, v.markdown
		from artifacts a join artifact_versions v on v.artifact_id = a.id
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.ref_key = $1 and a.issue_key = $2
		order by v.number desc limit 1
	`, source.refKey, key).Scan(&source.id, &kind, &primary, &document.Slug, &document.Name, &deletedAt, &deletedBy,
		&source.retired, &source.version, &markdown)
	if errors.Is(err, pgx.ErrNoRows) {
		return premortemSource{}, &PremortemDocumentError{Missing: true, Problem: fmt.Sprintf("%s holds no document %q", key, slug)}
	}
	if err != nil {
		return premortemSource{}, fmt.Errorf("read the document %s: %w", source.refKey, err)
	}
	if document.DeletedAt, document.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return premortemSource{}, fmt.Errorf("decode the actor that deleted the document %s: %w", source.refKey, err)
	}
	if deleted := artifactDeletedError(document); deleted != nil {
		return premortemSource{}, &PremortemDocumentError{Problem: deleted.Error(), deleted: deleted}
	}
	source.address = refs.ArtifactRef(&key, "", nil, slug, kind, primary)
	if markdown == nil {
		return premortemSource{}, &PremortemDocumentError{Problem: fmt.Sprintf(
			"%s is a file and holds no markdown: a pre-mortem is a markdown document", source.address)}
	}
	source.markdown = *markdown
	return source, nil
}

// premortemCheck is one check block an entry of the map names, resolved: its node, and the kind
// and the id a prevented_by tuple names it by (farEndOf).
type premortemCheck struct {
	node model.GraphNode
	end  storedEnd
}

// premortemPrevention is the checks one entry of the map names, resolved, and the entry's position
// in the map, from 1.
type premortemPrevention struct {
	entry    PremortemEntry
	position int
	checks   []premortemCheck
}

// checkPremortemMap holds the map to the document and resolves the checks it names, read for who:
// one entry for each risk the document holds, each naming a risk it holds, once, with a reason and
// with check addresses each named once, each a check block that is not gone and that who may see
// (premortemChecks). The first entry that breaks one of those, in the map's order, is refused, and
// then the first risk no entry names; each is a PremortemMapError. A check of a document whose block
// index is owed is no check the map can name while the index is owed: its entry's
// PremortemMapError wraps the check's 409 BLOCK_INDEX_OWED. It answers each entry by its risk's
// number. That each check stands in the issue's project is the store's rule, which the write holds
// (refusedPrevention).
func checkPremortemMap(ctx context.Context, q store.Queryer, who model.Actor, document premortem, entries []PremortemEntry) (map[int]premortemPrevention, error) {
	checks, owed, err := premortemChecks(ctx, q, who, entries)
	if err != nil {
		return nil, err
	}
	resolved := make(map[int]premortemPrevention, len(entries))
	for index, entry := range entries {
		refused := func(format string, args ...any) error {
			return &PremortemMapError{Entry: index + 1, Risk: entry.Risk, Problem: fmt.Sprintf(format, args...)}
		}
		if blankText(entry.Reason) {
			return nil, refused("the reason is blank: an entry says why its checks prevent the risk, or why none does")
		}
		for at, address := range entry.Checks {
			if blankText(address) {
				return nil, refused("check %d is blank: a check is the dispatch:// address of a check block", at+1)
			}
			if slices.Index(entry.Checks, address) != at {
				return nil, refused("it names the check %s twice", address)
			}
		}
		if _, held := document.risk(entry.Risk); !held {
			return nil, refused("the document holds no risk %d: it holds risks %s", entry.Risk, document.held())
		}
		if first, named := resolved[entry.Risk]; named {
			return nil, refused("risk %d has an entry already, entry %d: a risk takes one entry", entry.Risk, first.position)
		}
		prevention := premortemPrevention{entry: entry, position: index + 1}
		for _, address := range entry.Checks {
			if refusal, held := owed[address]; held {
				return nil, &PremortemMapError{Entry: index + 1, Risk: entry.Risk, Problem: refusal.Error(), refusal: refusal}
			}
			check, found := checks[address]
			if !found {
				return nil, refused("%s names no check block that is not gone", address)
			}
			prevention.checks = append(prevention.checks, check)
		}
		resolved[entry.Risk] = prevention
	}
	for _, risk := range document.risks {
		if _, named := resolved[risk.number]; !named {
			return nil, &PremortemMapError{Risk: risk.number, Problem: fmt.Sprintf(
				"every risk the document holds takes one entry, its checks or none, and %q has none", risk.heading)}
		}
	}
	return resolved, nil
}

// premortemChecks is each check block the addresses of entries name, by its address, read through
// the read registry with who's visibility (decodeNodeAddress, then refs.Nodes), as the lens read
// reads its node: a block of any issue's document, since a risk of one issue may be prevented by
// a check of another; that the check stands in the risk's project is the store's to hold when the
// conversion writes (refusedPrevention), as it holds the pointer route's. Each address is read
// once, however many entries name it: one read names which of the documents the addresses name
// owe their block index (owedDocuments), and every other address is read at once, in one read of
// the registry and one read of the blocks' types. An address that decodes to no document block, a
// block no current version holds, one who may not see, one that is gone and one that is no check
// are all absent, alike, so the answer tells nothing of a node who may not see.
//
// Only a block of a document that read names is read on its own (owedBlock), and joins the read at
// once where owedBlock finds the index no longer owed: no check of such a document resolves while
// its index is owed, since only a decision or a reading resolves through its node
// (refs.OwedBlockNode), so each address naming a block of such a document who may see is
// answered in owed, by address, with its 409 BLOCK_INDEX_OWED: a block who may not see in it too,
// as a block id the document does not hold is. A decision or a reading who may see is no check,
// and a block of a document who may not see is none either, so both are absent.
func premortemChecks(ctx context.Context, q store.Queryer, who model.Actor, entries []PremortemEntry) (map[string]premortemCheck, map[string]error, error) {
	named := map[string]refs.Target{}
	var targets []refs.Target
	for _, entry := range entries {
		for _, address := range entry.Checks {
			if _, read := named[address]; read {
				continue
			}
			kind, id, ok := decodeNodeAddress(address)
			if !ok || kind != refs.BlockNodeKind {
				continue
			}
			target := refs.Target{Kind: kind, ID: id}
			named[address] = target
			if !slices.Contains(targets, target) {
				targets = append(targets, target)
			}
		}
	}
	checks := make(map[string]premortemCheck, len(named))
	owed := map[string]error{}
	owing, err := owedDocuments(ctx, q, targets)
	if err != nil {
		return nil, nil, err
	}
	refusals := map[refs.Target]error{}
	indexed := make([]refs.Target, 0, len(targets))
	for _, target := range targets {
		if document, _, addressed := strings.Cut(target.ID, "#"); !addressed || !slices.Contains(owing, document) {
			indexed = append(indexed, target)
			continue
		}
		_, _, isOwed, err := owedBlock(ctx, q, who, "", target.ID)
		var refusal *apiError
		switch {
		case errors.As(err, &refusal) && refusal.code == apicode.BlockIndexOwed:
			refusals[target] = refusal
		case err != nil:
			return nil, nil, err
		case !isOwed:
			indexed = append(indexed, target)
		}
	}
	for address, target := range named {
		if refusal, refused := refusals[target]; refused {
			owed[address] = refusal
		}
	}
	if len(indexed) == 0 {
		return checks, owed, nil
	}
	nodes, err := refs.Nodes(ctx, q, who, indexed)
	if err != nil {
		return nil, nil, err
	}
	standing := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if node.State != graphstore.StateGone {
			standing = append(standing, node.ID)
		}
	}
	rows, err := q.Query(ctx, `select node_id from document_blocks where node_id = any($1) and type = $2`, standing, graphstore.BlockTypeCheck)
	if err != nil {
		return nil, nil, fmt.Errorf("read the types of the blocks the map names: %w", err)
	}
	typed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, fmt.Errorf("read the types of the blocks the map names: %w", err)
	}
	for address, target := range named {
		if node, found := nodes[target]; found && node.State != graphstore.StateGone && slices.Contains(typed, node.ID) {
			checks[address] = premortemCheck{node: node, end: farEndOf(node, address)}
		}
	}
	return checks, owed, nil
}

// errPremortemPlanChanged abandons an open whose unlocked discovery is no longer
// the set the owner locks protect. Only this error requests a fresh transaction;
// an unplanned batch is a programming error, not a retry signal.
var errPremortemPlanChanged = errors.New("the pre-mortem conversion plan changed before its owner locks were taken")

type premortemConversionPlan struct {
	source      premortemSource
	document    premortem
	documentErr error
	lensID      string
	riskIDs     []string
	retractions []graphstore.Tuple
	nodes       []store.GraphNode
	at          time.Time
}

// planPremortemConversion discovers every node the conversion writes without
// taking a lock. The locked read below remains the source of validation and of
// the report. RetirementPreventions is also the retirement's own retraction read.
// A document it finds no row of is refused as the conversion refuses it: an issue
// no row holds, in the words the route's hidden-document answer mirrors
// (missingDocumentAnswer), else a slug the issue holds no document under.
func planPremortemConversion(ctx context.Context, tx pgx.Tx, key, slug string, actor model.Actor) (premortemConversionPlan, error) {
	source, err := readPremortemSource(ctx, tx, key, slug)
	if missing := (*PremortemDocumentError)(nil); errors.As(err, &missing) && missing.Missing {
		if _, _, issueErr := issueStatus(ctx, key, pooledOwnerRead(tx)); errors.Is(issueErr, pgx.ErrNoRows) {
			return premortemConversionPlan{}, &PremortemDocumentError{Missing: true, Problem: fmt.Sprintf("no issue %s holds a document %q", key, slug)}
		} else if issueErr != nil {
			return premortemConversionPlan{}, fmt.Errorf("read the issue %s: %w", key, issueErr)
		}
	}
	if err != nil {
		return premortemConversionPlan{}, err
	}
	plan := premortemConversionPlan{source: source}
	moved, err := graphstore.CurrentOut(ctx, tx, graphstore.KindArtifact, source.refKey, []string{graphstore.TupleMovedTo})
	if err != nil {
		return plan, err
	}
	if len(moved) != 0 || source.retired {
		return plan, nil
	}
	plan.document, plan.documentErr = parsePremortem(source.markdown)
	if plan.documentErr != nil {
		// The locked read reports the document refusal, so this plan stays empty.
		return plan, nil
	}
	plan.lensID = uuid.NewString()
	plan.riskIDs = make([]string, len(plan.document.risks))
	for index := range plan.riskIDs {
		plan.riskIDs[index] = uuid.NewString()
	}
	// Every new reasoning node has the same project-visible recorded author.
	// AuthorFacts supplies both author rows and alias tuple from-ends, including
	// a proved session beside a person author. Do not duplicate that derivation.
	authors, facts, _ := graphstore.AuthorFacts(graphstore.KindLens, plan.lensID, actor, time.Time{}, graphstore.NoEvent)
	plan.retractions, err = docs.RetirementPreventions(ctx, tx, source.id, source.refKey, time.Time{}, actor)
	if err != nil {
		return plan, err
	}
	plan.nodes = make([]store.GraphNode, 0, 2+len(plan.riskIDs)+len(authors)+len(facts)+len(plan.retractions))
	plan.nodes = append(plan.nodes, store.GraphNode{Kind: graphstore.KindArtifact, ID: source.refKey},
		store.GraphNode{Kind: graphstore.KindLens, ID: plan.lensID})
	for _, id := range plan.riskIDs {
		plan.nodes = append(plan.nodes, store.GraphNode{Kind: graphstore.KindRisk, ID: id})
	}
	for _, node := range authors {
		plan.nodes = append(plan.nodes, store.GraphNode{Kind: node.Kind, ID: node.ID})
	}
	for _, tuple := range facts {
		plan.nodes = append(plan.nodes, store.GraphNode{Kind: tuple.FromKind, ID: tuple.FromID})
	}
	for _, tuple := range plan.retractions {
		plan.nodes = append(plan.nodes, store.GraphNode{Kind: tuple.FromKind, ID: tuple.FromID})
	}
	return plan, nil
}

func (p *premortemConversionPlan) open(ctx context.Context, tx pgx.Tx, actor model.Actor) error {
	if len(p.nodes) == 0 {
		return nil
	}
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(actor)); err != nil {
		return err
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, node := range p.nodes {
			b.RegisterGraphNode(node.Kind, node.ID)
		}
		// This is the real conversion timestamp, not a statement added only to
		// force an open. It shares the first batch with the complete declaration.
		b.Queue("", `select now()`).QueryRow(func(row pgx.Row) error { return row.Scan(&p.at) })
		return nil
	})
}

func (p *premortemConversionPlan) revalidatePreventions(ctx context.Context, tx pgx.Tx, actor model.Actor) error {
	if len(p.nodes) == 0 {
		return nil
	}
	current, err := docs.RetirementPreventions(ctx, tx, p.source.id, p.source.refKey, p.at, actor)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(p.retractions, current, func(a, b graphstore.Tuple) bool {
		return a.FromKind == b.FromKind && a.FromID == b.FromID && a.ToKind == b.ToKind && a.ToID == b.ToID
	}) {
		return errPremortemPlanChanged
	}
	return nil
}

// premortemConversionAttempts counts the initial transaction and any replanned attempts.
const premortemConversionAttempts = 3

// RunPremortemConversion is the shared entry for the route and the command. It
// owns one READ COMMITTED transaction per attempt, up to three attempts in all,
// retrying only changed discovery in a fresh transaction, never by widening an
// already-open plan. A dry run executes every write in a top-level store-owned
// rollback-only transaction, rolls it back and returns no event. A successful
// non-dry attempt commits before returning its events for publication.
func RunPremortemConversion(ctx context.Context, pool *store.Pool, proving, recorded model.Actor, key, slug string, entries []PremortemEntry, dryRun bool) (PremortemReport, []model.Event, error) {
	if dryRun {
		ctx = store.WithRollbackOnly(ctx)
	}
	// Only changed discovery retries, within this total number of attempts.
	for range premortemConversionAttempts {
		report, events, err := runPremortemAttempt(ctx, pool, proving, recorded, key, slug, entries, dryRun)
		if !errors.Is(err, errPremortemPlanChanged) {
			return report, events, err
		}
	}
	return PremortemReport{}, nil, errPremortemPlanChanged
}

func runPremortemAttempt(ctx context.Context, pool *store.Pool, proving, recorded model.Actor, key, slug string, entries []PremortemEntry, dryRun bool) (PremortemReport, []model.Event, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return PremortemReport{}, nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	report, events, err := ConvertPremortem(ctx, tx, proving, recorded, key, slug, entries, dryRun)
	if err != nil {
		return PremortemReport{}, nil, err
	}
	if dryRun {
		if err := tx.Rollback(ctx); err != nil {
			return PremortemReport{}, nil, fmt.Errorf("roll the dry run back: %w", err)
		}
	} else if err := tx.Commit(ctx); err != nil {
		return PremortemReport{}, nil, err
	}
	return report, events, nil
}

// ConvertPremortem is the one-transaction body of RunPremortemConversion. It converts the
// pre-mortem document slug of the issue key into nodes in tx, as the credential proving that
// proved the caller and the actor recorded the write records (reasoningWrite).
//
// Before locking, it discovers the document, lens, risks, author rows and
// retirement retractions as one complete union. It takes the issue owner and
// every check document owner together (lockReasoningOwners), then opens that
// complete union before any graph-node row lock. It rereads the source and
// retractions under these locks. A changed read abandons the attempt;
// RunPremortemConversion replans it. The locked read takes the newest version. A
// document whose address carries a moved_to tuple already is converted: the call answers that
// lens, AlreadyConverted, and writes nothing. Otherwise it parses the document (parsePremortem),
// holds entries to it (checkPremortemMap), retires the document and moves its address to the lens
// (retireConvertedDocument), and then writes, through writeReasoningNodes at graphstore.NoEvent,
// one lens of kind pre-mortem under the issue's node, whose verdict is the document's verdict
// followed by its two closing sections, and under it one risk for each risk of the document in
// the order of their numbers, each with its heading, its early warning and its prevention and a
// prevented_by tuple to each check its entry names. It answers the report and the events the
// conversion appended - the document.retired of the retirement - which the caller publishes once
// tx commits.
//
// The document is retired before the risks are written so that the store holds their
// prevented_by tuples to the document as it will stand: nobody runs a retired document's checks,
// so an entry naming a check the document itself holds is refused by the store's rule as any
// check of a retired document is (graphstore's pointerRules), rather than written and then
// retracted by the retirement that follows (docs.RetireDocument), which would answer the caller a
// pointer the store no longer holds (spec requirement r-premortem-nodes).
//
// With dryRun, tx must be a top-level transaction begun with store.WithRollbackOnly.
// Every write and store validation runs normally, with no savepoint. The caller
// rolls tx back; Commit cannot seal or commit it. The report names no new address
// and returns no event.
//
// A map the document refuses is a PremortemMapError, and a document that is none, deleted, no
// pre-mortem, or retired by anything but a conversion a PremortemDocumentError; each is refused
// before anything is written. An entry naming a check of another project than the issue's, a
// check of a retired document, or a check of the document the conversion retires, is refused by
// the store's rule as the write runs, in a dry run as in a real one, and answered as the
// PremortemMapError of that entry, wrapping the store's graphstore.ErrInvalidPointer
// (refusedPrevention); the write it refused belongs to tx, which the caller rolls back on that
// error, so nothing remains and the document stays unretired.
func ConvertPremortem(ctx context.Context, tx pgx.Tx, proving, recorded model.Actor, key, slug string, entries []PremortemEntry, dryRun bool) (PremortemReport, []model.Event, error) {
	if dryRun && !store.RollbackOnly(tx) {
		return PremortemReport{}, nil, errors.New("a pre-mortem dry run requires a top-level store rollback-only transaction")
	}
	plan, err := planPremortemConversion(ctx, tx, key, slug, recorded)
	if err != nil {
		return PremortemReport{}, nil, err
	}
	var checks []string
	for _, entry := range entries {
		checks = append(checks, entry.Checks...)
	}
	if err := lockReasoningOwners(ctx, tx, key, checks); err != nil {
		return PremortemReport{}, nil, fmt.Errorf("take the owner locks of %s and of the documents of the checks its map names: %w", key, err)
	}
	if err := plan.open(ctx, tx, recorded); err != nil {
		return PremortemReport{}, nil, err
	}
	source, err := readPremortemSource(ctx, tx, key, slug)
	if err != nil {
		return PremortemReport{}, nil, err
	}
	if source.id != plan.source.id || source.version != plan.source.version ||
		source.retired != plan.source.retired || source.markdown != plan.source.markdown {
		return PremortemReport{}, nil, errPremortemPlanChanged
	}
	if err := plan.revalidatePreventions(ctx, tx, recorded); err != nil {
		return PremortemReport{}, nil, err
	}
	report := PremortemReport{
		Document: PremortemDocument{Address: source.address, ID: source.id, Version: source.version},
		DryRun:   dryRun,
		Lens:     PremortemLens{Kind: graphstore.LensKindPreMortem, On: "dispatch://" + key},
		Risks:    []PremortemRisk{},
	}
	moved, err := graphstore.CurrentOut(ctx, tx, graphstore.KindArtifact, source.refKey, []string{graphstore.TupleMovedTo})
	if err != nil {
		return PremortemReport{}, nil, err
	}
	if len(moved) > 0 {
		lens := "dispatch://" + moved[0].ToKind + "/" + moved[0].ToID
		report.AlreadyConverted, report.Lens.Address, report.Document.MovedTo = true, &lens, &lens
		report.Summary = fmt.Sprintf("%s is already converted into the pre-mortem lens %s, so nothing was written; "+
			"GET /api/v1/lenses?on=%s reads that lens with its risks.", source.address, lens, lens)
		return report, nil, nil
	}
	if source.retired {
		return PremortemReport{}, nil, &PremortemDocumentError{Problem: fmt.Sprintf(
			"%s is retired, and no conversion moved its address to a lens: a retired document takes no conversion", source.address)}
	}
	document, err := plan.document, plan.documentErr
	if err != nil {
		return PremortemReport{}, nil, &PremortemDocumentError{Problem: fmt.Sprintf(
			"%s (version %d) is no pre-mortem this conversion reads: %v", source.address, source.version, err)}
	}
	reader := proving.Recorded()
	preventions, err := checkPremortemMap(ctx, tx, reader, document, entries)
	if err != nil {
		return PremortemReport{}, nil, err
	}
	kind, err := lensKindNamed(ctx, tx, reader, graphstore.LensKindPreMortem)
	if err != nil {
		return PremortemReport{}, nil, err
	}
	at := plan.at.UTC()
	lensID, verdict := plan.lensID, document.lensVerdict()
	nodes := []reasoningNode{newLens(lensID, kind.ID, storedEnd{kind: graphstore.KindIssue, id: key}, "", &verdict)}
	report.Lens.Verdict = &verdict
	for index, risk := range document.risks {
		id, prevention := plan.riskIDs[index], preventions[risk.number]
		written := PremortemRisk{
			Number:      risk.number,
			riskTexts:   riskTexts{Heading: risk.heading, EarlyWarning: risk.earlyWarning, Prevention: risk.prevention},
			PreventedBy: make([]string, 0, len(prevention.checks)), Reason: prevention.entry.Reason,
		}
		checks := make([]storedEnd, len(prevention.checks))
		for index, check := range prevention.checks {
			checks[index] = check.end
			written.PreventedBy = append(written.PreventedBy, check.node.Ref)
		}
		node := newRisk(id, storedEnd{kind: graphstore.KindLens, id: lensID}, "", risk.heading, risk.earlyWarning, risk.prevention, checks...)
		if !dryRun {
			address := refs.StoreRef(graphstore.KindRisk, id)
			written.Address = &address
		}
		nodes = append(nodes, node)
		report.Risks = append(report.Risks, written)
	}

	lens := refs.StoreRef(graphstore.KindLens, lensID)
	retired, err := retireConvertedDocument(ctx, tx, source, key, lensID, lens, at, recorded)
	if err == nil {
		_, err = writeReasoningNodes(ctx, tx, reasoningWrite{
			reasoningCaller: reasoningCaller{proving: proving, recorded: recorded}, issue: key, at: at, nodes: nodes,
		})
	}
	if err != nil {
		return PremortemReport{}, nil, refusedPrevention(err, document, preventions)
	}
	if dryRun {
		report.Summary = fmt.Sprintf("Dry run, nothing written: converting %s (version %d) writes one pre-mortem lens "+
			"under %s with %d risks, retires the document and moves its address to that lens.",
			source.address, source.version, key, len(report.Risks))
		return report, nil, nil
	}
	report.Lens.Address, report.Document.MovedTo = &lens, &lens
	report.Summary = fmt.Sprintf("Converted %s (version %d) into the pre-mortem lens %s under %s, with %d risks; "+
		"the document is retired and its address moves to the lens.", source.address, source.version, lens, key, len(report.Risks))
	return report, []model.Event{retired}, nil
}

// retireConvertedDocument retires source, the document of the issue key the conversion writes the
// lens lensID, at lens, in the place of, as actor, at the transaction's own time at, before that
// lens and its risks are written (ConvertPremortem). It appends the moved_to tuple from the
// document's own address - the store's form of `dispatch://<KEY>/artifact/<slug>`, kind artifact
// at its ref_key, as a tuple names a document (farEndOf) - to the lens, through
// writeReasoningPointer at graphstore.NoEvent, so the readers of a move (graphstore.MovedTo: GET
// /api/v1/references?to= and refs.Closure) answer the document's old address with the lens. Then
// it retires the document through docs.RetireDocument, the one retire path, whose reason names the
// lens, "converted into the pre-mortem lens <lens>", and answers the document.retired event that
// retirement appended.
func retireConvertedDocument(ctx context.Context, tx pgx.Tx, source premortemSource, key, lensID, lens string, at time.Time, actor model.Actor) (model.Event, error) {
	if err := writeReasoningPointer(ctx, tx, reasoningPointer{issue: key, action: pointerAppend, pointer: graphstore.Tuple{
		FromKind: graphstore.KindArtifact, FromID: source.refKey, Kind: graphstore.TupleMovedTo, ToKind: graphstore.KindLens, ToID: lensID,
		At: at.UTC(), Who: actor, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		return model.Event{}, err
	}
	retirement, err := docs.RetireDocument(ctx, tx, source.id, actor, "converted into the pre-mortem lens "+lens)
	if err != nil {
		return model.Event{}, fmt.Errorf("retire %s: %w", source.address, err)
	}
	return retirement.Event, nil
}

// refusedPrevention is err as the entry of the map it refuses, where err is the store's refusal of
// a risk's prevented_by at a check of another project than the risk's or of a retired document,
// the document the conversion retires among them (graphstore's pointerRules): the
// PremortemMapError of the entry of the first risk, in the order the conversion writes them, whose
// entry names that check - the store holds a write's tuples in its order and refuses the first
// that breaks its rule - wrapping the refusal with the check named by its address (refusalNamed).
// Any other err it answers as it is.
func refusedPrevention(err error, document premortem, preventions map[int]premortemPrevention) error {
	for _, risk := range document.risks {
		prevention := preventions[risk.number]
		for _, check := range prevention.checks {
			if refusal, named := refusalNamed(err, namedEnd{storedEnd: check.end, address: check.node.Ref}); named {
				return &PremortemMapError{Entry: prevention.position, Risk: risk.number, Problem: refusal.Error(), refusal: refusal}
			}
		}
	}
	return err
}

// --- POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert ------------------------------

const premortemConvertRoute = http.MethodPost + " /api/v1/issues/{key}/artifacts/{slug}/premortem-convert"

// premortemConvertInput is the body of a conversion.
type premortemConvertInput struct {
	Actor *model.Actor `json:"actor"`
	// PreventedBy is the map from each risk of the document to the checks that prevent it, one
	// entry {risk, checks, reason} for each risk the document holds, checks empty for none. The
	// handler reads each entry on its own (decodePremortemEntries), so an entry of the wrong shape
	// is refused by its position.
	PreventedBy json.RawMessage `json:"prevented_by" required:"true"`
	// DryRun answers what the conversion would write, and writes nothing.
	DryRun bool `json:"dry_run"`
}

// premortemEntryInput is one entry of prevented_by as the route reads it, each member a pointer so
// a member the entry leaves out is told from its zero value.
type premortemEntryInput struct {
	Risk   *int      `json:"risk"`
	Checks *[]string `json:"checks"`
	Reason *string   `json:"reason"`
}

// premortemEntryShape is the shape of an entry as a refusal of another names it.
const premortemEntryShape = `{"risk": <the risk's number>, "checks": [<check address>, ...], "reason": "<text>"}, with checks [] for none`

// decodePremortemEntries reads prevented_by entry by entry: a body that leaves it out, or holds no
// list there, and an entry that is no object of the three members, holds another member, or holds
// a member of the wrong type, are refused, naming the entry by its position from 1 and the risk it
// names where that could be read. It answers the refusal's words, empty for a map it reads whole.
func decodePremortemEntries(raw json.RawMessage) ([]PremortemEntry, string) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, "prevented_by is required: one entry " + premortemEntryShape + " for each risk the document holds"
	}
	var listed []json.RawMessage
	if err := json.Unmarshal(raw, &listed); err != nil {
		return nil, "prevented_by is a list of entries " + premortemEntryShape
	}
	entries := make([]PremortemEntry, 0, len(listed))
	for index, member := range listed {
		var input premortemEntryInput
		decoder := json.NewDecoder(bytes.NewReader(member))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&input)
		// A risk of the wrong type is left at its zero value, never at what the entry holds, so it
		// names the entry only where it was read.
		var mistyped *json.UnmarshalTypeError
		isMistyped := errors.As(err, &mistyped)
		named := fmt.Sprintf("prevented_by entry %d", index+1)
		if input.Risk != nil && (err == nil || !isMistyped || mistyped.Field != "risk") {
			named += fmt.Sprintf(" (risk %d)", *input.Risk)
		}
		if err != nil {
			cause := strings.TrimPrefix(err.Error(), "json: ")
			if isMistyped && mistyped.Field != "" {
				cause = fmt.Sprintf("%s holds a JSON %s", mistyped.Field, mistyped.Value)
			}
			return nil, fmt.Sprintf("%s is no entry %s: %s", named, premortemEntryShape, cause)
		}
		var missing []string
		for _, field := range []struct {
			name string
			held bool
		}{{"risk", input.Risk != nil}, {"checks", input.Checks != nil}, {"reason", input.Reason != nil}} {
			if !field.held {
				missing = append(missing, field.name)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Sprintf("%s holds no %s: an entry is %s", named, strings.Join(missing, ", "), premortemEntryShape)
		}
		entries = append(entries, PremortemEntry{Risk: *input.Risk, Checks: *input.Checks, Reason: *input.Reason})
	}
	return entries, ""
}

// convertPremortemRoute is POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert: the
// conversion of the issue's pre-mortem document {slug}, as the credential that proved the caller.
// RunPremortemConversion owns a READ COMMITTED transaction per attempt, up to
// three attempts in all, retrying only changed discovery. A dry run executes every write in a
// top-level rollback-only transaction, rolls it back and publishes no event. A successful
// non-dry attempt commits before the route publishes the document.retired event of the
// retirement and answers the report. A body that is not JSON is decodeJSON's 400 INVALID_JSON;
// a map of any other shape, and a map the document refuses, are
// 400 ARTIFACT_INPUT naming the entry by its position and its risk, or the risk no entry names; an
// entry naming a check of another project, of a retired document or of the document {slug} itself,
// which the conversion retires, is the store's 400 INVALID_POINTER, naming the entry, its risk and
// the check, in a dry run as in a real one; no document {slug} of the issue is 404
// ARTIFACT_NOT_FOUND, a document its delete marked is 410 ARTIFACT_DELETED with the mark, as every
// route keyed by the document answers it (writeHandlerError), in a dry run as in a real one, and a
// document that is no pre-mortem, or that something other than a conversion retired, 400
// ARTIFACT_INPUT; an entry naming a check of a document whose block index is owed is 409
// BLOCK_INDEX_OWED with its Retry-After, naming the entry, its risk, the document and the owed
// version. Each writes nothing, and leaves the document unretired. A document converted already
// answers 200 naming its lens and writes nothing, and so does a dry run, naming what it would
// write.
func (s *server) convertPremortemRoute(w http.ResponseWriter, r *http.Request) {
	var input premortemConvertInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	caller, ok := s.reasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	entries, refusal := decodePremortemEntries(input.PreventedBy)
	if refusal != "" {
		writeError(w, r, apicode.ArtifactInput, refusal)
		return
	}
	ctx := r.Context()
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	report, events, err := RunPremortemConversion(ctx, pool, caller.proving, caller.recorded, r.PathValue("key"), r.PathValue("slug"), entries, input.DryRun)
	var refusedMap *PremortemMapError
	var refusedDocument *PremortemDocumentError
	var deleted *artifactDeletedRefusal
	var owed *apiError
	switch {
	case errors.As(err, &refusedMap) && errors.Is(err, graphstore.ErrInvalidPointer):
		writeError(w, r, apicode.InvalidPointer, refusedMap.Error())
		return
	case errors.As(err, &refusedMap) && errors.As(err, &owed) && owed.code == apicode.BlockIndexOwed:
		s.writeHandlerError(w, r, &apiError{code: owed.code, retryAfter: owed.retryAfter, message: refusedMap.Error()})
		return
	case errors.As(err, &refusedMap):
		writeError(w, r, apicode.ArtifactInput, refusedMap.Error())
		return
	case errors.As(err, &deleted):
		s.writeHandlerError(w, r, deleted)
		return
	case errors.As(err, &refusedDocument) && refusedDocument.Missing:
		writeError(w, r, apicode.ArtifactNotFound, refusedDocument.Error())
		return
	case errors.As(err, &refusedDocument):
		writeError(w, r, apicode.ArtifactInput, refusedDocument.Error())
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, events...)
	// The report reads its lens's verdict and its risks' texts where they stand, as a write's own
	// answer does. A conversion that wrote them then stores their trees behind its commit, so for a
	// caller that asked for the trees the store finds those readings in the process's cache
	// (priorityAnswer). A dry run rolled its writes back, and a document converted already wrote
	// nothing and answers no verdict and no risk, so neither stores a tree.
	shapeBuilt(wantsDisplayTrees(r), report.shape)
	if !report.DryRun {
		s.storeDisplayTrees(ctx, r.PathValue("key"), walkedTexts(report.texts)...)
	}
	WriteJSON(w, http.StatusOK, report)
}
