package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	meaningQueueHelpers           = 4
	meaningQueueOneProjectHelpers = 1
)

const meaningColdBudget = time.Second

const meaningShareReserve = time.Second

const (
	meaningWalkCost         = 10.0
	meaningMessageWalkCost  = 25.0
	meaningExactCostPer1000 = 3.0
)

const meaningArmsAcquireWait = 5 * time.Millisecond

const meaningArmsExportSQL = `select pg_export_snapshot()`

const meaningArmsExportFailedLine = "dispatch search: exporting the meaning transaction's snapshot failed, so the search began again and runs its meaning queue on its own connection"

const (
	meaningItemSavepoint = "savepoint meaning_item"
	meaningItemRelease   = "release savepoint meaning_item"
)

const meaningArmsLockWait = 50 * time.Millisecond

var (
	meaningArmsLockTimeout = "set local lock_timeout = " + strconv.FormatInt(meaningArmsLockWait.Milliseconds(), 10)
	meaningArmsLockSetting = strconv.FormatInt(meaningArmsLockWait.Milliseconds(), 10)
)

func searchParamsUnread(text string, last int) []int {
	named := make([]bool, last+1)
	for at := 0; at < len(text); at++ {
		if text[at] != '$' {
			continue
		}
		end, number := at+1, 0
		for end < len(text) && '0' <= text[end] && text[end] <= '9' {
			number = number*10 + int(text[end]-'0')
			end++
		}
		if end > at+1 && number <= last {
			named[number] = true
		}
		at = end - 1
	}
	var unread []int
	for number := 1; number <= last; number++ {
		if !named[number] {
			unread = append(unread, number)
		}
	}
	return unread
}

func meaningArmsUnreadSQL(unread []int) string {
	names := []string{"true"}
	for _, number := range unread {
		names = append(names, searchParam(number)+"::text")
	}
	return "meaning_arms_unread as (select " + strings.Join(names, ", ") + ")\n"
}

var meaningArmRow = [...]struct{ name, typeName string }{
	{"kind", "text"}, {"list", "text"}, {"issue_key", "text"}, {"owner_artifact_id", "uuid"}, {"artifact_id", "uuid"},
	{"id", "text"}, {"block_id", "text"}, {"window_id", "text"}, {"covers", "text[]"}, {"issue_title", "text"},
	{"issue_status", "text"}, {"owner_project", "text"}, {"owner_slug", "text"}, {"owner_name", "text"},
	{"updated_at", "timestamptz"}, {"own", "boolean"}, {"r", "double precision"},
}

var meaningArmColumns, meaningArmColumnNames = func() (string, string) {
	columns, names := make([]string, len(meaningArmRow)), make([]string, len(meaningArmRow))
	for index, column := range meaningArmRow {
		names[index] = column.name
		columns[index] = column.name + " " + column.typeName
	}
	return strings.Join(columns, ", "), strings.Join(names, ", ")
}()

const meaningArmOrder = "a.id"

func meaningArmsBoundSQL(p meaningVectorParams, gate int, arms []*meaningVectorArmKind) string {
	columns := append([]string{searchParam(gate) + "::boolean as current"}, meaningVectorReachColumns(p)...)
	bound := "meaning_vector_graphs as materialized (\n  select " + strings.Join(columns, ",\n         ") + "\n),\n"
	for index, arm := range arms {
		bound += arm.name + " as (\n  select * from jsonb_to_recordset(" + searchParam(gate+1+index) + "::jsonb) as a(" + meaningArmColumns + ")\n),\n"
	}
	return bound
}

func (s *Server) beginMeaningSearch(ctx context.Context, parameters SearchParameters, bound time.Duration, beside bool) (pgx.Tx, string, error) {
	tx, err := s.BeginMeaningRead(ctx, parameters, bound)
	if err != nil || !beside {
		return tx, "", err
	}
	var snapshot string
	if err = tx.QueryRow(ctx, cmp.Or(s.MeaningArmsExport, meaningArmsExportSQL)).Scan(&snapshot); err == nil {
		return tx, snapshot, nil
	}
	_ = tx.Rollback(context.WithoutCancel(ctx))
	if ctx.Err() == nil {
		slog.WarnContext(ctx, meaningArmsExportFailedLine, "error", err, "search_key", parameters.LogKey)
	}
	tx, err = s.BeginMeaningRead(ctx, parameters, bound)
	return tx, "", err
}

var errNoQueryVector = errors.New("the query embedding answered no vector")

