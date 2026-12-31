package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	SearchDefaultLimit = 20
	SearchMaxLimit     = 50

	searchFusionK       = 60
	searchKeywordWeight = 1.0
	searchMeaningWeight = 0.4
	searchOwnKeyLead    = 1.0

	searchHitRankChars     = 65536
	searchEmbedTimeout     = 3 * time.Second
	searchEmbedWaitReserve = 1700 * time.Millisecond
	searchEmbedBudget      = 900 * time.Millisecond
	searchMeaningFloor     = 0.25
	headlineOptions        = "MaxWords=24, MinWords=12, MaxFragments=1"
	searchWindowCandidates = 10 * contracts.SearchKindDepth
)

type searchProjectScope int

const (
	searchOneProject searchProjectScope = iota
	searchSeveralProjects
)

func (scope searchProjectScope) of(column string) string {
	if scope == searchSeveralProjects {
		return column + " = any($2::text[])"
	}
	return "($2 = '' or " + column + " = $2)"
}

func (scope searchProjectScope) parameter() string {
	if scope == searchSeveralProjects {
		return "$2::text[]"
	}
	return "$2::text"
}

func (scope searchProjectScope) ofReadable(column string) string {
	return scope.ofReadableBy(column, searchViewer)
}

func (scope searchProjectScope) ofReadableBy(column, viewer string) string {
	return scope.of(column) + " and " + searchPlanNeutral(access.ProjectClause(column, viewer))
}

func (scope searchProjectScope) ofOwnedReadable(column, session string) string {
	return scope.ofOwnedReadableBy(column, session, searchViewer)
}

func (scope searchProjectScope) ofOwnedReadableBy(column, session, viewer string) string {
	return scope.of(column) + " and " + searchPlanNeutral(access.OwnedRowClause(column, session, viewer))
}

type searchWindow int

const (
	searchSince searchWindow = iota
	searchUntil
)

func joinKeywordSearchArms(kinds SearchKinds, arms [len(SearchIndexedKinds)]string, extra ...string) string {
	selected := make([]string, 0, len(arms))
	for index, arm := range arms {
		if kinds&(1<<index) == 0 {
			selected = append(selected, arm)
		}
	}
	sql := strings.Join(selected, "\n  union all")
	if kinds&1 == 0 {
		return sql
	}
	columns := "kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,\n" +
		"                issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r"
	for _, name := range extra {
		columns += ", " + name
	}
	return `select * from (` + sql + `
) keyword_arms(` + columns + `)`
}

func searchRowFilters(status, author, written string, window searchWindow) string {
	return searchStatusFilter(status) + searchAuthorFilter(author) + searchWrittenFilter(written, window)
}

func searchStatusFilter(status string) string {
	return `
     and (q.status_filter = '' or ` + status + ` = q.status_filter)`
}

func searchAuthorFilter(author string) string {
	return `
     and (q.author_filter = '' or ` + author + `->>'id' = q.author_filter)`
}

func searchWrittenFilter(written string, window searchWindow) string {
	filter := `
     and (q.updated_since is null or ` + written + ` >= q.updated_since)`
	if window == searchUntil {
		filter += `
     and (q.updated_to is null or ` + written + ` < q.updated_to)`
	}
	return filter
}

func searchKeywordRank(searchColumn string) string {
	return "ts_rank_cd(" + searchColumn + ", q.tsq, 32)"
}

const askBlockNodeSQL = `case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end`

var searchOwnKeyScoreSQL = fmt.Sprintf(`%g + 1.0 / (1 + coalesce(array_position((select own_keys from q), id), cardinality((select own_keys from q))))`, searchOwnKeyLead)

var searchFusedSQL = fmt.Sprintf(`fused as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own) then %[3]s
              else sum(case list when 'keyword' then %[1]g * r else %[2]g * r end) / ($8 + 1)
          end as score
    from legs group by kind, id
),
`, searchKeywordWeight, searchMeaningWeight, searchOwnKeyScoreSQL)

var (
	windowOwnerUUID = store.CanonicalUUID(`split_part(e.id, '#', 1)`)
	windowItemUUID  = windowItemUUIDOf("e")
)

func windowItemUUIDOf(alias string) string {
	return store.CanonicalUUID("split_part(split_part(" + alias + ".id, '#', 1), '/', 2)")
}

var searchPresentTexts = `  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched,
  -- with the answer read from the ask's node (askrows.FoundText). A document hit that is an
  -- uploaded text file has no markdown, and its snippet is cut from its file text (file_text, the
  -- text its search item holds).
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then coalesce(
        (select ` + versions.TextOf("v") + ` from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1), -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
        (select f.text from file_text f where f.artifact_id = r.artifact_id and f.state = 'text'))
      when 'comment' then (select ` + refs.StatusCommentBodySQL("c.body", "c.author", searchViewer) + ` from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.found_text from ` + askrows.Judged(askrows.ID, askrows.FoundText) + ` k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  offset 0) txt on true
`

const (
	searchHeadlineSQL       = `ts_headline('english', src.text, q.tsq, 'StartSel=' || sel.start_sel || ', StopSel=' || sel.stop_sel || ', ' || `
	searchHeadlineSelectSQL = searchHeadlineSQL + `$5) as headline,
       src.text, sel.start_sel, sel.stop_sel, sel.is_free,
       src.window_start, origin.text as origin_text, origin.pieces as origin_pieces`
	searchSentinelLateralSQL = `  -- The pair of private-use characters the headline is cut and read with (searchHeadlineSelectSQL).
  left join lateral (
    select p.start_sel, p.stop_sel,
           coalesce(strpos(src.text, p.start_sel) = 0 and strpos(src.text, p.stop_sel) = 0, false) as is_free
      from (values (1, U&'\E000', U&'\E001'), (2, U&'\E002', U&'\E003'), (3, U&'\E004', U&'\E005'),
                   (4, U&'\E006', U&'\E007'), (5, U&'\E008', U&'\E009'), (6, U&'\E00A', U&'\E00B'),
                   (7, U&'\E00C', U&'\E00D'), (8, U&'\E00E', U&'\E00F')) as p(ord, start_sel, stop_sel)
     order by is_free desc, p.ord
     limit 1
  ) sel on true
`
)

var searchPartsSelectSQL = searchPartsSelect("$5")

func searchPartsSelect(options string) string {
	return `case when ` + searchPartsGateSQL + `
            then ts_headline('english',
                             regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g'),
                             (select q.tsq from q),
                             'StartSel=' || p.start_sel || ', StopSel=' || p.stop_sel || ', ' || ` + options + `)
       end as headline_parts,
       case when ` + searchPartsGateSQL + `
            then regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g')
       end as text_parts`
}

var searchSourceWindowSQL = fmt.Sprintf(`  -- Cut a window around the first term, or from the head of the source.
  left join lateral (
    select case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500)
             else 1 end as window_start
  ) source_start on true
  left join lateral (
    select search_text(substr(txt.text, source_start.window_start, %d)) as text,
           source_start.window_start
  offset 0) src on true
`, pmdoc.SearchWindowChars)

const searchPartsGateSQL = `p.is_free and strpos(p.headline, p.start_sel) = 0
       and p.text ~ '[[:alnum:]][.:/][[:alnum:]]'
       and exists (select from regexp_matches((select q.tsq from q)::text, '''([^'']+)''', 'g') as lexeme(word)
                    where strpos(lower(p.text), lexeme.word[1]) > 0
                       or lexeme.word[1] like '%i'
                          and strpos(lower(p.text), left(lexeme.word[1], -1) || 'y') > 0)`

func searchPageAndTailReading(legsSource, texts, shown string, seen int) string {
	page := "page"
	if shown != "" {
		page = searchAsOfRankedPage
	}
	return fmt.Sprintf(`%[2]s as (
  select l.*, f.score, f.own_lead
    from %[1]s l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)%[3]s
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.artifact_slug, p.artifact_name, p.artifact_is_primary, p.id, p.block_id, p.hit_block_id, p.score::float8,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[6]s, p.capped
  from (
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text as owner_artifact_id, r.owner_name,
       ar.slug as artifact_slug, ar.name as artifact_name, coalesce(ar.is_primary, false) as artifact_is_primary,
       r.id, r.block_id, hit.block_id as hit_block_id, r.score,
       %[4]s, t.capped,
       r.own_lead, r.updated_at
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
%[5]s order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
  ) p
 order by p.score desc, case when p.own_lead then p.id end, p.updated_at desc, p.id
`, legsSource, page, shown, searchHeadlineSelectSQL, searchSnippetLaterals(texts, seen), searchPartsSelectSQL)
}

func searchSnippetLaterals(texts string, seen int) string {
	visibleBlock := refs.VisibleEnd(searchBlockKinds, `case r.kind when 'document' then 'block' else r.kind || '_block' end`,
		`case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id`,
		true, searchParam(seen))
	return fmt.Sprintf(`%[1]s%[2]s%[3]s%[4]s  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_history x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where %[5]s
     order by ts_rank_cd(to_tsvector('english', search_text(left(coalesce(block.text, ''), %[6]d))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
`, texts, searchSourceWindowSQL, searchOriginLateralWithPlans(seen), searchSentinelLateralSQL, visibleBlock, searchHitRankChars)
}

var searchRerankTexts = strings.Replace(searchPresentTexts, "\n    end as text\n", "\n    end || '' as text\n", 1)

const searchRerankPlanTaskOpening = `'(:::plan_task)[ \t]*\{[^\r\n]*', '\1', 'g'`

