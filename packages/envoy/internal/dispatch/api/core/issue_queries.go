package core

import (
	"context"
	"encoding/json"

	"fmt"

	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func IssueStatusOrderSQL(column string, placeOutside bool) string {
	var order strings.Builder
	order.WriteString("case " + column)
	for index, status := range model.IssueStatuses {
		fmt.Fprintf(&order, "\n\t\twhen '%s' then %d", status, index+1)
	}
	if placeOutside {
		fmt.Fprintf(&order, "\n\t\telse %d", IssueStatusOutsidePlace)
	}
	order.WriteString("\n\t\tend")
	return order.String()
}

var IssueStatusOutsidePlace = len(model.IssueStatuses) + 1

var IssueStatusCase = IssueStatusOrderSQL("i.status", false)

type ListingValues struct {
	Parent, PriorityColumns, RepoColumns, RankRevision, Joins string `json:"-" dispatch:"private"`
}

func IssuePinnedJoin(login string) string {
	return "\n\t\tjoin user_issue_state s on s.issue_key = i.key and s.login = " + login + " and s.pinned"
}

func NextParameters(last int) func() string {
	return func() string {
		last++
		return "$" + strconv.Itoa(last)
	}
}

func IssueInheritedValuesTerm(name, subjects string) string {
	return name + ` as materialized (
		select * from dispatch_issue_inherited_values(array(` + subjects + `), ` + asof.CutArgument + `)
	)`
}

func IssuePriorityValuesTerm(values, resolved string) string {
	return resolved + ` as (
		select issue_key as key, priority, priority_source as source from ` + values + `
		where priority is not null
	)`
}

func IssueAdvancesValuesTerm(values string, byteOrder bool) string {
	key := `issue_key`
	if byteOrder {
		key = `issue_key collate "C" as issue_key`
	}
	return `advances as (
		select ` + key + `, ids, revision, inherited from ` + values + `
	)`
}

const IssueListFilterTermsAfterParent = `
		  and ` + issueListUpdatedFromFilter + `
		  and ` + issueListLabelFilter + `
		  and ` + IssueListOpenFilter + `
		  and ` + IssueListPriorityFilter + `
		  and ` + issueListClosedFilter + `
		  and ` + issueListAdvancesFilter

const (
	IssueListPriorityFilter = `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from priority_inherited where priority = any($7::smallint[]))
		       or i.key in (select key from priority_none))`

	issueListAdvancesFilter = `((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (i.key in (select key from advancing where named or $13::boolean)
		           or ($12::boolean and i.key not in (select key from advancing))))
		       or ($15::boolean and i.key in (select key from advances_originating where named or $13::boolean)))`
)

const issueListFiltersV2Parameters = 18

const (
	issueListProjectFilterV2 = `(cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))`
	IssueListOpenFilter      = `(not $6::boolean or i.closed_at is null)`
	IssueListOpenFilterAtCut = `(not $6::boolean or i.open)`
)

const (
	IssueListStatusFilter = `(cardinality($2::text[]) = 0 or i.status = any($2::text[]))`

	issueListUpdatedFromFilter = `($4::timestamptz is null or i.updated_at >= $4)`
	issueListClosedFilter      = `($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)`
	issueListUpdatedToFilter = `($18::timestamptz is null or i.updated_at < $18)`
)

const issueListLabelFilter = `($5::text[] = '{}' or (cardinality(i.labels) > 0 and translate(i.labels::text, $16::text, $17::text)::text[] @> $5))`

var IssueListOrder = IssueStatusCase + `, i.rank asc, i.created_at asc, i.key asc`

const IssueClaimColumns = `i.claimed_by, i.claimed_at`

const issueProgressColumns = `i.tasks_done, i.tasks_total, coalesce(progress.children_done, 0), coalesce(progress.children_total, 0)`

const issueProgressColumnsUnread = `null::integer, null::integer, 0::bigint, 0::bigint`

const IssueProgressLateral = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key
	) progress on true`

var IssueProgressLateralAtCut = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from ` + IssueCandidateChildren(`i.key`, `c.status`, `c`) + `
	) progress on true`

func IssueCandidates(candidates string) string {
	return `(select distinct n.issue_key as candidate_key from (` + candidates + `) n) candidate`
}

func IssueCandidateChildren(parent, columns, alias string) string {
	return IssueCandidates(asof.IssuesNamingParent(parent)) + `
		cross join lateral (select ` + columns + ` from issues c where c.key = candidate.candidate_key and c.parent_key = ` + parent + ` offset 0) ` + alias
}

const IssueAdvancesColumns = `coalesce(advances.ids, '{}'), coalesce(advances.revision, 0), coalesce(advances.inherited, '{}')`

var IssueAdvancesTerms = prioritystore.AdvancesTermsJoining(issueAdvancesWalk, prioritystore.AdvancesLiveJoin)

