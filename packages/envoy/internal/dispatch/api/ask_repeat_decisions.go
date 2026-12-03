package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The decisions arm of the ask repeat check: the third set of items R1 names, each `##` section of
// an issue's decisions.md in the ask's project outside `## Replaced`, read from the document's
// latest stored version - the version document_search indexes - by the Decisions view's own walk
// (decisionSectionsIn), never from the live text, which can hold edits no version stored yet. The
// filter, the score, the link and the time all read that one version.

// decisionsUncutBytes is the longest markdown whose stored vector search_vector (migration 0087)
// is sure to build from the whole text rather than from a prefix of it.
//
// Postgres refuses a tsvector whose lexemes and positions take more than 1,048,575 bytes
// (MAXSTRPOS, src/backend/tsearch/to_tsany.c), and search_vector catches that refusal and builds
// the vector of the text's first half, quarter, ... instead. Each distinct lexeme takes its own
// bytes, at most one of alignment and two for its count of positions, and each of its positions
// two more, so a token the parser indexes costs the vector at most its length and five bytes. A
// word of the text is at least one byte and a separator; a hyphenated word is indexed whole and as
// each of its parts, so n parts of L bytes in all, written in L+n bytes with their hyphens and the
// separator, cost at most 2L+6n+4, which is greatest per byte for two one-byte parts: 5 per byte;
// a URL, indexed whole, as its host and as its path, costs less per byte than that, and every
// other token is indexed once. search_text (0056) only puts a space into a long run of
// underscore-joined words, which the parser already reads as words of their own, and the ask-block
// removal (20261121060636) only takes text out. So a text of at most MAXSTRPOS/5 bytes always
// fits, and search_vector's first try, the whole text, is the vector it stores.
// TestADecisionsTextAtTheUncutLengthIsIndexedWhole holds that for a text of this length built of
// twenty-part hyphenated runs, the costliest text per byte that 0087 measured.
//
// A decisions.md longer than this is read by the decisions arm whatever its stored vector holds,
// since that vector may hold only a prefix of it, and no part the arm scores is longer than this,
// so Postgres never refuses one (askRepeatDecisionParts).
const decisionsUncutBytes = 1_048_575 / 5

// decisionsRoleSlug is the slug of an issue's decisions document, as its role names it.
var decisionsRoleSlug = model.RoleDocumentSlugs[model.ArtifactRoleDecisions]

// askRepeatDecisionDocuments is the CTE decisions_documents: each issue's decisions.md in project,
// found as the Decisions view finds it (issueDecisionsDocument), the document at the slug its role
// names, else the one document of the issue whose filename it is, and only where the writer may
// read the issue and the document (refs.VisibleKind for writer), so a document the writer may not
// read is never scored. every_reader is whether every reader of the project may read both, which
// makes a match of the document restricted where it is false.
func askRepeatDecisionDocuments(project, visibleProjects, writer, every string) string {
	return `decisions_documents as materialized (
  select ar.id, ar.ref_key, ar.issue_key, i.project_key, ar.slug, ar.kind, ar.is_primary,
         (` + refs.VisibleKind("issue", "i.key", every) + `)
           and (` + refs.VisibleKind("artifact", "ar.ref_key", every) + `) as every_reader
    from issues i
    join artifacts ar on ar.issue_key = i.key
   where i.project_key = ` + project + `
     and i.project_key = any(` + visibleProjects + `::text[])
     and (ar.slug = '` + decisionsRoleSlug + `'
          or ar.kind = 'doc' and ar.name = '` + decisionsDocumentName + `'
             and not exists (select 1 from artifacts r where r.ref_key = i.key || '/` + decisionsRoleSlug + `')
             and not exists (select 1 from artifacts o
                              where o.issue_key = i.key and o.kind = 'doc'
                                and o.name = '` + decisionsDocumentName + `' and o.id <> ar.id))
     and ` + refs.VisibleKind("issue", "i.key", writer) + `
     and ` + refs.VisibleKind("artifact", "ar.ref_key", writer) + `
)`
}