func (e *queryEmbedding) vectorFor(ctx context.Context) ([]float32, error) {
	if e.done != nil {
		select {
		case <-e.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	switch {
	case e.err != nil:
		return nil, e.err
	case e.vector == nil:
		return nil, errNoQueryVector
	}
	return e.vector, nil
}

type meaningRole int

const (
	meaningConn0 meaningRole = iota
	meaningFirstHelper
	meaningOtherHelper
)

func (role meaningRole) String() string {
	return [...]string{"conn0", "first_helper", "helper"}[role]
}

type meaningItem struct {
	kind     meaningItemKind
	arm      *meaningVectorArmKind
	project  string
	projects []string
	copies   int64
	cold     bool
	cost     float64
	walked   int
	own      []any
	filtered *meaningFilteredSlice
	pass     *meaningFilteredPassState
	whole    meaningSlice
}

type meaningItemSeen struct {
	conn     int
	role     meaningRole
	kind     meaningItemKind
	graph    string
	projects []string
	cold     bool
	filtered meaningFilteredPath
	share    time.Duration
}

type meaningRow struct {
	ID       string  `json:"meaning_id"`
	Owner    string  `json:"meaning_owner"`
	Project  *string `json:"meaning_project"`
	Distance float64 `json:"meaning_distance"`
	project  string
	raw      json.RawMessage
}

type meaningArmRows struct {
	walks         map[string][]meaningRow
	marked        []string
	exact         []meaningRow
	exactProjects []string
	answer        string
}

type meaningConn interface {
	Queryer
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

type meaningConnState struct {
	conn        int
	role        meaningRole
	lowered     bool
	lockTimeout string
}

type meaningItemAnswer struct {
	flag       bool
	rows       string
	held       bool
	dropped    bool
	exhausted  bool
	timeout    time.Duration
	left       time.Duration
	elapsed    time.Duration
	rolledBack bool
}

type meaningQueue struct {
	s            *Server
	parameters   SearchParameters
	arms         []*meaningVectorArmKind
	window       searchWindow
	form         searchProjectScope
	cutItems     map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement
	readProjects []string
	fillUnread   bool
	onePro       bool
	deadline     time.Time
	clock        clock.Clock
	identity     string

	cancels []context.CancelFunc
	wait    duty.Work

	helpersHeld atomic.Int64

	mu                      sync.Mutex
	changed                 *sync.Cond
	vector                  []float32
	arguments               []any
	readerSet, readerFailed bool
	reader                  meaningRole
	opening, asked, opened  int
	built, ending, merged   bool
	shared, firstOwn        []*meaningItem
	conn0Own                []*meaningItem
	running, takers, held   int
	firstHeld               bool
	readerReleased          bool
	readerKept              bool
	coldFrom                time.Time
	coldSpent               time.Duration
	coldRunning             int
	mergedAt                time.Time
	slowestWalk             time.Duration
	slowestExact            time.Duration
	fatal                   error
	rows                    map[*meaningVectorArmKind]*meaningArmRows
	causes                  []string
	coldDrops               searchColdDrops
	filteredPasses          []*meaningFilteredPassState
	worstKept               meaningKeptEnd
	filteredPlace           bool
}

func meaningQueueArms(parameters SearchParameters, armsRun bool) []*meaningVectorArmKind {
	if !armsRun {
		return nil
	}
	var arms []*meaningVectorArmKind
	for _, arm := range meaningVectorArmKinds {
		if arm.rankedIn(parameters.Kinds) && (parameters.Versions == nil || !slices.Contains(meaningVectorFormArms, arm)) {
			arms = append(arms, arm)
		}
	}
	return arms
}

func (s *Server) meaningHelperMarks(ctx context.Context, parameters SearchParameters) []context.Context {
	count := meaningQueueHelpers
	switch {
	case s.MeaningArmsInline:
		count = 0
	case s.MeaningQueueHelpers != 0:
		count = max(s.MeaningQueueHelpers, 0)
	case parameters.Project != "":
		count = meaningQueueOneProjectHelpers
	}
	var marks []context.Context
	for range count {
		mark, err := poolguard.ForConcurrentRead(ctx)
		if err != nil {
			break
		}
		marks = append(marks, mark)
	}
	return marks
}

func (s *Server) newMeaningQueue(parameters SearchParameters, arms []*meaningVectorArmKind, readProjects []string, deadline time.Time, identity string, cutItems map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement) *meaningQueue {
	q := &meaningQueue{
		s: s, parameters: parameters, arms: arms, cutItems: cutItems,
		window: searchSince, form: parameters.projectScope(),
		readProjects: readProjects,
		onePro:       parameters.Project != "", deadline: deadline, clock: parameters.boundClock(), identity: identity,
		rows: map[*meaningVectorArmKind]*meaningArmRows{},
	}
	if parameters.Until != nil {
		q.window = searchUntil
	}
	q.changed = sync.NewCond(&q.mu)
	return q
}

func (q *meaningQueue) startHelpers(marks []context.Context, snapshot string, embedding *queryEmbedding) {
	q.mu.Lock()
	q.opening = len(marks)
	q.mu.Unlock()
	for _, mark := range marks {
		ctx, cancel := context.WithCancel(mark)
		q.cancels = append(q.cancels, cancel)
		q.wait.Go(func() { q.helper(ctx, snapshot, embedding) })
	}
}

func (q *meaningQueue) stop() {
	for _, cancel := range q.cancels {
		cancel()
	}
	q.mu.Lock()
	q.fatal = cmp.Or(q.fatal, errMeaningQueueStopped)
	q.changed.Broadcast()
	q.mu.Unlock()
	q.wait.Wait()
	q.mu.Lock()
	held := q.filteredPlace
	q.filteredPlace = false
	q.mu.Unlock()
	if held {
		q.s.MeaningSearchSlots().releaseFilteredPlace()
	}
}

var (
	errMeaningQueueStopped = errors.New("the search ended before its meaning queue")
	errMeaningFillUnread   = errors.New("no read says whether the meaning vector fill is done")
)

type lostMeaningTransaction struct{ err error }

func (e *lostMeaningTransaction) Error() string {
	return "the search's transaction was lost with a meaning item: " + e.err.Error()
}
func (e *lostMeaningTransaction) Unwrap() error { return e.err }

func (q *meaningQueue) setVector(ctx context.Context, vector []float32) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.arguments == nil {
		q.vector = vector
		q.arguments = searchMeaningQueryArguments(ctx, q.parameters, vector, q.identity)
	}
}

func (q *meaningQueue) helper(ctx context.Context, snapshot string, embedding *queryEmbedding) {
	role, number, conn, release, ok := q.claim(ctx, snapshot, embedding)
	if !ok {
		return
	}
	defer func() { q.released(role, release()) }()
	defer q.leave(role)
	if role == meaningFirstHelper {
		read, err := q.readReach(ctx, conn, meaningFirstHelper)
		if err != nil {
			q.mu.Lock()
			q.ending, q.readerFailed = true, true
			q.changed.Broadcast()
			q.mu.Unlock()
			return
		}
		q.build(read, false)
	} else if !q.awaitBuilt() {
		return
	}
	_ = q.serve(ctx, conn, &meaningConnState{conn: number, role: role})
}

func (q *meaningQueue) claim(ctx context.Context, snapshot string, embedding *queryEmbedding) (meaningRole, int, meaningConn, func() error, bool) {
	defer func() {
		q.mu.Lock()
		q.opening--
		q.changed.Broadcast()
		q.mu.Unlock()
	}()
	vector, err := embedding.vectorFor(ctx)
	if err != nil {
		return 0, 0, nil, nil, false
	}
	q.setVector(ctx, vector)
	closed := func() bool { return q.ending || q.fatal != nil || (q.readerSet && q.reader == meaningConn0) }
	q.mu.Lock()
	shut := closed()
	if !shut {
		q.asked++
	}
	q.mu.Unlock()
	if shut {
		return 0, 0, nil, nil, false
	}
	conn, release, err := q.openHelper(ctx, snapshot)
	if err != nil {
		return 0, 0, nil, nil, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.opened++
	if closed() {
		_ = release()
		return 0, 0, nil, nil, false
	}
	q.held++
	if !q.readerSet {
		q.readerSet, q.reader, q.firstHeld = true, meaningFirstHelper, true
		return meaningFirstHelper, q.opened, conn, release, true
	}
	return meaningOtherHelper, q.opened, conn, release, true
}

func (q *meaningQueue) openHelper(ctx context.Context, snapshot string) (meaningConn, func() error, error) {
	left := q.timeLeft()
	settings := append(searchScanSettings(searchMeaningScan, left), meaningArmsLockTimeout, store.AllowIdleSetting(left))
	wait := cmp.Or(q.s.MeaningArmsAcquire, meaningArmsAcquireWait)
	if _, atCut := asof.CutFrom(ctx); atCut {
		opening := q.clock.Now()
		tx, err := asof.BeginImport(ctx, q.s.Deps.Store.Pool, wait, snapshot, settings...)
		if err != nil {
			return nil, nil, err
		}
		return tx, q.timingRelease(opening, func() error { return tx.Rollback(context.WithoutCancel(ctx)) }), nil
	}
	acquiring, stopAcquiring := context.WithTimeout(ctx, wait)
	defer stopAcquiring()
	conn, err := q.s.Deps.Store.Pool.Acquire(acquiring)
	if err != nil {
		return nil, nil, err
	}
	acquired := q.clock.Now()
	hold := poolguard.Hold(ctx)
	release := func() error {
		_, err := conn.Exec(context.WithoutCancel(ctx), "rollback")
		conn.Release()
		hold()
		return err
	}
	open := "begin isolation level repeatable read read only; set transaction snapshot " + store.QuoteLiteral(snapshot) + "; " + strings.Join(settings, "; ")
	if q.s.BeforeMeaningArmsOpen != nil {
		open = q.s.BeforeMeaningArmsOpen(open)
	}
	if _, err := conn.Exec(ctx, open); err != nil {
		_ = release()
		return nil, nil, err
	}
	return conn, q.timingRelease(acquired, release), nil
}

func (q *meaningQueue) timingHold(from time.Time, release func()) func() {
	return func() {
		release()
		q.helpersHeld.Add(int64(q.clock.Now().Sub(from)))
	}
}

func (q *meaningQueue) timingRelease(from time.Time, release func() error) func() error {
	var err error
	timed := q.timingHold(from, func() { err = release() })
	return func() error {
		timed()
		return err
	}
}

func (q *meaningQueue) leave(role meaningRole) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.held--
	if role == meaningFirstHelper {
		q.firstHeld = false
		q.conn0Own = append(q.conn0Own, q.firstOwn...)
		q.firstOwn = nil
		if !q.idle() {
			q.ending = true
		}
	}
	q.changed.Broadcast()
}

func (q *meaningQueue) released(role meaningRole, err error) {
	if role != meaningFirstHelper {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.readerReleased, q.readerKept = true, err == nil && !q.ending
	q.changed.Broadcast()
}

func (q *meaningQueue) readerLost() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cutItems != nil || q.reader != meaningFirstHelper {
		return false
	}
	for !q.readerReleased {
		q.changed.Wait()
	}
	return !q.readerKept
}

func (q *meaningQueue) markMoved(ctx context.Context, tx pgx.Tx) {
	if !q.readerLost() {
		return
	}
	var moved bool
	_, err := tx.Exec(ctx, store.StatementTimeoutSetting(q.timeLeft())+"; "+meaningArmsLockTimeout)
	if err == nil {
		batch := meaningQueueLocks(q.readProjects, nil)
		batch.Queue(store.MeaningVectorsMovedSQL, q.readProjects).QueryRow(func(row pgx.Row) error { return row.Scan(&moved) })
		err = tx.SendBatch(ctx, batch).Close()
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case err != nil:
		slog.WarnContext(ctx, meaningVectorsMovedFailedLine, "error", err, "search_key", q.parameters.LogKey)
		q.causes = append(q.causes, SearchCauseReachFailed)
	case moved:
		q.causes = append(q.causes, SearchCauseGraphMissing)
	}
}

const meaningVectorsMovedFailedLine = "dispatch search: reading whether meaning vectors moved while the search ran failed, so its page is marked degraded"

func (q *meaningQueue) awaitBuilt() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for !q.built && !q.ending && q.fatal == nil {
		q.changed.Wait()
	}
	return q.built && !q.ending && q.fatal == nil
}

func meaningQueueLocks(projects, relations []string) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue(meaningVectorLocksSQL, projects)
	for _, relation := range relations {
		batch.Queue("select 1 from public." + relation + " limit 0")
	}
	return batch
}