var issueAdvancesTermsAtCut = prioritystore.AdvancesTermsJoining(issueAdvancesWalk, IssueAdvancesLiveAtCut)

const IssueAdvancesLiveAtCut = `priorities_live_at_cut live on live.id = cu.to_id`

var issueAdvancesWalk = `advances_chain as (
		select s.key as start, s.key as issue_key, 0 as depth
		from subjects s
		union all
		select c.start, p.parent_key, c.depth + 1
		from advances_chain c join issues p on p.key = c.issue_key
		where p.parent_key is not null and c.depth < ` + ParentDepthCapSQL + `
	)`

const PriorityMembersLive = `join priority_nodes live on live.kind = '` + prioritystore.KindPriority + `' and live.id = m.priority_id
			and live.state = '` + prioritystore.StateLive + `'`

const PrioritiesLiveAtCutTerm = `priorities_live_at_cut as (
		select stated.id from (
			select distinct on (t.from_id) t.from_id as id, t.to_id as state
			from priority_tuples t
			where t.from_kind = '` + prioritystore.KindPriority + `' and t.kind = '` + prioritystore.AttributeState + `'
				and t.to_kind = '` + prioritystore.KindValue + `'
			order by t.from_id, t.seq desc
		) stated
		where stated.state = '` + prioritystore.StateLive + `'
	)`

const IssueAdvancesJoin = `left join advances on advances.issue_key = i.key`

const IssueListAdvancesJoin = IssueAdvancesJoin + ` collate "C"`

const advancesLiveNow = `priority_nodes n on n.kind = '` + prioritystore.KindPriority + `' and n.id = newest.to_id
			and n.state = '` + prioritystore.StateLive + `'`

func IssueAdvancesFilterTermsWalking(live string, atCut bool, seen func(alias string) string, rows, projectFilter string, limited bool) string {
	seedJoin, seedSeen, childSeen := "", "", ""
	narrow := `and (cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)`
	if seen != nil {
		seedJoin, seedSeen, childSeen = ` join issues si on si.key = s.key`, ` and `+seen("si"), ` and `+seen("c")
		narrow = `and (t.to_id = any($11::text[]) or $12::boolean or $13::boolean)`
	}
	children := refs.IssueChildrenLateral("c", "a.key")
	if atCut {
		children = `join issues c on c.parent_key = a.key`
	}
	advancing := `advances_spread as (
		select s.key, s.named, 0 as depth from advances_stated s` + seedJoin + ` where not $15::boolean and (s.named or $12::boolean or $13::boolean)` + seedSeen + `
		union all
		select c.key, a.named, a.depth + 1
		from advances_spread a ` + children + `
		where a.depth < ` + ParentDepthCapSQL + childSeen + `
	), advancing as (
		select key, bool_or(named) as named from advances_spread group by key
	)`
	origins := advancesOriginTerms("advances_relations", "advances_origin_keys", seen)
	if limited {
		advancing = `advances_candidates as (
		select i.key from ` + rows + ` i where (cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)
			and not $15::boolean and ` + projectFilter + ` and ` + IssueListOpenFilterAtCut + `
	), advancing as (
		select c.issue_key as key, (c.ids || c.inherited) && $11::text[] as named
		from dispatch_issue_inherited_values(array(select key from advances_candidates), ` + asof.CutArgument + `) c
		where cardinality(c.ids) > 0 or cardinality(c.inherited) > 0
	)`
		origins = inheritedAdvancesOriginTerms("advances_origin_keys")
	}
	return `advances_relations as (
		select newest.from_id as key, newest.to_id as priority
		from (
			` + prioritystore.AdvancesTupleRead(`, t.asserted`, narrow) + `
		) newest
		join ` + live + `
		where newest.asserted
	), advances_stated as (
		select key, bool_or(priority = any($11::text[])) as named
		from advances_relations
		group by key
	), ` + advancing + `, advances_origin_keys as (
		select key from advances_stated where $15::boolean and (named or $13::boolean)
	), ` + origins + `, advances_originating as (
		select key, bool_or(priority = any($11::text[])) as named
		from advances_origins
		group by key
	)`
}

func advancesOriginTerms(relations, keys string, seen func(alias string) string) string {
	stepSeen, aboveSeen, upJoin, upWhere := "", "", ` and up.priority = r.priority`, ""
	if seen != nil {
		stepSeen = ` and ` + seen("p")
		aboveSeen = `
				join issues ua on ua.key = a.above and ` + seen("ua")
		upJoin, upWhere = "", upJoin
	}
	return `advances_above as (
		select k.key, i.parent_key as above, 1 as depth
		from ` + keys + ` k join issues i on i.key = k.key
		where i.parent_key is not null
		union all
		select a.key, p.parent_key, a.depth + 1
		from advances_above a join issues p on p.key = a.above
		where p.parent_key is not null and a.depth < ` + ParentDepthCapSQL + stepSeen + `
	), advances_origins as (
		select r.key, r.priority
		from ` + relations + ` r
		where r.key in (select key from ` + keys + `)
			and not exists (
				select 1
				from advances_above a
				join ` + relations + ` up on up.key = a.above` + upJoin + aboveSeen + `
				where a.key = r.key` + upWhere + `
			)
	)`
}

