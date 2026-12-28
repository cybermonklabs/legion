package main

import (
	"io"
	"log"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

func podLogs(stderr io.Writer) (restore func()) {
	previous := log.Writer()
	log.SetOutput(redact.Writer(stderr))
	return func() { log.SetOutput(previous) }
}
