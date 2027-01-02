package documents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type PremortemEntry struct {
	Risk   int      `json:"risk" required:"true"`
	Checks []string `json:"checks" required:"true"`
	Reason string   `json:"reason" required:"true"`
}

type PremortemReport struct {
	Document         PremortemDocument `json:"document"`
	DryRun           bool              `json:"dry_run"`
	AlreadyConverted bool              `json:"already_converted"`
	Lens             PremortemLens     `json:"lens"`
	Risks            []PremortemRisk   `json:"risks"`
	Summary          string            `json:"summary"`
	signals          docs.RoomSignals
}

type PremortemDocument struct {
	Address string  `json:"address"`
	ID      string  `json:"id"`
	Version int     `json:"version"`
	MovedTo *string `json:"moved_to"`
}

type PremortemLens struct {
	Address     *string                  `json:"address"`
	Kind        string                   `json:"kind"`
	On          string                   `json:"on"`
	Verdict     *string                  `json:"verdict"`
	VerdictTree displaymodel.DisplayTree `json:"verdict_tree,omitempty"`
}

type PremortemRisk struct {
	Number             int     `json:"number"`
	Address            *string `json:"address"`
	graphkit.RiskTexts `dispatch:"private"`
	PreventedBy        []string `json:"prevented_by"`
	Reason             string   `json:"reason"`
}

func (report *PremortemReport) texts(visit graphkit.TextVisit) {
	graphkit.VisitTreeTextOf(visit, &report.Lens.VerdictTree, report.Lens.Verdict)
	for index := range report.Risks {
		report.Risks[index].Texts(visit)
	}
}

func (report *PremortemReport) shape(reader *texttrees.Reader) {
	report.texts(reader.Text)
}

func (report *PremortemReport) nodes() (live, gone []string) {
	size := 5
	for index := range report.Risks {
		size += 1 + len(report.Risks[index].PreventedBy)
	}
	nodes := make([]string, 0, size)
	nodes = append(nodes, report.Document.Address, report.Lens.On, refs.StoreRef(graphstore.KindLensKind, report.Lens.Kind))
	if report.Document.MovedTo != nil {
		nodes = append(nodes, *report.Document.MovedTo)
	}
	if report.Lens.Address != nil {
		nodes = append(nodes, *report.Lens.Address)
	}
	for index := range report.Risks {
		if address := report.Risks[index].Address; address != nil {
			nodes = append(nodes, *address)
		}
		nodes = append(nodes, report.Risks[index].PreventedBy...)
	}
	return nodes, nil
}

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

type PremortemDocumentError struct {
	Missing bool
	Problem string
	deleted error
}

func (e *PremortemDocumentError) Error() string { return e.Problem }

func (e *PremortemDocumentError) Unwrap() error { return e.deleted }

type premortemTypedError struct{ source premortemSource }

func (e *premortemTypedError) Error() string {
	return e.source.address + " holds typing that no version holds yet"
}

const (
	premortemVerdictHeading = "Verdict"
	premortemRisksHeading   = "The ten ways it goes wrong"

	premortemEarlyWarningLabel = "Early warning:"
	premortemPreventionLabel   = "Prevention:"
)