// askRepeatDecisionVersionsSelect reads the latest stored version of each decisions document the
// filter keeps: those where reaches holds, and every one whose latest stored version is longer
// than uncut bytes (octet_length, which reads the TOAST header and no text), since search_vector
// keeps only a prefix of a text whose vector passes Postgres's limit, or holds the text `:::ask{`,
// since search_document_text removes everything from it to the next `:::` by a pattern that reads
// no Markdown structure, so words of the view's sections can be in no stored vector.
func askRepeatDecisionVersionsSelect(reaches, uncut string) string {
	return `select d.id::text, d.ref_key, d.issue_key, d.project_key, d.slug, d.kind, d.is_primary, d.every_reader,
       v.number, v.created_at, v.markdown, v.authors
  from decisions_documents d
  join document_search ds on ds.artifact_id = d.id
  join artifact_versions v on v.artifact_id = d.id and v.number = ds.number
 where v.markdown is not null
   and (` + reaches + `
        or octet_length(v.markdown) > ` + uncut + `
        or strpos(v.markdown, ':::ask{') > 0)
 order by d.issue_key, d.id`
}

// askRepeatDecisionVersionsQuery is the decisions arm's filter for a question the check scores:
// a decisions document is kept where its document_search vector, the vector of its latest stored
// version, holds at least the bar's share of the question's picked weight, scored by the shared
// statement (nearCopyScoreStatement), since a section holds no word its document lacks, so a
// document below the bar holds no section above it.
//
// Parameters: $1 project, $2 the picked lexemes, $3 their idf, $4 visible projects (text[]),
// $5 writer visibility arg, $6 every-reader visibility arg (nil), $7 the bar,
// $8 decisionsUncutBytes.
var askRepeatDecisionVersionsQuery = nearCopyScoreStatement(nearCopyScoreSpec{
	LexemesParam: 2,
	WeightsParam: 3,
	ExtraCTEs:    []string{askRepeatDecisionDocuments("$1", "$4", "$5", "$6")},
	Arms: []string{
		`  select d.id::text as key, w.lexeme, w.idf
    from term_weights w
    join document_search ds on ds.search @@ w.tq
    join decisions_documents d on d.id = ds.artifact_id`,
	},
	Select: askRepeatDecisionVersionsSelect(`d.id::text in (select s.key from scored s where s.score >= $7)`, "$8"),
})

// askRepeatShortDecisionVersionsQuery is the decisions arm's filter for a short question
// (nearCopyIsShortText), which refuses only on a heading of equal words: a decisions document is
// kept where its document_search vector holds every lexeme of the question (an `&` tsquery, one
// probe of the GIN index), since a section whose heading has the question's lexemes lies in such a
// document. A question of no lexeme keeps none by its vector.
//
// Parameters: $1 project, $2 the question, $3 visible projects (text[]), $4 writer visibility
// arg, $5 every-reader visibility arg (nil), $6 decisionsUncutBytes.
var askRepeatShortDecisionVersionsQuery = `with ` + askRepeatDecisionDocuments("$1", "$3", "$4", "$5") + `,
new_query as (
  select (select string_agg(quote_literal(x), ' & ')::tsquery from unnest(title_lexemes($2)) x) as q
)
` + askRepeatDecisionVersionsSelect(`ds.search @@ (select q from new_query)`, "$6")

// askRepeatDecisionBlockTextsQuery reads what the block index recorded of the blocks of each kept
// document's latest stored version (blockIndexTextsAt), as a read at a cut reads it.
//
// Parameters: $1 the documents' ids (uuid[]), $2 each one's version (int[]).
var askRepeatDecisionBlockTextsQuery = `
		select k.artifact_id::text, r.block_id, r.text
		from unnest($1::uuid[], $2::int[]) k(artifact_id, number)
		cross join lateral (` + blockIndexTextsAt("k.artifact_id", "k.number") + `
		) r`