func searchPresentPageAndTail(seen int, rerank bool) string {
	pageStart, pageEnd := "", "limit $3 offset $6"
	texts := searchPresentTexts
	snippetColumns, lookup, payload, payloadInner, passagePage := "", "", "", "", ""
	if rerank {
		texts = searchRerankTexts
		pageStart = "select h.*, row_number() over (order by " + searchPresentOrder("h") + ") as position from (\n  "
		pageEnd = fmt.Sprintf("limit greatest(%d, $3::bigint + $6::bigint)) h", SearchRerankDepth)
		snippetColumns = "r.position, indexed.rerank_text, "
		payload, payloadInner = ", p.rerank_text, p.passage_id, p.own_lead", ", x.rerank_text"
		passagePage = " and false"
		lookup = fmt.Sprintf(`  -- Each item's text in the form store's search item sources index it, built from the current
    -- content and not read from search_items, whose row can be older than the item. Posts use the
    -- caller-visible text. A plan task's opening keeps its name and loses its attribute set, cut
    -- from the markdown before anything else reads it: ids and references say nothing of what the
    -- text is about, and a reference can name an item the caller cannot read.
  left join lateral (
    select case r.kind
      when 'issue' then (select search_text(r.id) || ' ' || search_text(txt.text) || E'\n' ||
                                search_document_text(regexp_replace(s.markdown, %[2]s))
                           from (select coalesce((select v.markdown from artifacts a
                                                    join artifact_versions v on v.artifact_id = a.id
                                                   where a.issue_key = r.id and a.is_primary
                                                     and not exists (select 1 from artifact_deletions ad
                                                                      where ad.artifact_id = a.id and ad.deleted_at is not null)
                                                   order by v.number desc limit 1), '') || '' as markdown offset 0) s)
      when 'document' then search_text(ar.name) || ' ' || search_text(ar.slug) || E'\n' ||
                           search_document_text(regexp_replace(coalesce(txt.text, ''), %[2]s))
      else search_text(txt.text)
    end as rerank_text
    where r.position <= %[1]d
  ) indexed on true
`, SearchRerankDepth, searchRerankPlanTaskOpening)
	}
	statement := fmt.Sprintf(`page as (
  %[6]sselect * from (select l.*, f.score, f.own_lead, f.passage_id, f.passage_score
                   from legs_unique l join fused f using (kind, id)) h
   order by %[1]s
   %[7]s
),
snippets as (
  select r.kind, r.id, r.issue_key, r.issue_title, r.issue_status,
         r.owner_project, r.owner_slug, r.owner_artifact_id, r.owner_name,
         r.block_id, r.score, r.own_lead, r.updated_at, r.passage_id, r.passage_score,
         ar.slug as ar_slug, ar.name as ar_name, ar.is_primary as ar_is_primary,
         hit.block_id as match_block_id,
         %[8]s%[3]s
    from page r cross join q
    left join artifacts ar on ar.id = r.artifact_id
%[4]s%[9]s)
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.ar_slug, p.ar_name, p.ar_is_primary, p.id, p.block_id, p.hit_block_id, p.score,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[5]s, p.capped%[10]s
  from (
select t.total, t.reachable, x.kind, case when x.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       x.issue_key, x.issue_title, x.issue_status,
       x.owner_project, x.owner_slug, x.owner_artifact_id::text as owner_artifact_id, x.owner_name,
       x.ar_slug, x.ar_name, coalesce(x.ar_is_primary, false) as ar_is_primary, x.id, x.block_id,
       x.match_block_id as hit_block_id,
       x.score::float8 as score,
       case when p.id is not null then p.headline else x.headline end as headline,
       case when p.id is not null then p.text else x.text end as text,
       -- A page with no hit answers one row of totals and no snippet row (x is null), which the
       -- scanner skips on its null kind; its sentinel pair and window start are still read into
       -- non-null columns, so they fall back to the first pair and the text's head as the inline
       -- sel lateral gives them for a null text (searchSentinelLateralSQL). Each snippet column
       -- carries the name the scanner and searchTaskOriginColumns read it by, as main's does.
       case when p.id is not null then p.start_sel else coalesce(x.start_sel, U&'\E000') end as start_sel,
       case when p.id is not null then p.stop_sel else coalesce(x.stop_sel, U&'\E001') end as stop_sel,
       case when p.id is not null then p.is_free else coalesce(x.is_free, false) end as is_free,
       case when p.id is not null then p.window_start else coalesce(x.window_start, 1) end as window_start,
       case when p.id is not null then p.origin_text else x.origin_text end as origin_text,
       case when p.id is not null then p.origin_pieces else x.origin_pieces end as origin_pieces,
       t.capped, x.passage_score, x.passage_id, x.own_lead, x.updated_at%[11]s
  from totals t cross join q
  left join snippets x on true
  left join snippets p on x.passage_id is not null and p.id = x.passage_id and p.kind = 'document'%[12]s
  ) p
 order by %[2]s
`, searchPresentOrder("h"), searchPresentOrder("p"), searchHeadlineSelectSQL, searchSnippetLaterals(texts, seen), searchPartsSelectSQL,
		pageStart, pageEnd, snippetColumns, lookup, payload, payloadInner, passagePage)
	return statement
}

func searchPresentOrder(a string) string {
	return "coalesce(" + a + ".passage_score, " + a + ".score) desc, case when " + a + ".own_lead then " + a + ".id end, " +
		a + ".updated_at desc, case when " + a + ".passage_score is not null then " + a + ".passage_id else " + a + ".id end, " +
		a + ".passage_score is null"
}

const (
	searchSeenParam             = 13
	searchSeenParamUntil        = searchSeenParam + 1
	searchMeaningSeenParam      = 16
	searchMeaningSeenParamUntil = searchMeaningSeenParam + 1
)

func searchQOpener(base int, inline bool) string {
	return searchQOpenerIn(base, searchSince, inline, searchOneProject)
}

func searchQOpenerIn(base int, window searchWindow, inline bool, projects searchProjectScope) string {
	until, viewer := "", base+5
	if window == searchUntil {
		until = fmt.Sprintf(",\n         $%d::timestamptz as updated_to", base+4)
		viewer++
	}
	materialization := ""
	if inline {
		materialization = "not materialized "
	}
	return fmt.Sprintf(`
with q as %[6]s(select websearch_to_tsquery('english', %[8]s) as tsq,
         $4::text as term, $%[1]d::text[] as own_keys,
         $%[2]d::text as status_filter, $%[3]d::text as author_filter, $%[4]d::timestamptz as updated_since%[5]s,
         $%[7]d::jsonb as viewer, %[9]s as projects),
`, base, base+1, base+2, base+3, until, materialization, viewer, searchWebsearchText, projects.parameter())
}

const searchViewer = `(select q.viewer from q)`

func searchReadable(project string) string {
	return searchPlanNeutral(access.ProjectClause(project, searchViewer))
}

