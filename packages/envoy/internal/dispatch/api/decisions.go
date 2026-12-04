package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// An issue's decisions are its document `decisions.md`, and this file is the server's half of the
// Decisions view: the view itself, Keep, and each person's last read version of a document.
//
// Each decision is one `##` section of that document: its heading block and every block after it
// up to the next heading of its level or higher. Its heading names the choice, its blocks give the
// reason and the options weighed, and each spec block it shaped is linked
// `dispatch://KEY/spec#b-<id>`, which the block index records as a link from the decision's own
// block to that spec block. The section headed exactly `## Replaced` holds replaced decisions as
// `###` sections, a paragraph that starts `Unsure:` marks a decision unsure, and a person's
// decision links its answered ask.
//
// A spec block X linked from decision D by link L is out of date exactly when D's own text
// changed after it first linked X and X has not changed since D did, both read from the
// document's text at a version (markStaleLinks) rather than from D's changed version, which is
// the greatest of the blocks D holds now and so does not move when a block leaves D or joins it.
// A new decision therefore marks nothing, and neither does the block index's first pass over a
// document, which gives every block and every pair one version.
//
// The links are read through refs.BlockLinks, the read GET /api/v1/block-links and GET
// /api/v2/block-links already serve, and each block's own changed version through
// refs.BlockChanges: this view writes no query for a link the block graph already answers.

const (
	// decisionsDocumentName is the document an issue's decisions live in; the slug its
	// reference names (`dispatch://KEY/artifact/decisions-md`) is its role's,
	// model.RoleDocumentSlugs[model.ArtifactRoleDecisions]. The view reads the slug first and
	// falls back to the filename, as every document reference resolves.
	decisionsDocumentName = "decisions.md"
	// replacedHeading is the section that holds replaced decisions; its own `###` sections are
	// the replaced ones, and it is no decision itself.
	replacedHeading = "Replaced"
	// unsurePrefix opens the paragraph that marks a decision unsure and says what would change
	// the agent's mind.
	unsurePrefix = "Unsure:"
)

// issueDecisions is GET /api/v1/issues/{key}/decisions: the issue's decisions document, the open
// questions its spec still holds, and each decision of that document in document order. document
// is null, with no decisions, when the issue has no decisions.md.
type issueDecisions struct {
	Document      *string          `json:"document"`
	OpenQuestions []issueAskRow    `json:"open_questions"`
	Decisions     []model.Decision `json:"decisions"`
}

// decisionSection is one decision as the document's own blocks give it, before the links, asks and
// keeps that complete it are read. start is where its heading block starts in the document's
// canonical markdown, and end the furthest end of its blocks there, an empty paragraph's included,
// which ends where it starts.
type decisionSection struct {
	headingBlock string
	heading      string
	level        int
	replaced     bool
	unsure       bool
	blockIDs     []string
	start        int
	end          int
}

