//go:build natslive && unix

// Command catchuprig is a test-only program: envoy-catchup's service (internal/catchup), made with
// catchup.New from the program's settings table (catchup.ReadSettings) and started with Start, as
// cmd/catchup makes and starts it, but with catchuptest's two data readers bound where cmd/catchup
// binds none that admits a session: catchuptest.Histories as the sessions' verified transition
// history and catchuptest.Chains as their predecessor chains; with catchuptest's hub gate
// (catchuptest.HubGate), whose rule checks no service, where cmd/catchup takes the hub's own rule;
// and with its rate slots on a slot clock of its own (catchup.SetSlotClock), which it steps once
// the service serves until the replica covers a rate slot (coverSlots), as catchuptest.Cover does.
// It builds only with the natslive tag, which SetSlotClock needs. The TypeScript rig of
// packages/envoy-client runs it against a NATS cluster that rig starts.
//
// With -plan it prints what such a rig needs to lay that cluster out (writePlan) and exits.
// Otherwise it listens at -listen, a loopback address whose port 0 is the kernel's choice, writes
// the address it took as the first line of its standard output, and serves there the service's
// /healthz, /readyz and /metrics beside one POST route for each method a rig fills the readers
// through:
//
//	/histories/set   {"sid": ..., "reading": catchup.ProfileReading}   Histories.Set
//	/histories/fail  {"sid": ..., "error": "..."}                      Histories.Fail
//	/chains/set      {"sid": ..., "rows": [catchup.ChainRow, ...]}     Chains.Set
//	/chains/failpage {"sid": ..., "offset": n, "error": "..."}         Chains.FailPage
//
// It listens on no port of the settings table's, since a rig cannot hand it a port that no other
// program takes first.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const name = "catchuprig"

func main() {
	ctx, stop := serviceboot.SignalContext(context.Background())
	code := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the program on args and environ, and answers its exit code: 2 when its arguments or
// settings are refused, 1 when its plan cannot be written, its listener cannot be opened, the
// service refused to start, its server failed or its drain did not end within the table's drain
// limit, and 0 otherwise. parent's end begins the drain.
func run(parent context.Context, args, environ []string, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	slog.SetDefault(logger)
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	printPlan := flags.Bool("plan", false, "print the plan of a rig's cluster and exit")
	listen := flags.String("listen", "", "the loopback address of the health and control routes")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		logger.Error("catchuprig arguments refused", "error", "unexpected argument")
		return 2
	}
	if *printPlan {
		if err := writePlan(stdout); err != nil {
			logger.Error("catchuprig could not write its plan", "error", err)
			return 1
		}
		return 0
	}
	if *listen == "" {
		logger.Error("catchuprig arguments refused", "error", "-listen is required")
		return 2
	}
	values, err := catchup.ReadSettings(environ)
	if err != nil {
		logger.Error("catch-up settings refused", "error", err)
		return 2
	}
	histories, chains := catchuptest.NewHistories(), catchuptest.NewChains()
	config := catchup.Config{Settings: values, Logger: logger, ProfileHistory: histories, Chain: chains, HubGate: hubGate()}
	slots := catchuptest.NewRunClock()
	clock := slots.Clock(1)
	catchup.SetSlotClock(&config, clock)
	service, err := catchup.New(config)
	if err != nil {
		logger.Error("catch-up settings refused", "error", err)
		return 2
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		logger.Error("catchuprig listen failed", "error", err)
		return 1
	}
	routes := controlHandler(histories, chains)
	routes.Handle("/", service.Handler())
	server := &http.Server{Handler: routes, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	served := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			served <- err
		}
	}()
	if _, err := fmt.Fprintln(stdout, listener.Addr().String()); err != nil {
		logger.Error("catchuprig could not write its address", "error", err)
		_ = server.Close()
		return 1
	}

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	started := make(chan error, 1)
	go func() { started <- service.Start(ctx) }()
	covered := make(chan error, 1)
	failed := false
	for {
		select {
		case err := <-started:
			if err == nil {
				// Start answers once, and a nil channel is never ready.
				started = nil
				go func() { covered <- coverSlots(service, slots) }()
				continue
			}
			if ctx.Err() == nil {
				logger.Error("catch-up start refused", "error", err)
				failed = true
			}
		case err := <-covered:
			if err == nil {
				covered = nil
				continue
			}
			logger.Error("catch-up covered no rate slot", "error", err)
			failed = true
		case <-ctx.Done():
		case err := <-served:
			logger.Error("catchuprig server failed", "error", err)
			failed = true
		}
		break
	}
	cancel()
	// The replica's slot loop parks on the clock no more once it stops, so a step still settling
	// waits for it no longer.
	clock.Leave()
	// serviceboot.Run drains once its parent has ended, so it takes the ended ctx.
	if err := serviceboot.Run(ctx, values.DrainLimit, func(ctx context.Context) error {
		return errors.Join(service.Stop(ctx), server.Shutdown(ctx))
	}); err != nil {
		logger.Error("catch-up stop failed", "setting", catchup.DrainLimitSetting, "drain_limit", values.DrainLimit.String(), "error", err)
		return 1
	}
	logger.Info("catch-up stopped")
	if failed {
		return 1
	}
	return 0
}