func searchJoinedReadable(project string) string {
	return searchPlanNeutral(access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer"))
}

func searchPlanNeutral(test string) string {
	return searchAccessTestMarker + `(nullif(` + test + `, false) is not null)`
}

const searchAccessTestMarker = "/* access test */ "

func searchOwnedReadable(project, session string) string {
	return searchPlanNeutral(access.OwnedRowClause(project, session, searchViewer))
}

func searchLabelReadable(label string, unlabelledPasses bool) string {
	if unlabelledPasses {
		return searchPlanNeutral(`(` + label + ` is null or ` + access.ProjectClause(label, searchViewer) + `)`)
	}
	return `(` + label + ` is not null and ` + searchPlanNeutral(access.ProjectClause(label, searchViewer)) + `)`
}

func searchKindsCTE(arms, exclude string, seen int) string {
	visible := refs.VisibleEnd(SearchRowKinds, `case arms.kind when 'document' then 'artifact' else arms.kind end`, `arms.id::text`, false, searchParam(seen))
	if exclude != "" {
		visible = `not (` + exclude + `) and ` + visible
	}
	return `kinds as (select * from (` + arms + `
) arms where ` + visible + `
),
`
}

const (
	searchIssueKind = iota
	searchDocumentKind
	searchCommentKind
	searchAskKind
	searchMessageKind
)

var SearchIndexedKinds = [...]string{
	searchIssueKind:    "issue",
	searchDocumentKind: "document",
	searchCommentKind:  "comment",
	searchAskKind:      "ask",
	searchMessageKind:  "message",
}

type SearchKinds uint8

const SearchNoKind = SearchKinds(1<<len(SearchIndexedKinds) - 1)

func (k SearchKinds) exclusion() string {
	return k.exclusionOn("kind")
}

func (k SearchKinds) exclusionOn(column string) string {
	if k == 0 {
		return ""
	}
	left := make([]string, 0, len(SearchIndexedKinds))
	for index, kind := range SearchIndexedKinds {
		if k&(1<<index) != 0 {
			left = append(left, "'"+kind+"'")
		}
	}
	return column + " in (" + strings.Join(left, ", ") + ")"
}

func (k SearchKinds) candidateKinds() SearchKinds {
	if k == SearchNoKind {
		return 0
	}
	return k
}

const searchMeaningUnindexedKinds = SearchKinds(1<<searchDocumentKind | 1<<searchCommentKind)

func (k SearchKinds) hasMeaningArm() bool {
	return k|searchMeaningUnindexedKinds != SearchNoKind
}

func (k SearchKinds) ranked() []string {
	if k == 0 {
		return nil
	}
	var kinds []string
	for index, kind := range SearchIndexedKinds {
		if k&(1<<index) == 0 {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

type searchStatements struct {
	once                      sync.Once
	keyword                   string
	keywordSeveral            string
	keywordUntil              string
	keywordSeveralUntil       string
	meaningEvery              string
	meaningScoped             string
	meaningJoined             string
	meaningSeveral            string
	meaningSeveralJoined      string
	meaningJoinedUntil        string
	meaningSeveralJoinedUntil string
	bm25Read                  [searchBM25Paths]string
	bm25ReadSeveral           [searchBM25Paths]string
	bm25ReadUntil             [searchBM25Paths]string
	bm25ReadSeveralUntil      [searchBM25Paths]string
	bm25ReadNames             [searchBM25Paths]bool
	builtinRead               [searchSeveralProjects + 1][searchUntil + 1]string
	builtinReadNames          bool
	bm25Count                 string
	bm25CountSeveral          string
	bm25CountUntil            string
	bm25CountSeveralUntil     string
	exactNumber               *searchStatements
}

var searchStatementsByKinds [int(SearchNoKind) + 1]searchStatements

func (k SearchKinds) statements() *searchStatements {
	pair := &searchStatementsByKinds[k]
	pair.once.Do(func() { pair.build(searchStatementsAroundKey{kinds: k}) })
	return pair
}

var searchStatementsAround sync.Map

type searchStatementsAroundKey struct {
	kinds   SearchKinds
	missing store.SearchIndexSet
	builtin bool
	rerank  bool
}

func (p SearchParameters) statements() *searchStatements {
	if p.missingIndexes == 0 && !p.builtin && !p.rerank {
		return p.Kinds.statements()
	}
	key := searchStatementsAroundKey{kinds: p.Kinds, missing: p.missingIndexes, builtin: p.builtin, rerank: p.rerank}
	if built, ok := searchStatementsAround.Load(key); ok {
		return built.(*searchStatements)
	}
	built := &searchStatements{}
	built.build(key)
	kept, _ := searchStatementsAround.LoadOrStore(key, built)
	return kept.(*searchStatements)
}

func (pair *searchStatements) build(key searchStatementsAroundKey) {
	k, missing, builtin, rerank := key.kinds, key.missing, key.builtin, key.rerank
	exclude := k.exclusion()
	k = k.candidateKinds()
	pair.buildPages(k, exclude, missing, rerank, false)
	if k == 0 && !rerank {
		pair.exactNumber = &searchStatements{}
		pair.exactNumber.buildPages(k, exclude, missing, false, true)
	}
	if builtin {
		for projects := range pair.builtinRead {
			for window := range pair.builtinRead[projects] {
				pair.builtinRead[projects][window], pair.builtinReadNames = searchBuiltinReadSQL(searchProjectScope(projects), searchWindow(window), k, missing)
			}
		}
	} else {
		for path := range searchBM25Paths {
			pair.bm25Read[path], pair.bm25ReadNames[path] = searchBM25ReadSQL(searchOneProject, searchSince, k, missing, path, searchBM25ProductionDepths)
			pair.bm25ReadSeveral[path], _ = searchBM25ReadSQL(searchSeveralProjects, searchSince, k, missing, path, searchBM25ProductionDepths)
			pair.bm25ReadUntil[path], _ = searchBM25ReadSQL(searchOneProject, searchUntil, k, missing, path, searchBM25ProductionDepths)
			pair.bm25ReadSeveralUntil[path], _ = searchBM25ReadSQL(searchSeveralProjects, searchUntil, k, missing, path, searchBM25ProductionDepths)
		}
	}
	count := func(projects searchProjectScope, window searchWindow) string {
		if missing.Has(searchBM25CountIndex) {
			return ""
		}
		return searchBM25CountSQL(projects, k, searchBM25ReadParams(window))
	}
	pair.bm25Count = count(searchOneProject, searchSince)
	pair.bm25CountSeveral = count(searchSeveralProjects, searchSince)
	pair.bm25CountUntil = count(searchOneProject, searchUntil)
	pair.bm25CountSeveralUntil = count(searchSeveralProjects, searchUntil)
}

func (pair *searchStatements) buildPages(k SearchKinds, exclude string, missing store.SearchIndexSet, rerank, exactNumber bool) {
	keyword := func(projects searchProjectScope, window searchWindow, seen int) string {
		p := searchBM25ParamsFor(9, seen, window)
		p.rerank = rerank
		var body string
		if exactNumber {
			body = searchBM25KeywordCandidates(projects, window, k, exclude, p) +
				searchExactNumberCandidatesSQL(projects, window, k, p, missing)
		} else {
			body = searchBM25QueryBody(projects, window, k, exclude, p, missing)
		}
		return searchQOpenerIn(9, window, false, projects) + body
	}
	pair.keyword = keyword(searchOneProject, searchSince, searchSeenParam)
	pair.keywordSeveral = keyword(searchSeveralProjects, searchSince, searchSeenParam)
	pair.keywordUntil = keyword(searchOneProject, searchUntil, searchSeenParamUntil)
	pair.keywordSeveralUntil = keyword(searchSeveralProjects, searchUntil, searchSeenParamUntil)
	meaning := func(projects searchProjectScope, window searchWindow, seen int, scope meaningProjectScope) string {
		meaningKinds := k | searchMeaningUnindexedKinds
		p := searchBM25ParamsFor(12, seen, window)
		p.rerank = rerank
		var body string
		if exactNumber {
			body = searchBM25MeaningCandidates(projects, window, k, meaningKinds, exclude, p) +
				searchExactNumberCandidatesSQL(projects, window, k, p, missing)
		} else {
			body = searchBM25MeaningPage(projects, window, k, meaningKinds, exclude, p, missing)
		}
		return searchQOpenerIn(12, window, true, projects) + searchMeaningArms(seen, scope, window, meaningKinds) + body
	}
	pair.meaningEvery = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningEveryProject)
	pair.meaningScoped = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningOneProject)
	pair.meaningJoined = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningOneProjectJoined)
	pair.meaningSeveral = meaning(searchSeveralProjects, searchSince, searchMeaningSeenParam, meaningSeveralProjects)
	pair.meaningSeveralJoined = meaning(searchSeveralProjects, searchSince, searchMeaningSeenParam, meaningSeveralProjectsJoined)
	pair.meaningJoinedUntil = meaning(searchOneProject, searchUntil, searchMeaningSeenParamUntil, meaningOneProjectJoined)
	pair.meaningSeveralJoinedUntil = meaning(searchSeveralProjects, searchUntil, searchMeaningSeenParamUntil, meaningSeveralProjectsJoined)
}

func (p SearchParameters) pageStatements() *searchStatements {
	statements := p.statements()
	if p.Versions == nil && p.listsWordsFirst() {
		return statements.exactNumber
	}
	return statements
}

func searchParam(number int) string {
	return "$" + strconv.Itoa(number)
}

var (
	SearchRowNodeKinds = []string{"issue", "artifact", string(refs.ItemAsk), string(refs.ItemComment), string(refs.ItemMessage)}

	SearchRowKinds   = refs.KindsOf(SearchRowNodeKinds...)
	searchBlockKinds = refs.KindsOf(refs.BlockNodeKind, refs.ItemAsk.BlockKind(), refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind())
)

func searchQueryBody(keywordLegs, fused, exclude string, seen int) string {
	return searchQueryBodyReading(keywordLegs, fused, exclude, searchPresentTexts, "", seen)
}

func searchQueryBodyReading(keywordLegs, fused, exclude, texts, shown string, seen int) string {
	return searchKindsCTE(keywordLegs, exclude, seen) + `ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + fused + `totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable,
         false as capped
),
` + searchPageAndTailReading("legs", texts, shown, seen)
}

var searchWindowLimit = "limit " + strconv.Itoa(searchWindowCandidates)

var searchMeaningScan = []string{
	searchClientConnectionCheck,
	searchIndexCacheOff,
	`set local hnsw.ef_search = 400`,
	`set local hnsw.iterative_scan = relaxed_order`,
	searchCustomPlans,
}

const searchCustomPlans = `set local plan_cache_mode = force_custom_plan`

var searchKeywordScan = []string{
	searchClientConnectionCheck,
	searchIndexCacheOff,
}

const searchIndexCacheOff = `set local pg_textsearch.memtable_cache_enabled = off`

const SearchStatementBound = 15 * time.Second

const SearchStatementBoundForAPI = SearchStatementBound

func (s *Server) StatementBound() time.Duration {
	return cmp.Or(s.SearchBound, SearchStatementBoundForAPI)
}

const SearchTimeoutFallbackBudget = time.Second

const searchKeywordBudgetAtACut = 6 * time.Second

func (s *Server) SearchBoundsAtACut() (meaning, keyword time.Duration) {
	bound := cmp.Or(s.CutStatementBound, s.StatementBound())
	keyword = cmp.Or(s.SearchCutKeywordBudget, searchKeywordBudgetAtACut)
	if keyword >= bound {
		keyword = bound / 2
	}
	return bound - keyword, keyword
}

func (s *Server) SearchBounds(ctx context.Context) (meaning, fallback time.Duration) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return s.SearchBoundsAtACut()
	}
	return s.StatementBound(), s.searchFallbackAllowance()
}

func (s *Server) searchFallbackAllowance() time.Duration {
	return cmp.Or(s.SearchFallbackBudget, SearchTimeoutFallbackBudget)
}

const SearchClientConnectionCheckInterval = time.Second

var searchClientConnectionCheck = `set local client_connection_check_interval = '` + SearchClientConnectionCheckInterval.String() + `'`

func SearchStatementEnded(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) || errors.Is(err, errSearchOutOfTime)
}

var ErrSearchTimedOut = errors.New("the search statement ran past its statement_timeout")

var errSearchOutOfTime = errors.New("the search's time ran out between two of its statements")

type EndedSearchStatement struct {
	Bound time.Duration `json:"-" dispatch:"private"`
	err   error
}

func (e *EndedSearchStatement) Error() string { return e.err.Error() }
func (e *EndedSearchStatement) Unwrap() error { return e.err }

func SearchEndedAt(err error, bound time.Duration) error {
	if !SearchStatementEnded(err) {
		return err
	}
	return &EndedSearchStatement{Bound: bound, err: err}
}

func SearchFailed(ctx context.Context, err error) error {
	ended := store.ReadCancellation(ctx, err)
	if errors.Is(err, errSearchOutOfTime) {
		ended = store.TimedOut
		if ctx.Err() != nil {
			ended = store.CallerLeft
		}
	}
	switch ended {
	case store.TimedOut:
		return fmt.Errorf("dispatch search: %w: %w", ErrSearchTimedOut, err)
	case store.CallerLeft:
		return fmt.Errorf("dispatch search: %w: %w", ctx.Err(), err)
	default:
		return err
	}
}

func searchWithinBound(ctx context.Context, parameters SearchParameters, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !parameters.boundClock().Now().Before(deadline) {
		return errSearchOutOfTime
	}
	return nil
}

func setSearchRemainingBound(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, statementLimit time.Duration) error {
	if err := searchWithinBound(ctx, parameters, deadline); err != nil {
		return err
	}
	left := deadline.Sub(parameters.boundClock().Now())
	if statementLimit > 0 {
		left = min(left, statementLimit)
	}
	_, err := tx.Exec(ctx, store.StatementTimeoutSetting(left))
	return err
}

func (s *Server) SearchSpan(ctx context.Context) time.Duration {
	meaning, fallback := s.SearchBounds(ctx)
	return meaning + fallback
}

func (s *Server) StartSearch(ctx context.Context, parameters SearchParameters) (SearchParameters, error) {
	if parameters.Clock == nil {
		parameters.Clock = s.Clock()
	}
	if !parameters.Deadline.IsZero() {
		return parameters, nil
	}
	if _, atCut := asof.CutFrom(ctx); !atCut && parameters.Versions == nil {
		if err := s.DrainSearchItemsBeforeSearch(ctx); err != nil {
			return parameters, err
		}
	}
	now := parameters.Clock.Now()
	if deadline, set := ctx.Deadline(); set {
		parameters.Deadline = now.Add(time.Until(deadline))
	} else {
		parameters.Deadline = now.Add(s.SearchSpan(ctx))
	}
	return parameters, nil
}

var ErrSearchDeadlinePassed = errors.New("the search's deadline passed before the read was sent")

// searchAfterPageBound is the least time the reads after a search's page have, from the moment the
// page is there: a page that is ready is answered, however little of the deadline its stages left.
const searchAfterPageBound = 5 * time.Second

type searchReads struct {
	pool     *store.Pool
	tx       pgx.Tx
	deadline time.Time
	clock    clock.Clock
}

func (s *Server) SearchReads(parameters SearchParameters) searchReads {
	return searchReads{pool: s.Deps.Store.Pool, deadline: parameters.Deadline, clock: parameters.boundClock()}
}

func (r searchReads) left() time.Duration {
	return r.deadline.Sub(r.clock.Now())
}

func (r searchReads) afterPage() searchReads {
	if own := r.clock.Now().Add(searchAfterPageBound); own.After(r.deadline) {
		r.deadline = own
	}
	return r
}

func (r searchReads) send(ctx context.Context, sql string, args []any) (pgx.BatchResults, error) {
	if r.tx == nil {
		left := r.left()
		if left < time.Millisecond {
			return nil, ErrSearchDeadlinePassed
		}
		return asof.SendBoundedRead(ctx, r.pool, left, sql, args...)
	}
	batch := &pgx.Batch{}
	if err := r.queueBound(batch); err != nil {
		return nil, err
	}
	batch.Queue(sql, args...)
	results := r.tx.SendBatch(ctx, batch)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, err
	}
	return results, nil
}

func (r searchReads) queueBound(batch *pgx.Batch) error {
	left := r.left()
	if left < time.Millisecond {
		return ErrSearchDeadlinePassed
	}
	batch.Queue(`select set_config('statement_timeout', $1, true)`, strconv.FormatInt(store.StatementTimeout(left).Milliseconds(), 10))
	return nil
}

// openSnapshot begins a read-only snapshot under a statement_timeout of what is left of the reads'
// bound and reads the caller's access again in it. The reads it answers run in that snapshot until
// their end gives the connection back.
func (s *Server) openSnapshot(ctx context.Context, reads searchReads) (searchReads, model.Viewer, error) {
	left := reads.left()
	if left < time.Millisecond {
		return reads, model.Viewer{}, ErrSearchDeadlinePassed
	}
	tx, err := s.BeginSearchScan(ctx, nil, left)
	if err != nil {
		return reads, model.Viewer{}, err
	}
	reads.tx = tx
	_, viewer, err := SnapshotViewerOf(ctx, tx)
	if err != nil {
		reads.end(ctx)
		return reads, model.Viewer{}, err
	}
	return reads, viewer, nil
}

func (r searchReads) end(ctx context.Context) {
	if r.tx != nil {
		_ = r.tx.Rollback(context.WithoutCancel(ctx))
	}
}

func (r searchReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	results, err := r.send(ctx, sql, args)
	if err != nil {
		return nil, err
	}
	rows, err := results.Query()
	if err != nil {
		_ = results.Close()
		return nil, err
	}
	return &searchReadRows{Rows: rows, results: results}, nil
}

func (r searchReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	results, err := r.send(ctx, sql, args)
	if err != nil {
		return searchReadRow{err: err}
	}
	return searchReadRow{row: results.QueryRow(), results: results}
}

type searchReadRows struct {
	pgx.Rows
	results pgx.BatchResults
}

func (r *searchReadRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *searchReadRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.Close()
	}
	return err
}

func (r *searchReadRows) Close() {
	r.Rows.Close()
	_ = r.results.Close()
}

type searchReadRow struct {
	row     pgx.Row
	results pgx.BatchResults
	err     error
}

func (r searchReadRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	err := r.row.Scan(dest...)
	if closed := r.results.Close(); err == nil {
		err = closed
	}
	return err
}

func (s *Server) searchReadFailed(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, ErrSearchTimedOut) || errors.Is(err, ErrSearchDeadlinePassed) || ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return err
	}
	return SearchFailed(ctx, SearchEndedAt(err, s.SearchSpan(ctx)))
}

func (s *Server) BeginMeaningScan(ctx context.Context) (pgx.Tx, error) {
	bound, _ := s.SearchBounds(ctx)
	return s.BeginSearchScan(ctx, searchMeaningScan, bound)
}

func (s *Server) BeginKeywordRead(ctx context.Context, parameters SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.BeginSearchScan(ctx, parameters.readScan(searchKeywordScan), bound)
}

func (s *Server) BeginMeaningRead(ctx context.Context, parameters SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.BeginSearchScan(ctx, parameters.readScan(searchMeaningScan), bound)
}

func (p SearchParameters) readScan(scan []string) []string {
	if p.Versions != nil {
		return scan
	}
	if p.builtin {
		return append(slices.Clip(scan), searchCustomPlans)
	}
	return append(slices.Clip(scan), searchBM25ReadPlanSettings)
}

func (p SearchParameters) countScan() (set []string, reset string) {
	switch {
	case p.countsAuthorFirst():
		return searchAuthorCountScan, searchAuthorCountReset
	case p.namesProjects():
		return []string{searchCountWorkMem}, searchCountWorkMemReset
	}
	return nil, ""
}

const searchCountWorkMemSize = "16MB"

const (
	searchCountWorkMem      = `set local work_mem = '` + searchCountWorkMemSize + `'`
	searchCountWorkMemReset = `set local work_mem to default`
)

var presentSearchTx = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func searchScanSettings(scan []string, bound time.Duration) []string {
	settings := make([]string, 0, len(scan)+1)
	settings = append(settings, store.StatementTimeoutSetting(bound))
	return append(settings, scan...)
}

func (s *Server) BeginSearchScan(ctx context.Context, scan []string, bound time.Duration) (pgx.Tx, error) {
	settings := searchScanSettings(scan, bound)
	if _, atCut := asof.CutFrom(ctx); atCut {
		tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			return nil, err
		}
		for _, setting := range settings {
			if setting == searchIndexCacheOff {
				continue
			}
			if _, err := tx.Exec(ctx, setting); err != nil {
				_ = tx.Rollback(context.WithoutCancel(ctx))
				return nil, err
			}
		}
		return tx, nil
	}
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

type meaningProjectScope int

const (
	meaningEveryProject meaningProjectScope = iota
	meaningOneProject
	meaningOneProjectJoined
	meaningSeveralProjects
	meaningSeveralProjectsJoined
)

func (scope meaningProjectScope) candidateProject(column string) string {
	switch scope {
	case meaningOneProject:
		return " and e.project_key = $2"
	case meaningOneProjectJoined:
		return " and " + searchOneProject.of(column)
	case meaningSeveralProjects:
		return " and " + searchSeveralProjects.of("e.project_key")
	case meaningSeveralProjectsJoined:
		return " and " + searchSeveralProjects.of(column)
	default:
		return ""
	}
}

func (scope meaningProjectScope) joined() bool {
	return scope == meaningOneProjectJoined || scope == meaningSeveralProjectsJoined
}

func searchQueryMeaningBody(keywordLegs, fused, exclude string, seen int, scope meaningProjectScope) string {
	return buildSearchMeaningBody(keywordLegs, fused, exclude, seen, scope, searchSince, 0)
}

func buildSearchMeaningBody(keywordLegs, fused, exclude string, seen int, scope meaningProjectScope, window searchWindow, kinds SearchKinds) string {
	arms := kinds | searchMeaningUnindexedKinds
	return searchMeaningArms(seen, scope, window, arms) +
		searchMeaningRankedPageOver(keywordLegs, fused, exclude, searchPresentTexts, "", seen, arms, searchOwnWindowLegs(kinds, seen))
}

func searchMeaningArms(seen int, scope meaningProjectScope, window searchWindow, kinds SearchKinds) string {
	issue := searchMeaningIssueArm(scope, window, seen)
	document := `meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, ds.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from artifacts a where a.id = ` + windowOwnerUUID + ` limit 1) a on true
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true, q
   where e.kind = 'document_block' and a.kind = 'doc' and e.embedding is not null and e.model = $11` + scope.candidateProject("p.key") + `
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and ` + searchJoinedReadable("p.key") + `
     and ` + refs.VisibleKind("artifact", "a.ref_key", searchParam(seen)) +
		searchRowFilters("i.status", "a.created_by", "ds.created_at", window) + `
   order by distance
   ` + searchWindowLimit + `
),
` + searchMeaningDocumentProjection
	comment := searchMeaningCommentArm(scope, window, seen) + ",\n"
	ask := searchMeaningAskArm(scope, window, seen)
	message := searchMeaningMessageArm(scope, window, seen)
	return joinMeaningSearchArms(kinds, [...]string{issue, document, comment, ask, message})
}

func joinMeaningSearchArms(kinds SearchKinds, arms [len(SearchIndexedKinds)]string) string {
	var sql strings.Builder
	for index, arm := range arms {
		if kinds&(1<<index) == 0 {
			sql.WriteString(arm)
		}
	}
	return sql.String()
}

const searchMeaningSimilarity = `1 - distance`

var (
	searchMeaningIssueProjection = `meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, ` + searchMeaningSimilarity + ` as r
    from meaning_issue_candidates where ` + searchMeaningSimilarity + ` >= $10
),
`
	searchMeaningDocumentProjection = `meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_document_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