// askRepeatBlockVisibilityQuery answers, for each block node address (`<ref_key>#<block id>`),
// whether the writer may read it and whether every reader of its project may.
//
// Parameters: $1 the addresses (text[]), $2 writer visibility arg, $3 every-reader visibility arg
// (nil).
var askRepeatBlockVisibilityQuery = `
select t.address, ` + refs.VisibleKind("block", "t.address", "$2") + `, ` + refs.VisibleKind("block", "t.address", "$3") + `
  from unnest($1::text[]) t(address)`

// askRepeatDecisionScoreQuery scores each decision section through the shared statement
// (nearCopyScoreStatement) as the distinct picked lexemes any of its parts holds: each part's
// vector is to_tsvector('english', search_text(<part markdown>)), with no ask-block removal, so a
// part's words are the words the view shows, and the statement's union of hits counts each lexeme
// of a section once, as duplicateScoreQuery counts a lexeme an issue's title and spec both hold
// once.
//
// Parameters: $1 the picked lexemes, $2 their idf, $3 each part's section key (text[]), $4 each
// part's markdown (text[]), $5 the bar.
var askRepeatDecisionScoreQuery = nearCopyScoreStatement(nearCopyScoreSpec{
	LexemesParam: 1,
	WeightsParam: 2,
	ExtraCTEs: []string{`section_parts as materialized (
  select p.key, to_tsvector('english', search_text(p.markdown)) as vec
    from unnest($3::text[], $4::text[]) p(key, markdown)
)`},
	Arms: []string{
		`  select p.key, w.lexeme, w.idf
    from term_weights w
    join section_parts p on p.vec @@ w.tq`,
	},
	Select: `select s.key, s.score from scored s where s.score >= $5`,
})

// askRepeatDecisionHeadingsQuery is the short-text rule for decisions (nearCopyIsShortText): a
// short question is refused only by a section whose heading holds the same lexemes, compared as
// duplicateEqualLexemesQuery compares an issue's title, the heading being what names the choice.
//
// Parameters: $1 the question, $2 each section's key (text[]), $3 its heading (text[]).
const askRepeatDecisionHeadingsQuery = `
with new_text as (select title_lexemes($1) as q_lex)
select h.key
  from new_text n
 cross join unnest($2::text[], $3::text[]) h(key, heading)
 where cardinality(n.q_lex) > 0
   and title_lexemes(h.heading) = n.q_lex`

// askRepeatDecisionRunQuery reads the versions of a document before the one the check scored,
// newest first, back to the newest version whose markdown does not hold the section's text there:
// a cut's text is a slice of its version's markdown (decisionCuts), so no version before that one
// can hold the section unchanged through the scored version.
//
// Parameters: $1 the document, $2 the version scored, $3 the section's text in it.
const askRepeatDecisionRunQuery = `
select v.number, v.created_at, coalesce(v.markdown, '')
  from artifact_versions v
 where v.artifact_id = $1::uuid and v.number < $2
   and v.number > coalesce((
         select max(x.number) from artifact_versions x
          where x.artifact_id = $1::uuid and x.number < $2 and strpos(coalesce(x.markdown, ''), $3) = 0), 0)
 order by v.number desc`

// askRepeatDecisionVersion is one decisions.md the filter kept, at its latest stored version.
type askRepeatDecisionVersion struct {
	id, refKey, issueKey, project, slug, kind string
	primary, everyReader                      bool
	number                                    int
	at                                        time.Time
	markdown                                  string
	authors                                   []byte
}

// askRepeatDecision is what the time of a listed decision is read from (unchangedSince): the
// version of its document the check scored, that version's stored markdown and the rendering the
// walk read, and where the section's heading block starts in that rendering, its heading and its
// occurrence.
type askRepeatDecision struct {
	artifactID       string
	number           int
	at               time.Time
	stored, rendered string
	start            int
	heading          string
	occurrence       int
}

// askRepeatDecisionItem is one decision section the writer may read, as the arm scores it: the
// version it stands in, the section's name, the visible text of its parts, and the address of
// each block it draws on that not every reader of the project may read.
type askRepeatDecisionItem struct {
	version          *askRepeatDecisionVersion
	decision         *askRepeatDecision
	duplicateHeading bool
	pieces           []string
	restrictedBlocks []string
}

// byteRange is [from, to) of a markdown.
type byteRange struct{ from, to int }