func (q *meaningQueue) lockRelations() []string {
	relations := []string{"embeddings", "graph_nodes"}
	for _, arm := range q.arms {
		relations = append(relations, arm.relations...)
	}
	if q.cutItems != nil {
		relations = append(relations, searchAsOfItemRelations...)
	}
	if q.filteredSearch() {
		relations = append(relations, "search_items")
	}
	slices.Sort(relations)
	return slices.Compact(relations)
}

func (q *meaningQueue) readReach(ctx context.Context, conn meaningConn, role meaningRole) ([]meaningSlice, error) {
	if q.fillUnread {
		return nil, errMeaningFillUnread
	}
	if role == meaningConn0 {
		if _, err := conn.Exec(ctx, "savepoint meaning_reach"); err != nil {
			return nil, err
		}
	}
	_, err := conn.Exec(ctx, store.StatementTimeoutSetting(q.timeLeft()))
	if err == nil {
		err = conn.SendBatch(ctx, meaningQueueLocks(q.readProjects, q.lockRelations())).Close()
	}
	if err == nil && role == meaningFirstHelper && q.s.AfterMeaningQueueLocks != nil {
		q.s.AfterMeaningQueueLocks(ctx)
	}
	var read []meaningSlice
	if err == nil {
		read, err = q.s.readMeaningSlices(ctx, conn, q.arms, q.readProjects)
	}
	if role == meaningConn0 {
		if err == nil {
			_, err = conn.Exec(ctx, "release savepoint meaning_reach")
		} else if undo := meaningUndo(ctx, conn, "meaning_reach"); undo != nil {
			return nil, undo
		}
	}
	return read, err
}