`
	searchMeaningAskProjection = `meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, ` + store.CastableUUID(`anchor->>'artifact_id'`) + `), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_ask_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
`
	searchMeaningMessageProjection = `meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_message_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`
)

func searchMeaningRankedPage(keywordLegs, fused, exclude, texts, shown string, seen int, kinds SearchKinds) string {
	return searchMeaningRankedPageOver(keywordLegs, fused, exclude, texts, shown, seen, kinds, searchRankedLegs)
}

func searchMeaningRankedPageOver(keywordLegs, fused, exclude, texts, shown string, seen int, kinds SearchKinds, legs string) string {
	var arms strings.Builder
	arms.WriteString(keywordLegs)
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) == 0 {
			arms.WriteString("\n  union all select * from meaning_")
			arms.WriteString(kind)
		}
	}
	return searchKindsCTE(arms.String(), exclude, seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
` + legs + fused + `legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
totals as (
  select (select count(*) from (select distinct kind, id from kinds) u) as total,
         (select count(*) from fused) as reachable,
         false as capped
),
` + searchPageAndTailReading("legs_unique", texts, shown, seen)
}

const searchRankedLegs = `legs as (
  select * from ranked where pos <= $7
),
`

type searchOwnWindowKind struct {
	kind                        int
	windowKind, ownerKey        string
	blockKind, blockOwner, join string
	budget                      int
}

var searchOwnWindowKinds = [...]searchOwnWindowKind{
	{kind: searchDocumentKind, windowKind: refs.DocumentWindowKind, ownerKey: "l.id",
		blockKind: refs.BlockNodeKind, blockOwner: "ar.ref_key", join: "\n    join artifacts ar on ar.id = l.artifact_id",
		budget: searchOwnWindowDocumentWindows},
	{kind: searchCommentKind, windowKind: refs.ItemComment.WindowKind(), ownerKey: "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id",
		blockKind: refs.ItemComment.BlockKind(), blockOwner: "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id",
		budget: searchOwnWindowCommentWindows},
}

