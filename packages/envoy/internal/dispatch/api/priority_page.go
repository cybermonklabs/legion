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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// A page of one priority's issues is GET /api/v1/issues?advances=<id> with no filter but `open`,
// paged by `limit` and `offset` or by `after`: the request the priorities page and a priority's own
// page send for their first rows (`advances=<id>&open=true&limit=200&offset=0`). The listing's text
// (issueSummaryQuery) gathers every member issue of the priority, sorts them all by the listing's
// order (issueListOrder) and then cuts the page, so a page of 200 of a priority of 2,977 issues
// read and sorted the 2,977. Once the fills of priority_members, of the fields it stores and of the
// order it stores have recorded themselves done (priorityPageSource), such a request sends a
// statement of its own (priorityPageQuery), which reads the priority's entries of
// priority_members_page_order (migration 20261216074806), an index of the priority's members in
// the listing's order, in that order, sorts none of them and stops one row past the page
// (priorityPageQuery says which other entries it can read), and answers what the listing's text
// answers: the same issues, in the same order, with the same columns and the same total
// (TestAPriorityPageAnswersAsTheGeneralListing). A paged answer of it carries next_after, the
// cursor of its last row, when more rows follow; `after` reads the page after that row.
//
// The same builder also answers the complete listing when no page was requested. It reads every
// matching member in the index's order, without a limit, and resolves the same columns and joins.
// Its membership estimate comes from priority_id and open alone, not the general text's unrelated
// filter arms. The complete form compares issue, primary-artifact and component-owner keys in
// byte order, as the component-member set read does (issueComponentsMembersByOwner). Equality is
// unchanged under the database's deterministic collation, but these joins cannot turn into one
// probe of a default-collation key index per member when the generic plan underestimates the list.
// Pages keep their default-collation joins, which can probe the indexes for their few rows.

// priorityPageKeys are the query keys an indexed listing of one priority's issues carries:
// one `advances` id, open or not, and optionally its page. Any other key, including `pinned`,
// `moved`, `own`, `route_status` or a cut, keeps the general listing's text.
var priorityPageKeys = []string{"advances", "open", "limit", "offset", "after"}

// priorityPageRequest answers the priority a request asks a listing of one priority's issues of,
// paged or complete: ids, none and some are its `advances` values as parseAdvancesFilter reads them,
// exactly one id and no keyword, and query names no key but priorityPageKeys.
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

// priorityPageSource says whether a listing of one priority's issues uses its indexed statement,
// and which values it reads each row's repository, priority and component owner from: the listing's
// source for a request that names an `advances` key (listingSource, whose held says whether the
// caller does not see every row), stored or resolved, once the fills of priority_members' fields
// (priorityMembersFieldsFilled) and of its order (priorityMembersOrderFilled) are done too. Until
// then, and where a test turns it off (server.priorityPageOff), the complete listing and its pages
// send the general listing's text.
func (s *server) priorityPageSource(ctx context.Context, held bool) (issueListingSource, bool) {
	if s.priorityPageOff {
		return listingWalk, false
	}
	source := s.listingSource(ctx, true, held)
	if source == listingWalk || !s.priorityMembersFieldsFilled(ctx) || !s.priorityMembersOrderFilled(ctx) {
		return listingWalk, false
	}
	return source, true
}

// The refusals of an `after` the page's statement cannot answer: one on a request that is no page
// of one priority's issues, one on a listing read at a cut, from as_of or from a token, whose rows
// the page's statement does not read (it reads priority_members, which holds the present alone),
// and one on such a page while the server still sends the listing's text for it
// (priorityPageSource), which pages by offset alone.
const (
	priorityPageAfterRefused = "after pages a listing of one priority's issues alone: advances=<priority id> " +
		"with no other query key but open and limit; page any other listing with limit and offset"
	priorityPageAfterAtCut = "after pages only the present listing of one priority's issues: a listing read at a " +
		"past time, from as_of or from a token's cut, pages with limit and offset"
	priorityPageAfterUnserved = "after pages a listing of one priority's issues once this server reads the " +
		"order priority_members stores, which it does not read yet; page with limit and offset"
	priorityPageAfterUndecoded = "after is not a cursor a page of one priority's issues answered in next_after"
)

