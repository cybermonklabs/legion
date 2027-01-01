package core

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNATSExitWaitStopsItsUnusedDeadline(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		exit := NatsExitWait{Ctx: ctx, Expire: cancel}
		exit.Arm(time.Now().Add(time.Second))
		exit.Wait()
		if exitTimerRuns(&exit) {
			t.Fatal("the unused exit timer's worker remained after wait returned")
		}
		exit.Arm(time.Now())
		exit.Arm(time.Now().Add(time.Second))
		synctest.Sleep(2 * time.Second)
		synctest.Wait()
		if err := ctx.Err(); err != nil {
			t.Fatalf("a joined unused exit timer cancelled its context: %v", err)
		}
		if exitTimerRuns(&exit) {
			t.Fatal("arming after wait started another exit timer worker")
		}
	})
}

func TestNATSExitWaitExpiresAtItsDeadline(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		exit := NatsExitWait{Ctx: ctx, Expire: cancel}
		exit.Arm(time.Now().Add(time.Second))
		synctest.Sleep(time.Second - time.Nanosecond)
		synctest.Wait()
		if err := ctx.Err(); err != nil {
			t.Fatalf("the exit timer cancelled its context before its deadline: %v", err)
		}
		synctest.Sleep(time.Nanosecond)
		synctest.Wait()
		if err := ctx.Err(); err != context.Canceled {
			t.Fatalf("the exit timer's context at its deadline is %v, want cancelled", err)
		}
		exit.Wait()
		if exitTimerRuns(&exit) {
			t.Fatal("the expired exit timer's worker remained after wait returned")
		}
	})
}

func TestNATSExitWaitReplacesOnlyPendingDeadline(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var expired atomic.Int32
		exit := NatsExitWait{Ctx: ctx, Expire: func() {
			expired.Add(1)
			cancel()
		}}
		started := time.Now()
		exit.Arm(started.Add(time.Second))
		synctest.Sleep(time.Second / 2)
		exit.Arm(started.Add(2 * time.Second))
		synctest.Sleep(time.Second / 2)
		synctest.Wait()
		if err := ctx.Err(); err != nil {
			t.Fatalf("the replaced exit deadline cancelled its context: %v", err)
		}
		synctest.Sleep(time.Second - time.Nanosecond)
		synctest.Wait()
		if err := ctx.Err(); err != nil {
			t.Fatalf("the replacement exit timer cancelled its context early: %v", err)
		}
		synctest.Sleep(time.Nanosecond)
		synctest.Wait()
		if err := ctx.Err(); err != context.Canceled {
			t.Fatalf("the replacement exit timer's context at its deadline is %v, want cancelled", err)
		}
		exit.Wait()
		if got := expired.Load(); got != 1 {
			t.Fatalf("the replaced exit timer expired %d times, want once", got)
		}
		if exitTimerRuns(&exit) {
			t.Fatal("a replaced exit timer worker remained after wait returned")
		}
	})
}

