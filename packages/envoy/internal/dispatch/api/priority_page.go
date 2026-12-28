package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var priorityPageKeys = []string{"advances", "open", "limit", "offset", "after"}

func priorityPageRequest(query url.Values, ids []string, none, some bool) (string, bool) {
	if len(ids) != 1 || none || some {
		return "", false
	}
	for key := range query {
		if !slices.Contains(priorityPageKeys, key) {
			return "", false
		}
	}
	return ids[0], true
}

func (s *server) priorityPageSource(ctx context.Context) (issueListingSource, bool) {
	if s.priorityPageOff {
		return listingWalk, false
	}
	source := s.listingSource(ctx, true)
	if source == listingWalk || !s.priorityMembersFieldsFilled(ctx) || !s.priorityMembersOrderFilled(ctx) {
		return listingWalk, false
	}
	return source, true
}

const (
	priorityPageAfterRefused = "after pages a listing of one priority's issues alone: advances=<priority id> " +
		"with no other query key but open and limit; page any other listing with limit and offset"
	priorityPageAfterAtCut = "after pages only the present listing of one priority's issues: a listing read at a " +
		"past time, from as_of or from a token's cut, pages with limit and offset"
	priorityPageAfterUnserved = "after pages a listing of one priority's issues once this server reads the " +
		"order priority_members stores, which it does not read yet; page with limit and offset"
	priorityPageAfterUndecoded = "after is not a cursor a page of one priority's issues answered in next_after"
)

type priorityPageCursor struct {
	Status    int       `json:"s"`
	Rank      string    `json:"r"`
	CreatedAt time.Time `json:"c"`
	Key       string    `json:"k"`
}

