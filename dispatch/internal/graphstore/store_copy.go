package graphstore

import (
	"cmp"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/sqlstate"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const storeCopyName = "graph_stores"

type oldStore struct {
	nodes, tuples string
	kinds         []string
	distance      int64
}

const distanceRange = 500_000_000_000

var oldStores = [...]oldStore{
	{nodes: "priority_nodes", tuples: "priority_tuples", kinds: []string{KindPriority}, distance: 1_000_000_000_000},
	{nodes: "workflow_nodes", tuples: "workflow_tuples", distance: 1_500_000_000_000,
		kinds: []string{KindAttestation, KindAttestationRun, KindMilestone, KindPlan, KindPullRequestAttestation, KindStep}},
}

var (
	priorityStore = oldStores[0]
	workflowStore = oldStores[1]
)

var (
	copiedNodeColumns  = []string{"kind", "id", "supertag", "visibility", "state", "attributes", "made_at", "made_by", "source_event"}
	copiedTupleColumns = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "asserted"}
)

func issueProjectSQL(node string) string {
	return `(select i.project_key from public.issues i where i.key = ` + node + `.attributes->>'issue')`
}

const (
	copyPriorities = "priorities"
	copyAdvances   = "advances"
	copyWorkflows  = "workflows"
	copyLeftNodes  = "left nodes"
	copyLeftTuples = "left facts"
	compareNodes   = "compare nodes"
	compareTuples  = "compare facts"
	analyzeNodes   = "analyze nodes"
	analyzeTuples  = "analyze facts"
	awaitOlder     = "await older"
)

var copyPhases = [...]string{
	copyPriorities, copyAdvances, copyWorkflows, copyLeftNodes, copyLeftTuples,
	compareNodes, compareTuples, analyzeNodes, analyzeTuples, awaitOlder,
}

type copyPlace struct {
	Round    int    `json:"round"`
	Phase    string `json:"phase"`
	Store    int    `json:"store"`
	Kind     int    `json:"kind"`
	After    string `json:"after"`
	AfterSeq int64  `json:"after_seq"`
}

func (p copyPlace) next() copyPlace {
	return copyPlace{Round: p.Round, Phase: copyPhases[slices.Index(copyPhases[:], p.Phase)+1]}
}

// StoreCopyWaits are the times that CopyStores waits: before its first step, after a step that
// another process or a lock kept it from or that kept its own locks for too long, after a failed step,
// after a comparison that found a difference, and between two looks at the transactions that it waits
// for.
type StoreCopyWaits struct {
	First, Busy, Failed, Difference, Older time.Duration
}

type storeCopySizes struct {
	nodes, tuples, window int
}

var defaultStoreCopySizes = storeCopySizes{nodes: 500, tuples: 2000, window: 20_000}

const (
	storeCopyHold        = 2 * time.Second
	storeCopyLockWait    = time.Second
	storeCopyAnalyzeWait = 10 * time.Second
	storeCopyAnalyzeTime = 15 * time.Minute
	storeCopyOlderLogged = time.Minute
	storeCopyOpenItems   = 100
)

const copyDifferences = "differences"

type storeCopy struct {
	pool     *store.Pool
	waits    StoreCopyWaits
	sizes    storeCopySizes
	stepHold time.Duration
	logger   *slog.Logger
}

// CopyStores copies the priorities, steps, plans, milestones and attestations from before the copy's
// triggers into the graph, compares both sides from the first row on, and stores in table_copies that
// they are equal (proved_at). The next release asks for that proof before it drops the old tables.
//
// It can stop and go on at any step, in any process, and several processes take turns. It returns
// once the proof stands, where table_copies has no row of this copy, or where an old name is no table
// any more: a build that came back after the change of names would store each fact a second time. It
// tries again after every other failure, until ctx ends, and logs each one except a copy that another
// process holds, a lock that it did not get and a deadlock.
func CopyStores(ctx context.Context, pool *store.Pool, waits StoreCopyWaits, logger *slog.Logger) {
	job := storeCopy{pool: pool, waits: waits, sizes: defaultStoreCopySizes, stepHold: storeCopyHold, logger: logger}
	job.run(ctx)
}

var (
	errStoreCopyDone    = errors.New("the copy is proved")
	errStoreCopyNoTable = errors.New("an old store is no table any more")
	errStoreCopyDiffers = errors.New("the graph differs from the old stores")
)

