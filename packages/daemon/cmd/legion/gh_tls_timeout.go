package main

import (
	"context"
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
)

func ghTLSTimeouts(stderr io.Writer) *tlstimeout.Recorder {
	return clicmd.TLSTimeoutRecorder("legion-gh", stderr)
}

type guardTLSTimeout struct {
	host  string
	event tlstimeout.Event
}

func (g *guardTLSTimeout) told(host string, event tlstimeout.Event) {
	g.host, g.event = host, event
}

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