// readDecisionRepeatCandidatesInTx is the decisions arm, on the shared near-copy read
// (read.SetStage(nearCopyStageDecisions) while it reads): the decision sections of the project's
// decisions.md documents at or above floor, or, for a short question, those whose heading holds the
// question's lexemes. unreadable is whether the filter kept a document whose latest stored version
// no parser of this build can cut: such a version gives no item, neither its whole text, which
// would join words of separate decisions, hold `## Replaced` and name no heading, nor the live
// tree, which can hold edits no version holds, so the check could not read every item R1 names.
func (s *server) readDecisionRepeatCandidatesInTx(
	ctx context.Context,
	read nearCopyReadTx,
	project, question string,
	visibleProjects []string,
	caller model.Actor,
	floor float64,
) (matches []scoredAskRepeat, unreadable bool, documents int, err error) {
	read.SetStage(nearCopyStageDecisions)
	writerVis := refs.VisibilityArg(caller.Recorded())
	everyVis := refs.VisibilityArg(everyReader)
	var rows pgx.Rows
	if read.Terms.Short {
		rows, err = read.Tx.Query(ctx, askRepeatShortDecisionVersionsQuery,
			project, question, visibleProjects, writerVis, everyVis, decisionsUncutBytes)
	} else {
		rows, err = read.Tx.Query(ctx, askRepeatDecisionVersionsQuery,
			project, read.Terms.Lexemes, read.Terms.Weights, visibleProjects, writerVis, everyVis, floor, decisionsUncutBytes)
	}
	if err != nil {
		return nil, false, 0, err
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (askRepeatDecisionVersion, error) {
		var version askRepeatDecisionVersion
		err := row.Scan(&version.id, &version.refKey, &version.issueKey, &version.project, &version.slug,
			&version.kind, &version.primary, &version.everyReader, &version.number, &version.at,
			&version.markdown, &version.authors)
		return version, err
	})
	if err != nil || len(versions) == 0 {
		return nil, false, 0, err
	}
	items, unreadable, err := askRepeatDecisionSections(ctx, read.Tx, versions, writerVis, everyVis)
	if err != nil || len(items) == 0 {
		return nil, unreadable, len(versions), err
	}
	scores, err := scoreAskRepeatDecisionItems(ctx, read, question, items, floor)
	if err != nil || len(scores) == 0 {
		return nil, unreadable, len(versions), err
	}
	matches, err = s.askRepeatDecisionMatches(ctx, read.Tx, items, scores)
	return matches, unreadable, len(versions), err
}

