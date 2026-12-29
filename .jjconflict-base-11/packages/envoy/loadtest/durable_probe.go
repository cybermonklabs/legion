package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const durableProbeQuery = `select d.version, pg_xact_commit_timestamp(c.xmin) from doc_updates d join public.loadtest_doc_update_commits c on c.artifact_id = d.artifact_id and c.version = d.version where d.artifact_id = $1::text::uuid and d.version > $2 and position($3 in d.update) > 0`

const durableGiveUp = 60 * time.Second

type durableProbe struct {
	conn *pgx.Conn

	mu            sync.Mutex
	floors        map[string]int64
	pending       []pendingMarker
	found         []float64
	foundByMarker map[int64]float64
}

type pendingMarker struct {
	doc      string
	marker   []byte
	number   int64
	sent     time.Time
	inWindow bool
	floor    int64
}

func newDurableProbe(ctx context.Context, url string, docs []string) (*durableProbe, error) {
	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := connectAs(connectCtx, url, "loadgen-durable-probe")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*durableProbe, error) {
		conn.Close(context.Background())
		return nil, err
	}
	var commitTimes string
	if err := conn.QueryRow(connectCtx, `select current_setting('track_commit_timestamp')`).Scan(&commitTimes); err != nil {
		return fail(fmt.Errorf("read track_commit_timestamp: %w", err))
	}
	if commitTimes != "on" {
		return fail(fmt.Errorf("track_commit_timestamp is %s on this Postgres: the probe times each marker to its row's commit (pg_xact_commit_timestamp)", commitTimes))
	}
	var copies bool
	if err := conn.QueryRow(connectCtx, `select exists (select 1 from pg_trigger where tgname = 'loadtest_doc_update_commits' and tgrelid = 'public.doc_updates'::regclass and tgenabled <> 'D') and to_regclass('public.loadtest_doc_update_commits') is not null`).Scan(&copies); err != nil {
		return fail(fmt.Errorf("read whether commit-trigger.sql's doc_updates trigger is installed: %w", err))
	}
	if !copies {
		return fail(fmt.Errorf("this Postgres has no public.loadtest_doc_update_commits trigger on doc_updates (commit-trigger.sql, which loadgen seed-finish installs and loadgen trigger-sql prints): the probe reads each marker's store commit from it, since a rewrite of a doc_updates row moves the row's own xmin"))
	}
	p := &durableProbe{conn: conn, floors: map[string]int64{}, foundByMarker: map[int64]float64{}}
	rows, err := conn.Query(connectCtx, `select artifact_id::text, max(version) from doc_updates where artifact_id = any($1::text[]::uuid[]) group by artifact_id`, docs)
	if err != nil {
		return fail(err)
	}
	for rows.Next() {
		var doc string
		var version int64
		if err := rows.Scan(&doc, &version); err != nil {
			rows.Close()
			return fail(err)
		}
		p.floors[doc] = version
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return p, nil
}

func (p *durableProbe) add(doc, marker string, number int64, sent time.Time, inWindow bool) {
	p.mu.Lock()
	p.pending = append(p.pending, pendingMarker{doc: doc, marker: []byte(marker), number: number, sent: sent, inWindow: inWindow, floor: p.floors[doc]})
	p.mu.Unlock()
}

func (p *durableProbe) loop(ctx context.Context) {
	defer p.conn.Close(context.Background())
	t := time.NewTicker(10 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		p.mu.Lock()
		look := slices.Clone(p.pending)
		p.mu.Unlock()
		if len(look) == 0 {
			continue
		}
		batch := &pgx.Batch{}
		for _, m := range look {
			batch.Queue(durableProbeQuery, m.doc, m.floor, m.marker)
		}
		results := p.conn.SendBatch(ctx, batch)
		answers := make([]probeAnswer, len(look))
		for i := range look {
			if err := results.QueryRow().Scan(&answers[i].version, &answers[i].committed); err != nil {
				answers[i].version = -1
			}
		}
		_ = results.Close()
		if ctx.Err() != nil {
			return
		}
		p.settle(answers, time.Now())
	}
}

type probeAnswer struct {
	version   int64
	committed time.Time
}

func (p *durableProbe) settle(answers []probeAnswer, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	kept := p.pending[:0]
	for i, m := range p.pending {
		if i < len(answers) && answers[i].version >= 0 {
			if m.inWindow {
				ms := float64(answers[i].committed.Sub(m.sent)) / 1e6
				p.found = append(p.found, ms)
				p.foundByMarker[m.number] = ms
			}
			p.floors[m.doc] = max(p.floors[m.doc], answers[i].version)
			continue
		}
		if now.Sub(m.sent) > durableGiveUp {
			continue
		}
		kept = append(kept, m)
	}
	p.pending = kept
}

func (p *durableProbe) foundMs() []float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.found)
}

func (p *durableProbe) foundByMarkerMs() map[int64]float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.foundByMarker)
}