func TestNATSExitWaitJoinsEveryFiredExpiry(t *testing.T) {
	t.Parallel()
	for _, rearm := range []bool{false, true} {
		name := "one fired expiry"
		if rearm {
			name = "rearm while an earlier expiry is running"
		}
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				started, release := make(chan struct{}, 2), make(chan struct{})
				defer close(release)
				var completed atomic.Int32
				exit := NatsExitWait{Ctx: ctx, Expire: func() {
					started <- struct{}{}
					<-release
					cancel()
					completed.Add(1)
				}}
				exit.Arm(time.Now().Add(time.Second))
				synctest.Sleep(time.Second)
				synctest.Wait()
				select {
				case <-started:
				default:
					t.Fatal("the exit timer had not started its expiry at its deadline")
				}
				want := int32(1)
				if rearm {
					exit.Arm(time.Now().Add(time.Second))
					synctest.Sleep(time.Second)
					synctest.Wait()
					select {
					case <-started:
					default:
						t.Fatal("the rearmed timer did not expire while its earlier expiry was held")
					}
					want = 2
				}
				waited := make(chan struct{})
				go func() { exit.Wait(); close(waited) }()
				synctest.Wait()
				select {
				case <-waited:
					t.Fatal("the exit timer wait returned while its expiry was held")
				default:
				}
				if err := ctx.Err(); err != nil {
					t.Fatalf("the held expiry completed its context effect: %v", err)
				}
				for done := int32(1); done <= want; done++ {
					release <- struct{}{}
					synctest.Wait()
					if got := completed.Load(); got != done {
						t.Fatalf("released %d exit expiries but %d completed", done, got)
					}
					if done < want {
						select {
						case <-waited:
							t.Fatal("the exit timer wait missed an earlier held expiry")
						default:
						}
					}
				}
				testwait.Receive(t, "the exit timer wait to join every expiry", waited)
				if err := ctx.Err(); err != context.Canceled {
					t.Fatalf("the joined exit timer's context is %v, want cancelled", err)
				}
				if exitTimerRuns(&exit) {
					t.Fatal("a fired exit timer worker remained after wait returned")
				}
			})
		})
	}
}

func TestNATSExitWaitConcurrentWaitAndRearmJoinFiredExpiry(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		var expired, completed atomic.Int32
		exit := NatsExitWait{Ctx: ctx, Expire: func() {
			if expired.Add(1) == 1 {
				close(started)
				<-release
			}
			cancel()
			completed.Add(1)
		}}
		exit.Arm(time.Now().Add(time.Second))
		synctest.Sleep(time.Second)
		synctest.Wait()
		select {
		case <-started:
		default:
			t.Fatal("the original exit expiry had not started at its deadline")
		}
		race := make(chan struct{})
		waited, armed := make(chan struct{}, 2), make(chan struct{}, 2)
		deadline := time.Now().Add(time.Second)
		for range 2 {
			go func() {
				<-race
				exit.Wait()
				waited <- struct{}{}
			}()
			go func() {
				<-race
				for range 16 {
					exit.Arm(deadline)
					exit.Arm(time.Time{})
				}
				armed <- struct{}{}
			}()
		}
		close(race)
		synctest.Wait()
		if got := len(armed); got != 2 {
			t.Fatalf("%d concurrent arm callers completed, want both", got)
		}
		if got := len(waited); got != 0 {
			t.Fatalf("%d exit waiters returned while the original expiry was held", got)
		}
		if got := expired.Load(); got != 1 {
			t.Fatalf("concurrent rearm started %d expiries, want only the original", got)
		}
		if got := completed.Load(); got != 0 {
			t.Fatalf("%d exit expiries completed before the original was released", got)
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("concurrent rearm completed the held context effect: %v", err)
		}
		if !exitTimerRuns(&exit) {
			t.Fatal("the original held expiry was no longer counted")
		}
		release <- struct{}{}
		for range 2 {
			testwait.Receive(t, "each concurrent exit wait to join the original expiry", waited)
		}
		if got := completed.Load(); got != 1 {
			t.Fatalf("the joined exit expiry completed %d times, want once", got)
		}
		if exitTimerRuns(&exit) {
			t.Fatal("a timer worker remained after both concurrent exit waits returned")
		}
		exit.Wait()
		exit.Wait()
		exit.Arm(time.Time{})
		exit.Arm(time.Now())
		exit.Arm(time.Now().Add(time.Second))
		synctest.Sleep(2 * time.Second)
		synctest.Wait()
		if got := expired.Load(); got != 1 {
			t.Fatalf("arming after repeated waits started %d expiries, want only the original", got)
		}
		if got := completed.Load(); got != 1 {
			t.Fatalf("arming after repeated waits completed %d expiries, want once", got)
		}
		if err := ctx.Err(); err != context.Canceled {
			t.Fatalf("the joined original expiry left context error %v, want cancelled", err)
		}
		if exitTimerRuns(&exit) {
			t.Fatal("arming after repeated waits left a timer worker running")
		}
	})
}

