//go:build unix

package tlstimeout

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type probeDeadline struct {
	context.Context
	expired <-chan struct{}
}

func (d probeDeadline) Done() <-chan struct{} { return d.expired }

func (d probeDeadline) Err() error {
	select {
	case <-d.expired:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestARecordEndsAtItsProbeBounds(t *testing.T) {
	t.Parallel()
	rig := newStalledRecord(t)
	type timeout struct {
		bound  time.Duration
		expire func()
	}
	timers := make(chan timeout, 2)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	withTimeout := func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		expired := make(chan struct{})
		expire := sync.OnceFunc(func() { close(expired) })
		stop := context.AfterFunc(parent, expire)
		timers <- timeout{bound, expire}
		return probeDeadline{context.Background(), expired}, func() {
			stop()
			expire()
		}
	}
	ended := startRecord(func() { rig.r.recordContext(ctx, rig.host, HandshakeTimeout, withTimeout) })
	rig.awaitBothProbes(t)

	expire := make(map[time.Duration]func(), 2)
	for range 2 {
		timer := testwait.Receive(t, "the recorder to set a probe deadline", timers)
		expire[timer.bound] = timer.expire
	}
	const goBound, curlBound = time.Second, 1500 * time.Millisecond
	if expire[goBound] == nil || expire[curlBound] == nil {
		t.Fatalf("probe deadlines did not include %v for Go and %v for curl", goBound, curlBound)
	}
	expire[goBound]()
	testwait.Receive(t, "the Go probe's connection to close at its deadline", rig.goClosed)
	expire[curlBound]()
	testwait.Receive(t, "the record to finish at its own probe deadlines", ended)
	rig.requireCurlReaped(t)
	_, _, values := parseRecord(t, rig.stderr.String())
	for key, want := range map[string]string{"host": rig.host, "go_error": "context deadline exceeded", "curl_total_s": "-", "curl_exit": "-"} {
		if values[key] != want {
			t.Errorf("%s=%q, want %q", key, values[key], want)
		}
	}
}

// A record is bounded in time, and every role of an issue pod shares the stamp: $TMPDIR is on the
// issue's volume and every role is one user. A record whose stamp another holder has locked,
// another record in its claim at that moment or a process stopped or stuck with the lock, returns
// while the lock is still held, writes nothing and runs no curl, as a record inside the minute
// does: of records made at once only one goes on. The stamp is a day old, so only the lock stops
// the record, and once the holder lets go a record writes its line.
func TestARecordWhoseStampAnotherHolderLocksWaitsForNothingAndWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newRecordRig(t, curlTimesOut)
	if err := os.Mkdir(rig.r.StampDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(rig.r.StampDir, rig.r.Client)
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dayOld := rig.r.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(stamp, dayOld, dayOld); err != nil {
		t.Fatal(err)
	}
	// A lock of an open file description of the test's own, which a record's open of the stamp is
	// not, so the record meets it as it meets another process's.
	holder, err := os.OpenFile(stamp, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	host := testport.Refused(t)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		rig.r.Record(host)
	}()
	testwait.Receive(t, "the record to return while another holder locks its stamp", returned)
	if rig.stderr.Len() != 0 || curlRuns(t, rig.curl) != 0 {
		t.Errorf("the record wrote %q and ran curl %d times while another holder locked its stamp, want nothing", rig.stderr.String(), curlRuns(t, rig.curl))
	}
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	rig.r.Record(host)
	if written := rig.stderr.String(); !strings.HasPrefix(written, "agent-secrets: tls handshake timeout recorded: host="+host+" ") || curlRuns(t, rig.curl) != 1 {
		t.Errorf("a record once the holder let go wrote %q and ran curl %d times, want its line and one", written, curlRuns(t, rig.curl))
	}
}
