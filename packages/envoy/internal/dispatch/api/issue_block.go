package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const issueRunPart = 4000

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
		holds: `t.key is not null and ` + seenBlockerHolds("k.key"),
		also:  `case when t.key is null then k.key in (` + issuesUnseenBlockersHold + `) else false end`,
		from: `listed k join page_links l on l.issue_key = k.key
			left join page_targets t on t.key = l.target_key`,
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
		from: `listed k join priority_members m on m.issue_key = k.key ` + priorityMembersLive, repeats: true,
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
		first: `m.issue_key`, second: `m.component_id`, holds: `x.id is not null`, order: ` order by m.issue_key collate "C", m.component_id`,
		from: `issue_component_members m ` + issueComponentsModelJoin + `
			where m.issue_key in (select component_owner from listed)`,
	},
	issueFactProjectRepo: {
		first: `p.key`, second: `p.default_repo`,
		from: `projects p where p.default_repo is not null`,
	},
}

func seenBlockerHolds(dependent string) string {
	return `cardinality(issue_unmet_blockers(jsonb_build_object(l.target_key, ` + store.IssueBlockerFact("t", "t", dependent) + `))) > 0`
}

// issuesUnseenBlockersHold selects the issues of a block that a blocker their reader does not see holds and none that
// the reader sees does, and asks once for an issue. PostgreSQL runs it at the first missing blocker, so it costs a
// reader of every blocker nothing. offset 0 keeps the planner from asking for an issue before it knows that a blocker
// of it is missing.
var issuesUnseenBlockersHold = `select unseen.issue_key
			from (
				select distinct l.issue_key from page_links l left join page_targets t on t.key = l.target_key where t.key is null offset 0
			) unseen
			where case when unseen.issue_key in (
				select l.issue_key from page_links l join page_targets t on t.key = l.target_key where ` + seenBlockerHolds("l.issue_key") + `
			) then false else public.dispatch_issue_has_unmet_blocker(unseen.issue_key, ` + asof.CutArgument + `) is not false end`

