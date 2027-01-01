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

func TestWWTFreshWhy(t *testing.T) {
	for _, events := range [][]string{{wwtS, wwtR}, {wwtS, wwtRF}, {wwtS, wwtX, wwtRF}, {wwtS, wwtX, wwtR}, {wwtX, wwtS, wwtRF}} {
		name := strings.Join(events, "-")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWWTRig(t, wwtOrder{name: "fresh-" + name, kind: 1})
			slots := func(when string) {
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					held, err := r.records.Slots(ctx, tx)
					t.Logf("WHY %s: %s: %d slots %+v, launched %d, released for wait %v", name, when, len(held), held, r.wLaunches(), r.recordOf(r.workerClaims[0].Issue).ReleasedForWaitAt)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			slots("at the start")
			mark := 0
			for _, e := range events {
				mark = len(r.logs.String())
				r.wDo(e)
				slots("right after " + e)
				r.diagState("right after " + e)
				r.wSettle()
				slots("settled after " + e)
			}
			r.diagState("at the end")
			n := 0
			for line := range strings.Lines(r.logs.String()[mark:]) {
				if n++; n > 120 {
					break
				}
				fmt.Printf("WHYLOG %s: %.700s\n", name, strings.TrimSpace(line))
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