func meaningUndo(ctx context.Context, conn meaningConn, savepoint string) error {
	if _, err := conn.Exec(ctx, "rollback to savepoint "+savepoint); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, "release savepoint "+savepoint)
	return err
}

func (q *meaningQueue) build(read []meaningSlice, failed bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.built = true
	if failed {
		q.causes = append(q.causes, SearchCauseReachFailed)
	}
	filtered := q.filteredSearch()
	passes := map[*meaningVectorArmKind]*meaningFilteredPassState{}
	exact := map[*meaningVectorArmKind][]meaningSlice{}
	for _, slice := range read {
		if slice.reach.State == store.MeaningReachMoving && q.cutItems == nil {
			q.causes = append(q.causes, SearchCauseGraphMissing)
		}
		if filtered && meaningFilteredArm(slice.arm) && slice.reach.State != store.MeaningReachExact {
			pass := passes[slice.arm]
			if pass == nil {
				pass = &meaningFilteredPassState{graph: slice.arm.graph.Key, budget: q.s.meaningFilteredBudgetOf(slice.arm),
					slices: map[string]*meaningFilteredSlice{}}
				passes[slice.arm] = pass
			}
			pass.slices[slice.project] = &meaningFilteredSlice{pass: pass, reach: slice.reach}
			continue
		}
		switch {
		case slice.reach.State == store.MeaningReachExact:
			exact[slice.arm] = append(exact[slice.arm], slice)
		case filtered:
			q.queue(&meaningItem{kind: meaningKeptItem, arm: slice.arm, project: slice.project, copies: slice.reach.Copies, whole: slice})
		default:
			q.queueWhole(slice)
		}
	}
	for _, arm := range q.arms {
		for _, item := range meaningExactItems(exact[arm], int64(q.s.meaningGraphKindOf(arm).ExactBound)) {
			q.queue(item)
		}
	}
	if len(passes) > 0 {
		q.filteredPlace = q.s.MeaningSearchSlots().tryFilteredPlace()
	}
	for _, arm := range q.arms {
		switch pass := passes[arm]; {
		case pass == nil:
		case q.filteredPlace:
			q.filteredPasses = append(q.filteredPasses, pass)
			q.queue(&meaningItem{kind: meaningPassItem, arm: arm, pass: pass})
		default:
			q.queueFirstSearches(arm, pass)
		}
	}
	q.changed.Broadcast()
}

func (q *meaningQueue) queueWhole(slice meaningSlice) {
	item := &meaningItem{arm: slice.arm, project: slice.project, copies: slice.reach.Copies}
	switch slice.reach.State {
	case store.MeaningReachWalked:
		item.kind = meaningWalkItem
	case store.MeaningReachCold:
		if !slice.arm.exactWhenUnwalkable {
			q.causes = append(q.causes, SearchCauseGraphCold)
			return
		}
		item.kind, item.cold = meaningWalkItem, true
	case store.MeaningReachMoving:
		if !slice.arm.exactWhenUnwalkable && slice.reach.Copies > int64(q.s.meaningGraphKindOf(slice.arm).ExactBound) {
			return
		}
		item.kind = meaningExactItem
	default:
		if !slice.arm.exactWhenUnwalkable || q.s.MeaningMissingLeftOut {
			q.causes = append(q.causes, SearchCauseGraphMissing)
			return
		}
		item.kind = meaningExactItem
	}
	q.queue(item)
}

func (item *meaningItem) reads() []string {
	if item.projects == nil && item.project != "" {
		return []string{item.project}
	}
	return item.projects
}

func meaningExactItems(slicesRead []meaningSlice, bound int64) []*meaningItem {
	largest := slices.SortedStableFunc(slices.Values(slicesRead), func(a, b meaningSlice) int { return cmp.Compare(b.reach.Copies, a.reach.Copies) })
	var items []*meaningItem
	for _, slice := range largest {
		at := slices.IndexFunc(items, func(item *meaningItem) bool { return item.copies+slice.reach.Copies <= bound })
		if at < 0 {
			at = len(items)
			items = append(items, &meaningItem{kind: meaningExactItem, arm: slice.arm})
		}
		items[at].projects = append(items[at].projects, slice.project)
		items[at].copies += slice.reach.Copies
	}
	return items
}

func (q *meaningQueue) queue(item *meaningItem) {
	item.cost = q.cost(item)
	at, _ := slices.BinarySearchFunc(q.shared, item.cost, func(queued *meaningItem, cost float64) int {
		if queued.cost >= cost {
			return -1
		}
		return 1
	})
	q.shared = slices.Insert(q.shared, at, item)
}

func (q *meaningQueue) cost(item *meaningItem) float64 {
	switch {
	case item.kind == meaningCandidatesItem, item.kind == meaningKeptItem, !item.arm.exactWhenUnwalkable:
		return math.MaxFloat64
	case item.kind == meaningWalkItem && item.arm.graph.Key == "message":
		return meaningMessageWalkCost
	case item.kind == meaningWalkItem:
		return meaningWalkCost
	}
	return float64(item.copies) / 1000 * meaningExactCostPer1000
}