func searchOwnWindowLegs(kinds SearchKinds, seen int, extra ...string) string {
	var legs, names strings.Builder
	for _, own := range searchOwnWindowKinds {
		if searchMeaningUnindexedKinds&(1<<own.kind) == 0 || kinds&(1<<own.kind) != 0 {
			continue
		}
		visible := refs.VisibleEnd(searchBlockKinds, "'"+own.blockKind+"'",
			own.blockOwner+" || '#' || covered.block_id", true, searchParam(seen))
		legs.WriteString(searchOwnWindowLeg(own, visible, extra))
		names.WriteString("\n  union all select * from " + searchOwnWindowLegName(own))
	}
	if names.Len() == 0 {
		return searchRankedLegs
	}
	return `ranked_legs as (
  select * from ranked where pos <= $7
),
` + legs.String() + `legs as (
  select * from ranked_legs` + names.String() + `
),
`
}

const (
	searchOwnWindowDocumentWindows = contracts.SearchOwnWindowDocumentWindows
	searchOwnWindowCommentWindows  = contracts.SearchOwnWindowCommentWindows
)

func searchOwnWindowLegName(own searchOwnWindowKind) string {
	return "own_window_" + SearchIndexedKinds[own.kind]
}

func searchOwnWindowLeg(own searchOwnWindowKind, visible string, extra []string) string {
	name, windowKind, ownerKey, join := searchOwnWindowLegName(own), own.windowKind, own.ownerKey, own.join
	visibleText := ""
	if own.kind == searchCommentKind {
		visibleText = ` and not case when ` + refs.ViewerHidesProjectsSQL(searchViewer) + ` then exists (
       select from comments comment_source where comment_source.id = ` + store.CanonicalUUID("l.id") + `
         and ` + refs.StatusCommentAuthorSQL("comment_source.author") + `
     ) else false end`
	}
	seen := func(alias string) string {
		return `not exists (
           select from unnest(` + alias + `.covers) covered(block_id)
            where (` + visible + `) is not true
         )`
	}
	count := func(limit string) string {
		return `cross join lateral (
        select count(*) as windows
          from (select from embeddings c
                 where c.kind = '` + windowKind + `' and split_part(c.id, '#', 1) = ` + ownerKey + `
                   and ` + seen("c") + visibleText + `
                 limit ` + limit + `) c
      ) n`
	}
	within, past := strconv.Itoa(own.budget), strconv.Itoa(own.budget+1)
	keyword := `l.kind = '` + SearchIndexedKinds[own.kind] + `' and l.list = 'keyword'`
	return name + `_fit as (
  with recursive walk(pos, reach) as (
    select l.pos, n.windows
      from ranked_legs l` + join + `
      ` + count(past) + `
     where ` + keyword + ` and l.pos = 1
    union all
    select l.pos, w.reach + n.windows
      from walk w
      join ranked_legs l on ` + keyword + ` and l.pos = w.pos + 1` + join + `
      ` + count(past+" - w.reach") + `
     where w.reach <= ` + within + `
  )
  select l.*
    from walk w
    join ranked_legs l on ` + keyword + ` and l.pos = w.pos
   where w.reach <= ` + within + `
),
` + name + ` as (
  select l.kind, 'meaning' as list, l.issue_key, l.owner_artifact_id, l.artifact_id, l.id, l.block_id,
         w.window_id, w.covers,
         l.issue_title, l.issue_status, l.owner_project, l.owner_slug, l.owner_name, l.updated_at,
         false as own, w.r` + extraLegColumns("l", extra) + `,
         row_number() over (order by w.r desc, l.updated_at desc, l.id) as pos
    from ` + name + `_fit l` + join + `
    cross join lateral (
      select e.id as window_id, e.covers, 1 - (e.embedding <=> $9::vector) as r
        from embeddings e
       where e.kind = '` + windowKind + `' and split_part(e.id, '#', 1) = ` + ownerKey + `
         and e.model = $11
         and ` + seen("e") + visibleText + `
       order by r desc nulls last, window_id
       limit 1
    ) w
   where w.r >= $10
),
`
}

func extraLegColumns(alias string, extra []string) string {
	var columns strings.Builder
	for _, name := range extra {
		columns.WriteString(", " + alias + "." + name)
	}
	return columns.String()
}

func searchMeaningCommentArm(scope meaningProjectScope, window searchWindow, seen int) string {
	if scope.joined() {
		return searchMeaningCommentArmJoined(scope, window, seen)
	}
	return `meaning_comment_candidates as (
  select e.id as window_id, e.covers, ` + windowItemUUID + ` as comment_id,
         e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11` +
		scope.candidateProject(searchMeaningCommentProject) + `
     and ` + searchLabelReadable("e.project_key", true) + `
     and ` + refs.VisibleKind("comment", windowItemUUID+`::text`, searchParam(seen)) + `
   order by distance
   ` + searchWindowLimit + `
),
meaning_comment as (
  select distinct on (c.id) 'comment' as kind, 'meaning' as list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         meaning_comment_candidates.window_id, meaning_comment_candidates.covers,
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_comment_candidates
    join comments c on c.id = meaning_comment_candidates.comment_id
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where ` + searchMeaningSimilarity + ` >= $10 and ` + searchOwnedReadable(searchMeaningCommentProject, "a.session_id") +
		searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window) + `
   order by c.id, r desc, meaning_comment_candidates.window_id
)`
}

const searchMeaningCommentProject = `coalesce(i.project_key, p.key)`

func searchMeaningCommentArmJoined(scope meaningProjectScope, window searchWindow, seen int) string {
	return `meaning_comment_candidates as (
  select c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from comments c where c.id = ` + windowItemUUID + ` limit 1) c on true
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11` +
		scope.candidateProject(searchMeaningCommentProject) + `
     and ` + searchOwnedReadable(searchMeaningCommentProject, "a.session_id") + `
     and ` + refs.VisibleKind("comment", "c.id::text", searchParam(seen)) +
		searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window) + `
   order by distance
   ` + searchWindowLimit + `
),
` + searchMeaningCommentJoinedProjection
}

const searchMeaningCommentJoinedProjection = `meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_comment_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_comment_candidates.id, r desc, window_id
)`

const (
	searchShapeKeyword           = "keyword"
	searchShapeKeywordDegraded   = "keyword-degraded"
	searchShapeKeywordBusy       = "keyword-busy"
	searchShapeMeaningEvery      = "meaning-every"
	searchShapeMeaningScoped     = "meaning-scoped"
	searchShapeMeaningJoined     = "meaning-joined"
	searchShapeMeaningAsOf       = "meaning-as-of"
	searchShapeMeaningAsOfScoped = "meaning-as-of-scoped"
	searchShapeNone              = "none"
)

const (
	searchFallbackKeyword          = searchShapeKeyword
	searchFallbackKeywordCancelled = "keyword-cancelled"
)

func (p SearchParameters) noteShape(ctx context.Context, shape string) {
	SearchTraceOf(ctx).noteShape(shape)
	if p.LogKey == "" {
		return
	}
	accesslog.NoteSearch(ctx, p.LogKey, shape)
}