func inheritedAdvancesOriginTerms(keys string) string {
	return `advances_origins as (
		select c.issue_key as key, unnest(c.origins) as priority
		from dispatch_issue_inherited_values(array(select key from ` + keys + `), ` + asof.CutArgument + `) c
	)`
}

func IssuePriorityFilterTermsOver(rows, projectFilter, openFilter string, limited bool) string {
	resolved := refs.IssuePriorityTermsOfRows("priority_candidates", "priority_inherited")
	if limited {
		resolved = refs.IssuePriorityReadTermsOfRows("priority_candidates", "priority_inherited")
	}
	return `priority_candidates as (
		select i.key, i.parent_key, i.priority from ` + rows + ` i
		where (cardinality($7::smallint[]) > 0 or $8::boolean) and i.priority is null
		  and ` + projectFilter + ` and ` + openFilter + `
	), ` + resolved + `, priority_none as (
		select s.key from priority_candidates s
		where $8::boolean and not exists (select 1 from priority_inherited p where p.key = s.key)
	)`
}

func IssueSummaryColumns(advances string, values ListingValues) string {
	return `i.key, i.title, i.status, i.priority, i.rank, i.labels, ` + values.Parent + `,
	       coalesce(blockers.keys, '{}'),
	       ` + advances + `,
	       ` + IssueMovedColumns + `,
	       ` + values.PriorityColumns + `,
	       i.assignee, i.route, i.updated_at, i.last_seq, ` + values.RankRevision + `, i.created_by, i.created_at,
	       coalesce(spec.id, ''),
	       ` + IssueClaimColumns + `,
	       case when i.closed_at is null then coalesce(open_asks.total, 0) else 0 end,
	       ` + issueProgressColumns + `,
	       ` + IssueComponentsColumns + `,
	       ` + values.RepoColumns + `,
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at, ` + CancelledCloseSequence
}

const CancelledCloseSequence = `case when i.status = 'done' then coalesce((
	select case when e.payload #>> '{close,disposition}' = 'cancelled' then e.seq else 0 end
	from events e where e.issue_key = i.key and e.type = 'issue.closed' and e.seq <= i.last_seq
	order by e.seq desc limit 1
), 0) else 0 end`

const IssueMovedColumns = `moved.created_at, moved.actor`

var IssueMovedJoin = IssueMovedJoinWhere("$14")

func IssueMovedJoinWhere(moved string) string {
	return BacklogMoveLateral("i", moved+`::boolean and i.status in (`+store.QuoteLiterals(PriorityBacklogStatuses)+`)`)
}

const (
	maxRepoLabel16      = len(repoLabelPrefix) + 39 + 1 + 100
	unsetPriorityFilter = "none"
	NoAdvancesFilter    = "none"
	AnyAdvancesFilter   = "any"
)

func ParseStatusFilter(values []string) []string {
	statuses := make([]string, 0, len(values))
	for _, raw := range values {
		if value := strings.TrimSpace(raw); value != "" {
			statuses = append(statuses, value)
		}
	}
	slices.Sort(statuses)
	return slices.Compact(statuses)
}

func ParsePriorityFilter(values []string) (priorities []int16, unset bool, err error) {
	priorities = []int16{}
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if value == unsetPriorityFilter {
			unset = true
			continue
		}
		switch value {
		case "0", "1", "2", "3":
			priorities = append(priorities, int16(value[0]-'0'))
		default:
			return nil, false, Errorf(apicode.InvalidPriority, "priority filter values must be 0 to 3 or %s, got %q", unsetPriorityFilter, raw)
		}
	}
	return priorities, unset, nil
}

func namesEveryPriorityLevel(priorities []int16) bool {
	for level := int16(0); level <= 3; level++ {
		if !slices.Contains(priorities, level) {
			return false
		}
	}
	return true
}

func ParseAdvancesFilter(values []string) (ids []string, none, some bool, err error) {
	ids = []string{}
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		switch value {
		case NoAdvancesFilter:
			none = true
		case AnyAdvancesFilter:
			some = true
		case "":
			return nil, false, false, Errorf(apicode.InvalidAdvances,
				"advances filter values must be a priority id, %s or %s, got %q", NoAdvancesFilter, AnyAdvancesFilter, raw)
		default:
			ids = append(ids, value)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), none, some, nil
}

type ClaimScan struct {
	Actor []byte     `json:"-" dispatch:"private"`
	At    *time.Time `json:"-" dispatch:"private"`
}

func (c *ClaimScan) Targets() []any { return []any{&c.Actor, &c.At} }

