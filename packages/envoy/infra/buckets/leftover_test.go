package buckets

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
