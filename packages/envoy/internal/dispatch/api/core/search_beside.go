package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchVectorParam  = 9
	searchNearestParam = searchWordsParam + 1

	searchNearestColumns = `kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r`
	searchNearestTypes = `kind text, list text, issue_key text, owner_artifact_id uuid, artifact_id uuid, id text, block_id text, window_id text, covers text[],
         issue_title text, issue_status text, owner_project text, owner_slug text, owner_name text, updated_at timestamptz, own boolean, r double precision`
)

func searchNearestKinds(kinds SearchKinds) []string {
	var named []string
	for index, kind := range SearchIndexedKinds {
		if (kinds.candidateKinds()|searchMeaningUnindexedKinds)&(1<<index) == 0 {
			named = append(named, kind)
		}
	}
	return named
}

// searchNearestParts shares the kinds with a nearest read between two statements: the messages, which
// read more than all the others together, and the others.
func searchNearestParts(kinds SearchKinds) [][]string {
	named := searchNearestKinds(kinds)
	messages := slices.Index(named, SearchIndexedKinds[searchMessageKind])
	if messages < 0 || len(named) == 1 {
		return [][]string{named}
	}
	return [][]string{{named[messages]}, slices.Delete(slices.Clone(named), messages, messages+1)}
}

func searchAsOfNearestQuery(versions store.TextVersions, scope meaningProjectScope, kinds SearchKinds, part []string) string {
	var parts []string
	for _, kind := range part {
		parts = append(parts, `
         '`+kind+`', (select coalesce(json_agg(n), '[]') from (select * from meaning_`+kind+` found(`+searchNearestColumns+`)) n)`)
	}
	return searchQOpener(12, true) + "text_versions as not materialized " + versions.SQL() + ",\n" +
		searchAsOfMeaningArms(searchAsOfLiteral(versions), scope, searchMeaningSeenParam, kinds.candidateKinds()) + `nearest as not materialized (
  select json_build_object(` + strings.Join(parts, ",") + `) as held
)
select held from nearest where ` + searchParam(searchVectorParam) + ` is not null`
}

func searchAsOfNearestHeldQuery(versions store.TextVersions, kinds SearchKinds) string {
	var held strings.Builder
	for _, kind := range searchNearestKinds(kinds) {
		held.WriteString("meaning_" + kind + ` as (
  select n.* from json_to_recordset(` + searchParam(searchNearestParam) + `::json->'` + kind + `') as n(` + searchNearestTypes + `)
),
`)
	}
	return searchQOpener(12, true) + searchAsOfTextsOfTheWords(versions, kinds) + held.String() +
		searchAsOfMeaningPage(searchAsOfLiteral(versions), true, kinds.exclusion(), searchMeaningSeenParam, kinds.candidateKinds())
}

// nearestBeside reads, on a connection of its own, the documents that hold the words, while the
// search's first connection reads the words of every other kind. Each connection that has done so
// takes the next part of the read of the texts nearest to the query's vector. The page's statement
// needs all of them. The connection that finds no part left plans it while the other still reads,
// and runs it.
type nearestBeside struct {
	parts       [][]string
	partsTaken  atomic.Int32
	pagePlanned atomic.Bool
	started     time.Time
	cancel      context.CancelFunc
	read        chan nearestRead
	taken       bool
}

type nearestRead struct {
	documents rankedWords
	held      heldNearest
	tx        pgx.Tx
	page      *plannedRead
	err       error
	at        nearestTimes
}

var errNoSearchVector = errors.New("no vector came for the search's text")

// heldNearest is what the parts of the nearest read gave: a JSON object with an array for each kind.
type heldNearest json.RawMessage

func (h heldNearest) with(other heldNearest) heldNearest {
	if len(h) == 0 {
		return other
	}
	if len(other) == 0 {
		return h
	}
	return slices.Concat(h[:len(h)-1], heldNearest(","), other[1:])
}

// nearestTimes is when each part of the second connection's work ended, from the start of the read.
type nearestTimes struct {
	documents, pagePlanned time.Duration
	parts                  []string
}