func (s *Server) RunSearch(ctx context.Context, origin searchorigin.Origin, parameters SearchParameters) (displaymodel.SearchResponse, error) {
	if !origin.Valid() {
		return displaymodel.SearchResponse{}, errSearchWithoutOrigin
	}
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	parameters, err := s.StartSearch(ctx, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	trace := SearchTraceOf(ctx)
	if trace == nil {
		trace = NewSearchTrace()
		ctx = WithSearchTrace(ctx, trace)
		defer func() {
			trace.TotalUS = time.Since(trace.Started).Microseconds()
			s.StoreSearchRecord(ctx, trace)
		}()
	}
	trace.take(origin, parameters)
	response, err := s.runSearchStages(ctx, trace, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	if err := s.readAfterPage(ctx, s.SearchReads(parameters).afterPage(), parameters, response.Results); err != nil {
		err = SearchFailed(ctx, SearchEndedAt(err, s.SearchSpan(ctx)))
		trace.fail(ctx, err)
		return displaymodel.SearchResponse{}, err
	}
	response.TookMS += time.Since(started).Milliseconds()
	return response, nil
}

func (s *Server) runSearchStages(ctx context.Context, trace *SearchTrace, parameters SearchParameters) (response displaymodel.SearchResponse, err error) {
	reads := s.SearchReads(parameters)
	defer func() {
		err = s.searchReadFailed(ctx, err)
		trace.settle(ctx, response, err)
	}()
	step := trace.start(searchStepKeys)
	keys, _ := searchKeyForms(parameters.Text)
	named, answered, err := s.searchIssueKey(ctx, parameters, keys)
	step.endWith(ctx, err)
	if answered || err != nil {
		return named, err
	}
	if parameters.Versions == nil {
		indexStep := trace.start(searchStepIndexes)
		read, err := s.searchRead(ctx, reads)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		parameters.builtin, parameters.missingIndexes = read.Builtin, read.Missing
		if read.Missing.LeavesOut() {
			indexStep.end(contracts.SearchDegradedIndexesBuilding)
		}
		if parameters.Engine == nil {
			engine, err := s.ReadSearchEngineOf(ctx, reads, parameters)
			if err != nil {
				return displaymodel.SearchResponse{}, err
			}
			parameters.Engine = &engine
		}
	}
	parameters.rerank = s.searchMayRerank(parameters) && !parameters.Engine.keysAlone
	if len(keys) == 0 {
		const nodesSQL = "select numnode(websearch_to_tsquery('english', " + searchWebsearchText + "))"
		var nodes int
		step := trace.start(searchStepNumnode)
		if parameters.Versions == nil {
			nodes = parameters.Engine.nodes
		} else {
			var lexemes bool
			err = reads.QueryRow(ctx,
				nodesSQL+", exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0)",
				parameters.Text, parameters.queryReading().words).Scan(&nodes, &lexemes)
			parameters.stopWordsOnly = !lexemes
		}
		step.endWith(ctx, err)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		if nodes == 0 {
			parameters.noteShape(ctx, searchShapeNone)
			if parameters.rerank {
				skipSearchRerank(ctx)
			}
			return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: parameters.Limit, Offset: parameters.Offset}, nil
		}
	}
	var releaseMeaning func()
	run := s.runKeywordOnlyDegraded
	busy := false
	switch {
	case parameters.KeywordsOnly:
		run = s.runKeywordsOnly
	case parameters.wordsAloneAtACut():
		run = s.runKeywordsOnly
	case s.Deps.Embedder == nil:
		trace.noteNoEmbedder()
	default:
		slots := s.MeaningSearchSlots()
		held := true
		switch {
		case parameters.WaitForMeaning:
			if err := slots.waitForAnswerer(ctx); err != nil {
				return displaymodel.SearchResponse{}, err
			}
		case !parameters.Kinds.hasMeaningArm():
			if !slots.tryInteractive() {
				held = false
				run = s.runKeywordsOnly
			}
		case !slots.tryInteractive():
			step := trace.start(searchStepMeaningSlot)
			err := slots.waitInteractive(ctx, s.MeaningSlotWaitBound())
			switch {
			case errors.Is(err, errMeaningSlotsBusy):
				step.end(SearchOutcomeTimedOut)
				busy, held = true, false
				run = s.runKeywordBusy
			case err != nil:
				step.endWith(ctx, err)
				return displaymodel.SearchResponse{}, err
			default:
				step.end(SearchOutcomeOK)
			}
		}
		if held {
			releaseMeaning = slots.release
			defer func() {
				if releaseMeaning != nil {
					releaseMeaning()
				}
			}()
			var embedding *queryEmbedding
			if parameters.Versions == nil {
				embedding = s.startQueryEmbedding(ctx, parameters)
				defer embedding.finish()
			} else if vector, err := s.embedQuery(ctx, parameters.Text); err != nil {
				slog.Warn(searchEmbeddingUnavailableLine, "error", err)
			} else {
				trace.noteVectorSet(s.Deps.Embedder.Identity())
				embedding = readyEmbedding(vector)
			}
			if embedding != nil {
				run = func(ctx context.Context, parameters SearchParameters) (searchPage, error) {
					return s.runMeaningSearchWithFallback(ctx, parameters, embedding)
				}
			}
		}
	}
	trace.startStatement(searchStepStatement)
	page, err := run(ctx, parameters)
	if err != nil {
		err = SearchFailed(ctx, err)
	}
	trace.endStatement(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	response = page.SearchResponse
	if busy && response.Total == 0 {
		return displaymodel.SearchResponse{}, searchBusyError()
	}
	if parameters.missingIndexes.LeavesOut() && response.Degraded == "" {
		response.Degraded = contracts.SearchDegradedIndexesBuilding
	}
	if parameters.rerank {
		if releaseMeaning != nil {
			releaseMeaning()
			releaseMeaning = nil
		}
		page.SearchResponse = response
		reranking := s.Deps.SearchReranking
		reranking.Timeout = min(reranking.Timeout, reads.left()-searchAfterPageBound)
		if err := reranking.finishPage(ctx, parameters, &page); err != nil {
			return displaymodel.SearchResponse{}, err
		}
		if len(page.plans) != 0 {
			started := time.Now()
			if err := s.drawSearchPlans(ctx, s.SearchReads(parameters).afterPage(), parameters, page.planQuery, page.plans, page.Results); err != nil {
				return displaymodel.SearchResponse{}, SearchFailed(ctx, err)
			}
			page.TookMS += time.Since(started).Milliseconds()
			page.showRerankPassages(page.start)
		}
		response = page.SearchResponse
	}
	return response, nil
}

func (s *Server) searchMayRerank(parameters SearchParameters) bool {
	reranking := s.Deps.SearchReranking
	return reranking.Client != nil && (parameters.RerankAsked || reranking.EverySearch) && !parameters.KeywordsOnly &&
		parameters.Versions == nil && parameters.Offset < SearchRerankDepth && !parameters.listsWordsFirst()
}

func (s *Server) runMeaningSearchWithFallback(ctx context.Context, parameters SearchParameters, embedding *queryEmbedding) (searchPage, error) {
	if _, atCut := asof.CutFrom(ctx); !atCut && s.Deps.SearchHedgeAfter > 0 {
		return s.runHedgedMeaningSearch(ctx, parameters, embedding)
	}
	started := time.Now()
	response, err := s.RunMeaningSearch(ctx, parameters, embedding)
	if !errors.Is(SearchFailed(ctx, err), ErrSearchTimedOut) || embedding.unavailable() {
		return response, err
	}

	_, budget := s.SearchBounds(ctx)
	fallbackCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	deadline, _ := fallbackCtx.Deadline()
	bound := time.Until(deadline)
	shape := logMeaningStatementEnded(ctx, parameters, err)
	if bound < time.Millisecond {
		return searchPage{}, err
	}
	if parameters.LogKey != "" {
		accesslog.NoteSearchFallback(ctx, searchFallbackKeyword)
	}
	trace := SearchTraceOf(ctx)
	trace.endStatement(ctx, SearchFailed(ctx, err))
	fallback := trace.start(searchStepKeywordFallback)
	response, fallbackErr := s.RunKeywordSearch(fallbackCtx, parameters, bound)
	outcome := searchKeywordFallbackOutcome(ctx, fallbackCtx, fallbackErr)
	fallback.end(outcome)
	trace.noteMeaningTimeout()
	if outcome == SearchOutcomeFailed {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", fallbackErr, "search_key", parameters.LogKey, "search_shape", shape)
	}
	if fallbackErr != nil || len(response.Results) == 0 {
		return searchPage{}, err
	}
	response.Degraded = contracts.SearchDegradedMeaningTimeout
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func logMeaningStatementEnded(ctx context.Context, parameters SearchParameters, err error) string {
	shape := ""
	if parameters.LogKey != "" {
		shape = accesslog.SearchShape(ctx)
	}
	slog.WarnContext(ctx, "dispatch search: meaning statement ended", "error", err, "search_key", parameters.LogKey, "search_shape", shape)
	return shape
}

func (s *Server) runHedgedMeaningSearch(ctx context.Context, parameters SearchParameters, embedding *queryEmbedding) (searchPage, error) {
	meaningCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return searchPage{}, err
	}
	keywordRead, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return searchPage{}, err
	}
	if s.KeepLosingKeywordRead {
		keywordRead = context.WithoutCancel(keywordRead)
	}
	clock := s.Clock()
	started := clock.Now()
	deadline := started.Add(cmp.Or(s.SearchFallbackBudget, s.StatementBound()))
	read := make(chan hedgedKeywordRead, 1)
	var start sync.Once
	var cancelKeyword context.CancelFunc
	startKeyword := func() {
		start.Do(func() {
			bound := deadline.Sub(clock.Now())
			if bound < time.Millisecond {
				return
			}
			keywordCtx, cancel := clock.WithDeadline(keywordRead, deadline)
			cancelKeyword = cancel
			go func() {
				response, err := s.RunKeywordSearch(WithSearchTrace(keywordCtx, nil), parameters, bound)
				read <- hedgedKeywordRead{response: response, err: err, outcome: searchKeywordFallbackOutcome(ctx, keywordCtx, err)}
			}()
		})
	}
	hedge := clock.AfterFunc(s.Deps.SearchHedgeAfter, startKeyword)
	response, err := s.RunMeaningSearch(meaningCtx, parameters, embedding)
	hedge.Stop()
	if !errors.Is(SearchFailed(ctx, err), ErrSearchTimedOut) || embedding.unavailable() {
		start.Do(func() {})
		if cancelKeyword != nil {
			if parameters.LogKey != "" {
				accesslog.NoteSearchFallback(ctx, searchFallbackKeywordCancelled)
			}
			if !s.KeepLosingKeywordRead {
				cancelKeyword()
			}
		}
		return response, err
	}

	shape := logMeaningStatementEnded(ctx, parameters, err)
	startKeyword()
	if cancelKeyword == nil {
		return searchPage{}, err
	}
	defer cancelKeyword()
	if parameters.LogKey != "" {
		accesslog.NoteSearchFallback(ctx, searchFallbackKeyword)
	}
	trace := SearchTraceOf(ctx)
	trace.endStatement(ctx, SearchFailed(ctx, err))
	fallback := trace.start(searchStepKeywordFallback)
	keyword := <-read
	fallback.end(keyword.outcome)
	trace.noteMeaningTimeout()
	if keyword.outcome == SearchOutcomeFailed {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", keyword.err, "search_key", parameters.LogKey, "search_shape", shape)
	}
	if keyword.err != nil || len(keyword.response.Results) == 0 {
		return searchPage{}, err
	}
	keyword.response.Degraded = contracts.SearchDegradedMeaningTimeout
	keyword.response.TookMS = clock.Now().Sub(started).Milliseconds()
	return keyword.response, nil
}

type hedgedKeywordRead struct {
	response searchPage
	err      error
	outcome  string
}

func (s *Server) runKeywordOnlyDegraded(ctx context.Context, parameters SearchParameters) (searchPage, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordDegraded)
}

func (s *Server) runKeywordBusy(ctx context.Context, parameters SearchParameters) (searchPage, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordBusy)
}

func (s *Server) runKeywordFallback(ctx context.Context, parameters SearchParameters, shape string) (searchPage, error) {
	parameters.noteShape(ctx, shape)
	response, err := s.RunKeywordSearch(ctx, parameters, s.StatementBound())
	if err == nil {
		response.Degraded = contracts.SearchDegradedEmbedderUnavailable
	}
	return response, err
}

func (s *Server) runKeywordsOnly(ctx context.Context, parameters SearchParameters) (searchPage, error) {
	parameters.noteShape(ctx, searchShapeKeyword)
	return s.RunKeywordSearch(ctx, parameters, s.StatementBound())
}

func (s *Server) RunKeywordSearch(ctx context.Context, parameters SearchParameters, bound time.Duration) (searchPage, error) {
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return searchPage{}, err
	}
	started := time.Now()
	tx, err := s.BeginKeywordRead(ctx, parameters, bound)
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.Viewer, err = SnapshotViewerOf(ctx, tx); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	if parameters.ownKeys, err = parameters.leadKeys(ctx, tx); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	statement := parameters.keywordStatement()
	arguments := searchQueryArguments(ctx, parameters)
	broadened := false
	var read searchBM25Read
	if parameters.Versions == nil {
		step := SearchTraceOf(ctx).startBM25()
		read, err = readBM25(ctx, tx, parameters, bound)
		step.finishBM25(ctx, SearchFailed(ctx, SearchEndedAt(err, bound)), read.path)
		if err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
		if read, err = countBM25(ctx, tx, parameters, read); err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
		arguments = searchBM25StatementArguments(arguments, read, s.Deps.SearchAddedIssues)
		broadened = read.broadened
	}
	rows, err := querySearchPage(ctx, tx, parameters, read, statement, arguments, 0)
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := s.scanVisibleSearchRows(ctx, tx, rows, parameters, searchSnippetQuery{term: parameters.queryReading().FirstTerm()})
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	response.Query.Broadened = broadened
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func (p SearchParameters) keywordStatement() string {
	if p.wordsAloneAtACut() && !p.KeywordsOnly {
		return searchAsOfKeywordQuery(*p.Versions, p.ranksFirstAtACut(), p.Kinds, true)
	}
	if p.Versions != nil {
		return searchAsOfQuery(*p.Versions, p.ranksFirstAtACut(), p.Kinds)
	}
	statements := p.pageStatements()
	switch several, until := p.projectScope() == searchSeveralProjects, p.Until != nil; {
	case several && until:
		return statements.keywordSeveralUntil
	case several:
		return statements.keywordSeveral
	case until:
		return statements.keywordUntil
	}
	return statements.keyword
}