func (q *meaningQueue) join(ctx context.Context, tx pgx.Tx, vector []float32) error {
	defer q.recordColdDrops(SearchTraceOf(ctx))
	defer q.recordFilteredPasses(SearchTraceOf(ctx))
	q.setVector(ctx, vector)
	reads := false
	q.mu.Lock()
	for !q.built && q.fatal == nil {
		if q.opening == 0 && (!q.readerSet || q.readerFailed) {
			q.readerSet, q.reader, q.readerFailed, reads = true, meaningConn0, false, true
			break
		}
		q.changed.Wait()
	}
	fatal := q.fatal
	q.mu.Unlock()
	if fatal != nil {
		return fatal
	}
	if reads {
		read, err := q.readReach(ctx, tx, meaningConn0)
		if err != nil {
			if ctx.Err() != nil || SearchStatementEnded(err) {
				return err
			}
			slog.WarnContext(ctx, meaningVectorReadFailedLine, "error", err, "search_key", q.parameters.LogKey)
		}
		q.build(read, err != nil)
	}
	state := &meaningConnState{role: meaningConn0}
	err := q.serve(ctx, tx, state)
	if state.lowered && err == nil {
		_, err = tx.Exec(ctx, "select set_config('lock_timeout', $1, true)", state.lockTimeout)
	}
	return err
}

func (q *meaningQueue) serve(ctx context.Context, conn meaningConn, state *meaningConnState) error {
	q.mu.Lock()
	q.takers++
	q.mu.Unlock()
	for {
		item, ok := q.next(state.role)
		if ok {
			started := q.clock.Now()
			answer, err := q.runItem(ctx, conn, state, item)
			answer.elapsed = q.clock.Now().Sub(started)
			ok = !q.settle(ctx, state.role, item, answer, err)
		}
		if !ok {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.takers--
			q.changed.Broadcast()
			return q.fatal
		}
	}
}

func (q *meaningQueue) idle() bool {
	return q.running == 0 && len(q.shared) == 0 && len(q.firstOwn) == 0 && len(q.conn0Own) == 0
}

func (q *meaningQueue) next(role meaningRole) (*meaningItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		if q.fatal != nil || (role != meaningConn0 && q.ending) {
			return nil, false
		}
		if item := q.pick(role); item != nil {
			q.running++
			if item.cold {
				q.countCold(1)
			}
			return item, true
		}
		if q.idle() {
			if !q.merged {
				q.merge()
				continue
			}
			return nil, false
		}
		if role == meaningOtherHelper && q.merged && len(q.shared) == 0 {
			return nil, false
		}
		q.changed.Wait()
	}
}

func (q *meaningQueue) pick(role meaningRole) *meaningItem {
	take := func(items *[]*meaningItem) *meaningItem {
		if len(*items) == 0 {
			return nil
		}
		item := (*items)[0]
		*items = (*items)[1:]
		return item
	}
	switch role {
	case meaningFirstHelper:
		if item := take(&q.firstOwn); item != nil {
			return item
		}
		if q.s.MeaningFirstHelperOffShared {
			return nil
		}
	case meaningConn0:
		if q.ending && q.held > 0 {
			return nil
		}
		if item := take(&q.conn0Own); item != nil {
			return item
		}
		if !q.firstHeld {
			if item := take(&q.firstOwn); item != nil {
				return item
			}
		}
		if q.s.MeaningConn0OffShared && q.held > 0 {
			return nil
		}
	}
	return take(&q.shared)
}

func (q *meaningQueue) timeLeft() time.Duration {
	return q.deadline.Sub(q.clock.Now())
}

func (q *meaningQueue) share() time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.shareLocked(q.clock.Now())
}

func (q *meaningQueue) shareLocked(now time.Time) time.Duration {
	left := q.deadline.Sub(now)
	waiting := len(q.shared) + len(q.firstOwn) + len(q.conn0Own) + 1
	takers := max(q.takers, 1)
	reserve := cmp.Or(q.s.MeaningShareReserve, meaningShareReserve)
	return min((left-reserve)/time.Duration((waiting+takers-1)/takers), left)
}

func (q *meaningQueue) coldTimeSpent(now time.Time) time.Duration {
	if q.coldRunning > 0 {
		return q.coldSpent + now.Sub(q.coldFrom)
	}
	return q.coldSpent
}

func (q *meaningQueue) countCold(walks int) {
	now := q.clock.Now()
	q.coldSpent, q.coldFrom = q.coldTimeSpent(now), now
	q.coldRunning += walks
}

func (q *meaningQueue) coldTimeout() (time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.clock.Now()
	if q.s.MeaningColdUnderTimeLeft {
		left := q.deadline.Sub(now)
		return left, left > 0
	}
	timeout := q.shareLocked(now)
	if budget := cmp.Or(q.s.MeaningColdBudget, meaningColdBudget); budget > 0 {
		timeout = min(timeout, budget-q.coldTimeSpent(now))
	}
	return timeout, timeout > 0
}

func (q *meaningQueue) walkDepth(arm *meaningVectorArmKind) int {
	kind := q.s.meaningGraphKindOf(arm)
	if q.onePro {
		return kind.OneProjectDepth
	}
	return kind.L
}

func (q *meaningQueue) mergeDepth(arm *meaningVectorArmKind) int {
	kind := q.s.meaningGraphKindOf(arm)
	if q.onePro {
		return kind.OneProjectDepth
	}
	return kind.D
}

func (q *meaningQueue) walkSearch(arm *meaningVectorArmKind) string {
	return strconv.Itoa(min(q.walkDepth(arm), meaningWalkSearchTop))
}

const meaningWalkSearchTop = 1000

const meaningWalkSearchRestored = "400"

