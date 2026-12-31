package buckets

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// shortLeftover are production's waits but for a watch of 2 s for a cut restore's leftover, for the
// rows of a cut restore. A leftover that appears later than that is not theirs to show:
// TestALeftoverAtTheEndOfTheWatchIsDeleted holds production's whole watch, and
// TestARestoresStartRefusedForALeftoverDeletesItAndStartsAgain a rerun that meets one.
func shortLeftover() waits {
	w := productionWaits(clock.Real())
	w.leftover = 2 * time.Second
	return w
}

// A real run's waits. The watch for a leftover is twice the 10 s nats-server takes to show one after
// a cut, and the retry of a start and a request's bound each outlast those 10 s too.
func TestARealRunsWaits(t *testing.T) {
	t.Parallel()
	want := waits{clock: clock.Real(), start: 60 * time.Second, request: 30 * time.Second, leftover: 20 * time.Second}
	if got := productionWaits(clock.Real()); got != want {
		t.Fatalf("a real run's waits are %+v, want %+v", got, want)
	}
}

// The watch for a cut restore's leftover deletes one that appears in the watch's last second, on
// the run's own clock: with the stream made 19 s after the watch began, once every delete before
// then has found none, a real run's watch of 20 s ends with it deleted. The control is a watch a
// second shorter, which has ended by then and leaves it.
func TestALeftoverAtTheEndOfTheWatchIsDeleted(t *testing.T) {
	t.Parallel()
	const appears = 19 * time.Second
	for _, row := range []struct {
		name    string
		shorter time.Duration
		left    bool
	}{
		{"a real run's watch", 0, false},
		{"control: a watch a second shorter", time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri, js := server(t)
			nc, _ := jetStream(t, uri)
			fake := clocktest.New(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
			start := fake.Now()
			w := productionWaits(fake)
			w.leftover -= row.shorter
			stream := "KV_" + bus.KnownSessionBucket

			watched := make(chan error, 1)
			go func() { watched <- deleteLeftover(t.Context(), w, nc, stream) }()
			ended := func() {
				t.Helper()
				if err := testwait.Receive(t, "the end of the watch", watched); err != nil {
					t.Fatalf("the watch for a leftover: %v", err)
				}
			}
			for at := time.Second; at <= appears; at += time.Second {
				fake.AwaitArmedAt(t, "the pause after a delete that found no leftover", start.Add(at))
				fake.Set(start.Add(at))
			}
			if row.left {
				ended()
			} else {
				fake.AwaitArmedAt(t, "the watch's last pause", start.Add(appears+time.Second))
			}
			makeBuckets(t, js, bus.KnownSessionBucket)
			if !row.left {
				fake.Set(start.Add(appears + time.Second))
				ended()
			}
			if left := streamThere(t, nc, stream); left != row.left {
				t.Fatalf("a leftover that appeared %s into a watch of %s is left: %t, want %t", appears, w.leftover, left, row.left)
			}
		})
	}
}

// A restore's start that JetStream refuses because the stream's name is still taken (10130), as a
// cut restore's leftover that the watch did not see takes it, deletes that stream and starts again,
// and the restore completes with the archive's every message. The control is a start with no time
// left to start again: it ends with the refusal, the leftover still there.
func TestARestoresStartRefusedForALeftoverDeletesItAndStartsAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	uri, js := server(t)
	nc, _ := jetStream(t, uri)
	bucket, stream := bus.KnownSessionBucket, "KV_"+bus.KnownSessionBucket
	makeBuckets(t, js, bucket)
	const keys = 3
	for _, key := range []string{"a", "b", "c"} {
		if _, err := js.Publish("$KV."+bucket+"."+key, []byte("kept")); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	if _, err := Backup(ctx, nc, dir, []string{bucket}, &bytes.Buffer{}); err != nil {
		t.Fatalf("setup: the backup: %v", err)
	}
	if err := js.DeleteStream(stream); err != nil {
		t.Fatal(err)
	}
	makeBuckets(t, js, bucket)

	fake := clocktest.New(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	fake.MoveAtEachArm(t)
	w := productionWaits(fake)
	w.start = -time.Second
	_, err := startRestore(ctx, w, nc, &bytes.Buffer{}, stream, filepath.Join(dir, bucket))
	if retry, deleteFirst := startRefused(err); !retry || !deleteFirst {
		t.Fatalf("control: a start with no time to start again = %v, want the refusal of a name still taken", err)
	}
	if info := streamOf(t, js, bucket); info.State.Msgs != 0 {
		t.Fatalf("control: the leftover holds %d messages, want it as it was, empty", info.State.Msgs)
	}

	var out bytes.Buffer
	state, err := startRestore(ctx, productionWaits(fake), nc, &out, stream, filepath.Join(dir, bucket))
	if err != nil || state.Msgs != keys {
		t.Fatalf("a restore started over a leftover = %d messages, %v, want %d\n%s", state.Msgs, err, keys, out.String())
	}
	if !strings.Contains(out.String(), "its start was refused") {
		t.Fatalf("the restore's start was not refused, so no leftover stood in its way:\n%s", out.String())
	}
	if info := streamOf(t, js, bucket); info.State.Msgs != keys {
		t.Fatalf("%s holds %d messages after the restore, want %d", stream, info.State.Msgs, keys)
	}
}

// losesAPiece dials as nats.go does, and loses piece number piece of the restore on each of the
// first left connections that send it: to a subject nobody listens on, which the server answers with
// "no responders" as it does before it knows the receiver, or, with cut, by closing the connection.
type losesAPiece struct {
	piece int
	cut   bool
	left  atomic.Int32
}

func (d *losesAPiece) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &losingConn{Conn: conn, d: d}, nil
}