func (c *ClaimScan) Resolve(key string) (*model.IssueClaim, error) {
	return c.resolveWith(key, nil)
}

func (c *ClaimScan) resolveWith(key string, actors ActorDecodeCache) (*model.IssueClaim, error) {
	if len(c.Actor) == 0 || c.At == nil {
		return nil, nil
	}
	actor, err := actors.decode(c.Actor)
	if err != nil {
		return nil, fmt.Errorf("decode issue %s claim actor: %w", key, err)
	}
	claim := model.IssueClaim{At: *c.At}
	if actor != nil {
		claim.Actor = *actor
	}
	return &claim, nil
}

type progressScan struct {
	TasksDone, TasksTotal       *int `json:"-" dispatch:"private"`
	ChildrenDone, ChildrenTotal int  `json:"-" dispatch:"private"`
}

func (p *progressScan) targets() []any {
	return []any{&p.TasksDone, &p.TasksTotal, &p.ChildrenDone, &p.ChildrenTotal}
}

func (p *progressScan) resolve() model.IssueProgress {
	var progress model.IssueProgress
	if p.TasksTotal != nil && *p.TasksTotal > 0 {
		progress.Tasks = &model.ProgressCount{Done: *p.TasksDone, Total: *p.TasksTotal}
	}
	if p.ChildrenTotal > 0 {
		progress.Children = &model.ProgressCount{Done: p.ChildrenDone, Total: p.ChildrenTotal}
	}
	return progress
}

type AdvancesScan struct {
	Ids       []string `json:"-" dispatch:"private"`
	Revision  int64    `json:"-" dispatch:"private"`
	Inherited []string `json:"-" dispatch:"private"`
}

func (a *AdvancesScan) Targets() []any { return []any{&a.Ids, &a.Revision, &a.Inherited} }

func (a *AdvancesScan) Resolve() []model.IssueAdvance {
	if len(a.Ids) > 1 {
		slices.Sort(a.Ids)
	}
	if len(a.Inherited) > 1 {
		slices.Sort(a.Inherited)
	}
	entries := make([]model.IssueAdvance, 0, len(a.Ids)+len(a.Inherited))
	own, inherited := a.Ids, a.Inherited
	for len(own) > 0 || len(inherited) > 0 {
		if len(own) > 0 && (len(inherited) == 0 || own[0] <= inherited[0]) {
			if len(inherited) > 0 && inherited[0] == own[0] {
				inherited = inherited[1:]
			}
			entries = append(entries, model.IssueAdvance{ID: own[0], Inherited: false})
			own = own[1:]
			continue
		}
		entries = append(entries, model.IssueAdvance{ID: inherited[0], Inherited: true})
		inherited = inherited[1:]
	}
	return entries
}

func LabelKey(label string) string {
	return strings.Map(leastFold, label)
}

