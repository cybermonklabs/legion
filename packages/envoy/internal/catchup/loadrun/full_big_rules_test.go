//go:build catchupload

package loadrun

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestFullTwice has three times near their bound of a second, one of which may lie there by design, and one far below it.
func TestFullTwice(t *testing.T) {
	r := fullRulesRun(t)
	for _, got := range []float64{0.9, 1.1, 0.3} {
		r.atMost("1", "a time", got, 1, "s")
	}
	from := time.Now()
	seen := &fullSeen{lost: []fullLostText{{1, 5, 5, fullSeconds(from, 1)}}, received: []fullReceived{{session: 1, message: 5, number: 5, stored: fullSeconds(from, 1), got: fullSeconds(from, 90), how: "read"}}}
	r.judgeLost("rules", seen, from, fullSeconds(from, 60), 92*time.Second)
	if judged, broken, twice := r.count(); judged != 4 || broken != 1 || twice != 2 {
		t.Errorf("%d bounds are judged, %d do not hold and %d have to run twice, want 4, 1 and 2: %+v", judged, broken, twice, r.checks)
	}
}

// TestFullHeldUp gives one session six copies, a second one a copy at the same time, and has the answer to the receipt of
// the second copy lost.
func TestFullHeldUp(t *testing.T) {
	r := fullRulesRun(t)
	from := time.Now()
	drawn := func(session int, number uint64) bool {
		lost, _ := fullLot("receipt", r.c.name(session), number, r.c.Lose)
		return lost
	}
	dropped := uint64(10)
	for !drawn(1, dropped) {
		dropped++
	}
	// The numbers beside it that the lot does not draw.
	sound := []uint64{}
	for next := dropped + 1; len(sound) < 9; next++ {
		if !drawn(1, next) && !drawn(2, next) {
			sound = append(sound, next)
		}
	}
	seen := &fullSeen{lost: []fullLostText{{1, sound[4], sound[4], from}}}
	add := func(session int, number uint64, got, confirmed float64) {
		each := fullReceived{session: session, message: number, number: number, logged: fullSeconds(from, got), got: fullSeconds(from, got)}
		if confirmed != 0 {
			each.confirmed = fullSeconds(from, confirmed)
		}
		seen.received = append(seen.received, each)
	}
	add(1, sound[0], 0.5, 0.51)
	add(1, dropped, 1, 3.01)
	add(1, sound[1], 2, 3.02)
	add(1, sound[2], 3.015, 3.03)
	add(1, sound[3], 3.5, 3.51)
	// Its answer is not lost and comes long after the lost one, so what waits behind it waits for something else.
	add(1, sound[7], 2.5, 8)
	add(1, sound[8], 7, 8.01)
	add(1, sound[4], 40, 40.01)
	add(1, sound[5], 50, 0)
	add(2, sound[6], 2, 2.01)
	want := map[uint64]bool{dropped: true, sound[1]: true, sound[2]: true, sound[4]: true, sound[7]: true}
	if held := r.heldUp(seen); !maps.Equal(held, want) {
		t.Errorf("held up are %v, want %v", held, want)
	}
}

// TestFullJudgeWays gives a session a hundred copies in each second, of which only the last one has a receipt.
func TestFullJudgeWays(t *testing.T) {
	who, err := newFullRecipients(fullConfigOf(1, 1, 1), 38_700_000, 387_000)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Now()
	for _, row := range []struct {
		name string
		// open is the seconds at whose end no receipt is answered.
		open, broken int
	}{
		{"each copy has its end with the receipt of a later one", 0, 0},
		{"copies behind the last receipt have none", 1, 2},
	} {
		r := fullRulesRun(t)
		r.who, r.c.Lose = who, math.MaxInt
		seen := &fullSeen{}
		for n := range 1000 {
			at := fullSeconds(from, float64(n)/100)
			each := fullReceived{session: 1, message: uint64(n + 1), number: uint64(n + 1), logged: at, stored: at, got: at}
			if n%100 == 99 && n/100 < 10-row.open {
				each.confirmed = at.Add(10 * time.Millisecond)
			}
			seen.received = append(seen.received, each)
		}
		r.judgeWays("rules", seen, nil, nil, 240, from, from.Add(time.Minute))
		if broken := r.brokenBounds(); len(broken) != row.broken {
			t.Errorf("%s: broken bounds %q, want %d", row.name, broken, row.broken)
		}
	}
}