func (q *meaningQueue) statement(item *meaningItem) meaningItemStatement {
	if item.kind == meaningPassItem || item.kind == meaningCodeItem || item.kind == meaningKeptItem {
		return meaningFilteredSQL(item.arm, item.kind, q.window, q.form, meaningFiltersOf(q.parameters))
	}
	if q.cutItems != nil {
		return q.cutItems[item.arm][item.kind]
	}
	return meaningItemSQL(item.arm, item.kind, q.window, q.form)
}

func (q *meaningQueue) itemArguments(statement meaningItemStatement, item *meaningItem) []any {
	q.mu.Lock()
	arguments := slices.Clone(q.arguments)
	vector := q.vector
	q.mu.Unlock()
	switch item.kind {
	case meaningWalkItem:
		arguments = append(arguments, item.project, meaningWalkVector(item.arm.graph, vector), q.walkDepth(item.arm))
	case meaningExactItem:
		arguments = append(arguments, item.reads())
	case meaningShortItem:
		arguments = append(arguments, item.reads(), item.walked)
	case meaningCandidatesItem:
		arguments = append(arguments, item.own...)
	case meaningPassItem:
		arguments = append(arguments, item.pass.projects(), item.pass.budget.passRows,
			max(item.pass.budget.exactWindows, int64(q.walkDepth(item.arm))))
	case meaningCodeItem:
		arguments = append(arguments, item.project, meaningWalkVector(item.arm.graph, vector),
			slices.Sorted(maps.Keys(item.filtered.counted)), q.walkDepth(item.arm))
	case meaningKeptItem:
		arguments = append(arguments, item.project, meaningWalkBreakEvenVectors(q.walkDepth(item.arm), item.copies))
	}
	for _, unread := range statement.unread {
		if unread <= len(arguments) {
			arguments[unread-1] = nil
		}
	}
	return arguments
}

func (q *meaningQueue) runItem(ctx context.Context, conn meaningConn, state *meaningConnState, item *meaningItem) (meaningItemAnswer, error) {
	var extra []string
	path := item.filteredPath()
	if hook := q.s.BeforeMeaningItem; hook != nil {
		seen := meaningItemSeen{conn: state.conn, role: state.role, kind: item.kind, graph: item.arm.graph.Key, projects: item.reads(), cold: item.cold, filtered: path}
		if item.cold || path != 0 {
			seen.share = q.share()
		}
		extra = hook(ctx, seen)
	}
	answer := meaningItemAnswer{left: q.timeLeft()}
	answer.timeout = answer.left
	switch {
	case item.cold:
		timeout, ok := q.coldTimeout()
		if !ok {
			answer.dropped = true
			return answer, nil
		}
		answer.timeout = timeout
	case path != 0:
		timeout, ok := q.filteredTimeout(item)
		if !ok {
			answer.exhausted = true
			return answer, nil
		}
		answer.timeout = timeout
	}
	statement := q.statement(item)
	if rewrite := q.s.MeaningItemRewrite; rewrite != nil {
		statement.sql = rewrite(statement.sql)
	}
	arguments := q.itemArguments(statement, item)
	if err := q.conn0Lock(ctx, conn, state); err != nil {
		return answer, err
	}
	opening := &pgx.Batch{}
	savepoint := state.role != meaningOtherHelper || item.cold || path != 0
	if savepoint {
		opening.Queue(meaningItemSavepoint)
	}
	store.QueueLocalSetting(opening, "statement_timeout", strconv.FormatInt(store.StatementTimeout(answer.timeout).Milliseconds(), 10))
	if err := conn.SendBatch(ctx, opening).Close(); err != nil {
		return answer, err
	}
	batch := &pgx.Batch{}
	var settings []meaningSetting
	walk := item.kind == meaningWalkItem
	switch item.kind {
	case meaningWalkItem:
		settings = append(settings, meaningSetting{"hnsw.ef_search", q.walkSearch(item.arm), meaningWalkSearchRestored}, meaningSetting{"enable_sort", "off", "on"})
		settings = append(settings, q.s.MeaningWalkSettings...)
		if item.filtered != nil {
			settings = append(settings, meaningSetting{"hnsw.max_scan_tuples", strconv.Itoa(item.arm.graph.FilteredScanTuples), strconv.Itoa(meaningScanTuples)})
		}
	case meaningKeptItem, meaningPassItem:
		settings = meaningListSettings
	}
	for _, setting := range settings {
		store.QueueLocalSetting(batch, setting.name, setting.value)
	}
	for _, sql := range extra {
		batch.Queue(sql)
	}
	batch.Queue(statement.sql, arguments...)
	for _, setting := range slices.Backward(settings) {
		store.QueueLocalSetting(batch, setting.name, setting.restore)
	}
	if walk {
		batch.Queue(meaningGraphCheckSQL[item.arm.graph.Key], item.project)
	}
	if savepoint {
		batch.Queue(meaningItemRelease)
	}
	if path != 0 && q.s.MeaningFilteredSeen != nil {
		q.s.MeaningFilteredSeen(meaningFilteredEvent{graph: item.arm.graph.Key, project: item.project, path: path, started: true, allowance: answer.timeout})
	}
	results := conn.SendBatch(ctx, batch)
	err := func() error {
		for range len(settings) + len(extra) {
			if _, err := results.Exec(); err != nil {
				return err
			}
		}
		if err := results.QueryRow().Scan(&answer.flag, &answer.rows); err != nil {
			return err
		}
		for range settings {
			if _, err := results.Exec(); err != nil {
				return err
			}
		}
		if walk {
			if err := results.QueryRow().Scan(&answer.held); err != nil {
				return err
			}
		}
		if savepoint {
			_, err := results.Exec()
			return err
		}
		return nil
	}()
	err = cmp.Or(err, results.Close())
	if err != nil {
		if savepoint && ctx.Err() == nil {
			answer.rolledBack = meaningUndo(ctx, conn, "meaning_item") == nil
		}
		return answer, err
	}
	return answer, nil
}