func (s *server) getIssueDecisions(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	// One reader for the whole answer: the open questions are the same ask rows the ask list
	// answers, so a caller that asked for the trees is given each question's here too. The
	// reader is nil for a caller that did not ask, and every call on it then does nothing.
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	answer := issueDecisions{OpenQuestions: []issueAskRow{}, Decisions: []model.Decision{}}
	spec, specFound, err := s.issueSpecDocument(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if specFound {
		if answer.OpenQuestions, err = s.specOpenQuestions(r.Context(), who, key, spec.ID, reader); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answer.Document, answer.Decisions, err = s.issueDecisionsOf(r.Context(), who, key, spec, specFound, reader)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}

// issueDecisionsOf is the issue's decisions document, its dispatch:// address or nil where the
// issue has none, and each decision it holds in document order, each with the maker of its changed
// version (decisionMakers), as both versions of GET decisions read them for who: an issue with no
// decisions.md answers nil and no decision. spec is the issue's spec where specFound, which the
// decisions' links point into.
func (s *server) issueDecisionsOf(
	ctx context.Context, who model.Actor, key string, spec model.Artifact, specFound bool, reader *displayTreeReader,
) (*string, []model.Decision, error) {
	document, found, err := s.issueDecisionsDocument(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, []model.Decision{}, nil
	}
	reference := artifactReference(document)
	specID := ""
	if specFound {
		specID = spec.ID
	}
	decisions, err := s.readDecisions(ctx, who, document, reference, specID, reader, true)
	if err != nil {
		return nil, nil, err
	}
	if err := decisionMakers(ctx, s.deps.Store.Pool, document.ID, decisions); err != nil {
		return nil, nil, err
	}
	return &reference, decisions, nil
}

// decisionMakers sets each decision's changed_by to the authors of the decisions document's version
// changed_version, and its ChangedVersionAt to that version's creation time, the time the binding
// gives an agent session among them its run at (bindRuns). Every distinct version the decisions
// name is read in one statement, as a block's node reads the authors of its changed version
// (refs' loadBlockNodes). A decision whose version no stored row holds names no maker.
func decisionMakers(ctx context.Context, q queryer, artifactID string, decisions []model.Decision) error {
	versions := map[int]bool{}
	for _, decision := range decisions {
		if decision.ChangedVersion > 0 {
			versions[decision.ChangedVersion] = true
		}
	}
	if len(versions) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		select number, authors, created_at from artifact_versions
		where artifact_id = $1::uuid and number = any($2::int[])
	`, artifactID, sortedNumbers(versions))
	if err != nil {
		return fmt.Errorf("read the makers of the decisions' versions: %w", err)
	}
	defer rows.Close()
	type maker struct {
		authors []model.Actor
		at      time.Time
	}
	makers := make(map[int]maker, len(versions))
	for rows.Next() {
		var number int
		var authors []byte
		var made maker
		if err := rows.Scan(&number, &authors, &made.at); err != nil {
			return fmt.Errorf("read the makers of the decisions' versions: %w", err)
		}
		if authors != nil {
			if err := json.Unmarshal(authors, &made.authors); err != nil {
				return fmt.Errorf("decode the authors of version %d of the decisions: %w", number, err)
			}
		}
		makers[number] = made
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the makers of the decisions' versions: %w", err)
	}
	for index := range decisions {
		if made, found := makers[decisions[index].ChangedVersion]; found {
			decisions[index].ChangedBy, decisions[index].ChangedVersionAt = made.authors, &made.at
		}
	}
	return nil
}

// artifactReference is a document's own dispatch:// address.
func artifactReference(document model.Artifact) string {
	return refs.ArtifactRef(document.IssueKey, document.Project, document.SessionID, document.Slug,
		document.Kind, document.Primary)
}

// issueSpecDocument is the issue's primary document, the spec a decision's links point into. An
// issue with none, and an issue that does not exist, answer found false: the view is a read, and
// an issue with no spec simply holds no decision link.
func (s *server) issueSpecDocument(ctx context.Context, key string) (model.Artifact, bool, error) {
	artifact, err := s.loadArtifactRow(ctx, s.deps.Store.Pool, s.deps.Store.Pool.QueryRow(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts where issue_key = $1 and is_primary and kind = 'doc'
	`, key))
	if err != nil {
		if artifactMissing(err) {
			return model.Artifact{}, false, nil
		}
		return model.Artifact{}, false, err
	}
	return artifact, true, nil
}

// issueDecisionsDocument is the issue's decisions.md: the document at the slug its reference
// names, else the one whose filename it is, as every document reference resolves.
func (s *server) issueDecisionsDocument(ctx context.Context, key string) (model.Artifact, bool, error) {
	target := artifactTarget{IssueKey: &key}
	document, err := s.loadArtifactByRefKey(ctx, s.deps.Store.Pool, target.refPrefix()+"/"+model.RoleDocumentSlugs[model.ArtifactRoleDecisions])
	if err == nil {
		return document, true, nil
	}
	if !isArtifactNotFound(err) {
		return model.Artifact{}, false, err
	}
	document, err = s.loadArtifactByDocumentReference(ctx, s.deps.Store.Pool, target, decisionsDocumentName)
	if err != nil {
		if artifactMissing(err) {
			return model.Artifact{}, false, nil
		}
		return model.Artifact{}, false, err
	}
	return document, true, nil
}

// artifactMissing reports whether err says the issue holds no such document: no row, no document
// of that name, or more than one, each of which this view reads as an issue with no decisions.md
// rather than as a refusal of the read.
func artifactMissing(err error) bool {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.code == apicode.ArtifactNotFound || apiErr.code == apicode.ArtifactReferenceAmbiguous
}