// askRepeatDecisionSections lists the decision sections of each kept version the writer may read.
// Each version is parsed as a stored rendering (pmdoc.ParseRendering, which reads renderings the
// write parser refuses) and rendered with its block offsets (pmdoc.RenderWithBlockOffsets),
// writing nothing, and walked as the Decisions view walks the document (decisionSectionsIn), so
// every section the view lists is an item, a heading inside a quote, a list item or a footnote
// definition included. A version the parser refuses gives none, and makes unreadable true.
//
// A block of a visible document can be reserved to its author, so each block of a version takes
// its id as the block index's record of that version establishes it (establishedBlockIDs), each
// recorded id is checked with refs.VisibleKind("block", ...), and a block whose established id is
// hidden from the writer, or that has no established id and whose text is the text of a hidden
// recorded id, is hidden from the writer: a section whose heading block is hidden, or stands in a
// hidden block, is no item for the writer, and the text of every other hidden block is left out of
// the section that holds it, so a paragraph under a hidden heading stays in that heading's section
// and never reaches the section above it. A block not every reader of the project may read, by the
// same rule, makes a match that draws on it restricted (askRepeatDecisionItem.restrictedBlocks).
//
// A section's text is each of its blocks, and a block that the view's cut holds whole across the
// heading that closes the section - a list, a quote, a footnote definition or a typed block such as
// a callout holding that heading - is cut at the start of that heading's line, so no word past the
// closing heading, a `## Replaced` section's or the next decision's, is scored for the section.
func askRepeatDecisionSections(
	ctx context.Context, tx pgx.Tx, versions []askRepeatDecisionVersion, writerVis, everyVis any,
) ([]askRepeatDecisionItem, bool, error) {
	type walked struct {
		version  *askRepeatDecisionVersion
		rendered string
		blocks   []model.ArtifactBlock
		sections []decisionSection
	}
	unreadable := false
	walks := make([]walked, 0, len(versions))
	for index := range versions {
		version := &versions[index]
		rendered, blocks, err := askRepeatDecisionRendering(version.markdown)
		if err != nil {
			unreadable = true
			slog.Warn("dispatch: the repeat check cannot cut a decisions document's latest stored version",
				"artifact", version.id, "version", version.number, "error", err)
			continue
		}
		sections := decisionSectionsIn(rendered, blocks)
		for _, section := range sections {
			if !section.replaced {
				walks = append(walks, walked{version: version, rendered: rendered, blocks: blocks, sections: sections})
				break
			}
		}
	}
	if len(walks) == 0 {
		return nil, unreadable, nil
	}

	ids := make([]string, len(walks))
	numbers := make([]int, len(walks))
	for index, walk := range walks {
		ids[index], numbers[index] = walk.version.id, walk.version.number
	}
	rows, err := tx.Query(ctx, askRepeatDecisionBlockTextsQuery, ids, numbers)
	if err != nil {
		return nil, unreadable, err
	}
	recorded := make(map[string]map[string]string, len(walks))
	var artifactID, blockID, text string
	if _, err := pgx.ForEachRow(rows, []any{&artifactID, &blockID, &text}, func() error {
		if recorded[artifactID] == nil {
			recorded[artifactID] = map[string]string{}
		}
		recorded[artifactID][blockID] = text
		return nil
	}); err != nil {
		return nil, unreadable, err
	}

	// Each block's addresses: its established id's, or, for a block with none, those of the
	// recorded ids that hold its text.
	addressesOf := make([][][]string, len(walks))
	var addresses []string
	listed := map[string]bool{}
	for index, walk := range walks {
		texts := recorded[walk.version.id]
		established := establishedBlockIDs(walk.rendered, walk.blocks, texts)
		holders := make(map[string][]string, len(texts))
		for id, text := range texts {
			holders[text] = append(holders[text], id)
		}
		addressesOf[index] = make([][]string, len(walk.blocks))
		for block := range walk.blocks {
			held := holders[walk.rendered[walk.blocks[block].From:walk.blocks[block].To]]
			if established[block] != "" {
				held = established[block : block+1]
			}
			for _, id := range held {
				address := walk.version.refKey + "#" + id
				addressesOf[index][block] = append(addressesOf[index][block], address)
				if !listed[address] {
					listed[address] = true
					addresses = append(addresses, address)
				}
			}
		}
	}
	writerSees, everySees := map[string]bool{}, map[string]bool{}
	if len(addresses) > 0 {
		rows, err := tx.Query(ctx, askRepeatBlockVisibilityQuery, addresses, writerVis, everyVis)
		if err != nil {
			return nil, unreadable, err
		}
		var address string
		var writer, every bool
		if _, err := pgx.ForEachRow(rows, []any{&address, &writer, &every}, func() error {
			writerSees[address], everySees[address] = writer, every
			return nil
		}); err != nil {
			return nil, unreadable, err
		}
	}

	var items []askRepeatDecisionItem
	for index, walk := range walks {
		hidden := make([]bool, len(walk.blocks))
		var hiddenRanges []byteRange
		for block := range walk.blocks {
			for _, address := range addressesOf[index][block] {
				if !writerSees[address] {
					hidden[block] = true
				}
			}
			if hidden[block] {
				hiddenRanges = append(hiddenRanges, byteRange{walk.blocks[block].From, walk.blocks[block].To})
			}
		}
		hiddenRanges = mergeByteRanges(walk.rendered, hiddenRanges, false)
		withheld := func(block int) bool {
			return hidden[block] || coveredBy(hiddenRanges, byteRange{walk.blocks[block].From, walk.blocks[block].To})
		}
		seen := map[string]int{}
		counts := map[string]int{}
		for _, section := range walk.sections {
			counts[section.heading]++
		}
		for _, section := range walk.sections {
			occurrence := seen[section.heading]
			seen[section.heading] = occurrence + 1
			if section.replaced || withheld(section.members[0]) {
				continue
			}
			closing := section.closedAt
			if closing < len(walk.rendered) {
				closing = strings.LastIndexByte(walk.rendered[:closing], '\n') + 1
			}
			var held []byteRange
			restricted := map[string]bool{}
			var restrictedBlocks []string
			for _, member := range section.members {
				block := walk.blocks[member]
				if to := min(block.To, closing); to > block.From {
					held = append(held, byteRange{block.From, to})
				}
				if withheld(member) {
					continue
				}
				for _, address := range addressesOf[index][member] {
					if !everySees[address] && !restricted[address] {
						restricted[address] = true
						restrictedBlocks = append(restrictedBlocks, address)
					}
				}
			}
			kept := subtractByteRanges(mergeByteRanges(walk.rendered, held, true), hiddenRanges)
			pieces := make([]string, len(kept))
			for piece, at := range kept {
				pieces[piece] = walk.rendered[at.from:at.to]
			}
			items = append(items, askRepeatDecisionItem{
				version: walk.version,
				decision: &askRepeatDecision{
					artifactID: walk.version.id,
					number:     walk.version.number,
					at:         walk.version.at,
					stored:     walk.version.markdown,
					rendered:   walk.rendered,
					start:      section.start,
					heading:    section.heading,
					occurrence: occurrence,
				},
				duplicateHeading: counts[section.heading] > 1,
				pieces:           pieces,
				restrictedBlocks: restrictedBlocks,
			})
		}
	}
	return items, unreadable, nil
}

