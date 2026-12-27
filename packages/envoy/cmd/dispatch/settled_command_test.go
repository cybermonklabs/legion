package main

import (
	"io"
	"log/slog"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func settledCommand(t *testing.T, server *testnats.Server, command func() int) int {
	t.Helper()
	before := map[uint64]bool{}
	for _, connection := range server.Connections(t) {
		before[connection.Cid] = true
	}
	var logs logtest.Buffer
	defer logtest.Swap(t, slog.NewTextHandler(io.MultiWriter(os.Stderr, &logs), nil))()
	defer func() {
		for _, connection := range server.Connections(t) {
			if before[connection.Cid] {
				continue
			}
			name := " name=" + connection.Name
			logtest.AwaitLogged(t, &logs, "the command's client "+connection.Name+" to write its last lines",
				`msg="envoy nats connection closed"`+name, `msg="envoy nats recovery cancelled"`+name)
		}
	}()
	return command()
}

func loggingToStderr() bus.DialOption {
	return bus.WithLogger(slog.New(slog.NewTextHandler(os.Stderr, nil)))
}