// readParts reads on tx each part of the nearest read that the other connection has not taken. It
// plans a part while the query's vector is still on its way, and reads none if vectorOf gives no vector.
func (b *nearestBeside) readParts(ctx context.Context, tx pgx.Tx, parameters SearchParameters, vectorOf func() ([]float32, error), identity string, deadline time.Time) (held heldNearest, times []string, err error) {
	scope := meaningEveryProject
	if parameters.Project != "" {
		scope = meaningOneProject
	}
	for {
		at := int(b.partsTaken.Add(1)) - 1
		if at >= len(b.parts) {
			return held, times, nil
		}
		nearest, err := planAhead(ctx, tx, searchAsOfNearestQuery(*parameters.Versions, scope, parameters.Kinds, b.parts[at]),
			searchMeaningQueryArguments(ctx, parameters, nil, identity), searchVectorParam)
		if err != nil {
			return nil, times, err
		}
		planned := time.Since(b.started)
		vector, err := vectorOf()
		if err != nil {
			return nil, times, err
		}
		embedded := time.Since(b.started)
		rows, err := nearest.runWithin(ctx, deadline.Sub(parameters.boundClock().Now()), embed.Literal(vector))
		if err != nil {
			return nil, times, err
		}
		part, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[json.RawMessage])
		if err != nil {
			return nil, times, err
		}
		held = held.with(heldNearest(part))
		times = append(times, fmt.Sprintf("%s planned %s started %s ended %s", strings.Join(b.parts[at], "+"), planned, embedded, time.Since(b.started)))
	}
}

// planPage plans the page's statement on tx, unless the other connection has planned it or does.
func (b *nearestBeside) planPage(ctx context.Context, tx pgx.Tx, parameters SearchParameters, identity string) (*plannedRead, error) {
	if !b.pagePlanned.CompareAndSwap(false, true) {
		return nil, nil
	}
	arguments := append(searchMeaningQueryArguments(ctx, parameters, nil, identity), nil, nil)
	return planAhead(ctx, tx, searchAsOfNearestHeldQuery(*parameters.Versions, parameters.Kinds), arguments, searchWordsParam, searchNearestParam)
}

// readNearestBeside starts the read of the nearest texts in the snapshot of tx. apart is a context
// that holds no connection (poolguard.ForConcurrentRead).
func (s *Server) readNearestBeside(ctx, apart context.Context, tx pgx.Tx, parameters SearchParameters, embedding *queryEmbedding, identity string, deadline time.Time) (*nearestBeside, error) {
	var snapshot string
	if err := tx.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		return nil, err
	}
	beside := &nearestBeside{started: time.Now(), read: make(chan nearestRead, 1), parts: searchNearestParts(parameters.Kinds)}
	apart, beside.cancel = context.WithCancel(apart)
	go func() {
		read := s.readNearest(apart, beside, snapshot, parameters, embedding, identity, deadline)
		if read.tx != nil && read.page == nil {
			_ = read.tx.Rollback(context.WithoutCancel(apart))
			read.tx = nil
		}
		beside.read <- read
	}()
	return beside, nil
}

func (s *Server) readNearest(ctx context.Context, beside *nearestBeside, snapshot string, parameters SearchParameters, embedding *queryEmbedding, identity string, deadline time.Time) (read nearestRead) {
	tx, err := s.BeginMeaningRead(ctx, parameters, deadline.Sub(parameters.boundClock().Now()))
	if err != nil {
		return nearestRead{err: err}
	}
	read.tx = tx
	bare, ok := tx.(interface{ Unwrapped() pgx.Tx })
	if !ok {
		read.err = fmt.Errorf("a search at a past time holds a %T", tx)
		return read
	}
	if _, read.err = bare.Unwrapped().Exec(ctx, `set transaction snapshot '`+snapshot+`'`); read.err != nil {
		return read
	}
	if parameters.Kinds&(1<<searchDocumentKind) == 0 {
		if read.documents, read.err = s.rankWordsAtACut(ctx, tx, parameters, searchDocumentsAlone); read.err != nil {
			return read
		}
	}
	read.at.documents = time.Since(beside.started)
	read.held, read.at.parts, read.err = beside.readParts(ctx, tx, parameters, func() ([]float32, error) {
		select {
		case <-embedding.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if embedding.err != nil || embedding.panicked != nil {
			return nil, errNoSearchVector
		}
		return embedding.vector, nil
	}, identity, deadline)
	if read.err != nil {
		return read
	}
	read.page, read.err = beside.planPage(ctx, tx, parameters, identity)
	read.at.pagePlanned = time.Since(beside.started)
	return read
}

// take waits for the read. The transaction it hands over with a planned page is the caller's to end.
func (b *nearestBeside) take() nearestRead {
	b.taken = true
	return <-b.read
}

// end stops a read that the search has not taken, and ends its transaction.
func (b *nearestBeside) end(ctx context.Context) {
	b.cancel()
	if b.taken {
		return
	}
	if read := b.take(); read.tx != nil {
		_ = read.tx.Rollback(context.WithoutCancel(ctx))
	}
}