func leastFold(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

func LabelFoldMap(labels []string) (from, to string) {
	var fromRunes, toRunes strings.Builder
	seen := make(map[rune]struct{})
	for _, label := range labels {
		for _, r := range label {
			if _, added := seen[r]; added {
				continue
			}
			least := leastFold(r)
			f := r
			for {
				seen[f] = struct{}{}
				fromRunes.WriteRune(f)
				toRunes.WriteRune(least)
				if f = unicode.SimpleFold(f); f == r {
					break
				}
			}
		}
	}
	return fromRunes.String(), toRunes.String()
}

func normalizeIssueLabels(values []string) ([]string, error) {
	return NormalizeLabels(values, callerLabelLimit)
}

type labelLimit func(key string) (units int, counted bool)

func callerLabelLimit(string) (int, bool) {
	return contracts.IssueLabelMax, true
}

func LabelFilterLimit(key string) (int, bool) {
	if strings.HasPrefix(key, repoLabelPrefix) {
		return maxRepoLabel16, true
	}
	return contracts.IssueLabelMax, true
}

func NormalizeLabels(values []string, limit labelLimit) ([]string, error) {
	counted := 0
	for _, value := range values {
		if _, counts := limit(strings.ToLower(strings.TrimSpace(value))); counts {
			counted++
		}
	}
	if counted > contracts.MaxIssueLabels {
		return nil, apiform.CountExceeded(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		label := strings.TrimSpace(value)
		units, _ := limit(strings.ToLower(label))
		if length := text.Units16(label); length == 0 || (units > 0 && length > units) {
			return nil, Errorf(apicode.LabelsInput, "each label must be 1 to %d characters", units)
		}
		key := LabelKey(label)
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, label)
	}
	return labels, nil
}

func ComponentsReasonOf(reader *texttrees.Reader, issue *displaymodel.IssueSummary) {
	if issue.Components.Mode == "none" {
		reader.TextOf(&issue.ComponentsReasonTree, issue.Components.Reason)
	}
}

type ActorDecodeCache map[string]*model.Actor

func (c ActorDecodeCache) decode(raw []byte) (*model.Actor, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if c != nil {
		if cached, ok := c[string(raw)]; ok {
			return cloneActor(cached), nil
		}
	}
	var decoded *model.Actor
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	if c != nil {
		c[string(raw)] = decoded
	}
	return cloneActor(decoded), nil
}

type ownedActor struct {
	actor  model.Actor
	origin model.ActorOrigin
	act    model.ActorAct
}

func cloneActor(src *model.Actor) *model.Actor {
	if src == nil {
		return nil
	}
	buf := &ownedActor{actor: *src}
	if src.Origin != nil {
		buf.origin = *src.Origin
		buf.actor.Origin = &buf.origin
	}
	if src.Owner != nil {
		owner := *src.Owner
		buf.actor.Owner = &owner
	}
	if src.Service != nil {
		service := *src.Service
		buf.actor.Service = &service
	}
	if src.Project != nil {
		project := *src.Project
		buf.actor.Project = &project
	}
	if src.Act != nil {
		buf.act = *src.Act
		if src.Act.Scopes != nil {
			buf.act.Scopes = slices.Clone(src.Act.Scopes)
		}
		buf.actor.Act = &buf.act
	}
	if src.Credential != nil {
		credential := *src.Credential
		credential.Scopes = slices.Clone(src.Credential.Scopes)
		credential.Projects = slices.Clone(src.Credential.Projects)
		if src.Credential.CI != nil {
			run := *src.Credential.CI
			credential.CI = &run
		}
		buf.actor.Credential = &credential
	}
	if src.Viewer != nil {
		viewer := *src.Viewer
		viewer.Sees = slices.Clone(src.Viewer.Sees)
		viewer.Lists = slices.Clone(src.Viewer.Lists)
		buf.actor.Viewer = &viewer
	}
	return &buf.actor
}

type IssueSummaryRow struct {
	Issue      displaymodel.IssueSummary `json:"-" dispatch:"private"`
	CreatedBy  []byte                    `json:"-" dispatch:"private"`
	MovedBy    []byte                    `json:"-" dispatch:"private"`
	Advances   AdvancesScan              `json:"-" dispatch:"private"`
	Claim      ClaimScan                 `json:"-" dispatch:"private"`
	Progress   progressScan              `json:"-" dispatch:"private"`
	Components ComponentsScan            `json:"-" dispatch:"private"`
	Repo       repoScan                  `json:"-" dispatch:"private"`
}

func (r *IssueSummaryRow) Targets(leading ...any) []any {
	targets := append(leading, &r.Issue.Key, &r.Issue.Title, &r.Issue.Status, &r.Issue.Priority, &r.Issue.Rank, &r.Issue.Labels, &r.Issue.Parent, &r.Issue.BlockedBy)
	targets = append(targets, r.Advances.Targets()...)
	targets = append(targets, &r.Issue.MovedAt, &r.MovedBy, &r.Issue.ResolvedPriority, &r.Issue.PriorityFrom)
	targets = append(targets, &r.Issue.Assignee, &r.Issue.Route, &r.Issue.UpdatedAt, &r.Issue.LastSeq, &r.Issue.RankRevision, &r.CreatedBy, &r.Issue.CreatedAt, &r.Issue.PrimaryArtifactID)
	targets = append(targets, r.Claim.Targets()...)
	targets = append(targets, &r.Issue.OpenAsks)
	targets = append(targets, r.Progress.targets()...)
	targets = append(targets, r.Components.Targets()...)
	targets = append(targets, r.Repo.targets()...)
	return append(targets, &r.Issue.DueDate, &r.Issue.ClosedAt, &r.Issue.CancelledCloseSeq)
}

// summaryEligibility answers whether any blocker holds the issue, and the unmet blockers its
// reader sees: a null in their place is what the reader does not see and what holds the issue
// (store.UnseenBlockersHold), and is named to nobody.
func SummaryEligibility(unmet []*string) model.IssueEligibility {
	seen := make([]string, 0, len(unmet))
	for _, key := range unmet {
		if key != nil {
			seen = append(seen, *key)
		}
	}
	eligibility := model.NewIssueEligibility(seen)
	eligible := len(unmet) == 0
	eligibility.Eligible = &eligible
	return eligibility
}

func (r *IssueSummaryRow) ResolveWith(actors ActorDecodeCache) (displaymodel.IssueSummary, error) {
	issue := r.Issue
	model.NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	var err error
	if issue.CreatedBy, err = actors.decode(r.CreatedBy); err != nil {
		return displaymodel.IssueSummary{}, fmt.Errorf("decode issue %s created_by actor: %w", issue.Key, err)
	}
	if issue.MovedBy, err = actors.decode(r.MovedBy); err != nil {
		return displaymodel.IssueSummary{}, fmt.Errorf("decode issue %s moved_by actor: %w", issue.Key, err)
	}
	if issue.Repo, issue.ResolvedRepo, err = r.Repo.resolve(issue.Key); err != nil {
		return displaymodel.IssueSummary{}, err
	}
	claim, err := r.Claim.resolveWith(issue.Key, actors)
	if err != nil {
		return displaymodel.IssueSummary{}, err
	}
	issue.Claim = claim
	issue.Advances = r.Advances.Resolve()
	issue.AdvancesRevision = r.Advances.Revision
	issue.Progress = r.Progress.resolve()
	issue.Components = r.Components.Resolve(issue.Key)
	return issue, nil
}

func SingleReadForm(values []string, key, value string) (bool, error) {
	switch {
	case len(values) == 0:
		return false, nil
	case len(values) == 1 && values[0] == value:
		return true, nil
	}
	return false, Errorf(apicode.InvalidQuery, "%s must be given once, as %s", key, value)
}

type IssueDetail struct {
	model.Issue
	Blocks []string `json:"blocks,omitzero"`
	// PlanNeeds is the issue's stored qualified plan needs into other issues and PlanNeededBy the
	// other issues' stored qualified plan needs into it, each as model.IssuePlanNeed names them and
	// in the order workflowstore.QualifiedNeedsOf and QualifiedNeedsInto answer them, less those
	// whose far-end issue the caller cannot see; nil, and left out, where the read read none.
	PlanNeeds    *[]model.IssuePlanNeed `json:"plan_needs,omitempty"`
	PlanNeededBy *[]model.IssuePlanNeed `json:"plan_needed_by,omitempty"`
	model.IssueRouteReach
	model.IssueClaimLiveness
	Progress             model.IssueProgress             `json:"progress"`
	PullRequest          *IssuePullRequest               `json:"pull_request,omitzero"`
	ApprovalGate         []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	CommentCount         int                             `json:"comment_count,omitempty"`
	ConversationNodes    *bool                           `json:"conversation_nodes,omitempty"`
	Artifacts            []ArtifactRead                  `json:"artifacts"`
	ArtifactCount        *int                            `json:"artifact_count,omitempty"`
	OpenAsks             []IssueOpenAsk                  `json:"open_asks"`
	Children             []model.IssueChild              `json:"children"`
	DesignGates          []IssueDesignGate               `json:"design_gates"`
	ReferencedByCount    *int                            `json:"referenced_by_count"`
	ComponentsReasonTree displaymodel.DisplayTree        `json:"components_reason_tree,omitempty"`
}

type IssuePullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state" enum:"open,merged,closed"`
	URL    string `json:"url"`
}