func (c storeCopy) run(ctx context.Context) {
	usual, stopped := c.sizes, copyPlace{}
	wait := c.waits.First
	for clock.Real().Sleep(ctx, wait) == nil {
		wait = 0
		place, err := c.step(ctx)
		if err == nil && place.Phase == awaitOlder {
			err = c.prove(ctx, place)
		}
		state := sqlstate.Read(err)
		held, tooLong := errors.AsType[*store.HoldEndedError](err)
		switch {
		case err == nil:
			if place != stopped {
				c.sizes = usual
			}
		case ctx.Err() != nil:
			return
		case tooLong:
			stopped = place
			c.sizes.nodes, c.sizes.tuples = max(1, c.sizes.nodes/2), max(1, c.sizes.tuples/2)
			c.logger.InfoContext(ctx, "dispatch: the copy into the graph takes fewer rows at once", "because", held.Error(),
				"nodes", c.sizes.nodes, "facts", c.sizes.tuples)
			wait = c.waits.Busy
		case errors.Is(err, errStoreCopyDone), errors.Is(err, errStoreCopyNoTable), errors.Is(err, store.ErrTableCopyGone):
			c.logger.InfoContext(ctx, "dispatch: the copy into the graph has nothing to do", "because", err.Error())
			return
		case errors.Is(err, store.ErrTableCopyHeld), state.Is(pgerrcode.LockNotAvailable), state.Is(pgerrcode.DeadlockDetected):
			wait = c.waits.Busy
		case errors.Is(err, errStoreCopyDiffers):
			c.logger.ErrorContext(ctx, "dispatch: the graph differs from the old stores; table_copy_open lists the rows", "error", err)
			wait = c.waits.Difference
		default:
			c.logger.ErrorContext(ctx, "dispatch: a step of the copy into the graph failed", "error", err)
			wait = c.waits.Failed
		}
	}
}

func (c storeCopy) step(ctx context.Context) (after copyPlace, err error) {
	var held store.TableCopy
	var at copyPlace
	var item string
	var differs error
	err = c.pool.InBackground(ctx, store.BackgroundStep{
		Name: "graph-store-copy",
		Hold: c.stepHold,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if held, at, err = c.hold(ctx, tx); err != nil {
				return err
			}
			item, err = lockNextItem(ctx, tx, at)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if after, err = c.runPhase(ctx, tx, &held, at, item); errors.Is(err, errStoreCopyDiffers) {
				differs, err = err, nil
			}
			if err != nil {
				return fmt.Errorf("%s: %w", at.Phase, err)
			}
			if after.Phase != at.Phase {
				c.logger.InfoContext(ctx, "dispatch: the copy into the graph goes on", "done", at.Phase, "next", after.Phase, "counts", held.Counts)
			}
			if held.Place, err = json.Marshal(after); err != nil {
				return err
			}
			return held.Save(ctx, tx)
		},
	})
	return after, cmp.Or(err, differs)
}

func (c storeCopy) hold(ctx context.Context, tx pgx.Tx) (store.TableCopy, copyPlace, error) {
	var place copyPlace
	if _, err := tx.Exec(ctx, lockTimeoutSetting(storeCopyLockWait)); err != nil {
		return store.TableCopy{}, place, err
	}
	held, err := store.HoldTableCopy(ctx, tx, storeCopyName)
	if err != nil {
		return held, place, err
	}
	if held.ProvedAt != nil {
		return held, place, errStoreCopyDone
	}
	if held.Counts == nil {
		held.Counts = map[string]int64{}
	}
	if err := json.Unmarshal(held.Place, &place); err != nil {
		return held, place, fmt.Errorf("read the place of the copy: %w", err)
	}
	if place.Phase == "" {
		place = copyPlace{Round: 1, Phase: copyPhases[0]}
	}
	names := make([]string, 0, 2*len(oldStores))
	for _, old := range oldStores {
		names = append(names, "public."+old.nodes, "public."+old.tuples)
	}
	if err := refuseOldNames(ctx, tx, names); err != nil {
		return held, place, err
	}
	if err := store.ExecLockWait(ctx, tx, `lock table `+strings.Join(names, ", ")+` in row share mode`); err != nil {
		return held, place, fmt.Errorf("hold the old stores: %w", err)
	}
	return held, place, refuseOldNames(ctx, tx, names)
}

