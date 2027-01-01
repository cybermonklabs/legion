package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Scratch, not for merge: what gives the slot back after the blocker finished, when the controller's tick comes only once a day.
var wwtTune = func(cfg *config.Config) { cfg.ControllerWakeInterval = 24 * time.Hour }

func TestWWTRnd118(t *testing.T) {
	for _, events := range [][]string{{wwtZ, wwtT, wwtS, wwtN, wwtX, wwtX, wwtZ, wwtX}, {wwtT, wwtS, wwtN, wwtZ, wwtX}, {wwtT, wwtS, wwtN, wwtX}} {
		name := strings.Join(events, "-")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWWTRig(t, wwtOrder{name: "why-" + name, kind: 0})
			mark := 0
			for _, e := range events {
				mark = len(r.logs.String())
				r.wDo(e)
				r.wSettle()
			}
			slots := func() (held []record.Slot) {
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
					held, err = r.records.Slots(ctx, tx)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return held
			}
			began := r.clock.Now()
			wall := time.Now()
			said := func(when string) int {
				held := slots()
				t.Logf("WHY %s: %s: daemon clock +%s, wall +%s: %d slots, worker 1 launched %d times", name, when,
					r.clock.Now().Sub(began), time.Since(wall).Round(time.Millisecond), len(held), r.wLaunches())
				return len(held)
			}
			r.diagState("right after the last event")
			said("right after the last event")
			time.Sleep(5 * time.Second)
			said("after 5 s without the clock")
			for _, step := range []time.Duration{time.Second, 4 * time.Second, 10 * time.Second, 14 * time.Second, 2 * time.Second, 30 * time.Second,
				time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute} {
				r.clock.advance(step)
				time.Sleep(3 * time.Second)
				r.wSettle()
				r.diagState("after a step of " + step.String())
				if said("after a step of "+step.String()) == 2 && r.wLaunches() > 0 {
					break
				}
			}
			n := 0
			for line := range strings.Lines(r.logs.String()[mark:]) {
				if n++; n > 220 {
					break
				}
				fmt.Printf("WHYLOG %s: %.600s\n", name, strings.TrimSpace(line))
			}
		})
	}
}

func (r *wwtRig) diagState(when string) {
	r.t.Helper()
	w := r.workerClaims[0]
	held := r.claim(w.Token)
	r.t.Logf("WHY %s: claim %s stop %t pending %+v", when, held.State, held.StopHolds(), held.Pending)
	rows, err := r.pool.Query(r.ctx, `select id, kind, payload::text, attempts, next_at::text, coalesce(last_error, ''), lease_token from outbox where issue = $1 order by id`, w.Issue)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind, payload, next, lastError, lease string
		var attempts int
		if err := rows.Scan(&id, &kind, &payload, &attempts, &next, &lastError, &lease); err != nil {
			r.t.Fatal(err)
		}
		r.t.Logf("WHY %s: row %d %s attempts %d next %s lease %q error %.300q payload %.500s", when, id, kind, attempts, next, lease, lastError, payload)
	}
}