type IssueOpenAsk struct {
	displaymodel.ShapedAsk
	LastReply *model.AskLastReply `json:"last_reply"`
}

func (s *Server) LoadIssue(ctx context.Context, q store.Queryer, key string) (model.Issue, error) {
	issue, _, err := s.LoadIssueWithProgress(ctx, q, key)
	return issue, err
}

func (s *Server) loadIssues(ctx context.Context, q store.Queryer, keys []string) (map[string]model.Issue, error) {
	issues := make(map[string]model.Issue, len(keys))
	err := readIssueRows(ctx, q, issueRowsStatement, keys, func(issue model.Issue) { issues[issue.Key] = issue })
	return issues, err
}

func loadIssueEventPayloads(ctx context.Context, q store.Queryer, keys []string) (map[string]model.IssueEventPayload, error) {
	payloads := make(map[string]model.IssueEventPayload, len(keys))
	var ancestors []string
	err := readIssueRows(ctx, q, issueEventRowsStatement, keys, func(issue model.Issue) {
		payload := model.NewIssueEventPayload(issue, model.ReferenceChanges{})
		payload.Ancestors = ancestors
		if payload.Ancestors == nil {
			payload.Ancestors = []string{}
		}
		payloads[issue.Key] = payload
	}, &ancestors)
	return payloads, err
}

func readIssueRows(ctx context.Context, q store.Queryer, statement string, keys []string, each func(model.Issue), extra ...any) error {
	if len(keys) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, statement, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	var links []byte
	columns := append([]any{&links}, extra...)
	for rows.Next() {
		issue, _, err := ScanIssueRow(rows, columns...)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(links, &issue.ExternalLinks); err != nil {
			return fmt.Errorf("decode the external links of %s: %w", issue.Key, err)
		}
		each(issue)
	}
	return rows.Err()
}

type IssueRowForm struct {
	Progress, AtCut, Visible, Eligibility bool
}

var IssueRowAdvancesTermsAtCut = PrioritiesLiveAtCutTerm + `,
		` + issueAdvancesTermsAtCut

