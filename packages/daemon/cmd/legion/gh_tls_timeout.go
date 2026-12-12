package main

import (
	"context"
	"io"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/app/clicmd"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// ghTLSTimeouts records a TLS handshake timeout of the request relay, or a guard read
// told through guardTLSTimeout. Neither has a child CPU measurement. Its curl starts through
// procgroup.NoReaper: legion gh reaps no child it did not start.
func ghTLSTimeouts(stderr io.Writer) *tlstimeout.Recorder {
	return &tlstimeout.Recorder{
		Client: "legion-gh", Stderr: stderr, Start: procgroup.NoReaper,
		Curl: clicmd.TLSTimeoutCurl, StampDir: clicmd.TLSTimeoutStampDir, Bound: clicmd.TLSTimeoutBound,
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
