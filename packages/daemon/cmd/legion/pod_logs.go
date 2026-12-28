package main

import (
	"io"
	"log"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

func podLogs(stderr io.Writer) (restore func()) {
	previous := log.Writer()
	log.SetOutput(redact.Writer(stderr))
	return func() { log.SetOutput(previous) }
}