var IssueRowStatements = func() map[IssueRowForm]string {
	const forms = 1 << 4
	statements := make(map[IssueRowForm]string, forms)
	for bits := range forms {
		form := IssueRowForm{Progress: bits&1 != 0, AtCut: bits&2 != 0, Visible: bits&4 != 0, Eligibility: bits&8 != 0}
		advances, components, progress := IssueAdvancesTerms, IssueComponentsTerms, IssueProgressLateral
		if form.AtCut {
			advances, components, progress = IssueRowAdvancesTermsAtCut, IssueComponentsTermsAtCut, IssueProgressLateralAtCut
		}
		if !form.Progress {
			progress = ""
		}
		extra := ""
		if form.Eligibility {
			extra = `,
		       ` + store.RequestUnmetBlockersOf("i.key")
		}
		if form.Visible {
			statements[form] = issueRowCTEsStart + issueRowSelectWithInheritance(`select $1::text as key`, extra, `i.key = $1`, components, progress, form.AtCut)
			continue
		}
		statements[form] = issueRowCTEsStart + issueRowSelect(`select $1::text as key`, extra, `i.key = $1`, advances, components, progress, form.AtCut)
	}
	return statements
}()

func IssueRowFormAt(ctx context.Context, progress bool) IssueRowForm {
	_, atCut := asof.CutFrom(ctx)
	return IssueRowForm{Progress: progress, AtCut: atCut, Eligibility: ContextAPIVersion(ctx) == ApiV2}
}

func (form IssueRowForm) Scan(row pgx.Row) (model.Issue, model.IssueProgress, error) {
	if !form.Eligibility {
		return ScanIssueRow(row)
	}
	var unmet []*string
	issue, progress, err := ScanIssueRow(row, &unmet)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.IssueEligibility = SummaryEligibility(unmet)
	return issue, progress, nil
}

var issueRowsStatement = issueRowCTEsStart + issueRowSelect(`select unnest($1::text[]) as key`, `,
		       `+IssueRowLinksColumn, `i.key = any($1::text[])`, IssueAdvancesTerms, IssueComponentsTerms, IssueProgressLateral, false)

var issueEventRowsStatement = issueRowCTEsStart + issueRowSelect(`select unnest($1::text[]) as key`, `,
		       `+IssueRowLinksColumn+`,
		       `+refs.IssueAncestorsTerm("i.parent_key"), `i.key = any($1::text[])`, IssueAdvancesTerms, IssueComponentsTerms, IssueProgressLateral, false)

const IssueRowLinksColumn = `coalesce((select json_agg(json_build_object('url', l.url, 'kind', l.kind) order by l.url)
		                 from issue_external_links l where l.issue_key = i.key), '[]')`

func issueRowSelect(subjects, extra, where, advances, components, progress string, atCut bool) string {
	return issueRowSelectOver(subjects, extra, where, advances, components, progress, "", issueRowCTEsEnd, atCut)
}

func issueRowSelectWithInheritance(subjects, extra, where, components, progress string, atCut bool) string {
	chain := IssueInheritedValuesTerm("read_inherited", `select i.key from subjects s join issues i on i.key = s.key`) + `, `
	values := `, ` + refs.IssueRepoTerms + `, ` + IssuePriorityValuesTerm("read_inherited", "priority_resolved")
	return issueRowSelectOver(subjects, extra, where, IssueAdvancesValuesTerm("read_inherited", false), components, progress, chain, values, atCut)
}

func issueRowSelectOver(subjects, extra, where, advances, components, progress, chain, values string, atCut bool) string {
	progressColumns := issueProgressColumnsUnread
	if progress != "" {
		progressColumns = issueProgressColumns
	}
	return subjects + `),
		` + chain + advances + `,
		` + components + values + issueRowColumns(atCut) + progressColumns +
		issueRowColumnsAfterProgress + extra + issueRowFrom + progress + issueRowJoins + where + "\n\t"
}

const issueRowCTEsStart = `
		with recursive subjects as (`

var issueRowCTEsEnd = `,
		` + refs.IssueRepoTerms + `,
		` + refs.IssuePriorityTerms

const issueRowColumnsBeforeParent = `
		select i.key, i.project_key, i.number, i.title, i.status, i.priority, i.rank, i.labels, `

var issueRowColumnsAfterParent = `,
		       coalesce((select array_agg(l.target_key order by l.target_key) from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'), '{}'),
		       ` + IssueAdvancesColumns + `,
		       `

const issueRowColumnsAfterPriority = `,
		       i.assignee, i.route, i.created_by, i.created_at, i.updated_at, i.closed_at,
		       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and a.is_primary), ''),
		       `

var issueRowColumnsAfterDecisions = `), ''), -- kept for one release: compat-objects
		       i.last_seq, ` + store.IssueRankRevisionOf("i.key") + `, ` + IssueClaimColumns + `,
		       `