func refuseOldNames(ctx context.Context, tx pgx.Tx, names []string) error {
	var gone []string
	if err := tx.QueryRow(ctx, `
		select coalesce(array_agg(named.name order by named.name), '{}') from unnest($1::text[]) as named(name)
		where (select c.relkind from pg_catalog.pg_class c where c.oid = pg_catalog.to_regclass(named.name)) is distinct from 'r'`,
		names).Scan(&gone); err != nil {
		return fmt.Errorf("read what the old stores are: %w", err)
	}
	if len(gone) > 0 {
		return fmt.Errorf("%w: %s", errStoreCopyNoTable, strings.Join(gone, ", "))
	}
	return nil
}

func lockTimeoutSetting(wait time.Duration) string {
	return "set local lock_timeout = " + strconv.FormatInt(wait.Milliseconds(), 10)
}

func (c storeCopy) runPhase(ctx context.Context, tx pgx.Tx, held *store.TableCopy, place copyPlace, item string) (copyPlace, error) {
	now := time.Now()
	switch place.Phase {
	case copyPriorities, copyAdvances, copyWorkflows:
		if held.CopyStartedAt == nil {
			held.CopyStartedAt = &now
		}
		return c.copyItem(ctx, tx, held, place, item)
	case copyLeftNodes:
		return c.copyLeftNodes(ctx, tx, held, place)
	case copyLeftTuples:
		after, err := c.copyLeftTuples(ctx, tx, held, place)
		if err == nil && after.Phase != place.Phase {
			held.CopiedAt = &now
		}
		return after, err
	case compareNodes:
		if place.Store == 0 && place.Kind == 0 && place.After == "" {
			held.CompareStartedAt, held.ComparedAt = &now, nil
			held.Counts[copyDifferences] = 0
			if err := store.ClearTableCopyOpen(ctx, tx, storeCopyName, store.TableCopyDiffers); err != nil {
				return place, err
			}
		}
		return c.compareNodes(ctx, tx, held, place)
	case compareTuples:
		after, err := c.compareTuples(ctx, tx, held, place)
		if err != nil || after.Phase == place.Phase {
			return after, err
		}
		if found := held.Counts[copyDifferences]; found > 0 {
			return copyPlace{Round: place.Round + 1, Phase: copyLeftNodes}, fmt.Errorf("%w in %d rows", errStoreCopyDiffers, found)
		}
		held.ComparedAt = &now
		return after, nil
	case analyzeNodes:
		return place.next(), analyzeCopied(ctx, tx, "graph_nodes", held.Counts["nodes"])
	case analyzeTuples:
		return place.next(), analyzeCopied(ctx, tx, "graph_tuples", held.Counts["facts"])
	case awaitOlder:
		return place, nil
	default:
		return place, fmt.Errorf("the place names a phase %q that this build does not have", place.Phase)
	}
}

type copiedItem struct {
	store                    oldStore
	following, nodes, tuples string
	lock                     func(ctx context.Context, tx pgx.Tx, item string) error
}

func lockItemsIssue(ctx context.Context, tx pgx.Tx, issue string) error {
	return store.LockOwners(ctx, tx, store.IssueOwner(issue))
}

var copiedItems = map[string]copiedItem{
	copyPriorities: {
		store:     priorityStore,
		following: `select id from public.priority_nodes where kind = 'priority' and id > $1 order by id limit 1`,
		nodes:     `n.kind = 'priority' and n.id = $1`,
		tuples:    `t.from_kind = 'priority' and t.from_id = $1`,
		lock: func(ctx context.Context, tx pgx.Tx, priority string) error {
			_, err := store.LockRows(ctx, tx, `select from public.priority_nodes where kind = 'priority' and id = $1 for share`, priority)
			return err
		},
	},
	copyAdvances: {
		store: priorityStore,
		following: `select from_id from public.priority_tuples
			where from_kind = 'issue' and from_id > $1 and to_kind <> 'value' order by from_id limit 1`,
		tuples: `t.from_kind = 'issue' and t.from_id = $1`,
		lock:   lockItemsIssue,
	},
	copyWorkflows: {
		store: workflowStore,
		following: `select to_id from public.workflow_tuples
			where to_kind = 'issue' and to_id > $1 and kind = 'part_of' order by to_id limit 1`,
		nodes:  `(n.kind, n.id) in (` + partsOfIssue + `)`,
		tuples: `t.seq = any(array(` + factsOfIssue + `))`,
		lock:   lockItemsIssue,
	},
}