func (s *Server) RunMeaningSearch(ctx context.Context, parameters SearchParameters, embedding *queryEmbedding) (searchPage, error) {
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return searchPage{}, err
	}
	started := time.Now()
	bound, _ := s.SearchBounds(ctx)
	boundClock := parameters.boundClock()
	deadline := boundClock.Now().Add(bound)
	tx, err := s.BeginMeaningRead(ctx, parameters, deadline.Sub(boundClock.Now()))
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.Viewer, err = SnapshotViewerOf(ctx, tx); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	if parameters.ownKeys, err = parameters.leadKeys(ctx, tx); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	identity := s.Deps.Embedder.Identity()
	var statement, shape string
	if parameters.Versions != nil {
		statement, shape = meaningStatementAtACut(parameters)
	} else {
		filtered := parameters.filtered()
		statements := parameters.pageStatements()
		several := parameters.projectScope() == searchSeveralProjects
		statement, shape = meaningStatementFor(statements, parameters.Project, filtered)
		if several {
			statement, shape = meaningStatementForSeveral(statements, filtered)
		}
		if parameters.Until != nil {
			statement, shape = statements.meaningJoinedUntil, searchShapeMeaningJoined
			if several {
				statement = statements.meaningSeveralJoinedUntil
			}
		}
	}
	parameters.noteShape(ctx, shape)
	var read searchBM25Read
	if parameters.Versions == nil {
		step := SearchTraceOf(ctx).startBM25()
		read, err = readBM25By(ctx, tx, parameters, deadline, searchBM25ReadPlanReset+"; "+searchCustomPlans)
		step.finishBM25(ctx, SearchFailed(ctx, SearchEndedAt(err, bound)), read.path)
		if err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
		if read, err = countBM25(ctx, tx, parameters, read); err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	degraded := ""
	var arguments []any
	vector, waited, err := embedding.collect(deadline.Add(-searchEmbedWaitReserve))
	meaning := err == nil
	if !meaning {
		slog.Warn(searchEmbeddingUnavailableLine, "error", err)
		statement, shape, degraded = parameters.keywordStatement(), searchShapeKeywordDegraded, contracts.SearchDegradedEmbedderUnavailable
		arguments = searchQueryArguments(ctx, parameters)
		parameters.noteShape(ctx, shape)
	} else {
		SearchTraceOf(ctx).noteVectorSet(identity)
		arguments = searchMeaningQueryArguments(ctx, parameters, vector, identity)
	}
	if parameters.Versions == nil {
		arguments = searchBM25StatementArguments(arguments, read, s.Deps.SearchAddedIssues)
	}
	if waited {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(boundClock.Now()))); err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	var statementLimit time.Duration
	if meaning {
		statementLimit = s.MeaningStatementBound
	}
	if statementLimit > 0 {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(statementLimit)); err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	rows, err := querySearchPage(ctx, tx, parameters, read, statement, arguments, statementLimit)
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	response, err := s.scanVisibleSearchRows(ctx, tx, rows, parameters, searchSnippetQuery{term: parameters.queryReading().FirstTerm()})
	rows.Close()
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	response.Query.Broadened = read.broadened
	if s.SearchScanned != nil {
		s.SearchScanned(response.SearchResponse)
	}
	response.Degraded = degraded
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func meaningStatementFor(statements *searchStatements, project string, filtered bool) (statement, shape string) {
	switch {
	case filtered:
		return statements.meaningJoined, searchShapeMeaningJoined
	case project == "":
		return statements.meaningEvery, searchShapeMeaningEvery
	default:
		return statements.meaningScoped, searchShapeMeaningScoped
	}
}

func meaningStatementForSeveral(statements *searchStatements, filtered bool) (statement, shape string) {
	if filtered {
		return statements.meaningSeveralJoined, searchShapeMeaningJoined
	}
	return statements.meaningSeveral, searchShapeMeaningScoped
}

func meaningStatementAtACut(parameters SearchParameters) (statement, shape string) {
	versions, ranksFirst := *parameters.Versions, parameters.ranksFirstAtACut()
	if parameters.Project != "" {
		return searchAsOfMeaningScopedQuery(versions, ranksFirst, parameters.Kinds), searchShapeMeaningAsOfScoped
	}
	return searchAsOfMeaningQuery(versions, ranksFirst, parameters.Kinds), searchShapeMeaningAsOf
}

func scanSearchRows(rows pgx.Rows, q string, limit, offset int, trees bool) (displaymodel.SearchResponse, error) {
	page, err := scanSearchRowsWithDocuments(rows, q, limit, offset, trees, false, nil)
	return page.SearchResponse, err
}

type searchSnippetRead struct {
	headline, source, headlineParts, textParts *string
	start, stop                                string
	pairFree                                   bool
	windowStart                                int
	originText                                 *string
	originPieces                               []string
}

type searchDocumentDisplay struct {
	index int
	read  searchSnippetRead
}

func scanSearchRowsWithDocuments(rows pgx.Rows, q string, limit, offset int, trees, rerank bool, documents *[]searchDocumentDisplay) (searchPage, error) {
	response := searchPage{SearchResponse: displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: limit, Offset: offset}}
	for rows.Next() {
		var result displaymodel.SearchResult
		var kind, ownerKind, id, indexed, passageID *string
		var display searchSnippetRead
		var ownerKey, ownerTitle, ownerStatus, ownerProject, ownerSlug, ownerArtifactID, ownerName, slug, name *string
		var primary bool
		var blockID *string
		var matchBlockID *string
		var rank *float64
		var leads *bool
		fields := [...]any{
			&response.Total,
			&response.Reachable,
			&kind,
			&ownerKind,
			&ownerKey,
			&ownerTitle,
			&ownerStatus,
			&ownerProject,
			&ownerSlug,
			&ownerArtifactID,
			&ownerName,
			&slug,
			&name,
			&primary,
			&id,
			&blockID,
			&matchBlockID,
			&rank,
			&display.headline,
			&display.source,
			&display.start,
			&display.stop,
			&display.pairFree,
			&display.windowStart,
			&display.originText,
			&display.originPieces,
			&display.headlineParts,
			&display.textParts,
			&response.TotalCapped,
			&indexed,
			&passageID,
			&leads,
		}
		n := len(fields)
		if !rerank {
			n -= 3
		}
		if err := rows.Scan(fields[:n]...); err != nil {
			return searchPage{}, err
		}
		if kind == nil {
			continue
		}
		if rerank {
			response.passageIDs = append(response.passageIDs, Deref(passageID))
		}
		if rerank && len(response.Results) < SearchRerankDepth {
			response.addRerankInput(*kind, Deref(ownerKey), Deref(ownerTitle), cmp.Or(Deref(name), Deref(ownerName)), Deref(indexed))
			if *leads {
				response.leads++
			}
		}
		result.Kind, result.ID, result.Rank, result.BlockID = *kind, *id, *rank, matchBlockID
		if *ownerKind == "issue" {
			result.Owner = model.SearchOwner{Kind: *ownerKind, Key: *ownerKey, Title: Deref(ownerTitle), Status: Deref(ownerStatus)}
			result.Issue = &model.SearchIssue{Key: *ownerKey, Title: Deref(ownerTitle), Status: Deref(ownerStatus)}
		} else {
			result.Owner = model.SearchOwner{
				Kind:       *ownerKind,
				Project:    Deref(ownerProject),
				Slug:       *ownerSlug,
				ArtifactID: *ownerArtifactID,
				Name:       *ownerName,
			}
		}
		if slug != nil {
			result.Artifact = &model.SearchArtifact{Slug: *slug, Name: *name}
		}
		documentSource := result.Kind == "document" || result.Kind == "issue" && Deref(display.originText) != Deref(ownerTitle)
		if documents != nil && documentSource && strings.Contains(Deref(display.originText), savedPlanTaskOpener) {
			*documents = append(*documents, searchDocumentDisplay{index: len(response.Results), read: display})
		} else {
			display.draw(&result, trees)
		}
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, matchBlockID, q)
		response.Results = append(response.Results, result)
	}
	if err := rows.Err(); err != nil {
		return searchPage{}, err
	}
	return response, nil
}

func (read searchSnippetRead) draw(result *displaymodel.SearchResult, trees bool) {
	headline := Deref(read.headline)
	mode := texttrees.ModeOfKind(result.Kind)
	source := Deref(read.source)
	setBackInto := source
	if !read.pairFree {
		setBackInto = ""
	}
	if read.headlineParts != nil && read.textParts != nil && read.pairFree && strings.Contains(*read.headlineParts, read.start) {
		if parts, ok := pmdoc.PartsHeadline(*read.headlineParts, *read.textParts, setBackInto, read.start, read.stop); ok {
			headline = parts
		}
	}
	snippet := pmdoc.SearchSnippet(headline, setBackInto, read.start, read.stop, mode)
	result.Snippet = markSnippet(snippet.Markdown, read.start, read.stop)
	if !trees {
		return
	}
	var tree json.RawMessage
	var eligible []int
	var err error
	if result.Kind == "ask" && read.originText != nil && read.originPieces == nil {
		err = errors.New("search snippet origin: ask source has no authored pieces")
	} else {
		tree, eligible, err = pmdoc.DisplaySearchSnippetJSON(snippet, source, read.start, read.stop, mode,
			pmdoc.SearchSource{Text: Deref(read.originText), WindowStart: read.windowStart, Pieces: read.originPieces})
	}
	if err != nil {
		slog.Warn(searchSnippetOriginMissEvent, "kind", result.Kind, "id", result.ID, "error", err)
		tree, eligible = pmdoc.DisplaySnippetJSON(snippet.Markdown, read.start, read.stop, mode), nil
	}
	result.SnippetTree = displaymodel.DisplayTree(tree)
	result.SnippetTreeTaskComments = eligible
}

type searchSnippetQuery struct {
	term    string
	tsquery *string
}

func (s *Server) scanVisibleSearchRows(ctx context.Context, tx pgx.Tx, rows pgx.Rows, parameters SearchParameters, snippet searchSnippetQuery) (searchPage, error) {
	var documents []searchDocumentDisplay
	response, err := scanSearchRowsWithDocuments(rows, parameters.Text, parameters.Limit, parameters.Offset, parameters.Trees, parameters.rerank, &documents)
	if err != nil || len(documents) == 0 {
		return response, err
	}
	rows.Close()
	if parameters.rerank {
		response.plans, response.planQuery = documents, snippet
		return response, nil
	}
	reads := s.SearchReads(parameters).afterPage()
	if _, atCut := asof.CutFrom(ctx); atCut {
		if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil {
			return searchPage{}, err
		}
	} else {
		reads.tx = tx
	}
	if err := s.drawSearchPlans(asof.WithoutCut(ctx), reads, parameters, snippet, documents, response.Results); err != nil {
		return searchPage{}, err
	}
	return response, nil
}

