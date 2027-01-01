package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Scratch diagnosis of INFRA-8609 (not for merge): why the retried worker of ex-B1:T-S and ex-T:T-S-N never starts.

func TestWWTDiag(t *testing.T) {
	for _, c := range []struct {
		name   string
		kind   int
		events []string
	}{
		{"B1-T-S-R-FA", 1, []string{wwtT, wwtS, wwtR, wwtFA}},
		{"T-T-S-N", 0, []string{wwtT, wwtS, wwtN}},
		{"B1-S-T-R-FA-control", 1, []string{wwtS, wwtT, wwtR, wwtFA}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newWWTRig(t, wwtOrder{name: "diag-" + c.name, kind: c.kind})
			mark := r.mark()
			for i, e := range c.events {
				if i == len(c.events)-1 {
					mark = r.mark()
				}
				r.trail = append(r.trail, e)
				r.wDo(e)
				r.wSettle()
			}
			r.wSettle()
			r.diag("after "+strings.Join(c.events, "-"), mark)
			for _, remedy := range []struct {
				name string
				do   func()
			}{
				{"three tick facts", func() {
					for range 3 {
						r.wDo(wwtX)
					}
				}},
				{"ten minutes of the clock", func() {
					r.clock.advance(10 * time.Minute)
					time.Sleep(3 * time.Second)
				}},
				{"another retry", func() { r.wDo(wwtR) }},
				{"the daemon starts again", func() { r.wDo(wwtZ) }},
				{"a stop and a retry", func() {
					r.wDo(wwtS)
					r.wDo(wwtR)
				}},
			} {
				mark := r.mark()
				remedy.do()
				r.wSettle()
				r.wSettle()
				launched := r.wLaunches()
				t.Logf("DIAG %s: after %s: worker 1 launched %d times", c.name, remedy.name, launched)
				if launched > 0 {
					r.diag("the remedy "+remedy.name+" started it", mark)
					return
				}
				r.diag("after the remedy "+remedy.name, mark)
			}
		})
	}
}

func (r *wwtRig) diag(when string, mark int) {
	r.t.Helper()
	key := r.workerClaims[0].Issue
	r.t.Logf("DIAG %s: %s", when, r.wSnap())
	if issue := r.recordOf(key); issue != nil {
		r.t.Logf("DIAG %s: record of %s: phase %s status %s dispatch %s generation %d handed %t releasedForWait %v running %+v",
			when, key, issue.Phase, issue.Status, issue.DispatchStatus, issue.Generation, issue.HandedOver, issue.ReleasedForWaitAt, issue.Running)
		full := fmt.Sprintf("%+v", *issue)
		r.t.Logf("DIAG %s: whole record: %.3000s", when, full)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		slots, err := r.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		r.t.Logf("DIAG %s: slots %+v", when, slots)
		return nil
	}); err != nil {
		r.t.Logf("DIAG %s: read the slots: %v", when, err)
	}
	if admission, err := json.Marshal(r.state().Admission); err == nil {
		r.t.Logf("DIAG %s: state admission %.4000s", when, admission)
	}
	rows, err := r.pool.Query(r.ctx, `select id, kind, payload::text, attempts, next_at, coalesce(last_error, ''), lease_token from outbox
		where issue = $1 order by id`, key)
	if err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	for rows.Next() {
		var id int64
		var kind, payload, lastError, lease string
		var attempts int
		var next time.Time
		if err := rows.Scan(&id, &kind, &payload, &attempts, &next, &lastError, &lease); err != nil {
			r.t.Fatalf("read the outbox: %v", err)
		}
		r.t.Logf("DIAG %s: row %d %s attempts %d next %s lease %q error %.300q payload %.600s", when, id, kind, attempts,
			next.UTC().Format(time.RFC3339), lease, lastError, payload)
	}
	rows.Close()
	logs := r.logs.String()
	if mark > len(logs) {
		mark = 0
	}
	shown := 0
	passes := 0
	for line := range strings.Lines(logs[mark:]) {
		if strings.Contains(line, `"admission: pass"`) {
			passes++
			continue
		}
		if !strings.Contains(line, "admission") && !strings.Contains(line, "slot") && !strings.Contains(line, "wait:") {
			continue
		}
		if shown < 60 {
			r.t.Logf("DIAG %s: log %.450s", when, strings.TrimSpace(line))
			shown++
		}
	}
	r.t.Logf("DIAG %s: %d admission passes in the log since the mark", when, passes)
	_ = record.WaitTimeCame
}