// askRepeatDecisionRendering is a stored version's rendering and its blocks, whose byte ranges
// index it: the version parsed as a stored rendering (pmdoc.ParseRendering) and rendered with its
// block offsets (pmdoc.RenderWithBlockOffsets), writing nothing. Only a typed block's id is the
// version's own; the parse mints every other (establishedBlockIDs).
func askRepeatDecisionRendering(markdown string) (string, []model.ArtifactBlock, error) {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return "", nil, err
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return "", nil, err
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	return rendered, blocks, nil
}

// scoreAskRepeatDecisionItems scores each item, by its index in items: for a short question
// (nearCopyIsShortText) 1 for each item whose heading holds the question's lexemes
// (askRepeatDecisionHeadingsQuery), else the share of the picked weight its parts hold
// (askRepeatDecisionScoreQuery), at or above floor.
func scoreAskRepeatDecisionItems(
	ctx context.Context, read nearCopyReadTx, question string, items []askRepeatDecisionItem, floor float64,
) (map[int]float64, error) {
	var rows pgx.Rows
	var err error
	if read.Terms.Short {
		keys := make([]string, len(items))
		headings := make([]string, len(items))
		for index, item := range items {
			keys[index], headings[index] = strconv.Itoa(index), item.decision.heading
		}
		rows, err = read.Tx.Query(ctx, askRepeatDecisionHeadingsQuery, question, keys, headings)
	} else {
		var keys, parts []string
		for index, item := range items {
			key := strconv.Itoa(index)
			for _, part := range askRepeatDecisionParts(item.pieces) {
				keys = append(keys, key)
				parts = append(parts, part)
			}
		}
		rows, err = read.Tx.Query(ctx, askRepeatDecisionScoreQuery, read.Terms.Lexemes, read.Terms.Weights, keys, parts, floor)
	}
	if err != nil {
		return nil, err
	}
	scores := map[int]float64{}
	var key string
	score := 1.0
	scanned := []any{&key}
	if !read.Terms.Short {
		scanned = append(scanned, &score)
	}
	if _, err := pgx.ForEachRow(rows, scanned, func() error {
		index, err := strconv.Atoi(key)
		if err != nil || index < 0 || index >= len(items) {
			return fmt.Errorf("the decision score answered key %q, which names no section", key)
		}
		scores[index] = score
		return nil
	}); err != nil {
		return nil, err
	}
	return scores, nil
}

