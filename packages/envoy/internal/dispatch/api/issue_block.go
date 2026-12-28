package api

import (
	"cmp"
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

type issueFact int

const (
	issueFactResolved issueFact = iota
	issueFactSpec
	issueFactBlocker
	issueFactOpenAsk
	issueFactChild
	issueFactAdvance
	issueFactAdvanceRevision
	issueFactRankRevision
	issueFactOwner
	issueFactOwnerComponent
	issueFactProjectRepo
	issueFactCount
)

type issueFactRead struct {
	places, first, second, optional, number, holds, also string
	from                                                 string
}

var issueFactReads = [issueFactCount]issueFactRead{
	issueFactResolved: {
		places: `k.place`, first: `coalesce(k.priority_source, '')`, second: `coalesce(k.component_owner, '')`, optional: `k.repo`,
		number: `coalesce(k.priority, -1)::bigint`, holds: `k.repo_too_deep`,
		from: `listed k`,
	},
	issueFactSpec: {
		places: `k.place`, first: `a.id::text`,
		from: `listed k join artifacts a on a.is_primary and a.issue_key = k.key`,
	},
	issueFactBlocker: {
		places: `k.place order by k.place, l.target_key`, first: `l.target_key order by k.place, l.target_key`,
		from: `listed k join issue_links l on l.kind = 'blocked_by' and l.issue_key = k.key`,
	},
	issueFactOpenAsk: {
		places: `k.place`,
		from:   `listed k join asks a on a.state = 'open' and a.issue_key = k.key`,
	},
	issueFactChild: {
		places: `k.place`, holds: `c.status = 'done'`,
		from: `listed k join issues c on c.parent_key = k.key`,
	},
	issueFactAdvance: {
		places: `k.place`, first: `m.priority_id`, holds: `m.own`, also: `m.inherited`,
		from: `listed k join priority_members m on m.issue_key = k.key ` + priorityMembersLive,
	},
	issueFactAdvanceRevision: {
		places: `k.place`, number: `t.seq`,
		from: `listed k join priority_tuples t on t.from_kind = '` + prioritystore.KindIssue + `' and t.kind = '` + prioritystore.RelationAdvances + `'
			and t.to_kind = '` + prioritystore.KindPriority + `' and t.from_id = k.key`,
	},
	issueFactRankRevision: {
		places: `k.place`, number: `r.revision`,
		from: `listed k join delivery_rank_issue_revisions r on r.issue_key = k.key`,
	},
	issueFactOwner: {
		first: `ic.issue_key`, second: `ic.mode`, optional: `ic.reason`,
		from: `issue_components ic where ic.issue_key in (select component_owner from listed)`,
	},
	issueFactOwnerComponent: {
		first: `m.issue_key order by m.issue_key collate "C", m.component_id`, second: `m.component_id order by m.issue_key collate "C", m.component_id`,
		holds: `x.id is not null order by m.issue_key collate "C", m.component_id`,
		from: `issue_component_members m ` + issueComponentsModelJoin + `
			where m.issue_key in (select component_owner from listed)`,
	},
	issueFactProjectRepo: {
		first: `p.key`, second: `p.default_repo`,
		from: `projects p where p.default_repo is not null`,
	},
}

var issueFactsQuery = func() string {
	query := `with listed as materialized (
		select r.issue_key as key, k.place::integer as place, r.priority, r.priority_source, r.repo, r.repo_too_deep, r.component_owner
		from unnest($1::text[]) with ordinality as k(key, place)
		join issue_resolved r on r.issue_key = k.key
	)`
	for fact, read := range issueFactReads {
		if fact > 0 {
			query += `
	union all`
		}
		query += `
	select ` + strconv.Itoa(fact)
		for _, column := range []struct{ kind, value string }{
			{"integer", read.places}, {"text", read.first}, {"text", read.second}, {"text", read.optional},
			{"bigint", read.number}, {"boolean", read.holds}, {"boolean", read.also},
		} {
			if column.value == "" {
				query += `, null::` + column.kind + `[]`
				continue
			}
			query += `, array_agg(` + column.value + `)`
		}
		query += `
	from ` + read.from
	}
	return query
}()

type issueFactRows struct {
	places        []int32
	first, second []string
	optional      []*string
	number        []int64
	holds, also   []bool

	starts, rows []int32
}

func (facts *issueFactRows) sort(count int) error {
	facts.starts = make([]int32, count+2)
	for _, place := range facts.places {
		if place < 1 || int(place) > count {
			return fmt.Errorf("a value of an issue listing stands at place %d of %d", place, count)
		}
		facts.starts[place]++
	}
	for place := range count + 1 {
		facts.starts[place+1] += facts.starts[place]
	}
	facts.rows = make([]int32, len(facts.places))
	for row := len(facts.places) - 1; row >= 0; row-- {
		place := facts.places[row]
		facts.starts[place]--
		facts.rows[facts.starts[place]] = int32(row)
	}
	facts.places = nil
	return nil
}

func (facts *issueFactRows) at(place int) []int32 {
	return facts.rows[facts.starts[place]:facts.starts[place+1]]
}

type issueOwnerComponents struct {
	mode         string
	reason       *string
	ids, unknown []string
}

type issueRun struct {
	keys       []string
	facts      [issueFactCount]issueFactRows
	components map[string]*issueOwnerComponents
	repos      map[string]*string
}

func readIssueRun(ctx context.Context, tx pgx.Tx, keys []string) (issueRun, error) {
	run := issueRun{keys: keys}
	rows, err := tx.Query(ctx, issueFactsQuery, keys)
	if err != nil {
		return issueRun{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var fact issueFact
		var read issueFactRows
		if err := rows.Scan(&fact, &read.places, &read.first, &read.second, &read.optional, &read.number, &read.holds, &read.also); err != nil {
			return issueRun{}, err
		}
		if issueFactReads[fact].places != "" {
			if err := read.sort(len(keys)); err != nil {
				return issueRun{}, err
			}
		}
		run.facts[fact] = read
	}
	if err := rows.Err(); err != nil {
		return issueRun{}, err
	}
	if resolved := len(run.facts[issueFactResolved].rows); resolved != len(keys) {
		return issueRun{}, fmt.Errorf("an issue listing read the resolved values of %d issues for %d keys", resolved, len(keys))
	}
	owners := run.facts[issueFactOwner]
	run.components = make(map[string]*issueOwnerComponents, len(owners.first))
	for row, owner := range owners.first {
		run.components[owner] = &issueOwnerComponents{mode: owners.second[row], reason: owners.optional[row]}
	}
	members := run.facts[issueFactOwnerComponent]
	for row, owner := range members.first {
		components := run.components[owner]
		if components == nil {
			continue
		}
		if members.holds[row] {
			components.ids = append(components.ids, members.second[row])
		} else {
			components.unknown = append(components.unknown, members.second[row])
		}
	}
	projects := run.facts[issueFactProjectRepo]
	run.repos = make(map[string]*string, len(projects.first))
	for row, project := range projects.first {
		run.repos[project] = &projects.second[row]
	}
	return run, nil
}

func (run *issueRun) fill(place int, project string, row *issueSummaryRow) {
	resolved := &run.facts[issueFactResolved]
	at := resolved.at(place)[0]
	if priority := int(resolved.number[at]); priority >= 0 {
		row.issue.ResolvedPriority = &priority
	}
	if source := &resolved.first[at]; *source != "" {
		row.issue.PriorityFrom = source
	}
	row.repo.tooDeep = resolved.holds[at]
	row.repo.resolved = cmp.Or(resolved.optional[at], run.repos[project])
	if owner := &resolved.second[at]; *owner != "" {
		if components := run.components[*owner]; components != nil {
			row.components = componentsScan{ownerKey: owner, mode: &components.mode, reason: components.reason, ids: components.ids, unknown: components.unknown}
		}
	}
	specs := &run.facts[issueFactSpec]
	for _, at := range specs.at(place) {
		row.issue.PrimaryArtifactID = specs.first[at]
	}
	blockers := &run.facts[issueFactBlocker]
	for _, at := range blockers.at(place) {
		row.issue.BlockedBy = append(row.issue.BlockedBy, blockers.first[at])
	}
	if row.issue.ClosedAt == nil {
		row.issue.OpenAsks = len(run.facts[issueFactOpenAsk].at(place))
	}
	children := &run.facts[issueFactChild]
	for _, at := range children.at(place) {
		row.progress.childrenTotal++
		if children.holds[at] {
			row.progress.childrenDone++
		}
	}
	advances := &run.facts[issueFactAdvance]
	for _, at := range advances.at(place) {
		if advances.holds[at] {
			row.advances.ids = append(row.advances.ids, advances.first[at])
		}
		if advances.also[at] {
			row.advances.inherited = append(row.advances.inherited, advances.first[at])
		}
	}
	revisions := &run.facts[issueFactAdvanceRevision]
	for _, at := range revisions.at(place) {
		row.advances.revision = max(row.advances.revision, revisions.number[at])
	}
	var rankRevision int64
	ranks := &run.facts[issueFactRankRevision]
	for _, at := range ranks.at(place) {
		rankRevision = ranks.number[at]
	}
	row.issue.RankRevision = &rankRevision
}

var issueRowsQuery = `select i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       ` + issueMovedColumns + `,
	       i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at, ` + issueClaimColumns + `,
	       i.tasks_done, i.tasks_total, i.repo, to_char(i.due_date, 'YYYY-MM-DD'), i.closed_at
	from unnest($1::text[]) with ordinality as k(key, place)
	cross join lateral (
		select ` + issueListRowColumns + `
		from issues i
		where i.key = k.key
		offset 0
	) i
	` + issueMovedJoinWhere("$2") + `
	order by k.place`

type issueBlock struct {
	row     issueSummaryRow
	project string
	targets []any
	actors  actorDecodeCache
	moved   bool
}

func newIssueBlock(moved bool) *issueBlock {
	block := &issueBlock{actors: make(actorDecodeCache), moved: moved}
	row := &block.row
	block.targets = []any{
		&row.issue.Key, &block.project, &row.issue.Title, &row.issue.Status, &row.issue.Priority, &row.issue.Rank, &row.issue.Labels, &row.issue.Parent,
		&row.issue.MovedAt, &row.movedBy,
		&row.issue.Assignee, &row.issue.Route, &row.issue.UpdatedAt, &row.issue.LastSeq, &row.createdBy, &row.issue.CreatedAt, &row.claim.actor, &row.claim.at,
		&row.progress.tasksDone, &row.progress.tasksTotal, &row.repo.own, &row.issue.DueDate, &row.issue.ClosedAt,
	}
	return block
}

func (block *issueBlock) read(ctx context.Context, tx pgx.Tx, run *issueRun, from, to int, into []displaymodel.IssueSummary) ([]displaymodel.IssueSummary, error) {
	clear(block.actors)
	keys := run.keys[from:to]
	rows, err := tx.Query(ctx, issueRowsQuery, keys, block.moved)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := into[:0]
	for rows.Next() {
		block.row = issueSummaryRow{}
		if err := rows.Scan(block.targets...); err != nil {
			return nil, err
		}
		if read := len(issues); read == len(keys) || block.row.issue.Key != keys[read] {
			return nil, fmt.Errorf("a block of an issue listing read %s at place %d of %d", block.row.issue.Key, read+1, len(keys))
		}
		run.fill(from+len(issues)+1, block.project, &block.row)
		issue, err := block.row.resolveWith(block.actors)
		if err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(issues) != len(keys) {
		return nil, fmt.Errorf("a block of an issue listing read %d issues for %d keys", len(issues), len(keys))
	}
	return issues, nil
}

func readIssueKeys(ctx context.Context, tx pgx.Tx, query string, arguments ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func readIssuesByKey(ctx context.Context, tx pgx.Tx, keys []string, moved bool) ([]displaymodel.IssueSummary, error) {
	if len(keys) == 0 {
		return []displaymodel.IssueSummary{}, nil
	}
	run, err := readIssueRun(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	return newIssueBlock(moved).read(ctx, tx, &run, 0, len(keys), make([]displaymodel.IssueSummary, 0, len(keys)))
}
