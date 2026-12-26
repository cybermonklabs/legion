package intake

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const wakeLaneProjectSubject = "notifications.legion.capture.wake"

func publishOwnWake(t *testing.T, js jetstream.JetStream, subject, id, session string) *jetstream.PubAck {
	t.Helper()
	return publish(t, js, subject, envelopeJSON(t, id, "envoy", fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":1793610000000}`, session)))
}

func ownSessionsHandler(own ...string) Handler {
	return ownSessionsReporting(nil, own...)
}

func ownSessionsReporting(applied chan<- string, own ...string) Handler {
	return handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		wake := fact.(ListenerWake)
		if applied != nil {
			applied <- wake.Report
		}
		if slices.Contains(own, wake.Session) {
			return Result{WakeReached: wake.Session}, nil
		}
		return Result{}, nil
	})
}

func requireNoFurtherWake(t *testing.T, applied <-chan string, what string) {
	t.Helper()
	select {
	case got := <-applied:
		t.Fatalf("%s: the daemon applied %q as well", what, got)
	default:
	}
}

// The listener's half of each row: restore mode stores both copies of a cut project's wake, and
// restore mode off stores the project copy alone
// (TestRestoreModeStoresTheSharedCopyOfEachWakeTheCutWouldStoreOnItsProjectLaneAlone in the
// listener's package). Here the daemon reads what the listener stored.
func TestAfterARestoreBelowTheBoundaryRestoreModeDeliversEachWakeOnceAndWithoutItTheWakeIsLost(t *testing.T) {
	t.Parallel()
	for _, restoreMode := range []bool{true, false} {
		t.Run(fmt.Sprintf("restore mode %t", restoreMode), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js := testnats.InProcessJetStream(t)
			stream := testnats.CreateStream(t, js, wakeTestConfig())
			pool := migratedPool(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
			var boundary *jetstream.PubAck
			for i := range 5 {
				boundary = publishOwnWake(t, js, wakeLaneProjectSubject, fmt.Sprintf("before-the-restore-%d", i), "own-old")
			}
			record := wakeTestRecord(boundary.Sequence)
			record.Private = false
			writeWakeTrustRecord(t, spec.WakeTrustFile, record)
			openIntake(t, js, pool, spec).Close()

			// A restore that keeps the stream's ID, from a copy older than the boundary.
			if err := js.DeleteStream(ctx, notificationStream); err != nil {
				t.Fatal(err)
			}
			stream = testnats.CreateStream(t, js, wakeTestConfig())
			applied := make(chan string, 16)
			readers := openIntake(t, js, pool, spec)
			defer runConsumers(t, readers, ownSessionsReporting(applied, "own"))()

			if restoreMode {
				publishOwnWake(t, js, legionWakeSubject, "after-the-restore", "own")
			}
			project := publishOwnWake(t, js, wakeLaneProjectSubject, "after-the-restore", "own")
			if project.Sequence > boundary.Sequence {
				t.Fatalf("the wake's project copy is at %d, want it at or below the boundary %d", project.Sequence, boundary.Sequence)
			}
			if restoreMode {
				requireWakeTestFact(t, applied, "after-the-restore")
			}

			for i := 0; ; i++ {
				info, err := stream.Info(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if info.State.LastSeq > boundary.Sequence {
					break
				}
				publishOwnWake(t, js, legionWakeSubject+".filler", fmt.Sprintf("filler-%d", i), "nobody")
			}
			testwait.Eventually(t, "the daemon to read its project lane past the boundary again", func() bool {
				return readers.WakeLanes(time.Now()).ProjectLane == wakeTestProject
			})
			live := publishOwnWake(t, js, wakeLaneProjectSubject, "past-the-boundary", "own")
			assertAcknowledgedThrough(t, stream, wakeTestProject, live)
			requireWakeTestFact(t, applied, "past-the-boundary")
			if restoreMode {
				requireNoFurtherWake(t, applied, "the wake after the restore, applied once from its shared copy")
				return
			}
			requireNoFurtherWake(t, applied, "restore mode off: the wake after the restore had its project copy alone, at or below the boundary, so it is lost")
		})
	}
}

func TestAFirstStartWithItsBoundaryReadsItsProjectLaneAndWithoutOneKeepsTheSharedLaneAlone(t *testing.T) {
	t.Parallel()
	for _, mounted := range []bool{true, false} {
		t.Run(fmt.Sprintf("boundary mounted %t", mounted), func(t *testing.T) {
			t.Parallel()
			js := testnats.InProcessJetStream(t)
			stream := testnats.CreateStream(t, js, wakeTestConfig())
			pool := migratedPool(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
			boundary := publishOwnWake(t, js, wakeLaneProjectSubject, "before-the-first-start", "own")
			if mounted {
				record := wakeTestRecord(boundary.Sequence)
				record.Private = false
				writeWakeTrustRecord(t, spec.WakeTrustFile, record)
			}
			applied := make(chan string, 16)
			readers := openIntake(t, js, pool, spec)
			defer runConsumers(t, readers, ownSessionsReporting(applied, "own"))()

			if !mounted {
				if gate := readers.WakeLanes(time.Now()).Gate; gate.Verdict != WakeLaneGateUnknown {
					t.Fatalf("a first start with no boundary reads the gate %q (%s), want unknown, which keeps the project off the cut", gate.Verdict, gate.Reason)
				}
				shared := publishOwnWake(t, js, legionWakeSubject, "kept-shared", "own")
				assertAcknowledgedThrough(t, stream, wakeTestShared, shared)
				requireWakeTestFact(t, applied, "kept-shared")
				requireProjectWakeAbsent(t, stream)
				return
			}
			testwait.Eventually(t, "the daemon to read its project lane", func() bool {
				return !readers.WakeLanes(time.Now()).ReadingBothSince.IsZero()
			})
			joined := publishOwnWake(t, js, wakeLaneProjectSubject, "on-its-lane-alone", "own")
			assertAcknowledgedThrough(t, stream, wakeTestProject, joined)
			requireWakeTestFact(t, applied, "on-its-lane-alone")
			if reading := readers.WakeLanes(time.Now()); reading.OwnLaneApplied != 1 || reading.ProjectLane != wakeTestProject {
				t.Fatalf("the first start read %+v, want its project lane %s with one own-lane wake", reading, wakeTestProject)
			}
		})
	}
}

func missSessions(reading WakeLaneReading) []string {
	sessions := make([]string, 0, len(reading.Misses))
	for _, miss := range reading.Misses {
		sessions = append(sessions, miss.Session)
	}
	slices.Sort(sessions)
	return sessions
}

func tickThrough(lanes *wakeLanes, from, to time.Time) {
	for at := from.Add(wakeLaneTick); !at.After(to); at = at.Add(wakeLaneTick) {
		lanes.tick(at)
	}
}

func TestASharedOnlyWakeForAnOwnSessionCountsOneMissNamingItsSessionAndAWakeWithBothCopiesNone(t *testing.T) {
	t.Parallel()
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	boundary := publishOwnWake(t, js, wakeLaneProjectSubject, "before-the-boundary", "own-old")
	record := wakeTestRecord(boundary.Sequence)
	record.Private = false
	writeWakeTrustRecord(t, spec.WakeTrustFile, record)
	readers := openIntake(t, js, pool, spec)
	defer runConsumers(t, readers, ownSessionsHandler("own-shared-only", "own-both"))()
	testwait.Eventually(t, "the daemon to read its project lane", func() bool {
		return !readers.WakeLanes(time.Now()).ReadingBothSince.IsZero()
	})

	publishOwnWake(t, js, legionWakeSubject, "shared-only", "own-shared-only")
	publishOwnWake(t, js, legionWakeSubject, "both-copies", "own-both")
	foreign := publishOwnWake(t, js, legionWakeSubject, "another-daemons", "another-daemons-session")
	assertAcknowledgedThrough(t, stream, wakeTestShared, foreign)
	read := time.Now()
	if reading := readers.WakeLanes(read); reading.ProjectLane != wakeTestProject {
		t.Fatalf("the daemon reads the project lane %q, want %s", reading.ProjectLane, wakeTestProject)
	}
	tickThrough(readers.lanes, read, read.Add(time.Minute))
	if reading := readers.WakeLanes(read.Add(time.Minute)); len(reading.Misses) != 0 || reading.SharedOnlyMisses != 0 {
		t.Fatalf("a minute after the shared copies, within the %s window, the daemon counts %d misses %v, want none yet",
			SharedOnlyMissWindow, reading.SharedOnlyMisses, reading.Misses)
	}

	projectCopy := publishOwnWake(t, js, wakeLaneProjectSubject, "both-copies", "own-both")
	assertAcknowledgedThrough(t, stream, wakeTestProject, projectCopy)
	past := read.Add(time.Minute + SharedOnlyMissWindow)
	tickThrough(readers.lanes, read.Add(time.Minute), past)
	reading := readers.WakeLanes(past)
	if got := missSessions(reading); !slices.Equal(got, []string{"own-shared-only"}) || reading.SharedOnlyMisses != 1 {
		t.Fatalf("past the window the daemon counts %d misses naming %v, want one naming own-shared-only: a wake with both copies of one event identity counts none, and another daemon's session none",
			reading.SharedOnlyMisses, got)
	}
	if reading.OwnLaneApplied != 1 {
		t.Errorf("own-lane applied count %d, want 1: the wake of own-both came on the project lane", reading.OwnLaneApplied)
	}
	if miss := reading.Misses[0]; miss.EventID != "shared-only" {
		t.Errorf("the miss names event %q, want shared-only", miss.EventID)
	}
}

func TestTheWakeWatcherCountsAMissWhenTheProjectCopyArrivesTooLate(t *testing.T) {
	t.Parallel()
	const firstTickAfterDeadline = 15*time.Minute + 15*time.Second
	for _, row := range []struct {
		name   string
		copyAt time.Duration
		want   int
	}{
		{"copy-at-14m55s", 14*time.Minute + 55*time.Second, 0},
		{"no-copy", 0, 1},
		{"copy-at-15m20s-after-tick", 15*time.Minute + 20*time.Second, 1},
		{"copy-at-15m05s-before-tick", 15*time.Minute + 5*time.Second, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				logs := &lockedBuffer{}
				c := &Consumers{spec: consumerSpec(logs), lanes: newWakeLanes()}
				c.lanes.reading(wakeTestProject, time.Now())
				go c.watchWakeLanes(ctx)
				synctest.Wait()

				// Apply the shared copy halfway between watcher ticks.
				time.Sleep(15 * time.Second)
				run := consumerRun{spec: c.spec, lanes: c.lanes, projectWake: &projectWake{}}
				wake := decodedMessage{Source: "envoy", EventID: "boundary-wake", Fact: ListenerWake{Kind: ListenerWakeAgent, Session: "own"}}
				run.noteWake(legionWakeSubject, wake, "own", true)
				if row.copyAt != 0 {
					timer := time.AfterFunc(row.copyAt, func() {
						run.noteWake(wakeLaneProjectSubject, wake, "", false)
					})
					defer timer.Stop()
				}

				time.Sleep(firstTickAfterDeadline - time.Second)
				synctest.Wait()
				const missLine = "intake: shared-only wake miss"
				if got := strings.Count(logs.String(), missLine); got != 0 {
					t.Fatalf("before the first tick after the deadline: got %d miss log lines, want 0", got)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				atTick := strings.Count(logs.String(), missLine)

				time.Sleep(time.Minute)
				synctest.Wait()
				misses := c.WakeLanes(time.Now()).SharedOnlyMisses
				lines := strings.Count(logs.String(), missLine)
				t.Logf("misses = %d; miss log lines at first tick = %d, after later ticks = %d", misses, atTick, lines)
				if misses != row.want || atTick != row.want || lines != row.want {
					t.Fatalf("want %d misses and %d miss log lines at and after the first tick past the deadline", row.want, row.want)
				}
			})
		})
	}
}