const partsOfIssue = `select part.from_kind, part.from_id from public.workflow_tuples part
	where part.to_kind = 'issue' and part.to_id = $1 and part.kind = 'part_of'`

const factsOfIssue = `select fact.seq from (` + partsOfIssue + `) part, lateral (
		select v.seq from public.workflow_tuples v where v.from_kind = part.from_kind and v.from_id = part.from_id and v.to_kind = 'value'
		union all
		select l.seq from public.workflow_tuples l where l.from_kind = part.from_kind and l.from_id = part.from_id and l.to_kind <> 'value'
	) fact`

func lockNextItem(ctx context.Context, tx pgx.Tx, place copyPlace) (string, error) {
	kind, byItem := copiedItems[place.Phase]
	if !byItem {
		return "", nil
	}
	var item string
	if err := tx.QueryRow(ctx, kind.following, place.After).Scan(&item); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("read the item after %q: %w", place.After, err)
	}
	if err := kind.lock(ctx, tx, item); err != nil {
		return "", fmt.Errorf("lock %s: %w", item, err)
	}
	return item, nil
}

func (c storeCopy) copyItem(ctx context.Context, tx pgx.Tx, held *store.TableCopy, place copyPlace, item string) (copyPlace, error) {
	if item == "" {
		return place.next(), nil
	}
	kind, whole := copiedItems[place.Phase], true
	var err error
	if kind.nodes != "" {
		if whole, err = c.copyNodes(ctx, tx, held, kind.store, kind.nodes, item); err != nil {
			return place, fmt.Errorf("copy %s: %w", item, err)
		}
	}
	if whole {
		if whole, err = c.copyTuples(ctx, tx, held, kind.store, kind.tuples, item); err != nil {
			return place, fmt.Errorf("copy %s: %w", item, err)
		}
	}
	if whole {
		place.After = item
	}
	return place, nil
}

func (c storeCopy) copyNodes(ctx context.Context, tx pgx.Tx, held *store.TableCopy, old oldStore, where string, args ...any) (bool, error) {
	columns := strings.Join(copiedNodeColumns, ", ")
	return copyRows(ctx, tx, held, "nodes", c.sizes.nodes, `
		with held as materialized (
			select n.* from public.`+old.nodes+` n
			where `+where+` and not exists (select from public.graph_nodes g where g.kind = n.kind and g.id = n.id)
			order by n.kind, n.id limit `+strconv.Itoa(c.sizes.nodes)+` for share of n nowait
		), copied as (
			insert into public.graph_nodes (`+columns+`, project_key)
			select `+columns+`, `+issueProjectSQL("held")+` from held
			on conflict (kind, id) do nothing
			returning 1
		)
		select (select count(*) from held), (select count(*) from copied)`, args)
}

func (c storeCopy) copyTuples(ctx context.Context, tx pgx.Tx, held *store.TableCopy, old oldStore, where string, args ...any) (bool, error) {
	columns, distance := strings.Join(copiedTupleColumns, ", "), strconv.FormatInt(old.distance, 10)
	return copyRows(ctx, tx, held, "facts", c.sizes.tuples, `
		with held as materialized (
			select t.* from public.`+old.tuples+` t
			where `+where+` and not exists (select from public.graph_tuples g where g.seq = t.seq + `+distance+`)
			order by t.seq limit `+strconv.Itoa(c.sizes.tuples)+` for share of t
		), copied as (
			insert into public.graph_tuples (seq, `+columns+`)
			select seq + `+distance+`, `+columns+` from held order by seq
			on conflict (seq) do nothing
			returning 1
		)
		select (select count(*) from held), (select count(*) from copied)`, args)
}

func copyRows(ctx context.Context, tx pgx.Tx, held *store.TableCopy, what string, most int, statement string, args []any) (bool, error) {
	var found, copied int64
	if err := tx.QueryRow(ctx, statement, args...).Scan(&found, &copied); err != nil {
		return false, fmt.Errorf("copy the %s: %w", what, err)
	}
	held.Counts[what] += copied
	return found < int64(most), nil
}

func (c storeCopy) nodeWindow(ctx context.Context, tx pgx.Tx, place copyPlace) (kind string, last *string, err error) {
	old := oldStores[place.Store]
	kind = old.kinds[place.Kind]
	err = tx.QueryRow(ctx, `select id from public.`+old.nodes+` where kind = $1 and id > $2 order by id offset $3 limit 1`,
		kind, place.After, c.sizes.window-1).Scan(&last)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return kind, last, err
}

