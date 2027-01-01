package main

import (
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
)

func ghTLSTimeouts(stderr io.Writer) *tlstimeout.Recorder {
	return clicmd.TLSTimeoutRecorder("legion-gh", stderr)
}