type losingConn struct {
	net.Conn
	d      *losesAPiece
	pieces int
}

func (c *losingConn) Write(p []byte) (int, error) {
	const verb = "PUB "
	at := bytes.Index(p, []byte(verb+"$JS.SNAPSHOT.RESTORE."))
	if at < 0 {
		return c.Conn.Write(p)
	}
	c.pieces++
	if c.pieces != c.d.piece || c.d.left.Add(-1) < 0 {
		return c.Conn.Write(p)
	}
	if c.d.cut {
		_ = c.Conn.Close()
		return 0, net.ErrClosed
	}
	lost := bytes.Clone(p)
	subject := at + len(verb)
	lost[subject+bytes.IndexByte(lost[subject:], ' ')-1] = '-'
	return c.Conn.Write(lost)
}

// A restore whose first piece meets "no responders" has not started, so it starts again and spends
// none of the restore's two runs. A later piece that meets it, and a connection cut at the first
// piece, each spend one. A first piece that nobody ever takes ends both runs, each once the time to
// start is over.
func TestARestoreWhoseFirstPieceNobodyHeardStartsAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const bucket, stream, keys = bus.KnownSessionBucket, "KV_" + bus.KnownSessionBucket, 60
	uri, js := server(t)
	source, _ := jetStream(t, uri)
	makeBuckets(t, js, bucket)
	value := make([]byte, 4096)
	for i := range keys {
		if _, err := rand.Read(value); err != nil {
			t.Fatal(err)
		}
		if _, err := js.Publish(fmt.Sprintf("$KV.%s.k%d", bucket, i), value); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	if _, err := Backup(ctx, source, dir, []string{bucket}, &bytes.Buffer{}); err != nil {
		t.Fatalf("setup: the backup: %v", err)
	}
	archive, err := readArchive(filepath.Join(dir, bucket))
	if err != nil {
		t.Fatal(err)
	}

	const spent = "run 1 of 2 stopped part way"
	for _, row := range []struct {
		name    string
		piece   int
		cut     bool
		times   int32
		again   bool
		spends  bool
		refused bool
	}{
		{name: "the first piece once", piece: 1, times: 1, again: true},
		{name: "the first piece of two starts", piece: 1, times: 2, again: true},
		{name: "the second piece", piece: 2, times: 1, spends: true},
		{name: "a connection cut at the first piece", piece: 1, cut: true, times: 1, spends: true},
		{name: "every first piece", piece: 1, times: 1 << 20, again: true, spends: true, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dialer := &losesAPiece{piece: row.piece, cut: row.cut}
			dialer.left.Store(row.times)
			nc, err := natsgo.Connect(uri, natsgo.SetCustomDialer(dialer), natsgo.Timeout(10*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			defer nc.Close()
			fake := clocktest.New(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
			fake.MoveAtEachArm(t)
			begin, w := fake.Now(), productionWaits(fake)
			var out bytes.Buffer
			state, err := restoreOne(ctx, w, nc, &out, bucket, filepath.Join(dir, bucket), archive, 0)
			t.Logf("the restore: %v\n%s", err, out.String())
			if again := strings.Contains(out.String(), errFirstPieceUnheard.Error()); again != row.again {
				t.Errorf("the restore started again for a first piece nobody heard: %t, want %t", again, row.again)
			}
			if took := fake.Now().Sub(begin); row.again && took < w.leftover {
				t.Errorf("the restore started again after %s, before its watch for a leftover of %s ended", took, w.leftover)
			}
			if spends := strings.Contains(out.String(), spent); spends != row.spends {
				t.Errorf("the restore spent its first run: %t, want %t", spends, row.spends)
			}
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), "run 2: "+errFirstPieceUnheard.Error()) || streamThere(t, nc, stream) {
					t.Fatalf("a restore whose first piece nobody ever hears = %v, want both runs' error and no stream", err)
				}
				return
			}
			if err != nil || state.Msgs != keys || streamOf(t, js, bucket).State.Msgs != keys {
				t.Fatalf("the restore ended with %d messages, %v, want %d", state.Msgs, err, keys)
			}
		})
	}
}