func (p copyPlace) afterNodeWindow(last *string) copyPlace {
	switch {
	case last != nil:
		p.After = *last
	case p.Kind+1 < len(oldStores[p.Store].kinds):
		p.Kind, p.After = p.Kind+1, ""
	case p.Store+1 < len(oldStores):
		p.Store, p.Kind, p.After = p.Store+1, 0, ""
	default:
		return p.next()
	}
	return p
}

func (c storeCopy) tupleWindow(ctx context.Context, tx pgx.Tx, place copyPlace) (last int64, more bool, err error) {
	err = tx.QueryRow(ctx, `select seq from public.`+oldStores[place.Store].tuples+` where seq > $1 order by seq offset $2 limit 1`,
		place.AfterSeq, c.sizes.window-1).Scan(&last)
	if errors.Is(err, pgx.ErrNoRows) {
		return distanceRange - 1, false, nil
	}
	return last, true, err
}

func (p copyPlace) afterTupleWindow(last int64, more bool) copyPlace {
	switch {
	case more:
		p.AfterSeq = last
	case p.Store+1 < len(oldStores):
		p.Store, p.AfterSeq = p.Store+1, 0
	default:
		return p.next()
	}
	return p
}

func (c storeCopy) copyLeftNodes(ctx context.Context, tx pgx.Tx, held *store.TableCopy, place copyPlace) (copyPlace, error) {
	kind, last, err := c.nodeWindow(ctx, tx, place)
	if err != nil {
		return place, err
	}
	whole, err := c.copyNodes(ctx, tx, held, oldStores[place.Store], `n.kind = $1 and n.id > $2 and ($3::text is null or n.id <= $3)`, kind, place.After, last)
	if err != nil || !whole {
		return place, err
	}
	return place.afterNodeWindow(last), nil
}

func (c storeCopy) copyLeftTuples(ctx context.Context, tx pgx.Tx, held *store.TableCopy, place copyPlace) (copyPlace, error) {
	last, more, err := c.tupleWindow(ctx, tx, place)
	if err != nil {
		return place, err
	}
	whole, err := c.copyTuples(ctx, tx, held, oldStores[place.Store], `t.seq > $1 and t.seq <= $2`, place.AfterSeq, last)
	if err != nil || !whole {
		return place, err
	}
	return place.afterTupleWindow(last, more), nil
}

func differingColumns(key string, columns []string) string {
	named := make([]string, len(columns))
	for index, column := range columns {
		named[index] = `case when o.` + column + ` is distinct from g.` + column + ` then '` + column + `' end`
	}
	return `case when g.` + key + ` is null then 'not in the graph' when o.` + key + ` is null then 'only in the graph' else concat_ws(', ', ` + strings.Join(named, ", ") + `) end`
}

func (c storeCopy) compareNodes(ctx context.Context, tx pgx.Tx, held *store.TableCopy, place copyPlace) (copyPlace, error) {
	old := oldStores[place.Store]
	if place.Kind == 0 && place.After == "" {
		if err := c.noteDifferences(ctx, tx, held, `
			select kind, id, 'kind' from public.`+old.nodes+` where not kind = any($1::text[])`, old.kinds); err != nil {
			return place, err
		}
	}
	kind, last, err := c.nodeWindow(ctx, tx, place)
	if err != nil {
		return place, err
	}
	columns := append(slices.Clone(copiedNodeColumns[2:]), "project_key")
	const window = `kind = $1 and id > $2 and ($3::text is null or id <= $3)`
	if err := c.noteDifferences(ctx, tx, held, `
		select * from (
			select $1::text, coalesce(o.id, g.id), `+differingColumns("id", columns)+` as detail
			from (select `+strings.Join(copiedNodeColumns, ", ")+`, `+issueProjectSQL("n")+` as project_key from public.`+old.nodes+` n where `+window+`) o
			full join (select * from public.graph_nodes where `+window+`) g on g.id = o.id
		) compared where detail <> ''`, kind, place.After, last); err != nil {
		return place, err
	}
	return place.afterNodeWindow(last), nil
}