// askRepeatDecisionMatches is each scored item as a match: its candidate names the scored version
// (artifactReference's address with its version, `dispatch://KEY/artifact/<slug>@v<n>`), the
// section's heading and occurrence, and answers with the heading; its time is the scored version's
// until askRepeatDecisionTimes reads the time of the earliest version from which the section is
// unchanged, for the matches the refusal lists. The asks it names are read from the section's own
// markdown with the reference grammar, as the document's own index reads the version
// (refs.Reader.Mentions, resolved for the version's writer), never from block_refs, which holds the
// live block ids a stored version does not keep.
func (s *server) askRepeatDecisionMatches(
	ctx context.Context, tx pgx.Tx, items []askRepeatDecisionItem, scores map[int]float64,
) ([]scoredAskRepeat, error) {
	readers := map[*askRepeatDecisionVersion]*refs.Reader{}
	matches := make([]scoredAskRepeat, 0, len(scores))
	for index, item := range items {
		score, matched := scores[index]
		if !matched {
			continue
		}
		version := item.version
		reader := readers[version]
		if reader == nil {
			var writers []model.Actor
			if version.authors != nil {
				if err := json.Unmarshal(version.authors, &writers); err != nil {
					return nil, fmt.Errorf("decode the authors of version %d of %s: %w", version.number, version.id, err)
				}
			}
			var writer model.Actor
			if len(writers) > 0 {
				writer = writers[0]
			}
			reader = refs.NewReader(ctx, tx, writer, "artifact", version.id, s.deps.Origins)
			readers[version] = reader
		}
		var cited []string
		for _, located := range reader.Mentions(strings.Join(item.pieces, "\n\n")) {
			if located.Kind == "ask" && located.ID != "" {
				cited = append(cited, located.ID)
			}
		}
		issueKey := version.issueKey
		matches = append(matches, scoredAskRepeat{
			Candidate: model.AskRepeatCandidate{
				Kind: "decision",
				Ref: refs.ArtifactRef(&issueKey, version.project, nil, version.slug, version.kind, version.primary) +
					"@v" + strconv.Itoa(version.number),
				Heading:    item.decision.heading,
				Occurrence: item.decision.occurrence,
				Href:       issueDocumentHref("/issues/"+issueKey, version.slug, version.primary),
				Answer:     item.decision.heading,
				AnsweredAt: version.at.UTC().Format(time.RFC3339),
			},
			Score:            score,
			Project:          version.project,
			Restricted:       !version.everyReader || len(item.restrictedBlocks) > 0,
			RestrictedBlocks: item.restrictedBlocks,
			CitedAsks:        cited,
			DuplicateHeading: item.duplicateHeading,
			TieBreak:         version.at,
			decision:         item.decision,
		})
	}
	return matches, nil
}

// askRepeatDecisionTimes sets the time of each decision among matches, the matches the refusal
// lists, to the time of the earliest stored version of its document from which its section's text
// is unchanged through the version the check scored (unchangedSince).
func askRepeatDecisionTimes(ctx context.Context, q queryer, matches []scoredAskRepeat) error {
	for index := range matches {
		decision := matches[index].decision
		if decision == nil {
			continue
		}
		at, err := decision.unchangedSince(ctx, q)
		if err != nil {
			return err
		}
		matches[index].Candidate.AnsweredAt = at.UTC().Format(time.RFC3339)
	}
	return nil
}