func priorityPageCursorOf(issue displaymodel.IssueSummary) string {
	cursor := priorityPageCursor{Status: issueStatusOutsidePlace, Rank: issue.Rank, CreatedAt: issue.CreatedAt.UTC(), Key: issue.Key}
	if place := slices.Index(model.IssueStatuses, issue.Status); place >= 0 {
		cursor.Status = place + 1
	}
	encoded, err := json.Marshal(cursor)
	if err != nil {
		panic("encode a priority page's cursor: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func parsePriorityPageCursor(values []string) (*priorityPageCursor, error) {
	refusal := errorf(apicode.InvalidQuery, priorityPageAfterUndecoded)
	if len(values) != 1 {
		return nil, refusal
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(values[0]))
	if err != nil {
		return nil, refusal
	}
	var read struct {
		Status    *int       `json:"s"`
		Rank      *string    `json:"r"`
		CreatedAt *time.Time `json:"c"`
		Key       *string    `json:"k"`
	}
	if err := json.Unmarshal(raw, &read); err != nil || read.Status == nil || read.Rank == nil || read.CreatedAt == nil || read.Key == nil || *read.Key == "" {
		return nil, refusal
	}
	if *read.Status < 1 || *read.Status > issueStatusOutsidePlace {
		return nil, refusal
	}
	if !text.Storable(*read.Rank) || !text.Storable(*read.Key) {
		return nil, refusal
	}
	return &priorityPageCursor{Status: *read.Status, Rank: *read.Rank, CreatedAt: *read.CreatedAt, Key: *read.Key}, nil
}

var (
	priorityPageStatusOrder = issueStatusOrderSQL("m.status", true)
	priorityPageOrder       = priorityPageStatusOrder + `, m.rank, m.created_at, m.issue_key`
)

const (
	priorityPageMembers        = `m.priority_id = $1 and (not $2::boolean or m.closed_at is null)`
	priorityPageMembersLimited = priorityPageMembers + `
		and exists (select 1 from issues visible_issue where visible_issue.key = m.issue_key)`
	priorityPageLive = `exists (select from priority_nodes live where live.kind = '` + prioritystore.KindPriority + `'
			and live.id = $1 and live.state = '` + prioritystore.StateLive + `')`
)

type priorityPageFrom int

const (
	priorityPageAtOffset priorityPageFrom = iota
	priorityPageAfter
	priorityPageAll
)

func priorityPageMembersOf(limited bool) string {
	if limited {
		return priorityPageMembersLimited
	}
	return priorityPageMembers
}

func priorityPageQuery(source issueListingSource, from priorityPageFrom, limited bool) string {
	if from == priorityPageAll {
		return priorityPageAllQuery(source, limited)
	}
	cursor, offset, position := "", "\n\t\toffset $4", "p.place - $4"
	if from == priorityPageAfter {
		cursor, offset, position = `
		  and (`+priorityPageOrder+`) > ($4::integer, $5::text, $6::timestamptz, $7::text)`, "", "p.place"
	}
	members := priorityPageMembersOf(limited)
	reads := listingReadsOf(source, listingPageSeed, limited)
	return `with recursive priority_page as materialized (
		select m.issue_key as key, row_number() over (order by ` + priorityPageOrder + `) as place
		from priority_members m
		where ` + members + ` and ` + priorityPageLive + cursor + `
		order by ` + priorityPageOrder + `
		limit $3 + 1` + offset + `
	), priority_page_count as materialized (
		select count(*) as total
		from priority_members m
		where ` + members + ` and ` + priorityPageLive + `
	), listed as (
		select p.key, p.place, true as in_page from priority_page p where ` + position + ` <= $3
		union all
		select (select m.issue_key from priority_members m where ` + members + ` limit 1), 0, false
		where not exists (select 1 from priority_page) and (select c.total from priority_page_count c) > 0
	), subjects as (
		select key from listed
	), ` + reads.walk + reads.advancesTerms + `, ` + reads.valueTerms + `
	select (select c.total from priority_page_count c) as total,
	       exists (select 1 from priority_page p where ` + position + ` > $3) as more,
	       listed.in_page, listed.place,
	       ` + issueSummaryColumnsWithMoved(issueAdvancesColumns, priorityPageMovedColumns, reads.values) + `
	from listed join issues i on i.key = listed.key
	` + issueSummaryJoins(true, reads.values, listingProgressJoin(source, true), "") + `
`
}

const priorityPageMovedColumns = `null::timestamptz, null::jsonb`

func priorityPageAllQuery(source issueListingSource, limited bool) string {
	membersBase := `select m.issue_key as key, m.own, m.inherited,
		       row_number() over (order by ` + priorityPageOrder + `) as place
		from priority_members m
		where ` + priorityPageMembersOf(limited) + ` and ` + priorityPageLive
	const (
		issuesScan = `issues_scan as materialized (
		select ` + issueListRowColumns + `
		from issues i
		where i.key collate "C" in (select key collate "C" from priority_page)
		   or i.parent_key collate "C" in (select key collate "C" from priority_page)
	)`
		narrowJoins = `left join (
			select l.issue_key collate "C" as issue_key, array_agg(l.target_key order by l.target_key) as keys
			from issue_links l
			where l.kind = 'blocked_by'
			  and l.issue_key collate "C" in (select key collate "C" from priority_page)
			group by 1
		) blockers on blockers.issue_key = p.key collate "C"
		left join (
			select a.issue_key collate "C" as issue_key, count(*) as total
			from asks a
			where a.state = 'open'
			  and a.issue_key collate "C" in (select key collate "C" from priority_page)
			group by 1
		) open_asks on open_asks.issue_key = p.key collate "C"
		left join (
			select c.parent_key collate "C" as parent_key,
			       count(*) filter (where c.status = 'done') as children_done,
			       count(*) as children_total
			from issues_scan c
			where c.parent_key is not null
			group by 1
		) progress on progress.parent_key = p.key collate "C"
		left join (
			select m.issue_key collate "C" as issue_key,
			       array_agg(m.priority_id collate "C") filter (where m.own) as ids,
			       array_agg(m.priority_id collate "C") filter (where m.inherited) as inherited
			from priority_members m
			` + priorityMembersLive + `
			where m.priority_id <> $1
			  and m.issue_key collate "C" in (select key collate "C" from priority_page)
			group by 1
		) other_adv on other_adv.issue_key = p.key collate "C"
		left join (
			select t.from_id collate "C" as issue_key, max(t.seq) as revision
			from priority_tuples t
			where t.from_kind = '` + prioritystore.KindIssue + `' and t.kind = '` + prioritystore.RelationAdvances + `'
			  and t.to_kind = '` + prioritystore.KindPriority + `'
			  and t.from_id collate "C" in (select key collate "C" from priority_page)
			group by 1
		) adv_rev on adv_rev.issue_key = p.key collate "C"`
		advSelect = `case
		           when other_adv.ids is null then case when p.own then array[$1::text collate "C"] else '{}'::text[] end
		           when p.own then array_prepend($1::text collate "C", other_adv.ids)
		           else other_adv.ids
		       end as adv_ids,
		       coalesce(adv_rev.revision, 0) as adv_revision,
		       case
		           when other_adv.inherited is null then case when p.inherited then array[$1::text collate "C"] else '{}'::text[] end
		           when p.inherited then array_prepend($1::text collate "C", other_adv.inherited)
		           else other_adv.inherited
		       end as adv_inherited`
	)
	if source == listingResolved {
		prioritySource := `r.priority_source`
		if limited {
			prioritySource = `(select shown.key from issues shown where shown.key = r.priority_source) as priority_source`
		}
		return `with recursive priority_page as materialized (
		select p.key, p.own, p.inherited, p.place,
		       spec.id as spec_id,
		       r.priority, ` + prioritySource + `,
		       r.repo, r.repo_too_deep, r.component_owner
		from (` + membersBase + `) p
		left join artifacts spec on spec.is_primary and spec.issue_key = p.key collate "C"
		left join issue_resolved r on r.issue_key = p.key collate "C"
	), ` + issuesScan + `, comp_owner as (
		select p.key, p.component_owner as owner_key, ic.mode, ic.reason
		from priority_page p
		join issue_components ic on ic.issue_key = p.component_owner collate "C"
	)` + issueComponentsMembersByOwner + `
	select (select count(*) from priority_page) as total,
	       false as more,
	       true as in_page,
	       n.place,
	       i.key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       n.blockers_keys,
	       n.adv_ids, n.adv_revision, n.adv_inherited,
	       ` + priorityPageMovedColumns + `,
	       n.res_priority, n.res_priority_source,
	       i.assignee, i.route, i.updated_at, i.last_seq, ` + store.IssueRankRevisionColumn("i.key") + `, i.created_by, i.created_at,
	       coalesce(n.spec_id::text, ''),
	       ` + issueClaimColumns + `,
	       case when i.closed_at is null then n.open_asks_total else 0 end,
	       i.tasks_done, i.tasks_total, n.children_done, n.children_total,
	       n.comp_owner_key, n.comp_mode, n.comp_reason, n.comp_ids, n.comp_unknown,
	       ` + refs.IssueRepoColumnsOver(`n.res_repo`, `n.res_repo_too_deep`) + `,
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at
	from (
		select p.key, p.place,
		       coalesce(blockers.keys, '{}') as blockers_keys,
		       ` + advSelect + `,
		       p.priority as res_priority, p.priority_source as res_priority_source,
		       p.repo as res_repo, p.repo_too_deep as res_repo_too_deep,
		       p.spec_id,
		       coalesce(open_asks.total, 0) as open_asks_total,
		       coalesce(progress.children_done, 0) as children_done,
		       coalesce(progress.children_total, 0) as children_total,
		       comp.owner_key as comp_owner_key, comp.mode as comp_mode, comp.reason as comp_reason,
		       comp.ids as comp_ids, comp.unknown as comp_unknown
		from priority_page p
		` + narrowJoins + `
		left join comp on comp.key = p.key collate "C"
		offset 0
	) n
	join issues_scan i on i.key = n.key collate "C"
	` + refs.IssueRepoDefaultJoin + `
	` + store.IssueRankRevisionJoin("i.key", "priority_page") + `
`
	}
	reads := listingReadsOf(source, listingPageSeed, limited)
	return `with recursive priority_page as materialized (
		select p.key, p.own, p.inherited, p.place, spec.id as spec_id
		from (` + membersBase + `) p
		left join artifacts spec on spec.is_primary and spec.issue_key = p.key collate "C"
	), subjects as (
		select key from priority_page
	), ` + issuesScan + `, ` + reads.walk + reads.valueTerms + `
	select (select count(*) from priority_page) as total,
	       false as more,
	       true as in_page,
	       n.place,
	       i.key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       n.blockers_keys,
	       n.adv_ids, n.adv_revision, n.adv_inherited,
	       ` + priorityPageMovedColumns + `,
	       ` + reads.values.priorityColumns + `,
	       i.assignee, i.route, i.updated_at, i.last_seq, ` + store.IssueRankRevisionColumn("i.key") + `, i.created_by, i.created_at,
	       coalesce(n.spec_id::text, ''),
	       ` + issueClaimColumns + `,
	       case when i.closed_at is null then n.open_asks_total else 0 end,
	       i.tasks_done, i.tasks_total, n.children_done, n.children_total,
	       ` + issueComponentsColumns + `,
	       ` + reads.values.repoColumns + `,
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at
	from (
		select p.key, p.place, p.spec_id,
		       coalesce(blockers.keys, '{}') as blockers_keys,
		       ` + advSelect + `,
		       coalesce(open_asks.total, 0) as open_asks_total,
		       coalesce(progress.children_done, 0) as children_done,
		       coalesce(progress.children_total, 0) as children_total
		from priority_page p
		` + narrowJoins + `
		offset 0
	) n
	join issues_scan i on i.key = n.key collate "C"
	` + reads.values.joins + `
	` + store.IssueRankRevisionJoin("i.key", "priority_page") + `
`
}

type priorityPageShapes struct {
	unpaged, atOffset, after string
}

func priorityPageShapesOf(source issueListingSource, limited bool) priorityPageShapes {
	return priorityPageShapes{
		unpaged:  priorityPageQuery(source, priorityPageAll, limited),
		atOffset: priorityPageQuery(source, priorityPageAtOffset, limited),
		after:    priorityPageQuery(source, priorityPageAfter, limited),
	}
}

type priorityPageSources struct {
	stored, resolved priorityPageShapes
}

func priorityPageSourcesOf(limited bool) priorityPageSources {
	return priorityPageSources{stored: priorityPageShapesOf(listingStored, limited), resolved: priorityPageShapesOf(listingResolved, limited)}
}

var priorityPageTexts, priorityPageTextsLimited = priorityPageSourcesOf(false), priorityPageSourcesOf(true)

func (sources priorityPageSources) of(source issueListingSource) priorityPageShapes {
	if source == listingResolved {
		return sources.resolved
	}
	return sources.stored
}

func priorityPageStatement(texts priorityPageShapes, priority string, open bool, page *issuePage) (string, []any) {
	if page == nil {
		return texts.unpaged, []any{priority, open}
	}
	arguments := []any{priority, open, page.limit}
	if after := page.after; after != nil {
		return texts.after, append(arguments, after.Status, after.Rank, after.CreatedAt, after.Key)
	}
	return texts.atOffset, append(arguments, page.offset)
}

func (s *server) readPriorityPage(w http.ResponseWriter, r *http.Request, source issueListingSource, priority string, open bool, page *issuePage) (issues []displaymodel.IssueSummary, total int, more, ok bool) {
	texts := textsForViewer(r.Context(), priorityPageTexts, priorityPageTextsLimited).of(source)
	text, arguments := priorityPageStatement(texts, priority, open, page)
	issues, total, more, err := s.scanPriorityPage(r.Context(), text, arguments, page)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, 0, false, false
	}
	issues, ok = s.finishIssueListing(w, r, issues, page != nil, "", nil)
	if ok {
		s.shapeComponentsReasons(r, issues)
	}
	return issues, total, more, ok
}

func (s *server) listPriorityPage(w http.ResponseWriter, r *http.Request, source issueListingSource, priority string, open bool, page *issuePage) {
	issues, total, more, ok := s.readPriorityPage(w, r, source, priority, open, page)
	if !ok {
		return
	}
	if page == nil {
		writeIssueSummariesJSON(w, http.StatusOK, issues)
		return
	}
	answer := page.holding(issues, total)
	if more && len(issues) > 0 {
		answer.NextAfter = priorityPageCursorOf(issues[len(issues)-1])
	}
	WriteJSON(w, http.StatusOK, answer)
}

type priorityPageScanRows struct {
	issues []displaymodel.IssueSummary
	places []int64
}

func (p *priorityPageScanRows) Len() int           { return len(p.issues) }
func (p *priorityPageScanRows) Less(i, j int) bool { return p.places[i] < p.places[j] }
func (p *priorityPageScanRows) Swap(i, j int) {
	p.places[i], p.places[j] = p.places[j], p.places[i]
	p.issues[i], p.issues[j] = p.issues[j], p.issues[i]
}

func (s *server) scanPriorityPage(ctx context.Context, text string, arguments []any, page *issuePage) ([]displaymodel.IssueSummary, int, bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, text, arguments...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	listed := priorityPageScanRows{issues: []displaymodel.IssueSummary{}}
	var direct []displaymodel.IssueSummary
	var placed []bool
	directCount := 0
	actors := make(actorDecodeCache)
	var row issueSummaryRow
	var inPage bool
	var place int64
	var prevPlace int64
	inOrder := true
	total, more := 0, false
	targets := row.targets(&total, &more, &inPage, &place)
	for rows.Next() {
		row = issueSummaryRow{}
		if err := rows.Scan(targets...); err != nil {
			return nil, 0, false, err
		}
		if !inPage {
			continue
		}
		issue, err := row.resolveWith(actors)
		if err != nil {
			return nil, 0, false, err
		}
		if page == nil && listed.places == nil && direct == nil && total > 0 {
			direct = make([]displaymodel.IssueSummary, total)
			placed = make([]bool, total)
		}
		if direct != nil {
			if place >= 1 && place <= int64(len(direct)) && !placed[place-1] {
				direct[place-1] = issue
				placed[place-1] = true
				directCount++
				continue
			}
			listed.issues = make([]displaymodel.IssueSummary, 0, max(total, directCount+1))
			listed.places = make([]int64, 0, max(total, directCount+1))
			for idx, seen := range placed {
				if seen {
					listed.issues = append(listed.issues, direct[idx])
					listed.places = append(listed.places, int64(idx+1))
				}
			}
			direct, placed = nil, nil
			inOrder = false
		}
		if listed.places == nil {
			capacity := total
			if page != nil {
				capacity = min(page.limit, max(total-page.offset, 0))
			}
			listed.issues = make([]displaymodel.IssueSummary, 0, capacity)
			listed.places = make([]int64, 0, capacity)
		}
		if len(listed.places) > 0 && place < prevPlace {
			inOrder = false
		}
		prevPlace = place
		listed.issues = append(listed.issues, issue)
		listed.places = append(listed.places, place)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	if direct != nil {
		if directCount == len(direct) {
			return direct, total, more, nil
		}
		issues := make([]displaymodel.IssueSummary, 0, directCount)
		for idx, seen := range placed {
			if seen {
				issues = append(issues, direct[idx])
			}
		}
		return issues, total, more, nil
	}
	if !inOrder {
		sort.Sort(&listed)
	}
	return listed.issues, total, more, nil
}