func (c storeCopy) compareTuples(ctx context.Context, tx pgx.Tx, held *store.TableCopy, place copyPlace) (copyPlace, error) {
	old := oldStores[place.Store]
	last, more, err := c.tupleWindow(ctx, tx, place)
	if err != nil {
		return place, err
	}
	if err := c.noteDifferences(ctx, tx, held, `
		select * from (
			select '`+old.tuples+`', coalesce(o.seq, g.seq - $3::bigint)::text, `+differingColumns("seq", copiedTupleColumns)+` as detail
			from (select * from public.`+old.tuples+` where seq > $1 and seq <= $2) o
			full join (select * from public.graph_tuples where seq > $1::bigint + $3::bigint and seq <= $2::bigint + $3::bigint) g on g.seq = o.seq + $3::bigint
		) compared where detail <> ''`, place.AfterSeq, last, old.distance); err != nil {
		return place, err
	}
	return place.afterTupleWindow(last, more), nil
}

func (c storeCopy) noteDifferences(ctx context.Context, tx pgx.Tx, held *store.TableCopy, statement string, args ...any) error {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.OpenTableCopyItem, error) {
		item := store.OpenTableCopyItem{Why: store.TableCopyDiffers}
		err := row.Scan(&item.Kind, &item.ID, &item.Detail)
		return item, err
	})
	if err != nil {
		return fmt.Errorf("compare the graph with the old stores: %w", err)
	}
	if len(items) == 0 {
		return nil
	}
	held.Counts[copyDifferences] += int64(len(items))
	return store.MarkTableCopyOpen(ctx, tx, storeCopyName, items[:min(len(items), storeCopyOpenItems)])
}

func analyzeCopied(ctx context.Context, tx pgx.Tx, table string, copied int64) error {
	if copied == 0 {
		return nil
	}
	for _, statement := range [...]string{
		lockTimeoutSetting(storeCopyAnalyzeWait), `set local transaction_timeout = 0`,
		store.StatementTimeoutSetting(storeCopyAnalyzeTime), `analyze public.` + table,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

type olderTransaction struct {
	ID, Login, Application string
}

const olderTransactionsSQL = `
	select l.virtualtransaction, coalesce(a.usename, ''), coalesce(a.application_name, '')
	from pg_catalog.pg_locks l join pg_catalog.pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
	  and a.datname = pg_catalog.current_database() and a.usesysid is not null
	  and l.pid <> pg_catalog.pg_backend_pid()
	  and ($1::text[] is null or l.virtualtransaction = any($1))
	order by l.virtualtransaction`

func (c storeCopy) olderTransactions(ctx context.Context, among []string) ([]olderTransaction, error) {
	rows, err := c.pool.Query(ctx, olderTransactionsSQL, among)
	if err != nil {
		return nil, fmt.Errorf("read the open transactions: %w", err)
	}
	older, err := pgx.CollectRows(rows, pgx.RowToStructByPos[olderTransaction])
	if err != nil {
		return nil, fmt.Errorf("read the open transactions: %w", err)
	}
	return older, nil
}

func (c storeCopy) awaitOlderTransactions(ctx context.Context) error {
	older, err := c.olderTransactions(ctx, nil)
	if err != nil {
		return err
	}
	started := time.Now()
	logged := time.Time{}
	for len(older) > 0 {
		if time.Since(logged) >= storeCopyOlderLogged {
			waits := make([]string, len(older))
			for index, each := range older {
				waits[index] = each.Login + " " + each.Application
			}
			slices.Sort(waits)
			c.logger.InfoContext(ctx, "dispatch: the copy into the graph waits for older transactions", "of", slices.Compact(waits), "since", started)
			logged = time.Now()
		}
		if err := clock.Real().Sleep(ctx, c.waits.Older); err != nil {
			return err
		}
		ids := make([]string, len(older))
		for index, each := range older {
			ids[index] = each.ID
		}
		if older, err = c.olderTransactions(ctx, ids); err != nil {
			return err
		}
	}
	return nil
}

func (c storeCopy) prove(ctx context.Context, place copyPlace) error {
	if err := c.awaitOlderTransactions(ctx); err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, c.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		held, at, err := c.hold(ctx, tx)
		if err != nil || at != place {
			return err
		}
		now := time.Now()
		held.ProvedAt = &now
		c.logger.InfoContext(ctx, "dispatch: the graph holds every row of the old stores", "counts", held.Counts)
		return held.Save(ctx, tx)
	})
}
