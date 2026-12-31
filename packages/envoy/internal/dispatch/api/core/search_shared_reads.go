package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchTextParam    = 1
	searchTermParam    = 4
	searchVectorParam  = 9
	searchOwnKeysParam = 12
	searchNearestParam = searchWordsParam + 1

	searchBesideWait = 10 * time.Millisecond

	searchDocumentsAlone = SearchNoKind &^ (1 << searchDocumentKind)

	searchNearestColumns = `kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r`
	searchNearestTypes = `kind text, list text, issue_key text, owner_artifact_id uuid, artifact_id uuid, id text, block_id text, window_id text, covers text[],
         issue_title text, issue_status text, owner_project text, owner_slug text, owner_name text, updated_at timestamptz, own boolean, r double precision`
)

var searchTypedParams = []int{searchTextParam, searchTermParam, searchOwnKeysParam}

var errNoSearchVector = errors.New("no vector came for the search's text")

type sharedReads struct {
	server     *Server
	parameters SearchParameters
	arguments  []any
	left       func() time.Duration

	mu        sync.Mutex
	reads     []sharedRead
	documents rankedWords
	nearest   json.RawMessage
	asked     bool
	vectors   map[string]string
	page      *store.PlannedStatement
	pageTx    pgx.Tx

	beside   pgx.Tx
	second   errgroup.Group
	panicked any
	stop     context.CancelFunc
}

type (
	searchVector func(context.Context) ([]float32, error)
	sharedRead   func(ctx context.Context, tx pgx.Tx, vector searchVector) error
)

func (s *Server) shareSearchReads(ctx, apart context.Context, tx pgx.Tx, parameters SearchParameters, embedding *queryEmbedding, identity string, left func() time.Duration) (*sharedReads, error) {
	var snapshot string
	if err := tx.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		return nil, err
	}
	shared := &sharedReads{server: s, parameters: parameters, left: left, stop: func() {}}
	handedOver := false
	defer func() {
		if !handedOver {
			shared.end(ctx)
		}
	}()
	trace := SearchTraceOf(ctx)
	step := trace.startRead(searchStepSecondConn)
	outcome, err := shared.begin(apart, cmp.Or(s.SearchBesideWait, searchBesideWait), snapshot)
	trace.outsideStatement(step.end(outcome))
	if outcome != SearchOutcomeOK {
		return nil, err
	}
	shared.arguments = searchMeaningQueryArguments(ctx, parameters, nil, identity)
	if parameters.Kinds&(1<<searchDocumentKind) == 0 {
		shared.reads = append(shared.reads, shared.readDocuments)
	}
	for _, kinds := range searchNearestParts(parameters.Kinds) {
		shared.reads = append(shared.reads, shared.nearestRead(kinds))
	}
	shared.reads = append(shared.reads, shared.planPage)
	apart, shared.stop = context.WithCancel(apart)
	shared.second.Go(func() error {
		defer func() { shared.panicked = recover() }()
		return shared.readOn(apart, shared.beside, func(ctx context.Context) ([]float32, error) {
			select {
			case <-embedding.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if embedding.err != nil || embedding.panicked != nil {
				return nil, errNoSearchVector
			}
			return embedding.vector, nil
		})
	})
	handedOver = true
	return shared, nil
}

func (r *sharedReads) begin(ctx context.Context, wait time.Duration, snapshot string) (outcome string, err error) {
	acquire, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if r.beside, err = r.server.Deps.Store.Pool.BeginReadBeside(ctx, acquire, snapshot); err == nil {
		err = r.server.setSearchScanAtACut(ctx, r.beside, searchScanSettings(r.parameters.readScan(searchMeaningScan), r.left()))
	}
	switch {
	case err == nil:
		return SearchOutcomeOK, nil
	case ctx.Err() != nil:
		return SearchOutcomeCanceled, ctx.Err()
	case errors.Is(err, store.ErrAcquireWait), errors.Is(err, context.DeadlineExceeded):
		return SearchOutcomeTimedOut, nil
	default:
		slog.WarnContext(ctx, "dispatch search: a search at a past time got no second connection and reads on one", "error", err)
		return SearchOutcomeFailed, nil
	}
}

func (r *sharedReads) next() sharedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reads) == 0 {
		return nil
	}
	read := r.reads[0]
	r.reads = r.reads[1:]
	return read
}

func (r *sharedReads) keep(result func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result()
}

func (r *sharedReads) readOn(ctx context.Context, tx pgx.Tx, vector searchVector) error {
	for read := r.next(); read != nil; read = r.next() {
		if err := read(ctx, tx, vector); err != nil {
			r.keep(func() { r.reads = nil })
			return err
		}
	}
	return nil
}

func (r *sharedReads) plan(ctx context.Context, tx pgx.Tx, statement string, arguments []any, late ...int) (*store.PlannedStatement, error) {
	return r.server.Deps.Store.Pool.PlanTxStatement(ctx, tx, r.left(), statement, arguments, append(late, searchTypedParams...)...)
}

func (r *sharedReads) run(ctx context.Context, planned *store.PlannedStatement, late ...any) (pgx.Rows, error) {
	for _, number := range searchTypedParams {
		late = append(late, r.arguments[number-1])
	}
	return planned.Query(ctx, r.left(), late...)
}

func (r *sharedReads) readDocuments(ctx context.Context, tx pgx.Tx, _ searchVector) error {
	documents, err := r.server.rankWordsAtACut(ctx, tx, r.parameters, searchDocumentsAlone)
	r.keep(func() { r.documents = documents })
	return err
}