func (q *meaningQueue) conn0Lock(ctx context.Context, conn meaningConn, state *meaningConnState) error {
	if state.role != meaningConn0 {
		return nil
	}
	q.mu.Lock()
	held := q.held
	q.mu.Unlock()
	switch {
	case held > 0 && !state.lowered:
		if err := conn.QueryRow(ctx, "select current_setting('lock_timeout'), set_config('lock_timeout', $1, true)", meaningArmsLockSetting).
			Scan(&state.lockTimeout, nil); err != nil {
			return err
		}
		state.lowered = true
	case held == 0 && state.lowered:
		if _, err := conn.Exec(ctx, store.LocalSettingSQL, "lock_timeout", state.lockTimeout); err != nil {
			return err
		}
		state.lowered = false
	}
	return nil
}

func (q *meaningQueue) settle(ctx context.Context, role meaningRole, item *meaningItem, answer meaningItemAnswer, err error) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.changed.Broadcast()
	q.running--
	if item.cold {
		q.countCold(-1)
	}
	if !answer.dropped && !answer.exhausted {
		switch item.kind {
		case meaningWalkItem:
			q.slowestWalk = max(q.slowestWalk, answer.elapsed)
		case meaningExactItem, meaningShortItem, meaningCodeItem, meaningKeptItem:
			q.slowestExact = max(q.slowestExact, answer.elapsed)
		}
	}
	if err == nil {
		switch {
		case answer.dropped:
			q.causes = append(q.causes, SearchCauseGraphCold)
			q.coldDrops.add(item.arm.kind, item.project)
			return false
		case answer.exhausted:
			q.filteredTimedOut(item, answer.elapsed)
			return false
		}
		if recordErr := q.record(item, answer); recordErr != nil {
			q.fatal = recordErr
			return true
		}
		return false
	}
	state := store.ReadSQLState(err)
	local := state.Is(pgerrcode.QueryCanceled) && answer.timeout < answer.left && answer.rolledBack
	switch {
	case ctx.Err() != nil:
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case local && item.cold:
		q.causes = append(q.causes, SearchCauseGraphCold)
		return false
	case local && item.filteredPath() != 0:
		q.filteredTimedOut(item, answer.elapsed)
		return false
	case state.Is(pgerrcode.QueryCanceled):
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case role == meaningConn0 && !answer.rolledBack:
		q.fatal = cmp.Or[error](q.fatal, &lostMeaningTransaction{err: err})
		return true
	case state.Is(pgerrcode.LockNotAvailable) && role != meaningFirstHelper && q.firstHeld && !q.ending:
		q.firstOwn = append(q.firstOwn, item)
		return !answer.rolledBack
	case role == meaningConn0 && !state.Is(pgerrcode.LockNotAvailable):
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case role == meaningConn0:
		q.ending = true
		q.conn0Own = append(q.conn0Own, item)
		return false
	}
	if state.Is(pgerrcode.LockNotAvailable) {
		q.ending = true
	}
	q.conn0Own = append(q.conn0Own, item)
	return !answer.rolledBack || role == meaningOtherHelper
}

func (q *meaningQueue) record(item *meaningItem, answer meaningItemAnswer) error {
	if item.kind == meaningPassItem {
		return q.recordPass(item, answer)
	}
	var objects []json.RawMessage
	if err := json.Unmarshal([]byte(answer.rows), &objects); err != nil {
		return fmt.Errorf("read the rows of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	rows := q.rows[item.arm]
	if rows == nil {
		rows = &meaningArmRows{walks: map[string][]meaningRow{}}
		q.rows[item.arm] = rows
	}
	if item.kind == meaningCandidatesItem {
		rows.answer = answer.rows
		return nil
	}
	read := make([]meaningRow, len(objects))
	for index, object := range objects {
		if err := json.Unmarshal(object, &read[index]); err != nil {
			return fmt.Errorf("read a row of a meaning %s item: %w", meaningItemMarker[item.kind], err)
		}
		read[index].raw, read[index].project = object, item.project
		if read[index].Project != nil {
			read[index].project = *read[index].Project
		}
	}
	switch item.kind {
	case meaningWalkItem:
		if !answer.flag || !answer.held {
			if !item.arm.exactWhenUnwalkable {
				q.causes = append(q.causes, SearchCauseGraphHeld)
				return nil
			}
			q.queue(&meaningItem{kind: meaningExactItem, arm: item.arm, project: item.project, copies: item.copies})
			return nil
		}
		rows.walks[item.project] = read
		if item.filtered != nil && q.markFiltered(item, read) {
			q.causes = append(q.causes, SearchCauseFilterBudget)
			rows.marked = append(rows.marked, item.project)
		}
		if item.arm.exactWhenShort && len(read) < q.walkDepth(item.arm) {
			q.queue(&meaningItem{kind: meaningShortItem, arm: item.arm, project: item.project, copies: item.copies, walked: len(read)})
		}
	case meaningShortItem:
		if answer.flag {
			delete(rows.walks, item.project)
			rows.exact = append(rows.exact, read...)
			rows.exactProjects = append(rows.exactProjects, item.project)
		}
	case meaningExactItem:
		rows.exact = append(rows.exact, read...)
		rows.exactProjects = append(rows.exactProjects, item.reads()...)
	case meaningCodeItem:
		rows.walks[item.project] = read
	case meaningKeptItem:
		outcome := meaningKeptOutcome(answer)
		if outcome == meaningFilteredComplete {
			rows.exact = append(rows.exact, read...)
			rows.exactProjects = append(rows.exactProjects, item.project)
		}
		q.endKept(item, outcome, answer.elapsed)
	}
	return nil
}

func meaningRowOrder(a, b meaningRow) int {
	return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.project, b.project), cmp.Compare(a.ID, b.ID))
}

