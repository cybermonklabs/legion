//go:build catchupload

package loadrun

import (
	"context"
	"flag"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

var fullTakeovers = flag.Int("full.takeovers", len(fullPoints), "takeovers of the test of the writer alone, at each point of its writes in turn")

// TestFullWriter runs the two writers alone, without a session or a replica. The one that owns the slices
// stands still at each point at which a write of its own can be stored without its answer, another takes
// over, and the first goes on. The ledger, which reads the servers' files, may find no fault.
func TestFullWriter(t *testing.T) {
	scale := 0.004
	if explicitlySet("full.scale") {
		scale = *fullScale
	}
	c := fullConfigOf(scale, 1, *fullRate)
	c.Overwrites, c.Lease, c.Renew = 2000, 1500*time.Millisecond, 300*time.Millisecond
	r := startFullRun(t, c, artifactDir(t))
	r.prepareStores()
	r.openRows("writers alone")
	r.watchLinks()
	r.startWriters("")
	ctx, stop := context.WithCancel(r.ctx)
	var load sync.WaitGroup
	load.Go(func() { r.offered(ctx, "writers alone", time.Hour, c.Copies, c.Messages) })
	came := map[string]int{}
	for n := range *fullTakeovers {
		point := fullPoints[n%len(fullPoints)]
		owner := r.owner()
		if _, err := r.tell(owner, fullOrder{Do: "pause", Point: point, Nth: 1 + rand.IntN(20)}); err != nil {
			t.Fatal(err)
		}
		if !r.waitStanding(owner, 40*time.Second) {
			t.Fatalf("%s does not stand still at %q", owner.name, point)
		}
		other := r.owner(owner)
		time.Sleep(time.Duration(rand.IntN(1500)) * time.Millisecond)
		r.wake(owner)
		came[point]++
		r.event("%s stood still at %q, %s took over, and the first goes on", owner.name, point, other.name)
		time.Sleep(time.Second)
	}
	stop()
	load.Wait()
	if !r.written(time.Minute) {
		t.Error("the writer does not come to the end of the log")
	}
	r.stopWriters()
	r.judgeLedger("5", "writers alone")
	r.judgeNumbers("5", "writers alone")
	r.currentRows().flush()
	reasons := map[string]int{}
	copies := 0
	if err := fullEachRow(r.rowsDir, "refusals", func(_ string, row fullCells) {
		reason, _, _ := strings.Cut(row.text("reason"), ":")
		reasons[reason]++
	}); err != nil {
		t.Fatal(err)
	}
	if err := fullEachRow(r.rowsDir, "appends", func(string, fullCells) { copies++ }); err != nil {
		t.Fatal(err)
	}
	r.event("stood still: %v; refusals: %v; copies stored %d", came, reasons, copies)

	r.plantFaults()
	r.requireBounds()
}

// plantFaults stores one copy of each kind of fault in the mailbox, past every rule of a writer, and fails
// unless the ledger finds each.
func (r *fullRun) plantFaults() {
	r.t.Helper()
	ledger, err := r.readLedger(0)
	if err != nil {
		r.t.Fatal(err)
	}
	if n := ledger.faults().any(); n != 0 {
		r.t.Fatalf("%d faults before one was planted", n)
	}
	store := func(session int, message, before uint64) {
		msg := natsgo.NewMsg(fullSubject(r.c.name(session), fullRights(r.c.name(session), 0)))
		msg.Header.Set(fullFromHeader, fullFrom(r.logID, message))
		msg.Header.Set(fullBeforeHeader, strconv.FormatUint(before, 10))
		msg.Data = fullBody(message, time.Now(), r.c.CopyBytes)
		if _, err := r.streams[0].PublishMsg(r.ctx, msg); err != nil {
			r.t.Fatal(err)
		}
	}
	var most []int
	for session, got := range ledger.got {
		if len(got) >= 3 {
			most = append(most, session)
		}
	}
	if len(most) < 2 {
		r.t.Fatal("no two sessions have three copies")
	}
	last := func(session int) fullStored { return ledger.got[session][len(ledger.got[session])-1] }
	// A copy that stands twice, and one that names the wrong copy before it.
	store(most[0], last(most[0]).message, last(most[0]).number)
	store(most[1], last(most[1]).message, last(most[1]).number-1)
	// A message that no copy came from, and then two whose copies stand in the wrong order.
	first := r.publish("message", time.Now(), []int{most[1]})
	second := r.publish("message", time.Now(), []int{most[1]})
	missing := r.publish("message", time.Now(), []int{most[0]})
	info, err := r.info(plainMail)
	if err != nil {
		r.t.Fatal(err)
	}
	store(most[1], second, info.State.LastSeq)
	store(most[1], first, info.State.LastSeq+1)
	time.Sleep(time.Second)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		if ledger, err = r.readLedger(0); err != nil {
			r.t.Fatal(err)
		}
		faults := ledger.faults()
		if faults.Twice == 2 && faults.Disordered == 1 && faults.Missing == 1 && faults.Unchained == 1 && faults.Strange == 0 {
			break
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the ledger finds %+v among the planted faults (message %d has no copy)", faults, missing)
		}
	}
	r.event("the ledger finds each planted fault: two copies twice, one out of order, one missing, one that names a wrong copy before it")
}

// TestFullLedger feeds the ledger one fault of each kind.
func TestFullLedger(t *testing.T) {
	c := fullConfigOf(0.004, 1, 1)
	const log = "log"
	newest := make([]uint64, c.sessions())
	newest[0] = 5
	copied := func(number, message, before uint64) fullStored {
		return fullStored{number: number, session: 0, log: log, message: message, before: before}
	}
	sound := []fullStored{copied(10, 101, 5), copied(12, 103, 10), copied(13, 104, 12)}
	for _, row := range []struct {
		name string
		got  []fullStored
		want fullFaults
	}{
		{"sound", sound, fullFaults{}},
		{"twice", append(slices.Clone(sound), copied(20, 104, 13)), fullFaults{Twice: 1}},
		{"out of order", []fullStored{sound[0], copied(12, 104, 10), copied(13, 103, 12)}, fullFaults{Disordered: 1}},
		{"missing", sound[:2], fullFaults{Missing: 1}},
		{"of no message", append(slices.Clone(sound), copied(20, 105, 13)), fullFaults{Strange: 1}},
		{"names a wrong copy before it", []fullStored{sound[0], copied(12, 103, 9), sound[2]}, fullFaults{Unchained: 1}},
	} {
		ledger := newFullLedger(c, log, newest)
		for _, message := range []uint64{101, 103, 104} {
			if err := ledger.message(message, c.name(0)+".aa,"+c.name(1)+".bb"); err != nil {
				t.Fatal(err)
			}
		}
		// The second session has every copy, so each fault is the first one's.
		ledger.copied(fullStored{number: 9, session: 1, log: log, message: 101})
		ledger.copied(fullStored{number: 11, session: 1, log: log, message: 103, before: 9})
		ledger.copied(fullStored{number: 14, session: 1, log: log, message: 104, before: 11})
		for _, each := range row.got {
			ledger.copied(each)
		}
		got := ledger.faults()
		got.Told = nil
		if got.Twice != row.want.Twice || got.Disordered != row.want.Disordered || got.Missing != row.want.Missing || got.Strange != row.want.Strange || got.Unchained != row.want.Unchained {
			t.Errorf("%s: %+v, want %+v", row.name, got, row.want)
		}
	}
	if err := newFullLedger(c, log, newest).message(1, "nobody.aa"); err == nil {
		t.Error("a message to a session that does not exist is taken")
	}
}