var (
	premortemRiskZero     = regexp.MustCompile(`^Risk (\d+)\b`)
	premortemNumberedRisk = regexp.MustCompile(`^(\d+)\\?[.)][ \t]`)
	premortemListItem     = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d+[.)])[ \t]`)
)

type documentHeading struct {
	line, level int
	text        string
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

func parsePremortem(markdown string) (Premortem, error) {
	normalized := strings.ReplaceAll(markdown, "\r\n", "\n")
	unmarked, _ := text.WithoutLeadingMark(normalized)
	lines := strings.Split(unmarked, "\n")
	code, opens := text.CodeBlockLines(normalized)
	var headings []documentHeading
	for index, line := range lines {
		if code[index] {
			continue
		}
		if level, title := markdownHeading(line); level > 0 {
			headings = append(headings, documentHeading{line: index, level: level, text: title})
		}
	}
	bounds := func(at int) (start, end int) {
		start, end = headings[at].line+1, len(lines)
		for _, next := range headings[at+1:] {
			if next.level <= headings[at].level {
				end = next.line
				break
			}
		}
		return start, end
	}
	section := func(at int) []string {
		start, end := bounds(at)
		return lines[start:end]
	}

	var document Premortem
	var found struct{ verdict, worldClass, firstSlice bool }
	inRisks := false
	addRisk := func(number int, heading string, at int) error {
		if _, held := document.Risk(number); held {
			return fmt.Errorf("it numbers two risks %d", number)
		}
		start, end := bounds(at)
		earlyWarning, held := listItemText(lines[start:end], code[start:end], opens[start:end], premortemEarlyWarningLabel)
		if !held {
			return fmt.Errorf("risk %d (%s) holds no list item opening with **%s**", number, heading, premortemEarlyWarningLabel)
		}
		prevention, held := listItemText(lines[start:end], code[start:end], opens[start:end], premortemPreventionLabel)
		if !held {
			return fmt.Errorf("risk %d (%s) holds no list item opening with **%s**", number, heading, premortemPreventionLabel)
		}
		document.Risks = append(document.Risks, PremortemRiskForAPI{
			Number: number, Heading: heading, EarlyWarning: earlyWarning, Prevention: prevention,
		})
		return nil
	}
	for at, heading := range headings {
		if heading.level <= 2 {
			inRisks = false
		}
		switch {
		case heading.level == 2 && strings.HasPrefix(heading.text, premortemVerdictHeading):
			document.Verdict, found.verdict = sectionText(section(at)), true
		case heading.level == 2 && heading.text == PremortemWorldClassHeading:
			document.WorldClass, found.worldClass = sectionText(section(at)), true
		case heading.level == 2 && heading.text == PremortemFirstSliceHeading:
			document.FirstSlice, found.firstSlice = sectionText(section(at)), true
		case heading.level == 2 && heading.text == premortemRisksHeading:
			inRisks = true
		case heading.level == 2 && premortemRiskZero.MatchString(heading.text):
			number, err := strconv.Atoi(premortemRiskZero.FindStringSubmatch(heading.text)[1])
			if err != nil {
				return Premortem{}, fmt.Errorf("the heading %q numbers no risk: %w", heading.text, err)
			}
			if err := addRisk(number, heading.text, at); err != nil {
				return Premortem{}, err
			}
		case heading.level == 3 && inRisks && premortemNumberedRisk.MatchString(heading.text):
			number, err := strconv.Atoi(premortemNumberedRisk.FindStringSubmatch(heading.text)[1])
			if err != nil {
				return Premortem{}, fmt.Errorf("the heading %q numbers no risk: %w", heading.text, err)
			}
			if err := addRisk(number, heading.text, at); err != nil {
				return Premortem{}, err
			}
		}
	}
	switch {
	case !found.verdict || issuekit.BlankText(document.Verdict):
		return Premortem{}, fmt.Errorf("it holds no section under a heading opening with %q", "## "+premortemVerdictHeading)
	case !found.worldClass || issuekit.BlankText(document.WorldClass):
		return Premortem{}, fmt.Errorf("it holds no section under %q", "## "+PremortemWorldClassHeading)
	case !found.firstSlice || issuekit.BlankText(document.FirstSlice):
		return Premortem{}, fmt.Errorf("it holds no section under %q", "## "+PremortemFirstSliceHeading)
	case len(document.Risks) == 0:
		return Premortem{}, errors.New(`it holds no risk: neither a "## Risk 0, ..." section nor a numbered risk under "## ` + premortemRisksHeading + `"`)
	}
	slices.SortFunc(document.Risks, func(a, b PremortemRiskForAPI) int { return a.Number - b.Number })
	return document, nil
}

func sectionText(lines []string) string {
	start, end := 0, len(lines)
	for start < end && issuekit.BlankText(lines[start]) {
		start++
	}
	for end > start && issuekit.BlankText(lines[end-1]) {
		end--
	}
	return strings.Join(lines[start:end], "\n")
}

func listItemText(lines []string, code, opens []bool, label string) (string, bool) {
	for index, line := range lines {
		if code[index] {
			continue
		}
		marker := premortemListItem.FindString(line)
		if marker == "" {
			continue
		}
		textAt, content := core.BlankRun(line, len(marker)-1, len(marker)-1)
		item := line[textAt:]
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
		for offset, next := range lines[index+1:] {
			at := index + 1 + offset
			level, _ := markdownHeading(next)
			prose, item := !code[at], premortemListItem.MatchString(next)
			_, indent := core.BlankRun(next, 0, 0)
			outside := indent < content && !issuekit.BlankText(next) && (code[at] || code[at-1])
			if outside || prose && (level > 0 || issuekit.BlankText(next)) || item && (prose || opens[at]) {
				break
			}
			text = append(text, strings.TrimSpace(next))
		}
		return strings.TrimRight(strings.Join(text, "\n"), "\n"), true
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
		return premortemSource{}, &PremortemDocumentError{Missing: true, Problem: fmt.Sprintf("%s holds no document %q", key, slug)}
	}
	if err != nil {
		return premortemSource{}, fmt.Errorf("read the document %s: %w", source.refKey, err)
	}
	if document.DeletedAt, document.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return premortemSource{}, fmt.Errorf("decode the actor that deleted the document %s: %w", source.refKey, err)
	}
	if deleted := core.ArtifactDeletedError(document); deleted != nil {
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
	end  graphkit.StoredEnd
}

type premortemPrevention struct {
	entry    PremortemEntry
	position int
	checks   []premortemCheck
}

func checkPremortemMap(ctx context.Context, q store.Queryer, who model.Actor, document Premortem, entries []PremortemEntry, unlocked issuekit.UnlockedDocuments) (map[int]premortemPrevention, error) {
	checks, owed, err := premortemChecks(ctx, q, who, entries, unlocked)
	if err != nil {
		return nil, err
	}
	resolved := make(map[int]premortemPrevention, len(entries))
	for index, entry := range entries {
		refused := func(format string, args ...any) error {
			return &PremortemMapError{Entry: index + 1, Risk: entry.Risk, Problem: fmt.Sprintf(format, args...)}
		}
		if issuekit.BlankText(entry.Reason) {
			return nil, refused("the reason is blank: an entry says why its checks prevent the risk, or why none does")
		}
		for at, address := range entry.Checks {
			if issuekit.BlankText(address) {
				return nil, refused("check %d is blank: a check is the dispatch:// address of a check block", at+1)
			}
			if slices.Index(entry.Checks, address) != at {
				return nil, refused("it names the check %s twice", address)
			}
		}
		if _, held := document.Risk(entry.Risk); !held {
			return nil, refused("the document holds no risk %d: it holds risks %s", entry.Risk, document.Held())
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
	for _, risk := range document.Risks {
		if _, named := resolved[risk.Number]; !named {
			return nil, &PremortemMapError{Risk: risk.Number, Problem: fmt.Sprintf(
				"every risk the document holds takes one entry, its checks or none, and %q has none", risk.Heading)}
		}
	}
	return resolved, nil
}

func premortemChecks(ctx context.Context, q store.Queryer, who model.Actor, entries []PremortemEntry, unlocked issuekit.UnlockedDocuments) (map[string]premortemCheck, map[string]error, error) {
	named := map[string]refs.Target{}
	var targets []refs.Target
	for _, entry := range entries {
		for _, address := range entry.Checks {
			if _, read := named[address]; read {
				continue
			}
			kind, id, ok := graphkit.DecodeNodeAddress(address)
			if !ok || kind != refs.BlockNodeKind || unlocked.Hold(address) {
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
	indexed, unread, err := graphkit.SplitOwedBlocks(ctx, q, who, targets)
	if err != nil {
		return nil, nil, err
	}
	for address, target := range named {
		if refusal := unread[target]; refusal != nil {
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
			checks[address] = premortemCheck{node: node, end: graphkit.FarEndOf(node, address)}
		}
	}
	return checks, owed, nil
}

func checksOf(entries []PremortemEntry) []string {
	var checks []string
	for _, entry := range entries {
		checks = append(checks, entry.Checks...)
	}
	return checks
}

func missingPremortem(key, slug string) error {
	return &PremortemDocumentError{Missing: true, Problem: fmt.Sprintf("no issue %s holds a document %q", key, slug)}
}

func convertLockedPremortem(ctx context.Context, tx pgx.Tx, broker *events.Broker, proving, recorded, reader model.Actor, key, slug string, entries []PremortemEntry, unlocked issuekit.UnlockedDocuments, dryRun bool) (PremortemReport, []model.Event, error) {
	if unlocked == nil {
		return PremortemReport{}, nil, missingPremortem(key, slug)
	}
	_, _, err := core.IssueStatus(ctx, key, core.LockedOwnerRead(tx))
	if errors.Is(err, pgx.ErrNoRows) {
		return PremortemReport{}, nil, missingPremortem(key, slug)
	}
	if err != nil {
		return PremortemReport{}, nil, fmt.Errorf("lock and read the issue %s: %w", key, err)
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
	moved, err := graphstore.LinksOut(ctx, tx, graphstore.KindArtifact, source.refKey, []string{graphstore.TupleMovedTo})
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
	if !dryRun {
		if err := docs.LockDocumentRoom(ctx, tx, source.id); err != nil {
			return PremortemReport{}, nil, err
		}
		owes, err := docs.OwesVersion(ctx, tx, source.id)
		if err != nil {
			return PremortemReport{}, nil, err
		}
		if owes {
			return PremortemReport{}, nil, &premortemTypedError{source: source}
		}
	}
	document, err := parsePremortem(source.markdown)
	if err != nil {
		return PremortemReport{}, nil, &PremortemDocumentError{Problem: fmt.Sprintf(
			"%s (version %d) is no pre-mortem this conversion reads: %v", source.address, source.version, err)}
	}
	preventions, err := checkPremortemMap(ctx, tx, reader, document, entries, unlocked)
	if err != nil {
		return PremortemReport{}, nil, err
	}
	kind, err := issuekit.LensKindNamed(ctx, tx, reader, graphstore.LensKindPreMortem)
	if err != nil {
		return PremortemReport{}, nil, err
	}
	at, err := issuekit.TransactionNow(ctx, tx)
	if err != nil {
		return PremortemReport{}, nil, err
	}

	lensID, verdict := uuid.NewString(), document.LensVerdict()
	nodes := []issuekit.ReasoningNode{issuekit.NewLens(lensID, kind.ID, graphkit.StoredEnd{Kind: graphstore.KindIssue, Id: key}, "", &verdict)}
	report.Lens.Verdict = &verdict
	for _, risk := range document.Risks {
		id, prevention := uuid.NewString(), preventions[risk.Number]
		written := PremortemRisk{
			Number:      risk.Number,
			RiskTexts:   graphkit.RiskTexts{Heading: risk.Heading, EarlyWarning: risk.EarlyWarning, Prevention: risk.Prevention},
			PreventedBy: make([]string, 0, len(prevention.checks)), Reason: prevention.entry.Reason,
		}
		checks := make([]graphkit.StoredEnd, len(prevention.checks))
		for index, check := range prevention.checks {
			checks[index] = check.end
			written.PreventedBy = append(written.PreventedBy, check.node.Ref)
		}
		node := issuekit.NewRisk(id, graphkit.StoredEnd{Kind: graphstore.KindLens, Id: lensID}, "", risk.Heading, risk.EarlyWarning, risk.Prevention, checks...)
		if !dryRun {
			address := refs.StoreRef(graphstore.KindRisk, id)
			written.Address = &address
		}
		nodes = append(nodes, node)
		report.Risks = append(report.Risks, written)
	}

	lens := refs.StoreRef(graphstore.KindLens, lensID)
	convert := func(q pgx.Tx) (docs.Retirement, error) {
		retired, err := retireConvertedDocument(ctx, q, broker, source, key, lensID, lens, at, recorded)
		if err != nil {
			return docs.Retirement{}, err
		}
		if _, err := issuekit.WriteReasoningNodes(ctx, q, issuekit.ReasoningWrite{
			ReasoningCaller: issuekit.ReasoningCaller{Proving: proving, Recorded: recorded}, Issue: key, At: at, Nodes: nodes,
		}); err != nil {
			return docs.Retirement{}, err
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
	report.Lens.Address, report.Document.MovedTo, report.signals = &lens, &lens, retired.Signals
	report.Summary = fmt.Sprintf("Converted %s (version %d) into the pre-mortem lens %s under %s, with %d risks; "+
		"the document is retired and its address moves to the lens.", source.address, source.version, lens, key, len(report.Risks))
	return report, []model.Event{retired.Event}, nil
}

func retireConvertedDocument(ctx context.Context, tx pgx.Tx, broker *events.Broker, source premortemSource, key, lensID, lens string, at time.Time, actor model.Actor) (docs.Retirement, error) {
	if err := issuekit.WriteReasoningPointer(ctx, tx, issuekit.ReasoningPointer{Issue: key, Action: issuekit.PointerAppend, Pointer: graphstore.Tuple{
		FromKind: graphstore.KindArtifact, FromID: source.refKey, Kind: graphstore.LinkMovedTo, ToKind: graphstore.KindLens, ToID: lensID,
		At: at.UTC(), Who: actor, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		return docs.Retirement{}, err
	}
	retirement, err := docs.RetireDocument(ctx, tx, broker, source.id, actor, "converted into the pre-mortem lens "+lens)
	if err != nil {
		return docs.Retirement{}, fmt.Errorf("retire %s: %w", source.address, err)
	}
	return retirement, nil
}

func refusedPrevention(err error, document Premortem, preventions map[int]premortemPrevention) error {
	for _, risk := range document.Risks {
		prevention := preventions[risk.Number]
		for _, check := range prevention.checks {
			if refusal, named := issuekit.RefusalNamed(err, issuekit.NamedEnd{StoredEnd: check.end, Address: check.node.Ref}); named {
				return &PremortemMapError{Entry: prevention.position, Risk: risk.Number, Problem: refusal.Error(), refusal: refusal}
			}
		}
	}
	return err
}

type PremortemConvertInput struct {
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
			return nil, fmt.Sprintf("%s is no entry %s: %s", named, premortemEntryShape, strings.TrimPrefix(core.JSONFaultText(err), "json: "))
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

func (s *Server) settlePremortem(r *http.Request, key, slug string) error {
	var id string
	err := s.Database().QueryRow(r.Context(), `
		select a.id::text from artifacts a
		where a.ref_key = $1 and a.issue_key = $2 and a.kind = 'doc'
			and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
			and not exists (select 1 from artifact_retirements retired where retired.artifact_id = a.id)
	`, graphstore.ArtifactRefKey(key, "", "", slug), key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find the document %s of %s to convert: %w", slug, key, err)
	}
	if err := s.Deps.Docs.SettleDocument(store.AsideFromRequest(core.OutlivingTheClient(r)), id); err != nil {
		slog.Warn("dispatch: convert a pre-mortem that did not settle first", "artifact", id, "error", docs.LoggedError(err))
	}
	return core.FenceRefusal(r.Context())
}

func (s *Server) premortemTypingRefusal(ctx context.Context, typed *premortemTypedError) *apicode.Refused {
	advice := ". Where somebody is typing in it, or this server had no time to save the version, send the conversion again " +
		"after the typing pauses. Where the document has no room for another version, close it in each page, " +
		"wait two minutes and upload its text again."
	_, err := s.Deps.Docs.TextWithSchemaVersion(ctx, typed.source.id)
	if errors.Is(err, docs.ErrDocNewerContent) || errors.Is(err, docs.ErrDocOutsideSchema) || errors.Is(err, docs.ErrDocumentUnloadable) {
		advice = ": " + core.UnreadableDocumentWords(err)
	}
	return &apicode.Refused{Code: apicode.StateStale, Message: typed.Error() + ", so it was not converted" + advice}
}

func (s *Server) convertPremortemRoute(w http.ResponseWriter, r *http.Request) {
	var input PremortemConvertInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	caller, ok := issuekit.Of(s.Server).ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	entries, refusal := decodePremortemEntries(input.PreventedBy)
	if refusal != "" {
		core.WriteError(w, r, apicode.ArtifactInput, refusal)
		return
	}
	ctx := r.Context()
	key, slug := r.PathValue("key"), r.PathValue("slug")
	if !input.DryRun {
		if err := s.settlePremortem(r, key, slug); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	marked, bound := core.WithTransactionBound(ctx)
	tx, unlocked, err := issuekit.Of(s.Server).BeginCheckedWrite(marked, caller.Reader, key, checksOf(entries))
	if err != nil {
		s.WriteHandlerError(w, r.WithContext(marked), err)
		return
	}
	bounded, cancel := bound.Within(marked)
	defer cancel()
	r = r.WithContext(bounded)
	defer tx.Rollback(bounded)
	report, events, err := convertLockedPremortem(bounded, tx, s.Deps.Events, caller.Proving, caller.Recorded, caller.Reader, key, slug, entries, unlocked, input.DryRun)
	var typed *premortemTypedError
	var refusedMap *PremortemMapError
	var refusedDocument *PremortemDocumentError
	var deleted *core.ArtifactDeletedRefusal
	var owed *apicode.Refused
	switch {
	case errors.As(err, &typed):
		if err := tx.Rollback(bounded); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("roll back the refused conversion of %s: %w", typed.source.address, err))
			return
		}
		s.WriteHandlerError(w, r, s.premortemTypingRefusal(ctx, typed))
		return
	case errors.As(err, &refusedMap) && errors.Is(err, graphstore.ErrInvalidPointer):
		core.WriteError(w, r, apicode.InvalidPointer, refusedMap.Error())
		return
	case errors.As(err, &refusedMap) && errors.As(err, &owed) && owed.Code == apicode.BlockIndexOwed:
		s.WriteHandlerError(w, r, &apicode.Refused{Code: apicode.BlockIndexOwed, RetryAfter: owed.RetryAfter, Message: refusedMap.Error()})
		return
	case errors.As(err, &refusedMap):
		core.WriteError(w, r, apicode.ArtifactInput, refusedMap.Error())
		return
	case errors.As(err, &deleted):
		s.WriteHandlerError(w, r, deleted)
		return
	case errors.As(err, &refusedDocument) && refusedDocument.Missing:
		core.WriteError(w, r, apicode.ArtifactNotFound, refusedDocument.Error())
		return
	case errors.As(err, &refusedDocument):
		core.WriteError(w, r, apicode.ArtifactInput, refusedDocument.Error())
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := commitUnderBound(bounded, tx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, events...)
	s.Deps.Docs.PublishRoomSignals(report.signals)
	texttrees.ShapeBuilt(texttrees.Wanted(r), report.shape)
	if !report.DryRun {
		graphkit.Of(s.Server).StoreDisplayTrees(ctx, key, graphkit.WalkedTexts(report.texts)...)
	}
	routing.WriteJSON(w, http.StatusOK, report)
}

const (
	PremortemWorldClassHeading = "What a world-class implementation looks like"
	PremortemFirstSliceHeading = "The smallest first slice that proves the model"
)

type PremortemRiskForAPI struct {
	Number                            int    `json:"-" dispatch:"private"`
	Heading, EarlyWarning, Prevention string `json:"-" dispatch:"private"`
}

type Premortem struct {
	Verdict, WorldClass, FirstSlice string                `json:"-" dispatch:"private"`
	Risks                           []PremortemRiskForAPI `json:"-" dispatch:"private"`
}

func (p Premortem) LensVerdict() string {
	return p.Verdict + "\n\n## " + PremortemWorldClassHeading + "\n\n" + p.WorldClass +
		"\n\n## " + PremortemFirstSliceHeading + "\n\n" + p.FirstSlice
}

func (p Premortem) Held() string {
	numbers := make([]string, len(p.Risks))
	run := true
	for index, risk := range p.Risks {
		numbers[index] = strconv.Itoa(risk.Number)
		run = run && risk.Number == p.Risks[0].Number+index
	}
	if run && len(p.Risks) > 1 {
		return numbers[0] + " to " + numbers[len(numbers)-1]
	}
	return strings.Join(numbers, ", ")
}

func (p Premortem) Risk(number int) (PremortemRiskForAPI, bool) {
	index := slices.IndexFunc(p.Risks, func(risk PremortemRiskForAPI) bool { return risk.Number == number })
	if index < 0 {
		return PremortemRiskForAPI{}, false
	}
	return p.Risks[index], true
}