func (q *meaningQueue) merge() {
	q.merged = true
	q.mergedAt = q.clock.Now()
	for _, arm := range q.arms {
		rows := q.rows[arm]
		if rows == nil {
			continue
		}
		exact := slices.Clone(rows.exact)
		slices.SortFunc(exact, meaningRowOrder)
		exact = meaningRowsOnce(exact, nil)
		exact = exact[:min(len(exact), searchWindowCandidates)]
		var walk []meaningRow
		for _, walked := range rows.walks {
			walk = append(walk, walked...)
		}
		slices.SortFunc(walk, meaningRowOrder)
		walk = meaningRowsOnce(walk, rows.exact)
		walk = walk[:min(len(walk), q.mergeDepth(arm))]
		if len(walk)+len(exact) == 0 {
			continue
		}
		q.queue(&meaningItem{kind: meaningCandidatesItem, arm: arm, own: q.candidateArguments(walk, exact)})
	}
}

func meaningRowsOnce(rows, taken []meaningRow) []meaningRow {
	seen := map[string]bool{}
	for _, row := range taken {
		seen[row.ID] = true
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row meaningRow) bool {
		duplicate := seen[row.ID]
		seen[row.ID] = true
		return duplicate
	})
}

func (q *meaningQueue) candidateArguments(walk, exact []meaningRow) []any {
	if q.cutItems != nil {
		return []any{meaningRawRows(walk), meaningRawRows(exact)}
	}
	walkProjects, walkIDs, walkOwners := make([]string, len(walk)), make([]string, len(walk)), make([]string, len(walk))
	for index, row := range walk {
		walkProjects[index], walkIDs[index], walkOwners[index] = row.project, row.ID, row.Owner
	}
	projects := slices.Compact(slices.Sorted(slices.Values(walkProjects)))
	exactProjects, exactIDs, exactOwners := make([]string, len(exact)), make([]string, len(exact)), make([]string, len(exact))
	distances := make([]float64, len(exact))
	for index, row := range exact {
		exactProjects[index], exactIDs[index], exactOwners[index], distances[index] = row.project, row.ID, row.Owner, row.Distance
	}
	return []any{walkProjects, walkIDs, walkOwners, append([]string{}, projects...), exactProjects, exactIDs, exactOwners, distances}
}

func meaningRawRows(rows []meaningRow) string {
	raw := make([]json.RawMessage, len(rows))
	for index, row := range rows {
		raw[index] = row.raw
	}
	encoded, _ := json.Marshal(raw)
	return string(encoded)
}

func (q *meaningQueue) answers(arms []*meaningVectorArmKind) []any {
	q.mu.Lock()
	defer q.mu.Unlock()
	answers := make([]any, len(arms))
	for index, arm := range arms {
		answers[index] = "[]"
		if rows := q.rows[arm]; rows != nil && rows.answer != "" {
			answers[index] = rows.answer
		}
	}
	return answers
}

func (q *meaningQueue) reach() meaningVectorReach {
	q.mu.Lock()
	defer q.mu.Unlock()
	reach := meaningVectorReach{walked: map[int][]string{}, exact: map[int][]string{}}
	for arm, rows := range q.rows {
		for _, project := range slices.Sorted(maps.Keys(rows.walks)) {
			if !slices.Contains(rows.marked, project) {
				reach.walked[arm.search] = append(reach.walked[arm.search], project)
			}
		}
		reach.exact[arm.search] = slices.Compact(slices.Sorted(slices.Values(rows.exactProjects)))
	}
	return reach
}

func (q *meaningQueue) degraded() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.causes)
}

func (q *meaningQueue) recordColdDrops(trace *SearchTrace) {
	if trace == nil {
		return
	}
	q.mu.Lock()
	if q.coldDrops.Count == 0 {
		q.mu.Unlock()
		return
	}
	dropped := searchColdDrops{Count: q.coldDrops.Count, Sample: slices.Clone(q.coldDrops.Sample)}
	q.mu.Unlock()
	trace.steps = append(trace.steps, SearchStep{Name: searchStepColdDropped, Outcome: SearchOutcomeTimedOut, Dropped: &dropped})
}

func (q *meaningQueue) recordFilteredPasses(trace *SearchTrace) {
	if trace == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, pass := range q.filteredPasses {
		if pass.outcome != 0 {
			trace.steps = append(trace.steps, SearchStep{Name: searchStepFilteredPass, US: pass.preparation.Microseconds(),
				Outcome: pass.outcome.String(), Path: pass.graph})
		}
	}
	if q.worstKept.outcome != 0 {
		trace.steps = append(trace.steps, SearchStep{Name: searchStepFilteredPass, US: q.worstKept.elapsed.Microseconds(),
			Outcome: q.worstKept.outcome.String(), Path: q.worstKept.graph})
	}
}

func (q *meaningQueue) recordRounds(trace *SearchTrace, joined time.Time, outcome string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	left := q.clock.Now()
	merged, first := left, outcome
	if q.merged {
		merged, first = q.mergedAt, SearchOutcomeOK
		if merged.Before(joined) {
			merged = joined
		}
	}
	trace.recordPart(searchStepRound1, merged.Sub(joined), first)
	trace.recordPart(searchStepSlowestWalk, q.slowestWalk, first)
	trace.recordPart(searchStepSlowestExact, q.slowestExact, first)
	if q.merged {
		trace.recordPart(searchStepRound2, left.Sub(merged), outcome)
	}
}

func (q *meaningQueue) recordHelpers(trace *SearchTrace, outcome string) {
	if trace == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	trace.steps = append(trace.steps, SearchStep{Name: searchStepHelpers, US: time.Duration(q.helpersHeld.Load()).Microseconds(),
		Outcome: outcome, Helpers: &searchHelpers{Asked: q.asked, Opened: q.opened}})
}

var meaningGraphCheckSQL = func() map[string]string {
	checks := map[string]string{}
	for _, kind := range store.MeaningGraphKinds {
		checks[kind.Key] = meaningGraphCurrentSQL("array[$1::text]", kind.Key)
	}
	return checks
}()
