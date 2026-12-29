//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// TestFullGoesOut has pages of different sizes be ready for a while.
func TestFullGoesOut(t *testing.T) {
	for _, row := range []struct {
		ready int
		waits time.Duration
		last  bool
		goes  bool
	}{
		{fullOldPage, 0, false, true},
		{fullOldPage - 1, 0, false, false},
		{1, fullOldLeast - time.Second, false, false},
		{1, fullOldLeast, false, true},
		{0, time.Minute, false, false},
		{1, 0, true, true},
	} {
		if fullGoesOut(row.ready, row.waits, row.last) != row.goes {
			t.Errorf("%d copies that have waited for %s go out: %t, want %t", row.ready, row.waits, !row.goes, row.goes)
		}
	}
}

// fullChainOf stores count copies for one session, each of which names the one before it.
func fullChainOf(t *testing.T, js jetstream.JetStream, c fullConfig, count int) {
	t.Helper()
	before := uint64(0)
	for i := range count {
		msg := natsgo.NewMsg(fullSubject(c.name(3), "aa"))
		msg.Header.Set(fullFromHeader, fullFrom("log", uint64(i+1)))
		msg.Header.Set(fullBeforeHeader, strconv.FormatUint(before, 10))
		msg.Data = fullBody(uint64(i+1), time.Now(), 100)
		stored, err := js.PublishMsg(t.Context(), msg)
		if err != nil {
			t.Fatal(err)
		}
		before = stored.Sequence
	}
}

// fullConsumerOf is a reader's consumer that has the right to read for as long as right says so.
func fullConsumerOf(nc *natsgo.Conn, c fullConfig, rows *fullRows, right *atomic.Bool) *fullConsumer {
	return &fullConsumer{
		js: must(jetstream.New(nc)), c: c, rows: rows,
		bounds: func(ctx context.Context) (uint64, uint64, error) { return fullFirst(ctx, nc) },
		right:  func(context.Context) (bool, error) { return right.Load(), nil },
	}
}

// TestFullConsumerReads reads a mailbox whose first copies have gone and that has a hole. On the way a copy gets lost, and
// one that is the first of its consumer, the consumer is deleted between two calls, and another reader starts. Then somebody
// deletes the consumer under the reader, which goes on, and at last another reader gets the right to read. The first one
// does not touch its consumer.
func TestFullConsumerReads(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, true))
	c := fullConfigOf(0.004, 1, 1)
	js := fullRulesStreams(t, nc, c)
	fullChainOf(t, js, c, 300)
	stream := must(js.Stream(t.Context(), plainMail))
	if err := errors.Join(stream.Purge(t.Context(), jetstream.WithPurgeSequence(21)), stream.DeleteMsg(t.Context(), 150)); err != nil {
		t.Fatal(err)
	}
	rows := newFullRows(t.TempDir(), "rules")
	defer rows.close()
	var right, later atomic.Bool
	right.Store(true)
	later.Store(true)
	f := fullConsumerOf(nc, c, rows, &right)
	var got, want []uint64
	for number := uint64(21); number <= 300; number++ {
		if number != 150 {
			want = append(want, number)
		}
	}
	happened := map[string]bool{}
	once := func(what string, due bool, do func()) {
		if due && !happened[what] {
			happened[what] = true
			do()
		}
	}
	from := uint64(1)
	for calls := 0; from <= 300 && calls < 40; calls++ {
		copies, through, _ := f.copies(t.Context(), from, 300, from+19, 20)
		for _, copied := range copies {
			got = append(got, copied.number)
			if copied.session != 3 || copied.message != copied.number || copied.before != copied.number-1 {
				t.Errorf("copy %d comes as %+v", copied.number, copied.fullStored)
			}
		}
		from = through + 1
		if ofReader, filtered, err := fullConsumersAt(t.Context(), js); err != nil || ofReader > 1 || filtered != 0 {
			t.Fatalf("at %d the reader has %d consumers, and %d have a filter: %v", from, ofReader, filtered, err)
		}
		loses := func() {
			batch := must(f.on.Fetch(1))
			for range batch.Messages() {
			}
		}
		once("a copy is lost", from > 60, loses)
		once("the first copy of a consumer is lost", from > 100, func() {
			must(0, f.bringTo(t.Context(), from))
			loses()
		})
		once("the consumer is deleted", from > 200, func() { must(0, js.DeleteConsumer(t.Context(), plainMail, fullOldConsumer)) })
		once("another reader starts", from > 250, func() { f = fullConsumerOf(nc, c, rows, &right) })
	}
	if !slices.Equal(got, want) {
		t.Errorf("the reader brings %d copies, want %d: %v", len(got), len(want), got)
	}
	rows.flush()
	made := 0
	must(0, fullEachRow(rows.dir, "consumers", func(string, fullCells) { made++ }))
	if made != 7 {
		t.Errorf("the reader made %d consumers, want 7", made)
	}

	go func() {
		time.Sleep(500 * time.Millisecond)
		_ = js.DeleteConsumer(context.Background(), plainMail, fullOldConsumer)
	}()
	if _, _, err := f.copies(t.Context(), 301, 310, 310, 10); !errors.Is(err, jetstream.ErrConsumerDeleted) {
		t.Errorf("when somebody deletes the consumer under a waiting reader, it says %v", err)
	}
	if copies, through, err := f.copies(t.Context(), 31, 40, 40, 10); err != nil || len(copies) != 10 || through != 40 {
		t.Errorf("after that the reader brings %d copies up to %d: %v", len(copies), through, err)
	}

	right.Store(false)
	next := fullConsumerOf(nc, c, rows, &later)
	if copies, _, err := next.copies(t.Context(), 101, 110, 110, 10); err != nil || len(copies) != 10 {
		t.Errorf("the next reader brings %d copies: %v", len(copies), err)
	}
	var err error
	for from, calls := uint64(41), 0; !errors.Is(err, errFullNoRight) && calls < 5; calls++ {
		_, from, err = f.copies(t.Context(), from, 300, from+9, 10)
		from++
	}
	if !errors.Is(err, errFullNoRight) {
		t.Errorf("a reader without the right to read says %v", err)
	}
	if on, err := js.Consumer(t.Context(), plainMail, fullOldConsumer); err != nil || on.CachedInfo().Config.OptStartSeq != 101 {
		t.Errorf("the consumer of the next reader is not there any more: %v", err)
	}
}