// priorityPageCursor is where a page of one priority's issues resumes: the place in the listing's
// order of the last row the page before it answered, which is the key of
// priority_members_page_order after the priority: the status's place (priorityPageStatusOrder), 1
// to 9 in the lifecycle and issueStatusOutsidePlace for a status outside it, the rank, the creation
// time and the key. The answer carries it as an opaque URL-safe string (priorityPageCursorOf),
// base64 of its JSON, which only this route reads.
type priorityPageCursor struct {
	Status    int       `json:"s"`
	Rank      string    `json:"r"`
	CreatedAt time.Time `json:"c"`
	Key       string    `json:"k"`
}

func priorityPageCursorOf(issue model.IssueSummary) string {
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

// parsePriorityPageCursor reads `after`, one value that priorityPageCursorOf wrote: a status place
// from 1 to issueStatusOutsidePlace, a rank, a creation time and a key, the rank and the key
// without NUL, which PostgreSQL's text cannot hold. Anything else is refused.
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

// priorityPageStatusOrder is the listing's status order over the status priority_members stores,
// with issueStatusOutsidePlace for a status outside the lifecycle, the expression
// priority_members_page_order indexes, and priorityPageOrder the whole of the listing's order over
// the stored row: the status, the rank, the creation time and the key, in the collations the index
// holds them in, which are the listing's (migrations 20261206095645, 20261216074806). The
// listing's own order leaves a status outside the lifecycle null (issueStatusCase), which sorts
// after every place of it as issueStatusOutsidePlace does, so the two order every row alike.
var (
	priorityPageStatusOrder = issueStatusOrderSQL("m.status", true)
	priorityPageOrder       = priorityPageStatusOrder + `, m.rank, m.created_at, m.issue_key`
)

// priorityPageMembers are the priority's members a page counts and lists, of the row of
// priority_members aliased `m`: those of the priority $1, and the open ones alone where $2.
// priorityPageLive holds the page to a priority that is live, as priorityMembersLive joins the
// listing's members to one: it names no row, so the planner runs it once, as a one-time filter.
const (
	priorityPageMembers = `m.priority_id = $1 and (not $2::boolean or m.closed_at is null)`
	priorityPageLive    = `exists (select from priority_nodes live where live.kind = '` + prioritystore.KindPriority + `'
			and live.id = $1 and live.state = '` + prioritystore.StateLive + `')`
)

// priorityPageFrom is where a listing of one priority's issues starts: at an offset, after a
// cursor's row (priorityPageCursor), or at the first member with no page cut.
type priorityPageFrom int

const (
	priorityPageAtOffset priorityPageFrom = iota
	priorityPageAfter
	priorityPageAll
)

// priorityPageQuery writes the statement of a listing of one priority's issues, with each row's
// values read as source reads them (stored or resolved). $1 is the priority and
// $2 whether it lists open issues alone. priorityPageAll reads the complete listing and binds no
// other parameter. A page binds its limit at $3; $4 is the offset at priorityPageAtOffset, and
// the cursor's status place, rank, creation time and key are $4 to $7 after a cursor's row.
//
// The cursor's row comparison is in the index's order, so it is the index's own condition (as
// myRepliesDismissedCursor is). The page reads $3 + 1 rows: the one past the page says whether
// more rows follow, which is when the answer carries next_after. row_number numbers the rows in
// the order the index answers in, so nothing sorts them, and the answer lists them in that order:
// the statement orders nothing after the joins, and scanPriorityPage puts the rows at their places,
// so no node of the plan sorts the page. row_number numbers the rows before the offset skips any,
// so at an offset a row's position on the page is its place less the offset. The statement
// subtracts the offset from the place and never adds it to $3: the listing takes any offset up to
// math.MaxInt, and answers an empty page with its total there, where the offset plus $3 passes the
// largest bigint. The count reads the same entries of the same index, which carries `closed_at`,
// so it reads no row of the table, and it reads the page's snapshot, as the listing's count does.
// An empty page of a priority that has members lists one of them marked `in_page` false, which
// carries the total (issueSummaryQuery says why).
//
// The scan of the index stops once it holds those $3 + 1 rows, but it can read more entries than
// them: at an offset it reads each entry before the offset, which the limit then skips, and on a
// page of open issues alone it reads each closed entry it meets, which the filter throws away, so
// a page near the end of a priority's open issues can read each closed entry after them.
//
// The complete form keeps every member in priority_page and counts that term, with no second
// membership scan and no synthetic empty-page row.
//
// held writes the statement for a caller that does not see every row, its viewer bound after the
// other parameters (priorityPageViewer): it counts and lists the members of the priority that the
// caller reaches through issues it sees alone (priorityMemberSeen), each row's own priority among
// its inherited ids only where the caller reaches it so (priorityMemberInheritedSeen), and each
// row's other priorities as issueAdvancesTermsStoredSeen holds them, so the answer's advances need
// no hold after it (advancesHoldDone); and each row's count of its children counts the children of
// projects the caller sees alone (issueChildrenSeen). The test reads the project and the projects a
// row inherits through from priority_members_page_order's entry, which carries them (migration
// 20261216074806), so the scan is still the index's alone, in its order, stopping one entry past
// the page, and the count reads the same entries.
//
// The held rows are numbered by a running count of the members the caller reaches, over a scan of
// the priority's members that the test does not filter, and kept after it (priorityPageRead.seen):
// Postgres cannot tell how many members the test keeps, which is nearly all of them, and estimated
// 27% where it kept 98.5%. A scan filtered by the test was sized for that share, so with lagging
// statistics Postgres sorted the priority's 7,421 members rather than read the index in its order
// (offset 100: 27.6 ms against a bound of 24.3 ms, run measure-e2cprio-4), and planned the complete
// listing's joins for 113 rows. Over the unfiltered scan its estimates are a caller's who sees every
// row, and the page asks for $3 + 1 kept rows after the offset's, not for the offset's too.
func priorityPageQuery(source issueListingSource, from priorityPageFrom, held bool) string {
	read, reads := priorityPageWhole, listingReadsOf(source, listingPageSeed)
	if held {
		viewer := priorityPageViewer(from)
		inherited := priorityMemberInheritedSeen("m", viewer)
		read = priorityPageRead{
			members:         priorityPageMembers + ` and ` + priorityMemberSeen(viewer),
			seen:            priorityMemberSeen(viewer),
			inherited:       inherited,
			inheritedColumn: inherited + ` as inherited`,
			childrenSeen:    issueChildrenSeen(viewer),
		}
		reads.advancesTerms = issueAdvancesTermsStoredSeen(viewer)
	}
	if from == priorityPageAll {
		return priorityPageAllQuery(source, read)
	}
	members := read.members
	cursor, offset, heldOffset, position := "", "\n\t\toffset $4", " and s.place > $4", "p.place - $4"
	if from == priorityPageAfter {
		cursor, offset, heldOffset, position = `
		  and (`+priorityPageOrder+`) > ($4::integer, $5::text, $6::timestamptz, $7::text)`, "", "", "p.place"
	}
	page := `select m.issue_key as key, row_number() over (order by ` + priorityPageOrder + `) as place
		from priority_members m
		where ` + members + ` and ` + priorityPageLive + cursor + `
		order by ` + priorityPageOrder + `
		limit $3 + 1` + offset
	if read.seen != "" {
		page = `select s.key, s.place
		from (
			select m.issue_key as key, ` + read.seen + ` as seen,
			       count(*) filter (where ` + read.seen + `) over (order by ` + priorityPageOrder + ` rows unbounded preceding) as place
			from priority_members m
			where ` + priorityPageMembers + ` and ` + priorityPageLive + cursor + `
		) s
		where s.seen` + heldOffset + `
		limit $3 + 1`
	}
	return `with recursive priority_page as materialized (
		` + page + `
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
	` + issueSummaryJoins(true, reads.values, "", read.childrenSeen) + `
`
}

// priorityPageRead is how a statement of a listing of one priority's issues reads the rows of
// priority_members m: members, the test of the members it counts and lists; seen, for a caller who
// does not see every row, the part of that test that holds them to the caller (priorityMemberSeen),
// which numbers and keeps the listed rows over a scan it does not filter (priorityPageQuery says
// why); inherited, the test that a row's priority is among its issue's inherited ids, and
// inheritedColumn, the same as the column `inherited`; and childrenSeen, what the count of a row's
// children adds (issueChildrenSeen). priorityPageWhole is the read of a caller who sees every row
// (priorityPageQuery's held says the other's).
type priorityPageRead struct {
	members, seen, inherited, inheritedColumn, childrenSeen string
}

var priorityPageWhole = priorityPageRead{members: priorityPageMembers, inherited: `m.inherited`, inheritedColumn: `m.inherited`}

// priorityPageViewer is the parameter a held statement of a listing of one priority's issues that
// starts from binds the caller's viewer at: the one after those priorityPageStatement binds it.
func priorityPageViewer(from priorityPageFrom) string {
	switch from {
	case priorityPageAll:
		return "$3"
	case priorityPageAfter:
		return "$8"
	}
	return "$5"
}

// priorityPageMovedColumns are the two null move cells for indexed single-priority listings,
// which never carry `?moved=true` (priorityPageKeys) and therefore need no lateral move join.
const priorityPageMovedColumns = `null::timestamptz, null::jsonb`

// priorityPageAllQuery writes the unpaged single-priority listing statement. It gathers the
// target priority's members once with primary artifact UUID and stored resolution attached while
// the row is narrow, scans issues once for both the listed rows and their direct-child progress
// counts, reuses the target priority's own/inherited flags so advances aggregation touches only
// other live priorities, joins all narrow per-key relations first, and joins the scanned issue
// rows once at the end. Key joins compare in byte order so the generic plan keeps hash joins
// rather than probing default-collation indexes per member. read is how it reads the rows of
// priority_members (priorityPageRead); a held read numbers and keeps its members over a scan it does
// not filter, as priorityPageQuery's pages do.
func priorityPageAllQuery(source issueListingSource, read priorityPageRead) string {
	membersBase := `select m.issue_key as key, m.own, ` + read.inheritedColumn + `,
		       row_number() over (order by ` + priorityPageOrder + `) as place
		from priority_members m
		where ` + read.members + ` and ` + priorityPageLive
	if read.seen != "" {
		membersBase = `select s.key, s.own, s.inherited, s.place
		from (
			select m.issue_key as key, m.own, ` + read.inheritedColumn + `, ` + read.seen + ` as seen,
			       count(*) filter (where ` + read.seen + `) over (order by ` + priorityPageOrder + ` rows unbounded preceding) as place
			from priority_members m
			where ` + priorityPageMembers + ` and ` + priorityPageLive + `
		) s
		where s.seen`
	}
	var (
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
			where c.parent_key is not null` + read.childrenSeen + `
			group by 1
		) progress on progress.parent_key = p.key collate "C"
		left join (
			select m.issue_key collate "C" as issue_key,
			       array_agg(m.priority_id collate "C") filter (where m.own) as ids,
			       array_agg(m.priority_id collate "C") filter (where ` + read.inherited + `) as inherited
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
		return `with recursive priority_page as materialized (
		select p.key, p.own, p.inherited, p.place,
		       spec.id as spec_id,
		       r.priority, r.priority_source, r.repo, r.repo_too_deep, r.component_owner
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
	       i.assignee, i.route, i.updated_at, i.last_seq, ` + store.IssueRankRevisionOf("i.key") + `, i.created_by, i.created_at,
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
`
	}
	reads := listingReadsOf(source, listingPageSeed)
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
	       i.assignee, i.route, i.updated_at, i.last_seq, ` + store.IssueRankRevisionOf("i.key") + `, i.created_by, i.created_at,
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
`
}

// priorityPageShapes are the complete listing and the two paged texts of one source, written by
// the same builder (priorityPageQuery).
type priorityPageShapes struct {
	unpaged, atOffset, after string
}

func priorityPageShapesOf(source issueListingSource, held bool) priorityPageShapes {
	return priorityPageShapes{
		unpaged:  priorityPageQuery(source, priorityPageAll, held),
		atOffset: priorityPageQuery(source, priorityPageAtOffset, held),
		after:    priorityPageQuery(source, priorityPageAfter, held),
	}
}

// priorityPageSources are the indexed listings of one priority's issues, complete or paged,
// of each source priorityPageSource serves, and priorityPageTexts the package's;
// priorityPageTextsHeld are theirs for a caller that does not see every row.
type priorityPageSources struct {
	stored, resolved priorityPageShapes
}

var (
	priorityPageTexts     = priorityPageSources{stored: priorityPageShapesOf(listingStored, false), resolved: priorityPageShapesOf(listingResolved, false)}
	priorityPageTextsHeld = priorityPageSources{stored: priorityPageShapesOf(listingStored, true), resolved: priorityPageShapesOf(listingResolved, true)}
)

func (sources priorityPageSources) of(source issueListingSource) priorityPageShapes {
	if source == listingResolved {
		return sources.resolved
	}
	return sources.stored
}

// priorityPageStatement is the text and the arguments of a listing of one priority's issues,
// open ones alone where open, read from source: the complete listing where page is nil. Where sees
// is not nil, the viewer of a caller that does not see every row, it is the held text, which binds
// sees last (priorityPageViewer).
func priorityPageStatement(source issueListingSource, priority string, open bool, page *issuePage, sees *model.Viewer) (string, []any) {
	texts, viewer := priorityPageTexts.of(source), []any(nil)
	if sees != nil {
		texts, viewer = priorityPageTextsHeld.of(source), []any{access.VisibilityArgument(*sees)}
	}
	if page == nil {
		return texts.unpaged, append([]any{priority, open}, viewer...)
	}
	arguments := []any{priority, open, page.limit}
	if after := page.after; after != nil {
		return texts.after, append(append(arguments, after.Status, after.Rank, after.CreatedAt, after.Key), viewer...)
	}
	return texts.atOffset, append(append(arguments, page.offset), viewer...)
}

// readPriorityPage reads the complete listing or page of one priority's issues, finished as
// every listing is (finishIssueListing), for sees as there; its statement held each row's advances
// already (advancesHoldDone). Both API versions use the same statement and scan, and write their
// own envelope. A refusal is written here and answers ok false.
func (s *server) readPriorityPage(w http.ResponseWriter, r *http.Request, source issueListingSource, priority string, open bool, page *issuePage, sees *model.Viewer) (issues []model.IssueSummary, total int, more, ok bool) {
	text, arguments := priorityPageStatement(source, priority, open, page, sees)
	issues, total, more, err := s.scanPriorityPage(r.Context(), text, arguments, page)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, 0, false, false
	}
	issues, ok = s.finishIssueListing(w, r, issues, page != nil, "", sees, advancesHoldDone)
	return issues, total, more, ok
}

// listPriorityPage answers the complete listing or page of one priority's issues in /api/v1's
// shape, with next_after on a page where more rows follow.
func (s *server) listPriorityPage(w http.ResponseWriter, r *http.Request, source issueListingSource, priority string, open bool, page *issuePage, sees *model.Viewer) {
	issues, total, more, ok := s.readPriorityPage(w, r, source, priority, open, page, sees)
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

// priorityPageScanRows orders summaries in place, comparing only their statement-assigned places.
type priorityPageScanRows struct {
	issues []model.IssueSummary
	places []int64
}

func (p *priorityPageScanRows) Len() int           { return len(p.issues) }
func (p *priorityPageScanRows) Less(i, j int) bool { return p.places[i] < p.places[j] }
func (p *priorityPageScanRows) Swap(i, j int) {
	p.places[i], p.places[j] = p.places[j], p.places[i]
	p.issues[i], p.issues[j] = p.issues[j], p.issues[i]
}

// scanPriorityPage runs a listing of one priority's issues (priorityPageQuery) and returns its
// rows at their places, the count of the priority's members it lists, and whether more rows follow,
// which the same statement made of the same snapshot. The row a paged statement answers for an
// empty page carries that count alone, and is dropped before it is resolved, as scanIssuePage does.
//
// page bounds the initial result capacity; nil requests the complete listing.
func (s *server) scanPriorityPage(ctx context.Context, text string, arguments []any, page *issuePage) ([]model.IssueSummary, int, bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, text, arguments...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	listed := priorityPageScanRows{issues: []model.IssueSummary{}}
	var direct []model.IssueSummary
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
		// Keep the target addresses, not the arrays or pointees retained by earlier results.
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
			direct = make([]model.IssueSummary, total)
			placed = make([]bool, total)
		}
		if direct != nil {
			if place >= 1 && place <= int64(len(direct)) && !placed[place-1] {
				direct[place-1] = issue
				placed[place-1] = true
				directCount++
				continue
			}
			listed.issues = make([]model.IssueSummary, 0, max(total, directCount+1))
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
			listed.issues = make([]model.IssueSummary, 0, capacity)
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
		issues := make([]model.IssueSummary, 0, directCount)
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
