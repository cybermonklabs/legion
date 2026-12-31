package issues

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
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
	issueFactSeenRankRevision
	issueFactCancelledClose
	issueFactOwner
	issueFactOwnerComponent
	issueFactProjectRepo
	issueFactCount
)

type issueFactRead struct {
	places, first, second, optional, id, number, holds, also string
	order, from                                              string
	repeats                                                  bool
}

var issueFactReads = [issueFactCount]issueFactRead{
	issueFactResolved: {
		places: `k.place`, first: `coalesce(k.priority_source, '')`, second: `coalesce(k.component_owner, '')`, optional: `k.repo`,
		number: `coalesce(k.priority, -1)::bigint`, holds: `k.repo_too_deep`,
		from: `listed k`, repeats: true,
	},
	issueFactSpec: {
		places: `k.place`, id: `a.id`,
		from: `listed k join artifacts a on a.is_primary and a.issue_key = k.key`,
	},
	issueFactBlocker: {
		places: `k.place`, first: `l.target_key`, order: ` order by k.place, l.target_key`,
		from: `listed k join issue_links l on l.kind = 'blocked_by' and l.issue_key = k.key`,
	},
	issueFactOpenAsk: {
		places: `k.place`,
		from:   `listed k join ` + askrows.Unchecked(askrows.IssueKey, askrows.RowOpen) + ` a on a.row_open and a.issue_key = k.key`,
	},
	issueFactChild: {
		places: `k.place`, holds: `c.status = 'done'`,
		from: `listed k join issues c on c.parent_key = k.key`,
	},
	issueFactAdvance: {
		places: `k.place`, first: `m.priority_id`, holds: `m.own`, also: `m.inherited`,
		from: `listed k join priority_members m on m.issue_key = k.key ` + core.PriorityMembersLive, repeats: true,
	},
	issueFactAdvanceRevision: {
		places: `k.place`, number: `t.seq`,
		from: `listed k join priority_tuples t on t.from_kind = '` + prioritystore.KindIssue + `' and t.kind = '` + prioritystore.RelationAdvances + `'
			and t.to_kind = '` + prioritystore.KindPriority + `' and t.from_id = k.key`,
	},
	issueFactRankRevision: {
		places: `k.place`, number: `r.revision`,
		from: `listed k join delivery_rank_issue_revisions r on r.issue_key = k.key and not (select dispatch_request_role())`,
	},
	issueFactSeenRankRevision: {
		places: `k.place`, number: `r.revision`,
		from: `listed k join dispatch_issue_rank_revisions((select $1::text[] where (select dispatch_request_role()))) r on r.issue_key = k.key`,
	},
	issueFactCancelledClose: {
		places: `k.place`, number: `c.seq`,
		from: `listed k join events c on c.issue_key = k.key and c.type = 'issue.closed' and c.payload #>> '{close,disposition}' = 'cancelled'
			where not exists (
				select from events later where later.issue_key = c.issue_key and later.type = 'issue.closed' and later.seq > c.seq
			)`,
	},
	issueFactOwner: {
		first: `ic.issue_key`, second: `ic.mode`, optional: `ic.reason`,
		from: `issue_components ic where ic.issue_key in (select component_owner from listed)`,
	},
	issueFactOwnerComponent: {
		first: `m.issue_key`, second: `m.component_id`, holds: `x.id is not null`, order: ` order by m.issue_key collate "C", m.component_id`,
		from: `issue_component_members m ` + core.IssueComponentsModelJoin + `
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
			{"uuid", read.id}, {"bigint", read.number}, {"boolean", read.holds}, {"boolean", read.also},
		} {
			if column.value == "" {
				query += `, null::` + column.kind + `[]`
				continue
			}
			query += `, array_agg(` + column.value + read.order + `)`
		}
		query += `
	from ` + read.from
		if read.places != "" {
			query += `
	group by k.place / ` + strconv.Itoa(core.IssueRunPart)
		}
	}
	return query
}()

type issueOwnerComponents struct {
	mode         string
	reason       *string
	ids, unknown []string
}

type issueRun struct {
	keys       []string
	parts      [][issueFactCount]core.IssueFactRows
	components map[string]*issueOwnerComponents
	repos      map[string]*string
}

func newIssueRun(keys []string) issueRun {
	return issueRun{keys: keys, parts: make([][issueFactCount]core.IssueFactRows, len(keys)/core.IssueRunPart+1), components: map[string]*issueOwnerComponents{}, repos: map[string]*string{}}
}

func (run *issueRun) queue(batch *pgx.Batch) {
	batch.Queue(issueFactsQuery, run.keys).Query(run.scan)
}

func (run *issueRun) scan(rows pgx.Rows) error {
	resolved := 0
	var members core.IssueFactRows
	for rows.Next() {
		var fact issueFact
		var read core.IssueFactRows
		if err := rows.Scan(&fact, &read.Places, &read.First, &read.Second, &read.Optional, &read.Ids, &read.Number, &read.Holds, &read.Also); err != nil {
			return err
		}
		switch fact {
		case issueFactOwner:
			for row, owner := range read.First {
				run.components[owner] = &issueOwnerComponents{mode: read.Second[row], reason: read.Optional[row]}
			}
			continue
		case issueFactOwnerComponent:
			members = read
			continue
		case issueFactProjectRepo:
			for row, project := range read.First {
				run.repos[project] = &read.Second[row]
			}
			continue
		case issueFactResolved:
			resolved += len(read.Places)
		}
		part := int(read.Places[0]) / core.IssueRunPart
		read.Index(min(core.IssueRunPart, len(run.keys)+1))
		if issueFactReads[fact].repeats {
			read.Share()
		}
		run.parts[part][fact] = read
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if resolved != len(run.keys) {
		return fmt.Errorf("an issue listing read the resolved values of %d issues for %d keys", resolved, len(run.keys))
	}
	for row, owner := range members.First {
		components := run.components[owner]
		if components == nil {
			continue
		}
		if members.Holds[row] {
			components.ids = append(components.ids, members.Second[row])
		} else {
			components.unknown = append(components.unknown, members.Second[row])
		}
	}
	return nil
}

func (run *issueRun) drop(read int) {
	clear(run.parts[:(read+1)/core.IssueRunPart])
}

func (run *issueRun) fill(place int, project string, row *core.IssueSummaryRow) {
	facts := &run.parts[place/core.IssueRunPart]
	resolved := &facts[issueFactResolved]
	at := resolved.At(place)[0]
	if priority := int(resolved.Number[at]); priority >= 0 {
		row.Issue.ResolvedPriority = &priority
	}
	if source := &resolved.First[at]; *source != "" {
		row.Issue.PriorityFrom = source
	}
	row.Repo.TooDeep = resolved.Holds[at]
	row.Repo.Resolved = cmp.Or(resolved.Optional[at], run.repos[project])
	if owner := &resolved.Second[at]; *owner != "" {
		if components := run.components[*owner]; components != nil {
			row.Components = core.ComponentsScan{OwnerKey: owner, Mode: &components.mode, Reason: components.reason, Ids: components.ids, Unknown: components.unknown}
		}
	}
	specs := &facts[issueFactSpec]
	for _, at := range specs.At(place) {
		row.Issue.PrimaryArtifactID = specs.Ids[at].String()
	}
	blockers := &facts[issueFactBlocker]
	for _, at := range blockers.At(place) {
		row.Issue.BlockedBy = append(row.Issue.BlockedBy, blockers.First[at])
	}
	if row.Issue.ClosedAt == nil {
		row.Issue.OpenAsks = len(facts[issueFactOpenAsk].At(place))
	}
	children := &facts[issueFactChild]
	for _, at := range children.At(place) {
		row.Progress.ChildrenTotal++
		if children.Holds[at] {
			row.Progress.ChildrenDone++
		}
	}
	advances := &facts[issueFactAdvance]
	for _, at := range advances.At(place) {
		if advances.Holds[at] {
			row.Advances.Ids = append(row.Advances.Ids, advances.First[at])
		}
		if advances.Also[at] {
			row.Advances.Inherited = append(row.Advances.Inherited, advances.First[at])
		}
	}
	revisions := &facts[issueFactAdvanceRevision]
	for _, at := range revisions.At(place) {
		row.Advances.Revision = max(row.Advances.Revision, revisions.Number[at])
	}
	var rankRevision int64
	for _, fact := range []issueFact{issueFactRankRevision, issueFactSeenRankRevision} {
		ranks := &facts[fact]
		for _, at := range ranks.At(place) {
			rankRevision = ranks.Number[at]
		}
	}
	row.Issue.RankRevision = &rankRevision
	if row.Issue.Status == "done" {
		closes := &facts[issueFactCancelledClose]
		for _, at := range closes.At(place) {
			row.Issue.CancelledCloseSeq = closes.Number[at]
		}
	}
}

var issueRowsQuery = `select i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       ` + core.IssueMovedColumns + `,
	       i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at, ` + core.IssueClaimColumns + `,
	       i.tasks_done, i.tasks_total, i.repo, to_char(i.due_date, 'YYYY-MM-DD'), i.closed_at
	from (select $1::text[] as keys offset 0) block
	cross join lateral (
		select ` + issueListRowColumns + `
		from issues i
		where i.key = any(block.keys)
		offset 0
	) i
	` + core.IssueMovedJoinWhere("$2")

type IssueBlock struct {
	row     core.IssueSummaryRow
	project string
	targets []any
	actors  core.ActorDecodeCache
	places  map[string]int
	moved   bool
}

func newIssueBlock(moved bool) *IssueBlock {
	block := &IssueBlock{actors: make(core.ActorDecodeCache), places: map[string]int{}, moved: moved}
	row := &block.row
	block.targets = []any{
		&row.Issue.Key, &block.project, &row.Issue.Title, &row.Issue.Status, &row.Issue.Priority, &row.Issue.Rank, &row.Issue.Labels, &row.Issue.Parent,
		&row.Issue.MovedAt, &row.MovedBy,
		&row.Issue.Assignee, &row.Issue.Route, &row.Issue.UpdatedAt, &row.Issue.LastSeq, &row.CreatedBy, &row.Issue.CreatedAt, &row.Claim.Actor, &row.Claim.At,
		&row.Progress.TasksDone, &row.Progress.TasksTotal, &row.Repo.Own, &row.Issue.DueDate, &row.Issue.ClosedAt,
	}
	return block
}

func (block *IssueBlock) queue(batch *pgx.Batch, run *issueRun, from, to int, issues *[]displaymodel.IssueSummary) {
	batch.Queue(issueRowsQuery, run.keys[from:to], block.moved).Query(func(rows pgx.Rows) error {
		return block.scan(rows, run, from, to, issues)
	})
}

func (block *IssueBlock) scan(rows pgx.Rows, run *issueRun, from, to int, into *[]displaymodel.IssueSummary) error {
	clear(block.actors)
	clear(block.places)
	keys := run.keys[from:to]
	for place, key := range keys {
		block.places[key] = place
	}
	issues := slices.Grow((*into)[:0], len(keys))[:len(keys)]
	*into = issues
	read := 0
	for ; rows.Next(); read++ {
		block.row = core.IssueSummaryRow{}
		if err := rows.Scan(block.targets...); err != nil {
			return err
		}
		place := block.places[block.row.Issue.Key]
		run.fill(from+place+1, block.project, &block.row)
		issue, err := block.row.ResolveWith(block.actors)
		if err != nil {
			return err
		}
		issues[place] = issue
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if read != len(keys) {
		return fmt.Errorf("a block of an issue listing read %d issues for %d keys", read, len(keys))
	}
	run.drop(to)
	return nil
}

func readIssueKeys(ctx context.Context, tx pgx.Tx, query string, arguments ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func queueIssueKeys(batch *pgx.Batch, keys *[]string, query string, arguments ...any) {
	batch.Queue(query, arguments...).Query(func(rows pgx.Rows) (err error) {
		*keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
}

func queueIssuesByKey(batch *pgx.Batch, keys []string, moved bool, issues *[]displaymodel.IssueSummary) {
	run := newIssueRun(keys)
	run.queue(batch)
	newIssueBlock(moved).queue(batch, &run, 0, len(keys), issues)
}