// specOpenQuestions are the issue's open asks whose block is in its spec, oldest first, in the
// shape every ask read has (askReadColumns, with the newest reply beside the row). An ask is open
// as its node holds it (asks.NodeAnswer.ApplyTo), which every read of an answer reads (R3), so the
// statement reads each of the spec's asks and the scan keeps the open ones. reader is the
// answer's own, and each row registers its texts with it once the slice has stopped growing: a
// shaping registers a pointer into the row, and an append that moved the backing array would
// leave the reader filling trees into memory the answer no longer holds.
func (s *server) specOpenQuestions(
	ctx context.Context, who model.Actor, key, specID string, reader *displayTreeReader,
) ([]issueAskRow, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select `+askReadColumns+` `+askReadFrom+`
		where a.issue_key = $1 and a.block_artifact_id = $2::uuid
		order by a.created_at, a.id
	`, key, specID)
	if err != nil {
		return nil, err
	}
	questions := []issueAskRow{}
	for rows.Next() {
		ask, reply, err := scanAskRead(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		if ask.State != "open" {
			continue
		}
		questions = append(questions, issueAskRow{Ask: ask, LastReply: reply})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	asks := make([]*model.Ask, len(questions))
	for index := range questions {
		asks[index] = &questions[index].Ask
	}
	if err := s.attachOpenedEventIDs(ctx, s.deps.Store.Pool, asks); err != nil {
		return nil, err
	}
	if err := attachAskBacklinkCounts(ctx, s.deps.Store.Pool, who, asks); err != nil {
		return nil, err
	}
	for index := range questions {
		questions[index].shape(reader)
	}
	return questions, nil
}

// readDecisions builds every decision of the decisions document: its sections from the document's
// own blocks, its links from the block graph (refs.BlockLinks), its asks from the block mentions
// its blocks hold, and its keeps from decision_keeps, a keep's text read through the version it
// names where its sum is not the decision's (markKeptAcrossRenderers). specID is "" when the
// issue has no spec, and every decision then has no links.
//
// The document is cut into its decisions at most once a view (decisionCuts), and that cut is the
// one reader of the document as it stands for both the keeps and the links (markStaleLinks): each
// decision is its cut that starts where its heading block does, named by that cut's key, the same
// key a stored version's cut gives it. A decision whose heading stands in a list item, a quote or
// a footnote definition has no cut, since such a heading opens none (decisionCuts); its key names
// no cut of any version (noCut), so it is never read as another decision of its heading. The cut
// parses the whole document, so it is made only where a mark can change a decision - some
// decision links the spec, or waits for review under a keep - and neither mark changes any other
// decision. It is taken from the cuts the process keeps (documentCuts) under the document's live
// key, which names no stored version, so a view of a markdown an earlier view cut parses none of
// it again. Each stored version the marks read is cut by scanStoredDecisions.
//
// reader is the answer's own, and each decision registers its text with it once the slice has
// stopped growing, as the open questions beside them do (specOpenQuestions): a shaping registers
// a pointer into the row, and an append that moved the backing array would leave the reader
// filling a tree into memory the answer no longer holds. Keep reads the decisions to compare one
// sum and answers none of them, so it passes no reader and no tree is read for it. It passes mark
// false too, since it reads no field either mark sets: neither the cut nor the marks are made for
// it, and a Keep parses no markdown and makes no read of the versions its keeps name
// (markKeptAcrossRenderers), so no failure of that read fails a Keep.
//
// Each decision's text is registered with the footnotes it calls that the document defines
// outside it (decisionFootnotes, registerBlockTree), as the batched reference read registers a
// block's, so its tree reads each call as the document does. The labels are read from what the
// process keeps of the document's parse by the markdown's sum (footnoteParses), so a view of a
// markdown an earlier read parsed parses none of it again for them either.
func (s *server) readDecisions(
	ctx context.Context, who model.Actor, document model.Artifact, reference, specID string, reader *displayTreeReader, mark bool,
) ([]model.Decision, error) {
	markdown, sections, err := s.decisionSections(ctx, document.ID)
	if err != nil {
		return nil, err
	}
	changes, err := refs.BlockChanges(ctx, s.deps.Store.Pool, document.ID)
	if err != nil {
		return nil, err
	}
	var links []model.BlockLink
	if specID != "" {
		if links, err = refs.BlockLinks(ctx, s.deps.Store.Pool, who, document.ID, specID); err != nil {
			return nil, err
		}
	}
	asks, err := decisionBlockAsks(ctx, s.deps.Store.Pool, document.ID)
	if err != nil {
		return nil, err
	}
	keeps, err := decisionKeeps(ctx, s.deps.Store.Pool, document.ID)
	if err != nil {
		return nil, err
	}
	decisions := make([]model.Decision, 0, len(sections))
	// markable is whether a mark can change some decision: one that links the spec
	// (markStaleLinks), or one that waits for review under a keep (markKeptAcrossRenderers).
	markable := false
	for _, section := range sections {
		decision := model.Decision{
			BlockID:  section.headingBlock,
			Heading:  section.heading,
			Ref:      refs.BlockRef(reference, section.headingBlock),
			Text:     sliceMarkdown(markdown, section.start, section.end),
			Kind:     "agent",
			Unsure:   section.unsure,
			Replaced: section.replaced,
			Asks:     []string{},
			Links:    []model.DecisionLink{},
		}
		held := make(map[string]bool, len(section.blockIDs))
		for _, blockID := range section.blockIDs {
			held[blockID] = true
			if change, ok := changes[blockID]; ok && change.Version > decision.ChangedVersion {
				at := change.At
				decision.ChangedVersion, decision.ChangedAt = change.Version, &at
			}
			decision.Asks = append(decision.Asks, asks[blockID]...)
		}
		for _, link := range links {
			if !held[link.From.BlockID] {
				continue
			}
			decision.Links = append(decision.Links, model.DecisionLink{
				FromBlock:      link.From.BlockID,
				To:             link.To,
				CreatedVersion: link.CreatedVersion,
				CreatedAt:      link.CreatedAt,
			})
		}
		if len(decision.Asks) > 0 {
			decision.Kind = "person"
		}
		if keep, ok := keeps[section.headingBlock]; ok {
			decision.Kept = &keep
		}
		decision.TextSHA256 = decisionTextSum(decision.Text)
		decision.WaitingReview = decision.Kind == "agent" && !decision.Replaced &&
			(decision.Kept == nil || decision.Kept.TextSHA256 != decision.TextSHA256)
		decisions = append(decisions, decision)
		markable = markable || len(decision.Links) > 0 || decision.WaitingReview && decision.Kept != nil
	}
	if reader != nil {
		// Keep passes no reader: it answers no tree, so no footnote is read for it.
		called := decisionFootnotes(document.ID, markdown, decisions)
		for index := range decisions {
			registerBlockTree(reader, pmdoc.DisplayLatest, &decisions[index].TextTree, decisions[index].Text, called[index])
		}
	}
	if !mark || !markable {
		return decisions, nil
	}
	current := documentCuts.cut(documentCutKey{artifactID: document.ID, live: true}, markdown)
	keyAt := make(map[int]sectionKey, len(current.cuts))
	for key, cut := range current.cuts {
		keyAt[cut.start] = key
	}
	keys := make([]sectionKey, len(sections))
	for i, section := range sections {
		key, found := keyAt[section.start]
		if !found {
			key = sectionKey{heading: section.heading, occurrence: noCut}
		}
		keys[i] = key
	}
	versions, err := s.markKeptAcrossRenderers(ctx, document.ID, decisions, keys, current)
	if err != nil {
		return nil, err
	}
	if err := s.markStaleLinks(ctx, document.ID, decisions, keys, current, versions); err != nil {
		return nil, err
	}
	return decisions, nil
}

// decisionFootnotes is, by each decision's index in decisions, the source of the tree of its text
// (blockTreeSource), the footnotes its text calls that the document artifactID defines outside
// the decision. A decision's text is its section of markdown, the document's markdown the view
// cut it from, so it holds no definition the document writes outside the section, and read alone
// it reads a call of such a label as text, where the document reads, and the browser editor
// holds, a reference. The labels are read from the parse of markdown as the batched reference
// read reads a block's (footnotesCalledIn): a decision's heading is no typed block, so the
// rendering writes no id for it and no node of the parse holds it, and its labels are each label
// the document defines that its text writes as a call, up to case. markdown is the document as it
// stands, and this read reads no block's containers from its parse, so that parse works out no
// ranges of its nested blocks, which only a pin's read and a read of an ambiguous block, or of
// one whose placement passed its request's budget, read (footnoteParseOf). markdown's parse is
// read only where some decision's text holds a call at all (`[^`), since a decision that calls
// no footnote has no labels to read, and what the labels are read from is kept, so this read
// parses again no markdown an earlier read parsed (footnoteParses). A markdown the parser refuses
// leaves every decision the tree of its text alone; the failure is logged.
func decisionFootnotes(artifactID, markdown string, decisions []model.Decision) map[int]blockTreeSource {
	var texts map[int]drawnText
	for index := range decisions {
		if !strings.Contains(decisions[index].Text, "[^") {
			continue
		}
		if texts == nil {
			texts = map[int]drawnText{}
		}
		block := refs.DocumentBlock{ArtifactID: artifactID, BlockID: decisions[index].BlockID}
		texts[index] = drawnText{block: block, text: decisions[index].Text}
	}
	if texts == nil {
		return nil
	}
	return footnotesCalledIn(footnoteParseOf(markdown, artifactID, false), texts)
}

// markStaleLinks decides each link's `stale`: the decision's own text changed after it first
// linked the spec block, and that spec block has not changed since the decision did.
//
// Both halves are answered by the decision's text at a version, never by its changed version:
// that version is the greatest of the blocks the decision holds now, so a block removed from the
// decision, or moved into or out of it, changes the text and leaves the version where it was
// (the reviewer's measurement on #2626). The text at the version that created the link says
// whether the decision changed since; the text at the version current when the spec block last
// changed says whether it changed since that, which is what clears a link the spec answered.
//
// A version this document does not hold, a version whose markdown the parser refuses
// (storedDecisions.refused), and a spec block Dispatch records no change for, each leave the link
// as it is: the view marks nothing it cannot read, as the block index's first pass over a
// document marks nothing. Each decision is named across versions by its heading and its
// occurrence among the cuts of that heading (sectionKey), and current is the document as it
// stands cut by the same rule (readDecisions), so a document that carries one heading twice still
// names each of them, and a decision with no cut leaves its links as they are. A version another
// renderer version stored, or none stamped, holds the decision's text where this build reads its
// text of the decision as the text now, both alone (storedDecisions.holds), so a renderer change,
// which leaves every version stored before it in its renderer's spelling, marks no link. A text
// that does not stand alone then or now (decisionCut.alone), or that holds `[^`
// (pmdoc.FragmentReadsAs), is compared by its sum alone. keepsRead is the versions the keeps' pass
// read (markKeptAcrossRenderers), which storedDecisionsAt takes rather than reading them again.
func (s *server) markStaleLinks(
	ctx context.Context, artifactID string, decisions []model.Decision, keys []sectionKey,
	current documentCut, keepsRead map[int]storedDecisions,
) error {
	times := map[int64]time.Time{}
	numbers := map[int]bool{}
	for _, decision := range decisions {
		for _, link := range decision.Links {
			numbers[link.CreatedVersion] = true
			if link.To.ChangedAt != nil {
				times[link.To.ChangedAt.UnixNano()] = *link.To.ChangedAt
			}
		}
	}
	if len(numbers) == 0 {
		return nil
	}
	atTime, err := s.versionsAtTimes(ctx, artifactID, sortedTimes(times))
	if err != nil {
		return err
	}
	for _, number := range atTime {
		numbers[number] = true
	}
	versions, err := s.storedDecisionsAt(ctx, artifactID, sortedNumbers(numbers), current, keepsRead)
	if err != nil {
		return err
	}
	for i := range decisions {
		decision := &decisions[i]
		now, ok := current.cuts[keys[i]]
		if !ok || len(decision.Links) == 0 {
			continue
		}
		// One decision's links mostly name the same few versions, and comparing a version another
		// renderer version stored can pay pmdoc.FragmentReadsAs (storedDecisions.holds), so each
		// version is compared with the decision once.
		compared := map[int]bool{}
		heldAt := func(number int) (bool, bool) {
			version, read := versions[number]
			if !read || version.refused {
				return false, false
			}
			held, done := compared[number]
			if !done {
				held = version.holds(keys[i], now)
				compared[number] = held
			}
			return true, held
		}
		for j := range decision.Links {
			decision.Links[j].Stale = staleLink(decision.Links[j], heldAt, atTime)
		}
	}
	return nil
}

// staleLink is that rule for one link, over the versions markStaleLinks read: heldAt reports
// whether the view read the version of that number - the document holds it, and the parser reads
// its markdown - and whether that version holds the decision's text now (storedDecisions.holds).
// A time keys atTime by its own instant (UnixNano), since a time read back from Postgres is the
// same instant in another `time.Time` value, which no map matches.
//
// A version the view did not read leaves the link as it is. A version it read that gives this
// decision no text - its heading was renamed since, or that version carried fewer decisions of
// that heading - holds text that differs from the text now, which it does.
func staleLink(link model.DecisionLink, heldAt func(number int) (read, held bool), atTime map[int64]int) bool {
	read, held := heldAt(link.CreatedVersion)
	if !read || held {
		return false
	}
	if link.To.ChangedAt == nil {
		return false
	}
	number, asked := atTime[link.To.ChangedAt.UnixNano()]
	if !asked {
		return false
	}
	if number == 0 {
		// The spec block last changed before this document held a version of its own, so every
		// change of the decision came after it.
		return true
	}
	read, held = heldAt(number)
	return read && !held
}

// versionsAtTimes is, for each time, the document's greatest version written at or before it:
// the version of decisions.md that stood when a spec block changed, keyed by the time's own
// instant. A time before the document's first version answers 0.
func (s *server) versionsAtTimes(
	ctx context.Context, artifactID string, times []time.Time,
) (map[int64]int, error) {
	at := map[int64]int{}
	if len(times) == 0 {
		return at, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select asked.ord, version.number
		from unnest($2::timestamptz[]) with ordinality as asked(at, ord)
		left join lateral (
			select v.number from artifact_versions v
			where v.artifact_id = $1::uuid and v.created_at <= asked.at
			order by v.number desc limit 1
		) version on true
	`, artifactID, times)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int
		var number *int
		if err := rows.Scan(&ordinal, &number); err != nil {
			return nil, err
		}
		if ordinal < 1 || ordinal > len(times) {
			continue
		}
		at[times[ordinal-1].UnixNano()] = 0
		if number != nil {
			at[times[ordinal-1].UnixNano()] = *number
		}
	}
	return at, rows.Err()
}

