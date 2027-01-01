package main

import (
	"io"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
)

func ghTLSTimeouts(stderr io.Writer) *tlstimeout.Recorder {
	return clicmd.TLSTimeoutRecorder("legion-gh", stderr)
}