func (r *sharedReads) nearestRead(kinds []string) sharedRead {
	return func(ctx context.Context, tx pgx.Tx, vector searchVector) error {
		scope := meaningEveryProject
		if r.parameters.Project != "" {
			scope = meaningOneProject
		}
		statement := searchAsOfNearestQuery(*r.parameters.Versions, scope, r.parameters.Kinds, kinds)
		planned, err := r.plan(ctx, tx, statement, r.arguments, searchVectorParam)
		if err != nil {
			return err
		}
		found, err := vector(ctx)
		if err != nil {
			return err
		}
		literal := embed.Literal(found)
		if err := r.askVectorsRead(ctx, tx, literal); err != nil {
			return err
		}
		rows, err := r.run(ctx, planned, literal)
		if err != nil {
			return err
		}
		nearest, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[json.RawMessage])
		r.keep(func() { r.nearest = joinedJSON(r.nearest, nearest) })
		return err
	}
}

func (r *sharedReads) askVectorsRead(ctx context.Context, tx pgx.Tx, vector string) error {
	first := false
	r.keep(func() { first, r.asked = !r.asked, true })
	if !first {
		return nil
	}
	arguments := searchVectorsReadArguments(vector, searchComparedKinds(r.parameters.Kinds))
	read, err := scanSearchVectorsRead(tx.Query(ctx, searchVectorsReadQuery, append([]any{pgx.QueryExecModeCacheStatement}, arguments...)...))
	r.keep(func() { r.vectors = read })
	return err
}

func (r *sharedReads) planPage(ctx context.Context, tx pgx.Tx, _ searchVector) error {
	page, err := r.plan(ctx, tx, searchAsOfHeldPageQuery(*r.parameters.Versions, r.parameters.Kinds),
		append(slices.Clone(r.arguments), nil, nil), searchWordsParam, searchNearestParam)
	r.keep(func() { r.page, r.pageTx = page, tx })
	return err
}

func (r *sharedReads) awaitSecond() error {
	err := r.second.Wait()
	if r.panicked != nil {
		panic(r.panicked)
	}
	return err
}

func (r *sharedReads) readPage(ctx context.Context, own pgx.Tx, words rankedWords) (pgx.Rows, pgx.Tx, error) {
	if err := r.awaitSecond(); err != nil {
		return nil, own, err
	}
	unused, page := r.beside, r.pageTx
	if page == r.beside {
		unused = own
	}
	if err := unused.Rollback(context.WithoutCancel(ctx)); err != nil {
		return nil, page, err
	}
	rows, err := r.run(ctx, r.page, words.with(r.documents).encoded(), r.nearest)
	return rows, page, err
}

func (r *sharedReads) end(ctx context.Context) {
	if r.beside == nil {
		return
	}
	defer func() {
		_ = r.beside.Rollback(context.WithoutCancel(ctx))
		r.beside = nil
	}()
	r.stop()
	if err := r.awaitSecond(); err != nil && !errors.Is(err, errNoSearchVector) && !errors.Is(err, context.Canceled) && !SearchStatementEnded(err) {
		slog.WarnContext(ctx, "dispatch search: the second connection of a search at a past time failed", "error", err)
	}
	SearchTraceOf(ctx).noteVectorsRead(r.vectors)
}

func searchNearestParts(kinds SearchKinds) [][]string {
	var messages, others []string
	for index, kind := range SearchIndexedKinds {
		switch {
		case (kinds.candidateKinds()|searchMeaningUnindexedKinds)&(1<<index) != 0:
		case index == searchMessageKind:
			messages = append(messages, kind)
		default:
			others = append(others, kind)
		}
	}
	return slices.DeleteFunc([][]string{messages, others}, func(part []string) bool { return len(part) == 0 })
}

func searchAsOfNearestQuery(versions store.TextVersions, scope meaningProjectScope, kinds SearchKinds, read []string) string {
	lists := make([]string, len(read))
	for at, kind := range read {
		lists[at] = `
         '` + kind + `', (select coalesce(json_agg(n), '[]') from (select * from meaning_` + kind + ` found(` + searchNearestColumns + `)) n)`
	}
	return searchQOpener(searchOwnKeysParam, true) + "text_versions as not materialized " + versions.SQL() + ",\n" +
		searchAsOfMeaningArms(searchAsOfLiteral(versions), scope, searchMeaningSeenParam, kinds.candidateKinds()) + `nearest as not materialized (
  select json_build_object(` + strings.Join(lists, ",") + `) as held
)
select held from nearest where ` + searchParam(searchVectorParam) + ` is not null`
}

func searchAsOfHeldPageQuery(versions store.TextVersions, kinds SearchKinds) string {
	var held strings.Builder
	for _, read := range searchNearestParts(kinds) {
		for _, kind := range read {
			held.WriteString("meaning_" + kind + ` as (
  select n.* from json_to_recordset(` + searchParam(searchNearestParam) + `::json->'` + kind + `') as n(` + searchNearestTypes + `)
),
`)
		}
	}
	return searchQOpener(searchOwnKeysParam, true) + searchAsOfTextsOfTheWords(versions, kinds) + held.String() +
		searchAsOfMeaningPage(searchAsOfLiteral(versions), true, kinds.exclusion(), searchMeaningSeenParam, kinds.candidateKinds())
}