func TestFullConsumerBehind(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, true))
	c := fullConfigOf(0.004, 1, 1)
	js := fullRulesStreams(t, nc, c)
	fullChainOf(t, js, c, 100)
	rows := newFullRows(t.TempDir(), "rules")
	defer rows.close()
	var right atomic.Bool
	right.Store(true)
	f := fullConsumerOf(nc, c, rows, &right)
	f.bounds = func(context.Context) (uint64, uint64, error) { return 1, 200, nil }
	for _, from := range []uint64{51, 101} {
		began := time.Now()
		copies, through, err := f.copies(t.Context(), from, 150, from+99, 100)
		if want := int(101 - from); err == nil || len(copies) != want || through != 100 || time.Since(began) > fullOldSilent/2 {
			t.Errorf("on a server that ends at copy 100 the reader brings %d copies from %d on, want %d, and takes all up to %d for read after %s: %v", len(copies), from, want, through, time.Since(began), err)
		}
	}
	fullChainOf(t, js, c, 100)
	if copies, through, err := f.copies(t.Context(), 101, 150, 150, 50); err != nil || len(copies) != 50 || through != 150 {
		t.Errorf("once the server has them the reader brings %d copies up to %d, want 50 up to 150: %v", len(copies), through, err)
	}
	f.bounds = func(context.Context) (uint64, uint64, error) { return 1, 300, nil }
	calls, through := 0, uint64(200)
	for err := error(nil); through == 200 && calls <= 2*fullOldBehind; calls++ {
		if _, through, err = f.copies(t.Context(), 201, 250, 250, 50); (err == nil) != (through == 250) {
			t.Errorf("the reader takes all up to %d for read: %v", through, err)
		}
	}
	if through != 250 || calls != fullOldBehind+1 {
		t.Errorf("behind numbers that no server has the reader comes to %d after %d consumers, want 250 after %d", through, calls, fullOldBehind+1)
	}
}

// TestFullConsumerUnread has a copy that cannot be read, since it names none before it. The reader leaves it out with an
// alert, has a new consumer when it comes to it, and goes through the mailbox twice.
func TestFullConsumerUnread(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, true))
	c := fullConfigOf(0.004, 1, 1)
	js := fullRulesStreams(t, nc, c)
	for i, before := range []string{"0", "1", "2", "1", "none", "3"} {
		msg := natsgo.NewMsg(fullSubject(c.name(3), "aa"))
		msg.Header.Set(fullFromHeader, fullFrom("log", uint64(i+1)))
		msg.Header.Set(fullBeforeHeader, before)
		msg.Data = fullBody(uint64(i+1), time.Now(), 100)
		must(js.PublishMsg(t.Context(), msg))
	}
	rows := newFullRows(t.TempDir(), "rules")
	defer rows.close()
	var right atomic.Bool
	right.Store(true)
	f := fullConsumerOf(nc, c, rows, &right)
	for range 2 {
		var got []uint64
		for from := uint64(1); from <= 6; {
			copies, through, err := f.copies(t.Context(), from, 6, from+2, 3)
			if err != nil {
				time.Sleep(50 * time.Millisecond)
			}
			for _, copied := range copies {
				got = append(got, copied.number)
			}
			if from = through + 1; from == 4 && len(copies) != 0 {
				must(0, js.DeleteConsumer(t.Context(), plainMail, fullOldConsumer))
			}
		}
		if want := []uint64{1, 2, 3, 4, 6}; !slices.Equal(got, want) {
			t.Errorf("the reader brings %v, want %v", got, want)
		}
	}
	rows.flush()
	alerts := 0
	must(0, fullEachRow(rows.dir, "alerts", func(string, fullCells) { alerts++ }))
	if alerts != 2 {
		t.Errorf("%d alerts, want one for each time", alerts)
	}
}

