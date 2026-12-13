//go:build envoy_observation_test

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// The probe's observation build, which only tests build (the tag envoy_observation_test, after
// cmd/listener's observation build): its clock is a clocktest.Fake that moves only through the
// control server ENVOY_PROBE_CONTROL_ADDR names, on a loopback address alone, which also pauses
// the sends, holds the paths' receipts and releases or claims the role (package probe's
// control.go). The sends, the overdue scans, the receipts' ages and the maximum gauge's window run
// on that clock; the registrations, authentication, NATS and every network deadline run on the
// real clock, and the settings, the credentials, the registrations, the dial and the metrics run
// the production code, as in every other build. A test or a harness reads the clock's armed
// deadlines (GET /test/clock) and moves the clock only once the timer it expects is armed.
//
// The routes, under /test/:
//
//	GET  /test/clock          {"now", "armed"}: the clock's present and every deadline armed on it, earliest first
//	POST /test/clock          {"advance": D} or {"set": time}: move the clock, firing each timer due by then in
//	                          deadline order and waiting for what each does (a send, an overdue count, a held
//	                          receipt's release), then answer as GET does
//	POST /test/sends          {"paused": bool}: pause or resume the sends; 204
//	POST /test/holds          {"paths": [...]}: hold each path's frames unanswered; 204
//	POST /test/holds/release  {"paths": [...]}: answer the newest held copy of each message, its receipt now; 204
//	POST /test/holds/next     {"path", "age": D}: hold the path's next receipt until the message is D old; 204
//	POST /test/role           {"claim": bool}: claim the role, or release it, through the listener; 204, or
//	                          502 with what the listener answered

// probeClock is the probe's controlled clock, at the whole second the process started, so the
// times the probe serves and writes read as whole seconds until the clock is moved.
var probeClock = clocktest.New(time.Now().Truncate(time.Second))

// init replaces observation's default (clock_real.go), the real clock and no control, with this
// build's controlled clock and control server.
func init() {
	observation = observationControl
}

// observationControl is this build's observation: the controlled clock and the start of the
// control server on the loopback address ENVOY_PROBE_CONTROL_ADDR names, whose bound address the
// probe writes. It refuses an address that is not loopback, and no address at all, since the clock
// moves only through it.
func observationControl(lookup func(string) (string, bool)) (clock.Clock, func(*probe.Probe) error, error) {
	addr, _ := lookup(probe.ControlAddrSetting)
	if addr = strings.TrimSpace(addr); addr == "" {
		return nil, nil, fmt.Errorf("%s is required by the probe's observation build: its clock moves only through that control server", probe.ControlAddrSetting)
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, nil, fmt.Errorf("%s=%q is no host and port: %w", probe.ControlAddrSetting, addr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, nil, fmt.Errorf("%s=%q is not a loopback address: the control server moves the probe's clock and holds its receipts for any caller, so it binds an address of 127.0.0.0/8 or ::1 alone", probe.ControlAddrSetting, addr)
	}
	return probeClock, func(p *probe.Probe) error {
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("%s=%q: %w", probe.ControlAddrSetting, addr, err)
		}
		server := &http.Server{Handler: controlRoutes(p), ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = server.Serve(listener) }()
		p.ControlListening(listener.Addr().String())
		return nil
	}, nil
}

// controlRoutes is the control server's handler over p and probeClock.
func controlRoutes(p *probe.Probe) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test/clock", func(w http.ResponseWriter, _ *http.Request) {
		writeClock(w)
	})
	mux.HandleFunc("POST /test/clock", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Advance string     `json:"advance"`
			Set     *time.Time `json:"set"`
		}
		if !decode(w, r, &body) {
			return
		}
		switch {
		case body.Advance != "" && body.Set != nil:
			writeError(w, http.StatusBadRequest, errors.New("name advance or set, not both"))
			return
		case body.Set != nil:
			probeClock.Set(*body.Set)
		case body.Advance != "":
			d, err := time.ParseDuration(body.Advance)
			if err != nil || d < 0 {
				writeError(w, http.StatusBadRequest, fmt.Errorf("advance=%q is no duration of zero or more", body.Advance))
				return
			}
			probeClock.Advance(d)
		default:
			writeError(w, http.StatusBadRequest, errors.New("name advance or set"))
			return
		}
		writeClock(w)
	})
	mux.HandleFunc("POST /test/sends", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Paused *bool `json:"paused"`
		}
		if !decode(w, r, &body) {
			return
		}
		if body.Paused == nil {
			writeError(w, http.StatusBadRequest, errors.New("name paused, true or false"))
			return
		}
		p.PauseSends(*body.Paused)
		w.WriteHeader(http.StatusNoContent)
	})
	paths := func(apply func([]string) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Paths []string `json:"paths"`
			}
			if !decode(w, r, &body) {
				return
			}
			if err := apply(body.Paths); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
	mux.HandleFunc("POST /test/holds", paths(p.HoldPaths))
	mux.HandleFunc("POST /test/holds/release", paths(p.ReleasePaths))
	mux.HandleFunc("POST /test/holds/next", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Path string `json:"path"`
			Age  string `json:"age"`
		}
		if !decode(w, r, &body) {
			return
		}
		age, err := time.ParseDuration(body.Age)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("age=%q is no duration", body.Age))
			return
		}
		if err := p.HoldNextReceipt(body.Path, age); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /test/role", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Claim *bool `json:"claim"`
		}
		if !decode(w, r, &body) {
			return
		}
		if body.Claim == nil {
			writeError(w, http.StatusBadRequest, errors.New("name claim, true or false"))
			return
		}
		do := p.ReleaseRole
		if *body.Claim {
			do = p.ClaimRole
		}
		if err := do(); err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// decode reads r's JSON body into v, answering 400 and false when it cannot.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("decode the body: %w", err))
		return false
	}
	return true
}

func writeClock(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]any{"now": probeClock.Now(), "armed": probeClock.Armed()})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