func (s *Server) drawSearchPlans(ctx context.Context, reads searchReads, parameters SearchParameters, snippet searchSnippetQuery, documents []searchDocumentDisplay, results []displaymodel.SearchResult) error {
	sources := make([]string, len(documents))
	for i, document := range documents {
		sources[i] = Deref(document.read.originText)
	}
	projected, err := s.visiblePlanMarkdowns(ctx, reads, sources)
	if err != nil {
		return err
	}
	var changedTexts []string
	var changedResults []int
	for i, document := range documents {
		if projected[i] == sources[i] {
			if !strings.Contains(Deref(document.read.source), pmdoc.TaskFormComment) {
				document.read.originText = nil
			}
			document.read.draw(&results[document.index], parameters.Trees)
		} else {
			changedTexts = append(changedTexts, projected[i])
			changedResults = append(changedResults, document.index)
		}
	}
	if len(changedTexts) != 0 {
		return drawProjectedSearchSnippets(ctx, reads, parameters, snippet, changedTexts, changedResults, results)
	}
	return nil
}

var projectedSearchSnippetSQL = `
with q as (select coalesce($5::tsquery, websearch_to_tsquery('english', ` + searchWebsearchText + `)) as tsq, $2::text as term),
p as (
  select txt.pos, ` + searchHeadlineSQL + `$4) as headline, src.text,
         sel.start_sel, sel.stop_sel, sel.is_free, src.window_start
    from unnest($3::text[]) with ordinality txt(text, pos) cross join q
` + searchSourceWindowSQL + searchSentinelLateralSQL + `
)
select p.headline, p.text, p.start_sel, p.stop_sel, p.is_free, p.window_start, ` + searchPartsSelect("$4") + `
  from p order by p.pos`

func drawProjectedSearchSnippets(ctx context.Context, q store.Queryer, parameters SearchParameters, snippet searchSnippetQuery, texts []string, positions []int, results []displaymodel.SearchResult) error {
	rows, err := q.Query(ctx, projectedSearchSnippetSQL, parameters.Text, snippet.term, texts, headlineOptions, snippet.tsquery)
	if err != nil {
		return fmt.Errorf("read projected search headlines: %w", err)
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		if i == len(positions) {
			return errors.New("read more projected search headlines than documents")
		}
		read := searchSnippetRead{originText: &texts[i]}
		if err := rows.Scan(&read.headline, &read.source, &read.start, &read.stop, &read.pairFree, &read.windowStart,
			&read.headlineParts, &read.textParts); err != nil {
			return fmt.Errorf("read a projected search headline: %w", err)
		}
		read.draw(&results[positions[i]], parameters.Trees)
		i++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read projected search headlines: %w", err)
	}
	if i != len(positions) {
		return errors.New("read fewer projected search headlines than documents")
	}
	return nil
}

const searchEmbeddingUnavailableLine = "dispatch search: query embedding unavailable, answering keyword-only"

const hedgeCallFailedLine = "dispatch: a query embedding's call to the hedge deployment failed"

func (s *Server) embedQuery(ctx context.Context, q string) ([]float32, error) {
	trace := SearchTraceOf(ctx)
	step := trace.start(searchStepEmbed)
	calls := trace.embedCalls()
	vector, reason, err := s.embedQueryBounded(embed.WithCallLog(ctx, calls), q)
	step.endEmbedding(reason, calls)
	return vector, err
}

func (s *Server) embedQueryBounded(ctx context.Context, q string) ([]float32, string, error) {
	bounded, cancel := s.Clock().WithTimeout(ctx, searchEmbedTimeout)
	defer cancel()
	vectors, err := embed.FirstOf(s.queryEmbedders()...).Embed(bounded, []string{q}, embed.InputQuery)
	if err == nil && len(vectors) != 1 {
		err = fmt.Errorf("embed: embedder returned %d vectors for 1 query text", len(vectors))
	}
	reason := searchFallbackReason(ctx, bounded, err)
	if err != nil {
		return nil, reason, err
	}
	return vectors[0], reason, nil
}

func (s *Server) queryEmbedders() []embed.Embedder {
	if s.Deps.HedgeEmbedder == nil {
		return []embed.Embedder{s.Deps.Embedder, s.Deps.Embedder}
	}
	return []embed.Embedder{s.Deps.Embedder, queryHedge{s}}
}

type queryHedge struct{ s *Server }

func (h queryHedge) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	hedge := h.s.Deps.HedgeEmbedder
	vectors, err := hedge.Embed(ctx, texts, inputType)
	switch {
	case err == nil:
		h.s.HedgeFailing.Store(false)
	case ctx.Err() == nil && h.s.HedgeFailing.CompareAndSwap(false, true):
		h.s.Log().Warn(hedgeCallFailedLine, "identity", hedge.Identity(), "error", err)
	}
	return vectors, err
}

func (h queryHedge) Identity() string     { return h.s.Deps.HedgeEmbedder.Identity() }
func (h queryHedge) Limits() embed.Limits { return h.s.Deps.HedgeEmbedder.Limits() }

type queryEmbedding struct {
	trace    *SearchTrace
	step     int
	calls    *embed.CallLog
	cancel   context.CancelFunc
	search   context.Context
	clock    clock.Clock
	started  time.Time
	budget   time.Duration
	done     chan struct{}
	vector   []float32
	reason   string
	err      error
	us       int64
	recorded bool
	panicked any
}

func (s *Server) startQueryEmbedding(ctx context.Context, parameters SearchParameters) *queryEmbedding {
	trace := SearchTraceOf(ctx)
	embedding := &queryEmbedding{
		trace: trace, step: trace.reserveEmbedding(), calls: trace.embedCalls(), done: make(chan struct{}), search: ctx,
		clock: s.Clock(), started: s.Clock().Now(),
	}
	if !parameters.WaitForMeaning {
		embedding.budget = s.queryEmbedBudget()
	}
	ctx, embedding.cancel = context.WithCancel(embed.WithCallLog(ctx, embedding.calls))
	started := time.Now()
	go func() {
		defer close(embedding.done)
		defer func() { embedding.panicked = recover() }()
		embedding.vector, embedding.reason, embedding.err = s.embedQueryBounded(ctx, parameters.Text)
		embedding.us = time.Since(started).Microseconds()
	}()
	return embedding
}

func (s *Server) queryEmbedBudget() time.Duration {
	return cmp.Or(s.EmbedBudget, searchEmbedBudget)
}

func readyEmbedding(vector []float32) *queryEmbedding {
	return &queryEmbedding{vector: vector, recorded: true}
}

func (e *queryEmbedding) collect(deadline time.Time) (vector []float32, waited bool, err error) {
	if e.recorded {
		return e.vector, false, e.err
	}
	wait := e.trace.start(SearchStepEmbedWait)
	outcome := SearchOutcomeOK
	select {
	case <-e.done:
	default:
		waited = true
		bound := time.NewTimer(time.Until(deadline))
		var budget clock.Timer
		var budgetEnded <-chan time.Time
		if e.budget > 0 {
			budget = e.clock.NewTimerAt(e.started.Add(e.budget))
			budgetEnded = budget.C()
		}
		var ran string
		select {
		case <-e.done:
		case <-bound.C:
			ran = fmt.Sprintf("before %s of the search's bound was left", searchEmbedWaitReserve)
		case <-budgetEnded:
			ran = fmt.Sprintf("within the search's %s for it", e.budget)
		}
		bound.Stop()
		if budget != nil {
			budget.Stop()
		}
		select {
		case <-e.done:
		default:
			e.cancel()
			<-e.done
			if e.err != nil && e.reason == SearchFallbackEmbedCancelled && e.search.Err() == nil {
				outcome, e.reason = SearchOutcomeTimedOut, SearchFallbackEmbedTimeout
				err = fmt.Errorf("embedding did not answer %s: %w", ran, e.err)
			}
		}
	}
	e.cancel()
	e.trace.outsideStatement(wait.end(outcome))
	e.record()
	e.trace.noteEmbedding(e.us, e.reason)
	return e.vector, waited, cmp.Or(err, e.err)
}

func (e *queryEmbedding) unavailable() bool {
	return e.recorded && e.err != nil
}

func (e *queryEmbedding) finish() {
	if e.recorded {
		return
	}
	ended := false
	select {
	case <-e.done:
		ended = true
	default:
	}
	e.cancel()
	<-e.done
	e.record()
	if e.reason != "" && (ended || e.search.Err() != nil) {
		e.trace.noteEmbedding(e.us, e.reason)
	}
}

func (e *queryEmbedding) record() {
	e.recorded = true
	if e.panicked != nil {
		panic(e.panicked)
	}
	e.trace.fillEmbedding(e.step, e.us, e.reason, e.calls)
}

func markSnippet(headline, start, stop string) string {
	return strings.NewReplacer(start, "<mark>", stop, "</mark>").Replace(html.EscapeString(headline))
}

func issueDocumentHref(issueHref, slug string, primary bool) string {
	if primary {
		return issueHref + "/spec"
	}
	return issueHref + "/artifacts/" + url.PathEscape(slug)
}

func projectDocumentHref(project, slug string) string {
	return "/projects/" + url.PathEscape(project) + "/documents/" + url.PathEscape(slug)
}

func searchHref(kind string, owner model.SearchOwner, artifact *model.SearchArtifact, primary bool, id string, blockID, matchBlock *string, query string) string {
	issueHref := "/issues/" + owner.Key
	documentHref := ""
	if owner.Kind == "document" {
		documentHref = projectDocumentHref(owner.Project, owner.Slug)
	} else if artifact != nil {
		documentHref = issueDocumentHref(issueHref, artifact.Slug, primary)
	}

	switch kind {
	case "issue":
		return issueHref
	case "document":
		href := documentHref
		href += "?q=" + url.QueryEscape(query)
		if matchBlock != nil {
			href += "#b-" + text.EncodeBlockID(*matchBlock)
		}
		return href
	case "comment":
		if documentHref == "" {
			return issueHref + "/comments/" + id
		}
		return documentHref + "?comment=" + url.QueryEscape(id)
	case "ask":
		if documentHref == "" {
			return issueHref + "/asks/" + id
		}
		if blockID != nil {
			return documentHref + "#b-" + text.EncodeBlockID(*blockID)
		}
		return documentHref + "?ask=" + url.QueryEscape(id)
	case "message":
		return issueHref + "/messages/" + id
	default:
		return ""
	}
}