// unchangedSince is the time of the earliest stored version of the decision's document from which
// the decision's text is unchanged through the version the check scored. Each version is cut as
// the Decisions view cuts a stored version (decisionCuts, through the cuts the process keeps,
// documentCuts), and the decision is named across versions by its heading and its occurrence
// (sectionKey). A decision with no cut - its heading stands in a list item, a quote or a footnote
// definition - is read as written at the scored version, as is one whose text the version before
// it does not hold.
func (d *askRepeatDecision) unchangedSince(ctx context.Context, q queryer) (time.Time, error) {
	scored := documentCuts.cut(documentCutKey{artifactID: d.artifactID, number: d.number}, d.stored)
	key, found := d.cutKey(scored)
	if !found {
		return d.at, nil
	}
	section := scored.cuts[key]
	rows, err := q.Query(ctx, askRepeatDecisionRunQuery, d.artifactID, d.number, section.text)
	if err != nil {
		return time.Time{}, err
	}
	type earlier struct {
		number   int
		at       time.Time
		markdown string
	}
	run, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (earlier, error) {
		var version earlier
		err := row.Scan(&version.number, &version.at, &version.markdown)
		return version, err
	})
	if err != nil {
		return time.Time{}, err
	}
	since := d.at
	for _, version := range run {
		cut := documentCuts.cut(documentCutKey{artifactID: d.artifactID, number: version.number}, version.markdown)
		held, ok := cut.cuts[key]
		if !ok || held.sum != section.sum {
			break
		}
		since = version.at
	}
	return since, nil
}

// cutKey is the key of the decision's cut in scored, the cut of the version the check scored: the
// cut that starts where the decision's heading does, where the walk read the stored markdown
// itself, and otherwise the cut of its heading and occurrence.
func (d *askRepeatDecision) cutKey(scored documentCut) (sectionKey, bool) {
	if d.stored == d.rendered {
		for key, cut := range scored.cuts {
			if cut.start == d.start {
				return key, true
			}
		}
		return sectionKey{}, false
	}
	key := sectionKey{heading: d.heading, occurrence: d.occurrence}
	_, found := scored.cuts[key]
	return key, found
}

// askRepeatDecisionParts is a section's visible text as the parts the score reads: each piece
// whole, and a piece longer than decisionsUncutBytes as slices of it of at most that length, each
// cut at a word boundary, so no part's vector passes Postgres's limit.
func askRepeatDecisionParts(pieces []string) []string {
	parts := make([]string, 0, len(pieces))
	for _, piece := range pieces {
		for len(piece) > decisionsUncutBytes {
			cut := strings.LastIndexAny(piece[:decisionsUncutBytes+1], " \t\n\r\f\v")
			if cut <= 0 {
				// A run of more than decisionsUncutBytes with no blank: cut it at a rune.
				cut = decisionsUncutBytes
				for cut > 0 && !utf8.RuneStart(piece[cut]) {
					cut--
				}
			}
			parts = append(parts, piece[:cut])
			piece = strings.TrimLeft(piece[cut:], " \t\n\r\f\v")
		}
		if piece != "" {
			parts = append(parts, piece)
		}
	}
	return parts
}

// mergeByteRanges merges ranges, sorted by from, into the ranges they cover together, in order:
// ranges that overlap or touch, and with acrossBlank, ranges between which markdown holds only
// blanks, such as the blank line between two blocks, which no word stands in.
func mergeByteRanges(markdown string, ranges []byteRange, acrossBlank bool) []byteRange {
	var merged []byteRange
	for _, next := range ranges {
		if last := len(merged) - 1; last >= 0 && (next.from <= merged[last].to ||
			acrossBlank && strings.TrimSpace(markdown[merged[last].to:next.from]) == "") {
			merged[last].to = max(merged[last].to, next.to)
			continue
		}
		merged = append(merged, next)
	}
	return merged
}

// subtractByteRanges is kept less removed, both merged and in order (mergeByteRanges).
func subtractByteRanges(kept, removed []byteRange) []byteRange {
	var left []byteRange
	for _, at := range kept {
		from := at.from
		for _, gone := range removed {
			if gone.to <= from || gone.from >= at.to {
				continue
			}
			if gone.from > from {
				left = append(left, byteRange{from, gone.from})
			}
			from = max(from, gone.to)
		}
		if from < at.to {
			left = append(left, byteRange{from, at.to})
		}
	}
	return left
}

// coveredBy reports whether one of ranges, merged and in order, holds at whole.
func coveredBy(ranges []byteRange, at byteRange) bool {
	for _, held := range ranges {
		if held.from <= at.from && at.to <= held.to {
			return true
		}
	}
	return false
}
