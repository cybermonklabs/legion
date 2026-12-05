package main

import (
	"context"
	"io"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// tlsTimeoutCurl, tlsTimeoutStampDir and tlsTimeoutBound are the seams of every record of a TLS
// handshake timeout this package writes: `legion gh`'s and `legion leak-check pre-push`'s
// (ghTLSTimeouts), the daemon-API reads' (daemonClient) and `legion controller start`'s broker
// trade's (controllerDispatchBroker): its curl, the directory of its rate limit's stamps and the
// bound of its probes. Each is zero in the binary,
// where the record runs /usr/bin/curl, keeps its stamps under the system's temporary directory and
// bounds each probe at 5 s (tlstimeout.Recorder). Only this package's tests set them (TestMain,
// and the build legionBuild links); no code of the `legion` binary reads a variable for them.
var (
	tlsTimeoutCurl     string
	tlsTimeoutStampDir string
	tlsTimeoutBound    time.Duration
)

// ghTLSTimeouts records a TLS handshake timeout of the request relay, or a legacy guard read
// told through guardTLSTimeout. Neither has a child CPU measurement. Its curl starts through
// procgroup.NoReaper: legion gh reaps no child it did not start.
func ghTLSTimeouts(stderr io.Writer) *tlstimeout.Recorder {
	return &tlstimeout.Recorder{
		Client: "legion-gh", Stderr: stderr, Start: procgroup.NoReaper,
		Curl: tlsTimeoutCurl, StampDir: tlsTimeoutStampDir, Bound: tlsTimeoutBound,
	}
}

// guardTLSTimeout is what the leak guard's own gh read told of a stall of its TLS handshake
// (leakguard.Options.OnTLSTimeout, told), which `legion gh` and `legion leak-check pre-push`
// record once the call is over (recordGuardTLSTimeout): the host, "" where the guard told none,
// and the event, gh's own timeout line or the guard's own 8 s bound stopping gh before GitHub sent
// any answer, which the record line names.
type guardTLSTimeout struct {
	host  string
	event tlstimeout.Event
}

func (g *guardTLSTimeout) told(host string, event tlstimeout.Event) {
	g.host, g.event = host, event
}

// recordGuardTLSTimeout records, under ctx, what the leak guard's own gh read met (told), where it
// met one of the two events (its host is not empty) and a signal ended neither ctx nor any of
// also, the other contexts the call ran under (signalled): a call a signal stopped waits for no
// probe. It answers the status a signal that ended ctx during the record ends the command with
// (signalled), and whether one did: the record's probes end with ctx
// (tlstimeout.Recorder.RecordContext), so a SIGINT or a SIGTERM that comes while they run ends the
// command at once, with the status of a signal that came during the call itself.
func recordGuardTLSTimeout(ctx context.Context, told guardTLSTimeout, stderr io.Writer, also ...context.Context) (int, bool) {
	if _, ended := signalled(ctx); told.host == "" || ended {
		return 0, false
	}
	for _, ran := range also {
		if _, ended := signalled(ran); ended {
			return 0, false
		}
	}
	ghTLSTimeouts(stderr).RecordContext(ctx, told.host, told.event)
	return signalled(ctx)
}

// ghStderrTailBytes is how much of the end of gh's standard error runGhChild keeps, to read a TLS
// handshake timeout's line from (tlstimeout.HostInLine): gh prints that line last, alone.
const ghStderrTailBytes = 4 << 10

// ghStderrTail keeps the last ghStderrTailBytes of gh's standard error where gh's output is the
// caller's and this process's standard error is no terminal (runGhChild). Where gh's standard
// error goes through the stream copy's filter, it is handed what the filter passes on, beside the
// caller's descriptor, with no to. Otherwise it is the standard error runGhChild hands gh: every
// byte gh writes goes on to to at once, as gh's own write to that descriptor would, and a write to
// to that fails is dropped rather than handed back, so the copy goes on reading and gh never
// blocks on a full pipe. The one exception is to as this process's own standard error with no
// reader: that write kills this process with SIGPIPE, as gh's own write to that descriptor would
// have killed gh, and gh's writes fail after that, since nothing reads its pipe. One goroutine
// writes it, the stream copy's or exec's, and runGhChild reads kept once both Wait and the stream
// copy's wait have returned, which wait for that goroutine.
type ghStderrTail struct {
	to   io.Writer
	kept []byte
}

func (t *ghStderrTail) Write(p []byte) (int, error) {
	if t.to != nil {
		_, _ = t.to.Write(p)
	}
	if len(p) >= ghStderrTailBytes {
		t.kept = append(t.kept[:0], p[len(p)-ghStderrTailBytes:]...)
		return len(p), nil
	}
	if over := len(t.kept) + len(p) - ghStderrTailBytes; over > 0 {
		t.kept = append(t.kept[:0], t.kept[over:]...)
	}
	t.kept = append(t.kept, p...)
	return len(p), nil
}
