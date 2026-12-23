package api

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
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/lonecr"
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
	Risk   int      `json:"risk" required:"true"`
	Checks []string `json:"checks" required:"true"`
	Reason string   `json:"reason" required:"true"`
}

// PremortemReport is what one conversion did, or with dry_run would do: the document it reads, the
// lens and the risks it writes, each risk with the checks its prevented_by tuples point at and the
// reason its entry gave. A conversion of a document converted already writes nothing and names the
// lens the document's moved_to tuple points at, with no risk.
type PremortemReport struct {
	Document         PremortemDocument `json:"document"`
	DryRun           bool              `json:"dry_run"`
	AlreadyConverted bool              `json:"already_converted"`
	Lens             PremortemLens     `json:"lens"`
	Risks            []PremortemRisk   `json:"risks"`
	Summary          string            `json:"summary"`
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

func (report *PremortemReport) texts(visit textVisit) {
	visitTreeTextOf(visit, &report.Lens.VerdictTree, report.Lens.Verdict)
	for index := range report.Risks {
		report.Risks[index].texts(visit)
	}
}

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

const (
	premortemVerdictHeading    = "Verdict"
	premortemRisksHeading      = "The ten ways it goes wrong"
	premortemWorldClassHeading = "What a world-class implementation looks like"
	premortemFirstSliceHeading = "The smallest first slice that proves the model"
	premortemEarlyWarningLabel = "Early warning:"
	premortemPreventionLabel   = "Prevention:"
)

var (
	premortemRiskZero     = regexp.MustCompile(`^Risk (\d+)\b`)
	premortemNumberedRisk = regexp.MustCompile(`^(\d+)\\?[.)][ \t]`)
	premortemListItem     = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d+[.)])[ \t]`)
)

type premortemRisk struct {
	number                            int
	heading, earlyWarning, prevention string
}

type premortem struct {
	verdict, worldClass, firstSlice string
	risks                           []premortemRisk
}

func (p premortem) lensVerdict() string {
	return p.verdict + "\n\n## " + premortemWorldClassHeading + "\n\n" + p.worldClass +
		"\n\n## " + premortemFirstSliceHeading + "\n\n" + p.firstSlice
}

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

func (p premortem) risk(number int) (premortemRisk, bool) {
	index := slices.IndexFunc(p.risks, func(risk premortemRisk) bool { return risk.number == number })
	if index < 0 {
		return premortemRisk{}, false
	}
	return p.risks[index], true
}

type documentHeading struct {
	line, level int
	text        string
}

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

type premortemSource struct {
	id, refKey, address string
	retired             bool
	version             int
	markdown            string
}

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
		       v.number, `+versions.TextOf("v")+`
		from artifacts a join artifact_versions v on v.artifact_id = a.id
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.ref_key = $1 and a.issue_key = $2
		order by v.number desc limit 1
	`, source.refKey, key).Scan(&source.id, &kind, &primary, &document.Slug, &document.Name, &deletedAt, &deletedBy,
		&source.retired, &source.version, &markdown)
	if errors.Is(err, pgx.ErrNoRows) {
		return premortemSource{}, &PremortemDocumentError{Missing: true, Problem: fmt.Sprintf("%s holds no document %q", key, lonecr.Diagnostic(slug))}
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

type premortemCheck struct {
	node model.GraphNode
	end  storedEnd
}

type premortemPrevention struct {
	entry    PremortemEntry
	position int
	checks   []premortemCheck
}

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
			unseen, err := farEndUnseen(ctx, q, kind, id)
			if err != nil {
				return nil, nil, err
			}
			if unseen {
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

// ConvertPremortem converts the pre-mortem document slug of the issue key into nodes, in the
// caller's transaction tx, as the credential proving that proved the caller and the actor recorded
// the write records (reasoningWrite): it is the one conversion, which the route and the command
// both run.
//
// It first takes, in one call, the issue's owner lock - the lock the order on
// api/inbox_read.go's markInboxReadThreads puts before every other, and the owner of the document
// it converts - and the owner lock of the document of every check the map names (its race with a
// retirement or an index pass: lockReasoningOwners). So two conversions of one issue queue there
// and the second reads what the first wrote. It reads the document's newest version. A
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
// With dryRun it runs every one of those writes in a savepoint of tx and rolls the savepoint back,
// so the store's own rules hold the write as they would hold the real one and nothing of it
// remains, and it answers the report without the addresses nothing holds, and no event.
//
// A map the document refuses is a PremortemMapError, and a document that is none, deleted, no
// pre-mortem, or retired by anything but a conversion a PremortemDocumentError; each is refused
// before anything is written. An entry naming a check of another project than the issue's, a
// check of a retired document, or a check of the document the conversion retires, is refused by
// the store's rule as the write runs, in a dry run as in a real one, and answered as the
// PremortemMapError of that entry, wrapping the store's graphstore.ErrInvalidPointer
// (refusedPrevention); the write it refused is the savepoint's, rolled back, or tx's, which the
// caller rolls back on that error, so nothing of it remains and the document stays unretired.
func ConvertPremortem(ctx context.Context, tx pgx.Tx, proving, recorded model.Actor, key, slug string, entries []PremortemEntry, dryRun bool) (PremortemReport, []model.Event, error) {
	var checks []string
	for _, entry := range entries {
		checks = append(checks, entry.Checks...)
	}
	if err := lockReasoningOwners(ctx, tx, key, checks); err != nil {
		return PremortemReport{}, nil, fmt.Errorf("take the owner locks of %s and of the documents of the checks its map names: %w", key, err)
	}
	_, _, err := issueStatus(ctx, key, lockedOwnerRead(tx))
	if errors.Is(err, pgx.ErrNoRows) {
		return PremortemReport{}, nil, &PremortemDocumentError{Missing: true, Problem: fmt.Sprintf("no issue %s holds a document %q", key, lonecr.Diagnostic(slug))}
	}
	if err != nil {
		return PremortemReport{}, nil, fmt.Errorf("read the issue %s: %w", key, err)
	}
	source, err := readPremortemSource(ctx, tx, key, slug)
	if err != nil {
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
	document, err := parsePremortem(source.markdown)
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
	at, err := transactionNow(ctx, tx)
	if err != nil {
		return PremortemReport{}, nil, err
	}

	lensID, verdict := uuid.NewString(), document.lensVerdict()
	nodes := []reasoningNode{newLens(lensID, kind.ID, storedEnd{kind: graphstore.KindIssue, id: key}, "", &verdict)}
	report.Lens.Verdict = &verdict
	for _, risk := range document.risks {
		id, prevention := uuid.NewString(), preventions[risk.number]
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
	convert := func(q pgx.Tx) (model.Event, error) {
		retired, err := retireConvertedDocument(ctx, q, source, key, lensID, lens, at, recorded)
		if err != nil {
			return model.Event{}, err
		}
		if _, err := writeReasoningNodes(ctx, q, reasoningWrite{
			reasoningCaller: reasoningCaller{proving: proving, recorded: recorded}, issue: key, at: at, nodes: nodes,
		}); err != nil {
			return model.Event{}, err
		}
		return retired, nil
	}
	if dryRun {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return PremortemReport{}, nil, fmt.Errorf("open the dry run's savepoint: %w", err)
		}
		_, err = convert(savepoint)
		if rollback := savepoint.Rollback(ctx); err == nil && rollback != nil {
			err = fmt.Errorf("roll the dry run back: %w", rollback)
		}
		if err != nil {
			return PremortemReport{}, nil, refusedPrevention(err, document, preventions)
		}
		report.Summary = fmt.Sprintf("Dry run, nothing written: converting %s (version %d) writes one pre-mortem lens "+
			"under %s with %d risks, retires the document and moves its address to that lens.",
			source.address, source.version, key, len(report.Risks))
		return report, nil, nil
	}
	retired, err := convert(tx)
	if err != nil {
		return PremortemReport{}, nil, refusedPrevention(err, document, preventions)
	}
	report.Lens.Address, report.Document.MovedTo = &lens, &lens
	report.Summary = fmt.Sprintf("Converted %s (version %d) into the pre-mortem lens %s under %s, with %d risks; "+
		"the document is retired and its address moves to the lens.", source.address, source.version, lens, key, len(report.Risks))
	return report, []model.Event{retired}, nil
}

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

const premortemConvertRoute = http.MethodPost + " /api/v1/issues/{key}/artifacts/{slug}/premortem-convert"

type premortemConvertInput struct {
	Actor       *model.Actor    `json:"actor"`
	PreventedBy json.RawMessage `json:"prevented_by" required:"true"`
	DryRun      bool            `json:"dry_run"`
}

type premortemEntryInput struct {
	Risk   *int      `json:"risk"`
	Checks *[]string `json:"checks"`
	Reason *string   `json:"reason"`
}

const premortemEntryShape = `{"risk": <the risk's number>, "checks": [<check address>, ...], "reason": "<text>"}, with checks [] for none`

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
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	report, events, err := ConvertPremortem(ctx, tx, caller.proving, caller.recorded, r.PathValue("key"), r.PathValue("slug"), entries, input.DryRun)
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
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, events...)
	shapeBuilt(wantsDisplayTrees(r), report.shape)
	if !report.DryRun {
		s.storeDisplayTrees(ctx, r.PathValue("key"), walkedTexts(report.texts)...)
	}
	WriteJSON(w, http.StatusOK, report)
}