func issueRowColumns(atCut bool) string {
	return issueRowColumnsBeforeParent + "i.parent_key" + issueRowColumnsAfterParent + refs.IssuePriorityColumns + issueRowColumnsAfterPriority +
		issueRowRoleDocument(model.ArtifactRoleVerification, atCut) + `,
		       ` + issueRowRoleDocument(model.ArtifactRolePlan, atCut) + `,
		       coalesce((select a.id::text ` + refs.DecisionsDocumentOf("i.key", atCut) + issueRowColumnsAfterDecisions
}

func issueRowRoleDocument(role string, atCut bool) string {
	document := RoleDocumentFrom("a", "", "i.key", role) + RoleHolderFirst
	if atCut {
		document = ` from artifacts a where a.issue_key = i.key and ` + inboxsql.DocumentRolePredicate("a", role)
	}
	return `coalesce((select a.id::text` + document + `), '')`
}

var issueRowLiveColumns = issueRowColumns(false)

var issueRowColumnsAfterProgress = `,
		       ` + IssueComponentsColumns + `,
		       ` + refs.IssueRepoColumns + `, to_char(i.due_date, 'YYYY-MM-DD'), ` + CancelledCloseSequence

const issueRowFrom = `
		from issues i
		`

var issueRowJoins = `
		` + IssueAdvancesJoin + `
		` + IssueComponentsJoin + `
		` + refs.IssueRepoJoin + `
		` + refs.IssuePriorityJoin + `
		where `

const IssueExternalLinksStatement = `select url, kind from issue_external_links where issue_key = $1 order by url`

func ScanIssueRow(row pgx.Row, extra ...any) (model.Issue, model.IssueProgress, error) {
	var issue model.Issue
	var createdBy []byte
	var components ComponentsScan
	var claim ClaimScan
	var progress progressScan
	var repo repoScan
	var advances AdvancesScan
	targets := []any{
		&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Status, &issue.Priority, &issue.Rank, &issue.Labels,
		&issue.Parent, &issue.BlockedBy,
	}
	targets = append(targets, advances.Targets()...)
	targets = append(targets, &issue.ResolvedPriority, &issue.PriorityFrom)
	targets = append(targets,
		&issue.Assignee, &issue.Route, &createdBy, &issue.CreatedAt, &issue.UpdatedAt, &issue.ClosedAt,
		&issue.PrimaryArtifactID, &issue.VerificationArtifactID, &issue.PlanArtifactID, &issue.DecisionsArtifactID, &issue.LastSeq, &issue.RankRevision,
	)
	targets = append(targets, claim.Targets()...)
	targets = append(targets, progress.targets()...)
	targets = append(targets, components.Targets()...)
	targets = append(targets, repo.targets()...)
	targets = append(targets, &issue.DueDate, &issue.CancelledCloseSeq)
	if err := row.Scan(append(targets, extra...)...); err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	own, resolvedRepo, err := repo.resolve(issue.Key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.Repo, issue.ResolvedRepo = own, resolvedRepo
	model.NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	issue.Advances = advances.Resolve()
	issue.AdvancesRevision = advances.Revision
	issue.Components = components.Resolve(issue.Key)
	resolved, err := claim.Resolve(issue.Key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.Claim = resolved
	if err := json.Unmarshal(createdBy, &issue.CreatedBy); err != nil {
		return model.Issue{}, model.IssueProgress{}, fmt.Errorf("decode issue actor: %w", err)
	}
	return issue, progress.resolve(), nil
}

func ScanExternalLinks(rows pgx.Rows) ([]model.ExternalLink, error) {
	links := []model.ExternalLink{}
	for rows.Next() {
		var link model.ExternalLink
		if err := rows.Scan(&link.URL, &link.Kind); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return links, nil
}

func (s *Server) LoadIssueWithProgress(ctx context.Context, q store.Queryer, key string) (model.Issue, model.IssueProgress, error) {
	return LoadIssueForm(ctx, q, key, IssueRowFormAt(ctx, true))
}

func LoadIssueForm(ctx context.Context, q store.Queryer, key string, form IssueRowForm) (model.Issue, model.IssueProgress, error) {
	issue, progress, err := form.Scan(q.QueryRow(ctx, IssueRowStatements[form], key))
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	rows, err := q.Query(ctx, IssueExternalLinksStatement, key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	defer rows.Close()
	links, err := ScanExternalLinks(rows)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.ExternalLinks = links
	return issue, progress, nil
}

const IssueDesignGatesStatement = `
		select step, artifact_id, holds from design_gates where issue = $1
		  and step = any($2::text[]) -- kept for one release: design-gate-rows
		order by array_position($2::text[], step)
	`

func ScanIssueDesignGates(rows pgx.Rows) ([]IssueDesignGate, error) {
	gates := []IssueDesignGate{}
	for rows.Next() {
		var gate IssueDesignGate
		if err := rows.Scan(&gate.Step, &gate.ArtifactID, &gate.Holds); err != nil {
			return nil, err
		}
		gates = append(gates, gate)
	}
	return gates, rows.Err()
}