// controlHandler serves the readers' control routes, each one call of a reader's own method.
func controlHandler(histories *catchuptest.Histories, chains *catchuptest.Chains) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /histories/set", decoded(func(body struct {
		SID     string                 `json:"sid"`
		Reading catchup.ProfileReading `json:"reading"`
	}) {
		histories.Set(body.SID, body.Reading)
	}))
	mux.HandleFunc("POST /histories/fail", decoded(func(body struct {
		SID   string `json:"sid"`
		Error string `json:"error"`
	}) {
		histories.Fail(body.SID, errors.New(body.Error))
	}))
	mux.HandleFunc("POST /chains/set", decoded(func(body struct {
		SID  string             `json:"sid"`
		Rows []catchup.ChainRow `json:"rows"`
	}) {
		chains.Set(body.SID, body.Rows...)
	}))
	mux.HandleFunc("POST /chains/failpage", decoded(func(body struct {
		SID    string `json:"sid"`
		Offset int    `json:"offset"`
		Error  string `json:"error"`
	}) {
		chains.FailPage(body.SID, body.Offset, errors.New(body.Error))
	}))
	return mux
}

// hubGate is the hub gate maker catchuptest gives a service a test runs (catchuptest.HubGate),
// made on a *testing.B as stepOnHealthz makes its body.
func hubGate() bus.HubGateMaker {
	var maker bus.HubGateMaker
	testing.Benchmark(func(b *testing.B) { maker = catchuptest.HubGate(b) })
	return maker
}

// coverSlots steps run, the slot clock of service (catchup.SetSlotClock), a second at a time until
// the replica covers a rate slot, as its envoy_catchup_slots_held reads, and then leaves it
// standing, as catchuptest.Cover does: the replica writes its share of the slots at once, and on a
// clock that stands still it keeps covering them. RunClock.Step waits on a testing.TB, which a
// *testing.B gives it as stepOnHealthz's body is made; testing.Benchmark can call the body again,
// and a call after the first does nothing.
func coverSlots(service *catchup.Service, run *catchuptest.RunClock) error {
	const bound = 3 * time.Minute
	var err error
	done := false
	testing.Benchmark(func(b *testing.B) {
		if done {
			return
		}
		done = true
		until := run.Now() + bound
		for {
			held, readErr := slotsHeld(service)
			if readErr != nil || held > 0 {
				err = readErr
				return
			}
			if run.Now() >= until {
				err = fmt.Errorf("after %s on its slot clock the replica covers no rate slot", bound)
				return
			}
			run.Step(b, time.Second)
		}
	})
	return err
}

// slotsHeld is the envoy_catchup_slots_held that service's /metrics serves.
func slotsHeld(service *catchup.Service) (int64, error) {
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), catchup.SlotsHeldSeries+" "); ok {
			return strconv.ParseInt(value, 10, 64)
		}
	}
	return 0, fmt.Errorf("the replica's /metrics serves no %s", catchup.SlotsHeldSeries)
}

// decoded is a handler that decodes its request's body, every field known, and calls apply with
// it, answering 204, or 400 for a body that does not decode.
func decoded[T any](apply func(T)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body T
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		apply(body)
		w.WriteHeader(http.StatusNoContent)
	}
}