var issueFactsQuery = func() string {
	query := `with listed as materialized (
		select r.issue_key as key, k.place::integer as place, r.priority, r.priority_source, r.repo, r.repo_too_deep, r.component_owner
		from unnest($1::text[]) with ordinality as k(key, place)
		join issue_resolved r on r.issue_key = k.key
	), ` + pageBlockerTerms(`l.issue_key = any($1::text[])`)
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
	group by k.place / ` + strconv.Itoa(issueRunPart)
		}
	}
	return query
}()

type issueFactRows struct {
	places        []int32
	first, second []string
	optional      []*string
	ids           []pgtype.UUID
	number        []int64
	holds, also   []bool

	starts, rows []int32
}

func (facts *issueFactRows) index(places int) {
	facts.starts = make([]int32, places+1)
	for _, place := range facts.places {
		facts.starts[place%issueRunPart]++
	}
	for place := range places {
		facts.starts[place+1] += facts.starts[place]
	}
	facts.rows = make([]int32, len(facts.places))
	for row := len(facts.places) - 1; row >= 0; row-- {
		place := facts.places[row] % issueRunPart
		facts.starts[place]--
		facts.rows[facts.starts[place]] = int32(row)
	}
	facts.places = nil
}

func (facts *issueFactRows) at(place int) []int32 {
	if facts.starts == nil {
		return nil
	}
	place %= issueRunPart
	return facts.rows[facts.starts[place]:facts.starts[place+1]]
}

func (facts *issueFactRows) share() {
	held := map[string]*string{}
	one := func(text string) *string {
		if held[text] == nil {
			kept := text
			held[text] = &kept
		}
		return held[text]
	}
	for _, texts := range [][]string{facts.first, facts.second} {
		for row, text := range texts {
			texts[row] = *one(text)
		}
	}
	for row, text := range facts.optional {
		if text != nil {
			facts.optional[row] = one(*text)
		}
	}
}

type issueOwnerComponents struct {
	mode         string
	reason       *string
	ids, unknown []string
}

type issueRun struct {
	keys       []string
	parts      [][issueFactCount]issueFactRows
	components map[string]*issueOwnerComponents
	repos      map[string]*string
}

func newIssueRun(keys []string) issueRun {
	return issueRun{keys: keys, parts: make([][issueFactCount]issueFactRows, len(keys)/issueRunPart+1), components: map[string]*issueOwnerComponents{}, repos: map[string]*string{}}
}

func (run *issueRun) queue(batch *pgx.Batch) {
	batch.Queue(issueFactsQuery, run.keys).Query(run.scan)
}

func (run *issueRun) scan(rows pgx.Rows) error {
	resolved := 0
	var members issueFactRows
	for rows.Next() {
		var fact issueFact
		var read issueFactRows
		if err := rows.Scan(&fact, &read.places, &read.first, &read.second, &read.optional, &read.ids, &read.number, &read.holds, &read.also); err != nil {
			return err
		}
		switch fact {
		case issueFactOwner:
			for row, owner := range read.first {
				run.components[owner] = &issueOwnerComponents{mode: read.second[row], reason: read.optional[row]}
			}
			continue
		case issueFactOwnerComponent:
			members = read
			continue
		case issueFactProjectRepo:
			for row, project := range read.first {
				run.repos[project] = &read.second[row]
			}
			continue
		case issueFactResolved:
			resolved += len(read.places)
		}
		part := int(read.places[0]) / issueRunPart
		read.index(min(issueRunPart, len(run.keys)+1))
		if issueFactReads[fact].repeats {
			read.share()
		}
		run.parts[part][fact] = read
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if resolved != len(run.keys) {
		return fmt.Errorf("an issue listing read the resolved values of %d issues for %d keys", resolved, len(run.keys))
	}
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
	return nil
}

func (run *issueRun) drop(read int) {
	clear(run.parts[:(read+1)/issueRunPart])
}

func (run *issueRun) fill(place int, project string, row *issueSummaryRow) {
	facts := &run.parts[place/issueRunPart]
	resolved := &facts[issueFactResolved]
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
	specs := &facts[issueFactSpec]
	for _, at := range specs.at(place) {
		row.issue.PrimaryArtifactID = specs.ids[at].String()
	}
	blockers := &facts[issueFactBlocker]
	for _, at := range blockers.at(place) {
		row.issue.BlockedBy = append(row.issue.BlockedBy, blockers.first[at])
		if blockers.holds[at] {
			row.unmet = append(row.unmet, &blockers.first[at])
		} else if blockers.also[at] && len(row.unmet) == 0 {
			row.unmet = append(row.unmet, nil)
		}
	}
	if row.issue.ClosedAt == nil {
		row.issue.OpenAsks = len(facts[issueFactOpenAsk].at(place))
	}
	children := &facts[issueFactChild]
	for _, at := range children.at(place) {
		row.progress.childrenTotal++
		if children.holds[at] {
			row.progress.childrenDone++
		}
	}
	advances := &facts[issueFactAdvance]
	for _, at := range advances.at(place) {
		if advances.holds[at] {
			row.advances.ids = append(row.advances.ids, advances.first[at])
		}
		if advances.also[at] {
			row.advances.inherited = append(row.advances.inherited, advances.first[at])
		}
	}
	revisions := &facts[issueFactAdvanceRevision]
	for _, at := range revisions.at(place) {
		row.advances.revision = max(row.advances.revision, revisions.number[at])
	}
	var rankRevision int64
	ranks := &facts[issueFactRankRevision]
	for _, at := range ranks.at(place) {
		rankRevision = ranks.number[at]
	}
	row.issue.RankRevision = &rankRevision
}

var issueRowsQuery = `select i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       ` + issueMovedColumns + `,
	       i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at, ` + issueClaimColumns + `,
	       i.tasks_done, i.tasks_total, i.repo, to_char(i.due_date, 'YYYY-MM-DD'), i.closed_at, ` + cancelledCloseSequence + `
	from (select $1::text[] as keys offset 0) block
	cross join lateral (
		select ` + issueListRowColumns + `
		from issues i
		where i.key = any(block.keys)
		offset 0
	) i
	` + issueMovedJoinWhere("$2")

type issueBlock struct {
	row     issueSummaryRow
	project string
	targets []any
	actors  actorDecodeCache
	places  map[string]int
	moved   bool
}

func newIssueBlock(moved bool) *issueBlock {
	block := &issueBlock{actors: make(actorDecodeCache), places: map[string]int{}, moved: moved}
	row := &block.row
	block.targets = []any{
		&row.issue.Key, &block.project, &row.issue.Title, &row.issue.Status, &row.issue.Priority, &row.issue.Rank, &row.issue.Labels, &row.issue.Parent,
		&row.issue.MovedAt, &row.movedBy,
		&row.issue.Assignee, &row.issue.Route, &row.issue.UpdatedAt, &row.issue.LastSeq, &row.createdBy, &row.issue.CreatedAt, &row.claim.actor, &row.claim.at,
		&row.progress.tasksDone, &row.progress.tasksTotal, &row.repo.own, &row.issue.DueDate, &row.issue.ClosedAt, &row.issue.CancelledCloseSeq,
	}
	return block
}

func (block *issueBlock) queue(batch *pgx.Batch, run *issueRun, from, to int, issues *[]displaymodel.IssueSummary) {
	batch.Queue(issueRowsQuery, run.keys[from:to], block.moved).Query(func(rows pgx.Rows) error {
		return block.scan(rows, run, from, to, issues)
	})
}

func (block *issueBlock) scan(rows pgx.Rows, run *issueRun, from, to int, into *[]displaymodel.IssueSummary) error {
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
		block.row = issueSummaryRow{}
		if err := rows.Scan(block.targets...); err != nil {
			return err
		}
		place := block.places[block.row.issue.Key]
		run.fill(from+place+1, block.project, &block.row)
		issue, err := block.row.resolveWith(block.actors)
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
