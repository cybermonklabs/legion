package main

import (
	"context"
	"io"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

var (
	tlsTimeoutCurl     string
	tlsTimeoutStampDir string
	tlsTimeoutBound    time.Duration
)

func ghTLSTimeouts(stderr io.Writer) *tlstimeout.Recorder {
	return &tlstimeout.Recorder{
		Client: "legion-gh", Stderr: stderr, Start: procgroup.NoReaper,
		Curl: tlsTimeoutCurl, StampDir: tlsTimeoutStampDir, Bound: tlsTimeoutBound,
	}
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