func TestTheWakeLaneGateRefusesAStoppedDaemonAndAPlantedMissAndPassesAHealthyOne(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	day := func(lanes *wakeLanes, from time.Time, through time.Duration, gapAt, gap time.Duration) time.Time {
		at := from
		for elapsed := time.Duration(0); elapsed <= through; elapsed += wakeLaneTick {
			if gap > 0 && elapsed == gapAt {
				at = at.Add(gap)
			}
			at = at.Add(wakeLaneTick)
			lanes.tick(at)
		}
		return at
	}
	healthy := func() *wakeLanes {
		lanes := newWakeLanes()
		lanes.reading(wakeTestProject, start)
		lanes.sharedApplied("envoy\x00own-1", "ses-own", start.Add(time.Hour))
		lanes.projectCopy("envoy\x00own-1", "", false, start.Add(time.Hour+time.Second))
		return lanes
	}
	for _, row := range []struct {
		name    string
		lanes   func() (*wakeLanes, time.Time)
		verdict string
		reason  string
	}{
		{"healthy: up and reading both lanes all window, one own-lane wake, no miss", func() (*wakeLanes, time.Time) {
			lanes := healthy()
			return lanes, day(lanes, start, WakeLaneGateWindow, 0, 0)
		}, WakeLaneGatePass, ""},
		{"stopped inside the window, with no miss", func() (*wakeLanes, time.Time) {
			lanes := healthy()
			return lanes, day(lanes, start, WakeLaneGateWindow, 12*time.Hour, 10*time.Minute)
		}, WakeLaneGateRefused, "reading both lanes only since"},
		{"started again inside the window", func() (*wakeLanes, time.Time) {
			lanes := newWakeLanes()
			restarted := start.Add(20 * time.Hour)
			lanes.reading(wakeTestProject, restarted)
			lanes.sharedApplied("envoy\x00own-1", "ses-own", restarted.Add(time.Minute))
			lanes.projectCopy("envoy\x00own-1", "", false, restarted.Add(time.Minute))
			return lanes, day(lanes, restarted, 5*time.Hour, 0, 0)
		}, WakeLaneGateRefused, "reading both lanes only since"},
		{"a planted shared-only miss", func() (*wakeLanes, time.Time) {
			lanes := healthy()
			lanes.sharedApplied("envoy\x00planted", "ses-planted", start.Add(6*time.Hour))
			return lanes, day(lanes, start, WakeLaneGateWindow, 0, 0)
		}, WakeLaneGateRefused, "ses-planted"},
		{"quiet: no wake for its own sessions on its project lane", func() (*wakeLanes, time.Time) {
			lanes := newWakeLanes()
			lanes.reading(wakeTestProject, start)
			return lanes, day(lanes, start, WakeLaneGateWindow, 0, 0)
		}, WakeLaneGateRefused, "send one of its sessions a real wake"},
		{"no project lane read", func() (*wakeLanes, time.Time) {
			lanes := newWakeLanes()
			return lanes, day(lanes, start, WakeLaneGateWindow, 0, 0)
		}, WakeLaneGateUnknown, "reads no project wake lane"},
	} {
		t.Run(row.name, func(t *testing.T) {
			lanes, now := row.lanes()
			reading := lanes.read(now)
			if reading.Gate.Verdict != row.verdict || !strings.Contains(reading.Gate.Reason, row.reason) {
				t.Fatalf("the gate reads %q (%s), want %q naming %q; reading %+v", reading.Gate.Verdict, reading.Gate.Reason, row.verdict, row.reason, reading)
			}
			if row.verdict == WakeLaneGatePass && reading.OwnLaneApplied != 1 {
				t.Errorf("the passing gate prints an own-lane applied count of %d, want 1", reading.OwnLaneApplied)
			}
		})
	}
}
