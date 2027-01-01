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

func TestWWTSlotWhy(t *testing.T) {
	for _, events := range [][]string{{wwtT, wwtS, wwtR, wwtFA}, {wwtT, wwtFA}, {wwtS, wwtR, wwtFA}} {
		name := strings.Join(events, "-")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWWTRig(t, wwtOrder{name: "why-" + name, kind: 1})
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
			said("right after the last event")
			time.Sleep(5 * time.Second)
			said("after 5 s without the clock")
			for _, step := range []time.Duration{time.Second, 4 * time.Second, 10 * time.Second, 14 * time.Second, 2 * time.Second, 30 * time.Second,
				time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute} {
				r.clock.advance(step)
				time.Sleep(3 * time.Second)
				r.wSettle()
				if said("after a step of "+step.String()) == 2 {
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
