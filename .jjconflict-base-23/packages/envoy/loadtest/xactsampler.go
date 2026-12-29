package main

import (
	"cmp"
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type xactRow struct {
	pid    int32
	xact   time.Time
	hasXID bool
	state  string
	query  string
}

type xactSample struct {
	at   time.Time
	rows []xactRow
}

const xactSamplerQuery = `
select pid, xact_start, backend_xid is not null, coalesce(state, ''), coalesce(left(query, 80), '')
from pg_stat_activity
where datname = $1 and backend_type = 'client backend' and xact_start is not null and pid <> pg_backend_pid()`

const defaultXactInterval = 10 * time.Millisecond

const xactLongest = 5

type xactSampler struct {
	tr     *xactTracker
	errors int
}

func (p *xactSampler) loop(ctx context.Context, url, db string, from, to time.Time, lg *log.Logger) {
	var rows []xactRow
	p.errors = pollPG(ctx, url, from, to, p.tr.interval, "xactsampler", lg, func(ctx context.Context, conn *pgx.Conn) error {
		at := time.Now()
		res, err := conn.Query(ctx, xactSamplerQuery, db)
		if err != nil {
			return err
		}
		defer res.Close()
		rows = rows[:0]
		for res.Next() {
			var r xactRow
			if err := res.Scan(&r.pid, &r.xact, &r.hasXID, &r.state, &r.query); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		if err := res.Err(); err != nil {
			return err
		}
		p.tr.add(xactSample{at: at, rows: rows})
		return nil
	})
}

type xactKey struct {
	pid   int32
	start int64
}

type xactTrack struct {
	start              time.Time
	last               time.Time
	held               bool
	firstXID, lastXID  time.Time
	idleXID, idleNoXID int
	query              string
	seen               int
}

type xactTracker struct {
	interval    time.Duration
	samples     int
	first, last time.Time
	live        map[xactKey]*xactTrack
	ended       []*xactTrack
}

func newXactTracker(interval time.Duration) *xactTracker {
	return &xactTracker{interval: interval, live: map[xactKey]*xactTrack{}}
}

func (t *xactTracker) add(s xactSample) {
	t.samples++
	if t.samples == 1 {
		t.first = s.at
	}
	t.last = s.at
	for _, r := range s.rows {
		k := xactKey{r.pid, r.xact.UnixNano()}
		x := t.live[k]
		if x == nil {
			x = &xactTrack{start: r.xact}
			t.live[k] = x
		}
		x.last, x.query, x.seen = s.at, r.query, t.samples
		if r.hasXID {
			if !x.held {
				x.held, x.firstXID = true, s.at
			}
			x.lastXID = s.at
		}
		if r.state == "idle in transaction" {
			if r.hasXID {
				x.idleXID++
			} else {
				x.idleNoXID++
			}
		}
	}
	for k, x := range t.live {
		if x.seen == t.samples {
			continue
		}
		delete(t.live, k)
		if x.held {
			t.ended = append(t.ended, x)
		}
	}
}

type xactSummary struct {
	IntervalMs          float64     `json:"interval_ms"`
	Samples             int         `json:"samples"`
	Errors              int         `json:"errors"`
	SamplesPerS         float64     `json:"samples_per_s"`
	XIDHolders          int         `json:"xid_holders"`
	CommittedEvents     int         `json:"committed_events"`
	XIDHoldMs           stat        `json:"xid_hold_ms"`
	XactMs              stat        `json:"xact_ms"`
	IdleInXactWithXIDMs stat        `json:"idle_in_xact_with_xid_ms"`
	IdleInXactNoXIDMs   stat        `json:"idle_in_xact_without_xid_ms"`
	LongestXIDHolders   []xidHolder `json:"longest_xid_holders"`
}

type xidHolder struct {
	HoldMs float64 `json:"xid_hold_ms"`
	XactMs float64 `json:"xact_ms"`
	Query  string  `json:"last_query"`
}

func (t *xactTracker) summary(failedReads, committedEvents int) xactSummary {
	out := xactSummary{IntervalMs: durMs(t.interval), Samples: t.samples, Errors: failedReads, CommittedEvents: committedEvents,
		LongestXIDHolders: []xidHolder{}}
	if span := t.last.Sub(t.first); t.samples > 1 && span > 0 {
		out.SamplesPerS = float64(t.samples-1) / span.Seconds()
	}
	holders := make([]xidHolder, len(t.ended))
	var hold, xact, idleXID, idleNoXID []float64
	for i, x := range t.ended {
		holders[i] = xidHolder{HoldMs: durMs(x.lastXID.Sub(x.firstXID) + t.interval), XactMs: durMs(x.last.Sub(x.start)),
			Query: strings.Join(strings.Fields(x.query), " ")}
		hold = append(hold, holders[i].HoldMs)
		xact = append(xact, holders[i].XactMs)
		idleXID = append(idleXID, durMs(time.Duration(x.idleXID)*t.interval))
		idleNoXID = append(idleNoXID, durMs(time.Duration(x.idleNoXID)*t.interval))
	}
	out.XIDHolders = len(holders)
	out.XIDHoldMs, out.XactMs = mkStat(hold), mkStat(xact)
	out.IdleInXactWithXIDMs, out.IdleInXactNoXIDMs = mkStat(idleXID), mkStat(idleNoXID)
	slices.SortFunc(holders, func(a, b xidHolder) int {
		return cmp.Or(cmp.Compare(b.HoldMs, a.HoldMs), cmp.Compare(b.XactMs, a.XactMs), strings.Compare(a.Query, b.Query))
	})
	out.LongestXIDHolders = append(out.LongestXIDHolders, holders[:min(xactLongest, len(holders))]...)
	return out
}

func durMs(d time.Duration) float64 { return float64(d) / 1e6 }