// sortedNumbers and sortedTimes are the keys of a set, in order, so one read asks for each once.
func sortedNumbers(set map[int]bool) []int {
	numbers := make([]int, 0, len(set))
	for number := range set {
		numbers = append(numbers, number)
	}
	sort.Ints(numbers)
	return numbers
}

func sortedTimes(set map[int64]time.Time) []time.Time {
	times := make([]time.Time, 0, len(set))
	for _, at := range set {
		times = append(times, at)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	return times
}

// decisionTextSum is the sum a Keep records and the view compares: the decision's whole text, so
// a block removed from the decision, or moved into or out of it, asks for review again as a
// reworded block does. The decision's changed version cannot do that work, since it is the
// greatest of the blocks the decision holds now and a removal leaves every remaining block at
// the version it had.
func decisionTextSum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// decisionSections cuts the decisions document into its sections: each `##` heading outside
// `## Replaced`, and each `###` heading under it, with every block after the heading up to the
// next heading of its level or higher.
func (s *server) decisionSections(ctx context.Context, artifactID string) (string, []decisionSection, error) {
	markdown, blocks, err := s.deps.Docs.TextWithBlocks(ctx, artifactID)
	if err != nil {
		return "", nil, err
	}
	sort.SliceStable(blocks, func(a, b int) bool { return blocks[a].From < blocks[b].From })
	var sections []decisionSection
	var current *decisionSection
	inReplaced := false
	for _, block := range blocks {
		level, title := headingOf(markdown, block)
		if level > 0 {
			if current != nil && level <= current.level {
				sections = append(sections, *current)
				current = nil
			}
			if level <= 2 {
				inReplaced = level == 2 && title == replacedHeading
			}
			if current == nil {
				if !isDecisionHeading(level, inReplaced) {
					continue
				}
				current = &decisionSection{
					headingBlock: block.ID,
					heading:      title,
					level:        level,
					replaced:     inReplaced,
					blockIDs:     []string{block.ID},
					start:        block.From,
					end:          block.To,
				}
				continue
			}
		}
		if current == nil {
			continue
		}
		current.blockIDs = append(current.blockIDs, block.ID)
		if block.To > current.end {
			current.end = block.To
		}
		if block.Type == "paragraph" &&
			strings.HasPrefix(strings.TrimSpace(sliceMarkdown(markdown, block.From, block.To)), unsurePrefix) {
			current.unsure = true
		}
	}
	if current != nil {
		sections = append(sections, *current)
	}
	return markdown, sections, nil
}

// isDecisionHeading reports whether a heading of this level opens a decision: a `##` section
// outside `## Replaced`, or a `###` section under it.
func isDecisionHeading(level int, inReplaced bool) bool {
	if inReplaced {
		return level == 3
	}
	return level == 2
}

// headingOf reads a block's heading level and title from its own canonical markdown: `## Title` is
// level 2 with the title "Title". A block that is no heading answers level 0.
func headingOf(markdown string, block model.ArtifactBlock) (int, string) {
	if block.Type != "heading" {
		return 0, ""
	}
	text := strings.TrimSpace(sliceMarkdown(markdown, block.From, block.To))
	level := 0
	for level < len(text) && text[level] == '#' {
		level++
	}
	if level == 0 {
		return 0, ""
	}
	return level, strings.TrimSpace(text[level:])
}

// sliceMarkdown is markdown[from:to] held to the string's own bounds: a block range the document
// read gives lies inside it, and a range that does not answers "" rather than panicking.
func sliceMarkdown(markdown string, from, to int) string {
	if from < 0 || to > len(markdown) || from > to {
		return ""
	}
	return markdown[from:to]
}

// decisionBlockAsks is each block of the decisions document that mentions an ask, with the asks it
// mentions: the block index's own record of what the document's text cites.
func decisionBlockAsks(ctx context.Context, q queryer, artifactID string) (map[string][]string, error) {
	rows, err := q.Query(ctx, `
		select block_id, to_id from block_refs
		where artifact_id = $1::uuid and to_kind = 'ask' and kind = 'mentions'
		order by block_id, to_id
	`, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	asks := map[string][]string{}
	for rows.Next() {
		var blockID, askID string
		if err := rows.Scan(&blockID, &askID); err != nil {
			return nil, err
		}
		asks[blockID] = append(asks[blockID], askID)
	}
	return asks, rows.Err()
}

// decisionKeeps is every decision of the document a person has kept, by heading block.
func decisionKeeps(ctx context.Context, q queryer, artifactID string) (map[string]model.DecisionKeep, error) {
	rows, err := q.Query(ctx, `
		select block_id, text_sha256, changed_version, kept_by, kept_at
		from decision_keeps where artifact_id = $1::uuid
	`, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keeps := map[string]model.DecisionKeep{}
	for rows.Next() {
		keep := model.DecisionKeep{ArtifactID: artifactID}
		if err := rows.Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion,
			&keep.KeptBy, &keep.KeptAt); err != nil {
			return nil, err
		}
		keeps[keep.BlockID] = keep
	}
	return keeps, rows.Err()
}

// keepDecisionInput is the body of POST /api/v1/artifacts/{id}/blocks/{block_id}/keep.
type keepDecisionInput struct {
	TextSHA256 string `json:"text_sha256" required:"true"`
}

// keepDecision is POST /api/v1/artifacts/{id}/blocks/{block_id}/keep {"text_sha256": "<sum>"}:
// the caller agrees with the decision that heading block opens, as the text they read it at.
// The sum is the `text_sha256` the view served them, and a decision whose text has changed
// since is 409 DECISION_CHANGED with nothing written: a Keep over text nobody read is the one
// thing Keep exists to prevent, as `409 ASK_EDITED` holds an answer to the wording it was given
// on. Any other block - one that is no decision heading, or a decision under `## Replaced`,
// which is no longer the design - is 404 TARGET_NOT_FOUND.
func (s *server) keepDecision(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input keepDecisionInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.TextSHA256 == "" {
		writeError(w, r, apicode.InvalidKeep,
			"text_sha256 is the text_sha256 the decision was read at")
		return
	}
	document, err := s.loadArtifact(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The keep's /api/v2 route is under the document's issue, which the v1 path does not name
	// (dispatch://INFRA-4071/spec R3.1); a document of no issue is refused below.
	if document.IssueKey != nil {
		successorValue(r, "key", *document.IssueKey)
	}
	blockID := r.PathValue("block_id")
	decision, err := s.keptDecision(r.Context(), actor, document, blockID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if decision.TextSHA256 != input.TextSHA256 {
		writeError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	keep, err := s.writeDecisionKeep(r.Context(), actor, document, blockID, decision)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, keep)
}

// writeDecisionKeep records that actor keeps decision, which keptDecision found blockID opens in
// document, as its text stands: the one keep row of that decision, moved to actor and to now on
// a repeat, and decision.kept appended on the document's issue and published once the write
// commits. Both versions' keeps write it, POST /api/v1/artifacts/{id}/blocks/{block_id}/keep and
// PUT /api/v2/issues/{key}/decisions/{block_id}/state.
func (s *server) writeDecisionKeep(
	ctx context.Context, actor model.Actor, document model.Artifact, blockID string, decision model.Decision,
) (model.DecisionKeep, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.DecisionKeep{}, err
	}
	defer tx.Rollback(ctx)
	keep := model.DecisionKeep{ArtifactID: document.ID}
	if err := tx.QueryRow(ctx, `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1::uuid, $2, $3, $4, $5)
		on conflict (artifact_id, block_id) do update
			set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version,
				kept_by = excluded.kept_by, kept_at = now()
		returning block_id, text_sha256, changed_version, kept_by, kept_at
	`, document.ID, blockID, decisionTextSum(decision.Text), decision.ChangedVersion,
		model.CanonicalLogin(actor.ID)).
		Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt); err != nil {
		return model.DecisionKeep{}, err
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(*document.IssueKey).event("decision.kept", actor, map[string]any{
		"artifact_id":     document.ID,
		"block_id":        blockID,
		"changed_version": keep.ChangedVersion,
	}))
	if err != nil {
		return model.DecisionKeep{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.DecisionKeep{}, err
	}
	s.publish(ctx, event)
	return keep, nil
}

// keptDecision is the decision blockID opens in document, refused unless document is the
// decisions.md of its issue - resolved as the view resolves it, by slug and then by filename, so
// Keep and the view never disagree about which document holds the decisions - and that block is
// the heading of a decision outside `## Replaced`, as who may see it. Any other block is the block
// the path names that holds no decision: 404 BLOCK_NOT_FOUND under /api/v2, which /api/v1 names
// TARGET_NOT_FOUND (dispatch://INFRA-4071/spec R7).
func (s *server) keptDecision(ctx context.Context, who model.Actor, document model.Artifact, blockID string) (model.Decision, error) {
	notFound := errorf(apicode.BlockNotFound, "no decision %q in %s", blockID, document.Name)
	if document.IssueKey == nil {
		return model.Decision{}, notFound
	}
	decisionsDocument, found, err := s.issueDecisionsDocument(ctx, *document.IssueKey)
	if err != nil {
		return model.Decision{}, err
	}
	if !found || decisionsDocument.ID != document.ID {
		return model.Decision{}, notFound
	}
	decisions, err := s.readDecisions(ctx, who, document, artifactReference(document), "", nil, false)
	if err != nil {
		return model.Decision{}, err
	}
	for _, decision := range decisions {
		if decision.BlockID == blockID && !decision.Replaced {
			return decision, nil
		}
	}
	return model.Decision{}, notFound
}

// getDocumentRead is GET /api/v1/me/documents/{id}/read: the caller's last read version of the
// document, null when they have read none. It is per-person state, as GET /api/v1/me/state is.
func (s *server) getDocumentRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	document, err := s.loadArtifact(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read := model.DocumentRead{ArtifactID: document.ID}
	var version *int
	var at *time.Time
	err = s.deps.Store.Pool.QueryRow(r.Context(), `
		select version, read_at from user_document_reads where login = $1 and artifact_id = $2::uuid
	`, model.CanonicalLogin(actor.ID), document.ID).Scan(&version, &at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.writeHandlerError(w, r, err)
		return
	}
	read.Version, read.ReadAt = version, at
	WriteJSON(w, http.StatusOK, read)
}

// documentReadInput is the body of PUT /api/v1/me/documents/{id}/read.
type documentReadInput struct {
	Version *int `json:"version" required:"true"`
}

// putDocumentRead is PUT /api/v1/me/documents/{id}/read {"version": n}: the caller has read the
// document through that version. It is the caller's own view state, written as PUT
// /api/v1/me/issues/{key}/state is, and announces nothing. The version is 0 or more and fits
// user_document_reads.version, an integer column (fitsIntegerColumn); anything else is refused
// 400 INVALID_STATE before the write.
func (s *server) putDocumentRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input documentReadInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Version == nil || *input.Version < 0 || !fitsIntegerColumn(*input.Version) {
		writeError(w, r, apicode.InvalidState, fmt.Sprintf("version must be a whole number from 0 to %d", maxIntegerColumn))
		return
	}
	document, err := s.loadArtifact(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read, err := writeDocumentRead(r.Context(), s.deps.Store.Pool, model.CanonicalLogin(actor.ID), document.ID, *input.Version)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

// writeDocumentRead records, through q, that login has read the document artifactID names through
// version, replacing the read it held, and answers the read as stored: the work of PUT
// /api/v1/me/documents/{id}/read, through the pool, and of a document mark's write under /api/v2,
// in the transaction of the request's every mark.
func writeDocumentRead(ctx context.Context, q queryer, login, artifactID string, version int) (model.DocumentRead, error) {
	read := model.DocumentRead{ArtifactID: artifactID}
	var stored int
	var at time.Time
	if err := q.QueryRow(ctx, `
		insert into user_document_reads (login, artifact_id, version) values ($1, $2::uuid, $3)
		on conflict (login, artifact_id) do update set version = excluded.version, read_at = now()
		returning version, read_at
	`, login, artifactID, version).Scan(&stored, &at); err != nil {
		return model.DocumentRead{}, err
	}
	read.Version, read.ReadAt = &stored, &at
	return read, nil
}