func TestNATSExitWaitKeepsNonfutureDeadlineBehavior(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"zero", "now", "past"} {
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				exit := NatsExitWait{Ctx: ctx, Expire: cancel}
				var deadline time.Time
				want := error(nil)
				switch name {
				case "now":
					deadline = time.Now()
					want = context.Canceled
				case "past":
					deadline = time.Now().Add(-time.Second)
					want = context.Canceled
				}
				exit.Arm(deadline)
				if err := ctx.Err(); err != want {
					t.Fatalf("arming a %s exit deadline left context error %v, want %v", name, err, want)
				}
				if exitTimerRuns(&exit) {
					t.Fatal("a nonfuture exit deadline started an asynchronous worker")
				}
				exit.Wait()
			})
		})
	}
}

func TestNATSExitWaitRefusesExpiryAfterWorkerStop(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		exit := NatsExitWait{Ctx: ctx, Expire: cancel}
		exit.timerWork.Stop()
		exit.Arm(time.Now().Add(time.Second))
		synctest.Sleep(time.Second)
		synctest.Wait()
		if err := ctx.Err(); err != nil {
			t.Fatalf("a refused exit timer worker cancelled its context: %v", err)
		}
		exit.Wait()
		if exitTimerRuns(&exit) {
			t.Fatal("a refused exit timer worker remained after wait returned")
		}
	})
}

func TestNATSExitTimerStopPreservesDueUnreceivedExpiry(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		elapsed    time.Duration
		wantExpire bool
	}{
		{name: "unused future", elapsed: time.Second - time.Nanosecond},
		{name: "due but unreceived", elapsed: time.Second, wantExpire: true},
		{name: "past due but unreceived", elapsed: time.Second + time.Nanosecond, wantExpire: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				started, release := make(chan struct{}), make(chan struct{})
				defer close(release)
				var completed atomic.Bool
				timer := &natsExitTimer{
					timer:    time.NewTimer(time.Second),
					deadline: time.Now().Add(time.Second),
					stopped:  make(chan bool, 1),
				}
				exit := NatsExitWait{Ctx: ctx, timer: timer, Expire: func() {
					close(started)
					<-release
					cancel()
					completed.Store(true)
				}}
				synctest.Sleep(tt.elapsed)
				timer.stop()
				if !exit.timerWork.Go(func() { timer.run(exit.Expire) }) {
					t.Fatal("the exit owner refused its initial timer worker")
				}
				synctest.Wait()
				select {
				case <-started:
					if !tt.wantExpire {
						t.Fatal("stopping an unused future timer started expiry")
					}
				default:
					if tt.wantExpire {
						t.Fatal("stopping a due timer suppressed its unreceived expiry")
					}
				}
				if err := ctx.Err(); err != nil {
					t.Fatalf("the held or prevented expiry cancelled its context: %v", err)
				}
				if tt.wantExpire {
					waited := make(chan struct{})
					go func() { exit.Wait(); close(waited) }()
					synctest.Wait()
					select {
					case <-waited:
						t.Fatal("the exit timer wait returned while its due expiry was held")
					default:
					}
					release <- struct{}{}
					testwait.Receive(t, "the due exit timer's actual worker return", waited)
					if !completed.Load() {
						t.Fatal("the joined due expiry did not complete its effect")
					}
					if err := ctx.Err(); err != context.Canceled {
						t.Fatalf("the due exit timer's context is %v, want cancelled", err)
					}
				} else {
					if exitTimerRuns(&exit) {
						t.Fatal("a prevented exit timer's worker did not return")
					}
					exit.Wait()
					synctest.Sleep(time.Second)
					synctest.Wait()
					if err := ctx.Err(); err != nil {
						t.Fatalf("a prevented exit timer expired later: %v", err)
					}
				}
				if exitTimerRuns(&exit) {
					t.Fatal("the stopped exit timer's worker remained after wait returned")
				}
			})
		})
	}
}

func exitTimerRuns(exit *NatsExitWait) bool {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return exit.timerWork.WaitContext(ended) != nil
}