// TestFullJudgeLoads has n1 load a block of 8 MiB in each second, 3 before the time that counts, then 10, and 5 more after a
// restart, and n2 none in that time.
func TestFullJudgeLoads(t *testing.T) {
	for _, row := range []struct {
		name     string
		cached   int
		waited   int
		diskOnly bool
		counts   bool
		cachedBy float64
		missing  int
	}{
		{"each load waits", 0, 41600, false, true, 0, 0},
		{"a load is too quick", 0, 41500, false, true, 0, 1},
		{"cached loads need not wait", 3, 33285, true, true, 20, 0},
		{"cached loads need not wait and the others are too quick", 3, 33200, true, true, 20, 1},
		{"no server counts", 0, 0, false, false, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := fullRulesRun(t)
			r.cluster = &plainCluster{logs: t.TempDir()}
			r.c.Slowed, r.c.ReadFloor, r.c.DiskOnly = []int{0, 1}, 5200*time.Microsecond, row.diskOnly
			from := time.UnixMilli(1_000_000_000)
			log, idle := "other\n", "other\n"
			line := func(n, cached, waited int, at float64) string {
				return fmt.Sprintf("TESTER reads %d from_disk %d bytes %d disk_bytes %d read_mean_us 9000 with_wait_mean_us %d at %d\n", n, n-cached, n<<23, (n-cached)*(1<<23+4096), waited, fullSeconds(from, at).UnixMilli())
			}
			if row.counts {
				for i := range 13 {
					log += line(i+1, min(row.cached, max(0, i-2)), map[bool]int{true: 1, false: row.waited}[i < 3], float64(i-3))
				}
				for i := range 6 {
					log += line(i+1, 0, map[bool]int{true: 1, false: row.waited}[i == 5], float64(i+20))
				}
				idle += line(7, 0, 1, -5)
			}
			must(0, os.WriteFile(filepath.Join(r.cluster.logs, "n1.log"), []byte(log), 0o644))
			must(0, os.WriteFile(filepath.Join(r.cluster.logs, "n2.log"), []byte(idle), 0o644))
			r.judgeLoads("3", "rules", from, fullSeconds(from, 24.5))
			if len(r.missing) != row.missing {
				t.Errorf("without a result are %q, want %d", r.missing, row.missing)
			}
			if !row.counts {
				return
			}
			want := []float64{15, row.cachedBy, 9, float64(row.waited) / 1000, 0}
			if len(r.checks) != len(want) {
				t.Fatalf("the report says %+v, want %v", r.checks, want)
			}
			for i, want := range want {
				if got := r.checks[i].Got; got < want-1e-6 || got > want+1e-6 {
					t.Errorf("%s: %g, want %g", r.checks[i].What, got, want)
				}
			}
		})
	}
}

// TestFullJudgeStored gives each message of three minutes a copy for two sessions. The first is always quick.
func TestFullJudgeStored(t *testing.T) {
	const stored = "from the log's answer to the sender until it is stored"
	for _, row := range []struct {
		name                 string
		answered, read, took float64
		session              int
		found                bool
		held                 bool
	}{
		{"all is well", 0.01, 0.01, 0.1, 6, false, true},
		{"the writer reads the log late", 0.01, 2.5, 0.1, 6, false, false},
		{"the log answers late", 5, 0.01, 0.1, 6, false, true},
		{"the last copy is late", 0.01, 0.01, 2.5, 6, false, false},
		{"the writer finds the last copy stored late", 0.01, 0.01, 2.5, 6, true, false},
		{"the session of the bursts gets its copy late", 0.01, 0.01, 2.5, fullBusySession, false, true},
	} {
		r := fullRulesRun(t)
		from, seen := time.Now().Add(-10*time.Minute), &fullSeen{}
		for i := range 1800 {
			message, at := uint64(i+1), float64(i)/10
			logged := at + row.answered
			read := logged + row.read
			seen.publishes = append(seen.publishes, fullPublished{kind: "message", sent: fullSeconds(from, at), answered: fullSeconds(from, logged), message: message})
			seen.appends = append(seen.appends, fullAppended{session: 5, message: message, queued: fullSeconds(from, read), answered: fullSeconds(from, read+0.01)})
			last := fullAppended{session: row.session, message: message, queued: fullSeconds(from, read), answered: fullSeconds(from, read+row.took)}
			if row.found {
				seen.found = append(seen.found, last)
			} else {
				seen.appends = append(seen.appends, last)
			}
		}
		r.judgeAppends("1", "rules", seen, from, from.Add(3*time.Minute))
		broken := slices.DeleteFunc(r.brokenBounds(), func(what string) bool { return !strings.Contains(what, stored) })
		if (len(broken) == 0) != row.held {
			t.Errorf("%s: broken bounds %q, want held %t", row.name, broken, row.held)
		}
	}
}
