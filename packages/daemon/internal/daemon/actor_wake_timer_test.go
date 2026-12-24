package daemon

import (
	"context"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
)

func TestActorWakeTimerCompletesIdlePasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		var passes, gauges []time.Duration
		go runWakeTicker(ctx, wakeInterval(true, 0), func(bool) {
			passes = append(passes, time.Since(start))
		}, func() { gauges = append(gauges, time.Since(start)) })
		synctest.Wait()
		for step := 1; step <= 4; step++ {
			time.Sleep(15 * time.Second)
			synctest.Wait()
			if len(gauges) != step {
				t.Fatalf("completed passes at %v = %v, want %d", time.Since(start), gauges, step)
			}
		}
		want := []time.Duration{15 * time.Second, 30 * time.Second, 45 * time.Second, 60 * time.Second}
		if !reflect.DeepEqual(passes, want) || !reflect.DeepEqual(gauges, want) {
			t.Fatalf("passes=%v gauge=%v, want %v", passes, gauges, want)
		}
	})
}

func TestActorWakeTimerDoesNotStampBlockedPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		blocked := make(chan struct{})
		var stamp time.Time
		go runWakeTicker(ctx, wakeInterval(true, 0), func(first bool) {
			if !first {
				<-blocked
			}
		}, func() { stamp = time.Now() })
		synctest.Wait()
		time.Sleep(15 * time.Second)
		synctest.Wait()
		if age := time.Since(stamp); age < 0 || age >= 15*time.Second {
			t.Fatalf("first completed pass has gauge age %v", age)
		}
		time.Sleep(121 * time.Second)
		synctest.Wait()
		if age := time.Since(stamp); age <= 120*time.Second {
			t.Fatalf("blocked loop gauge age = %v, want > 120s", age)
		}
		cancel()
		close(blocked)
	})
}
