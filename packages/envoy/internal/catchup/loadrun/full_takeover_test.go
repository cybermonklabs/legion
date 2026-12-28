//go:build catchupload

package loadrun

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var (
	fullTakeovers = flag.Int("full.takeovers", 7, "takeovers of the test of the writer alone, at each point of its writes in turn")
	fullRounds    = flag.Int("full.rounds", 60, "batches of large copies, for each of the two places of the condition, in the test of two writers at once")
)

// TestFullRivals has the writer store batches of large copies while another one tries to store a copy for
// the same session. It takes the number that a refusal names and tries again with it, without reading that
// copy, which no writer of the form does: a read at the leader waits until the whole batch is stored. With
// the condition on the first copy alone the ledger has to find a copy that names one from the middle of a
// batch as the one before it, and with the condition on both ends none.
func TestFullRivals(t *testing.T) {
	defer func() {
		verdict := fullShownSeen
		if t.Failed() {
			verdict = fullShownUnseen
		}
		if err := fullShow(artifactDir(t), fullShown{fullBatchControl, verdict, *fullRounds >= 60}); err != nil {
			t.Error(err)
		}
		fmt.Printf("FULL_CONTROL %s %s by the ledger\n", fullBatchControl, strings.ToUpper(verdict))
	}()
	for _, guard := range []string{fullGuardFirst, fullGuardEnds} {
		t.Run(guard, func(t *testing.T) {
			c := fullConfigOf(0.004, 1, 1)
			c.Guard, c.CopyBytes, c.MessageBytes = guard, 500_000, 100
			r := startFullRun(t, c, artifactDir(t)+"/rivals-"+guard)
			r.openRows("rivals")
			r.watchLinks()
			r.newest = make([]uint64, c.sessions())
			w := &fullWriter{c: c, name: "writer", logID: r.logID, nc: r.conns[0], js: r.streams[0], rows: r.currentRows()}
			w.connected()
			w.single.Store(-1)
			inside, tries := 0, 0
			for round := range *fullRounds {
				before, tried := r.rivalRound(w, round%c.sessions())
				tries += tried
				if before != "" {
					if inside++; inside == 1 {
						r.event("the condition on %s, round %d: %s", guard, round, before)
					}
				}
			}
			r.event("the condition on %s: another writer got a copy in between those of a batch in %d of %d rounds, after %d tries", guard, inside, *fullRounds, tries)
			if guard == fullGuardFirst && inside == 0 {
				t.Errorf("the ledger finds no wrong copy in %d rounds with the condition on the first copy alone", *fullRounds)
			}
			if guard == fullGuardEnds && inside != 0 {
				t.Errorf("the ledger finds a wrong copy in %d of %d rounds with the condition on both ends", inside, *fullRounds)
			}
		})
	}
}

// rivalRound stores one batch of 60 copies beside four rivals with one copy each, and answers what the
// ledger finds twice or behind a wrong copy.
func (r *fullRun) rivalRound(w *fullWriter, session int) (found string, tries int) {
	r.t.Helper()
	const copies, rivals = 60, 4
	messages := make([]uint64, copies+rivals)
	for i := range messages {
		messages[i] = r.publish("message", time.Now(), []int{session})
	}
	info, err := r.info(plainMail)
	if err != nil {
		r.t.Fatal(err)
	}
	name, rights := r.c.name(session), fullRights(r.c.name(session), 0)
	// The session's last copy, which an earlier round can have stored, is where this round begins.
	r.filled = info.State.LastSeq
	known := r.newest[session]
	var tried [rivals]int
	var writers sync.WaitGroup
	stop := make(chan struct{})
	for i := range rivals {
		writers.Go(func() {
			guess := r.filled + 1
			for {
				select {
				case <-stop:
					return
				default:
				}
				msg := natsgo.NewMsg(fullSubject(name, rights))
				msg.Header.Set(fullFromHeader, fullFrom(r.logID, messages[copies+i]))
				msg.Header.Set(fullBeforeHeader, strconv.FormatUint(guess, 10))
				msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(guess, 10))
				msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, fullMailPrefix+name+".*")
				msg.Data = fullBody(messages[copies+i], time.Now(), 100)
				wait, cancel := context.WithTimeout(r.ctx, 10*time.Second)
				_, err := plainWriteMark(wait, r.conns[1+i], msg)
				cancel()
				tried[i]++
				if err == nil {
					return
				}
				if named, err := fullNamed(err); err == nil && named > r.filled {
					guess = named
				}
			}
		})
	}
	owed := make([]fullOwed, copies)
	for i := range owed {
		owed[i] = fullOwed{message: messages[i], stored: time.Now(), read: time.Now(), rights: rights}
	}
	ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
	defer cancel()
	term := &fullTerm{w: w, ctx: ctx, stop: cancel}
	target := &fullTarget{index: session, name: name, newest: fullNumber{Number: known}}
	stored, _ := term.store(target, owed, target.newest)
	time.Sleep(50 * time.Millisecond)
	close(stop)
	writers.Wait()
	if stored == nil {
		r.t.Fatal("the batch is not stored")
	}
	for _, each := range tried {
		tries += each
	}
	var ledger *fullLedger
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if ledger, err = r.readLedger(0); err == nil && len(ledger.got[session]) >= copies {
			break
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("n1 does not hold the batch: %v", err)
		}
	}
	got := ledger.got[session]
	r.newest[session] = got[len(got)-1].number
	faults := ledger.faults()
	if faults.Twice+faults.Unchained == 0 {
		return "", tries
	}
	for _, text := range faults.Told {
		if strings.Contains(text, "names") || strings.Contains(text, "is stored at") {
			return fmt.Sprintf("the batch lies at %d to %d, and %s", stored.Number-copies+1, stored.Number, text), tries
		}
	}
	return faults.Told[0], tries
}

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
	batches, single := 0, 0
	if err := fullEachRow(r.rowsDir, "refusals", func(_ string, row fullCells) {
		reason, _, _ := strings.Cut(row.text("reason"), ":")
		reasons[reason]++
	}); err != nil {
		t.Fatal(err)
	}
	if err := fullEachRow(r.rowsDir, "appends", func(_ string, row fullCells) {
		if row.number("copies_in_batch") > 1 {
			batches++
		} else {
			single++
		}
	}); err != nil {
		t.Fatal(err)
	}
	r.event("stood still: %v; refusals: %v; copies stored in batches %d, one by one %d", came, reasons, batches, single)
	if batches == 0 || single == 0 {
		t.Errorf("%d copies went in batches and %d one by one, want both", batches, single)
	}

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