func TestFullConsumerReturns(t *testing.T) {
	const missed, wanted = 100_000, 1000
	c := fullConfigOf(0.004, 1, 1)
	r := startFullRun(t, c, t.TempDir())
	r.openRows("returns")
	info, err := r.info(plainMail)
	if err != nil {
		t.Fatal(err)
	}
	leader := slices.Index([]string{plainMember(0), plainMember(1), plainMember(2)}, info.Cluster.Leader)
	nc := must(natsgo.Connect(fmt.Sprintf("nats://127.0.0.1:%d", r.cluster.client[leader]), plainOptions("reader")...))
	defer nc.Close()
	js := must(jetstream.New(nc))
	var right atomic.Bool
	right.Store(true)
	f := fullConsumerOf(nc, c, r.currentRows(), &right)
	last, behind, away := info.State.LastSeq, 0, (leader+1)%3
	for round := 0; round < 5 && behind == 0; round++ {
		r.cluster.running()[away].stop(t)
		for range missed / wanted {
			for range wanted {
				msg := natsgo.NewMsg(fullSubject(c.name(3), "aa"))
				msg.Header.Set(fullFromHeader, fullFrom("log", last+1))
				msg.Header.Set(fullBeforeHeader, strconv.FormatUint(last, 10))
				msg.Data = fullBody(last+1, time.Now(), c.CopyBytes)
				must(js.PublishMsgAsync(msg))
				last++
			}
			select {
			case <-js.PublishAsyncComplete():
			case <-time.After(time.Minute):
				t.Fatal("the two other servers store nothing")
			}
		}
		r.cluster.startMember(t, away)
		for came, read := time.Now(), false; time.Since(came) < 10*time.Second && !(read && behind != 0); {
			f.on = nil
			copies, through, err := f.copies(t.Context(), last-2*wanted+1, last-wanted, last-wanted, wanted)
			if read = err == nil; read && uint64(len(copies)) != through-(last-2*wanted) {
				t.Fatalf("%s after a server is back the reader brings %d copies from %d on, and takes all up to %d for read", time.Since(came), len(copies), last-2*wanted+1, through)
			}
			behind = max(behind, f.behind)
		}
	}
	t.Logf("%d consumers in a row lay on the server that did not have the copies yet", behind)
	if behind == 0 {
		t.Error("no consumer came to lie on the server that was behind, so this shows nothing")
	}
}

// TestFullConsumerKilled kills the server that holds the consumer in the middle of a pass.
func TestFullConsumerKilled(t *testing.T) {
	c := fullConfigOf(0.004, 1, 1)
	r := startFullRun(t, c, t.TempDir())
	r.openRows("killed")
	info, err := r.info(plainMail)
	if err != nil {
		t.Fatal(err)
	}
	nc := must(natsgo.Connect(r.cluster.urls(), plainOptions("reader")...))
	defer nc.Close()
	js := must(jetstream.New(nc))
	first := info.State.LastSeq + 1
	fullChainOf(t, js, c, 300)
	last := first + 299
	var right atomic.Bool
	right.Store(true)
	f := fullConsumerOf(nc, c, r.currentRows(), &right)
	next, killed := first, false
	for began := time.Now(); next <= last && time.Since(began) < time.Minute; {
		copies, through, err := f.copies(t.Context(), next, last, next+19, 20)
		if err != nil {
			time.Sleep(200 * time.Millisecond)
		}
		for _, copied := range copies {
			if copied.number != next {
				t.Fatalf("behind copy %d comes %d", next-1, copied.number)
			}
			next++
		}
		if next != through+1 {
			t.Fatalf("the reader has looked up to %d and brought the copies up to %d", through, next-1)
		}
		if !killed && next > first+100 {
			killed = true
			on := must(must(js.Consumer(t.Context(), plainMail, fullOldConsumer)).Info(t.Context()))
			for i, server := range r.cluster.running() {
				if plainMember(i) == on.Cluster.Leader {
					server.signal(t, syscall.SIGKILL)
					<-server.ended
				}
			}
		}
	}
	if !killed || next <= last {
		t.Errorf("the reader comes to copy %d of %d, and a server was killed: %t", next-1, last, killed)
	}
}
