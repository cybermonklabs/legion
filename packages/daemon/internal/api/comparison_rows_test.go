package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// If this test fails because it is brittle, delete it.
func TestACallerAboveTheDaemonsOwnContractIsLogged(t *testing.T) {
	t.Parallel()
	const caller = "192.0.2.1:41000"
	for _, tc := range []struct {
		name   string
		stated int
		warned bool
	}{
		{name: "a caller above this daemon's own", stated: DaemonAPIVersion() + 1, warned: true},
		{name: "a caller at this daemon's own", stated: DaemonAPIVersion()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			s := &server{log: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))}
			request := httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil)
			request.RemoteAddr = caller
			request.Header.Set(pluginContractHeader, strconv.Itoa(tc.stated))

			at := s.contractsFor(request)

			if at.restore != DaemonAPIVersion() || at.strip != DaemonAPIVersion() {
				t.Errorf("a caller at %d is served %d and %d, want this daemon's own %d on both sides", tc.stated, at.restore, at.strip, DaemonAPIVersion())
			}
			var lines []map[string]any
			for line := range strings.Lines(logs.String()) {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("decode the log line %q: %v", line, err)
				}
				lines = append(lines, entry)
			}
			if !tc.warned {
				if len(lines) != 0 {
					t.Errorf("a caller at this daemon's own contract logged %s, want no line: it is the edge, not above it", logs.String())
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("logs %s carry %d lines, want the one warning a caller above this contract gets", logs.String(), len(lines))
			}
			want := map[string]any{
				"level": "WARN", "msg": "api: serving a caller above this daemon's own contract",
				"pluginContract": float64(tc.stated), "daemonApiVersion": float64(DaemonAPIVersion()), "caller": caller,
			}
			for key, value := range want {
				if lines[0][key] != value {
					t.Errorf("the warning's %s is %v, want %v; line %s", key, lines[0][key], value, logs.String())
				}
			}
		})
	}
}

func TestANumberBelowOneIsNoContract(t *testing.T) {
	t.Parallel()
	s := &server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	stating := func(header string) *http.Request {
		request := httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil)
		request.RemoteAddr = statePodAddr + ":41000"
		if header != "" {
			request.Header.Set(pluginContractHeader, header)
		}
		return request
	}
	if unstated := s.contractsFor(stating("")); unstated != ownBody() {
		t.Fatalf("a caller that states no contract is placed at %+v, want this daemon's own body %+v", unstated, ownBody())
	}

	t.Run("a stated contract", func(t *testing.T) {
		for _, header := range []string{"0", "-1", "-46"} {
			if contract, stated := statedContract(stating(header)); stated || contract != 0 {
				t.Errorf("a header of %s states contract %d (%v), want none", header, contract, stated)
			}
			if placed := s.contractsFor(stating(header)); placed != ownBody() {
				t.Errorf("a caller stating %s is placed at %+v, want this daemon's own body %+v, as a caller that states nothing", header, placed, ownBody())
			}
		}
		if contract, stated := statedContract(stating("1")); !stated || contract != 1 {
			t.Errorf("a header of 1 states contract %d (%v), want 1", contract, stated)
		}
		if placed := s.contractsFor(stating("1")); placed.contract != 1 {
			t.Errorf("a caller stating 1 is placed at %+v, want by its header at 1", placed)
		}
	})

	t.Run("a recorded contract", func(t *testing.T) {
		none := []supervise.Claim{
			claimInPod("legion-legion-legion-208-planner", statePodUID, 0),
			claimInPod("legion-legion-legion-208-implementer", statePodUID, 0),
		}
		for _, c := range none {
			if recordsContract(c) {
				t.Errorf("a claim recording 0 records a contract: %+v", c)
			}
		}
		one := claimInPod("legion-legion-legion-208-planner", statePodUID, 1)
		if !recordsContract(one) {
			t.Errorf("a claim recording 1 records no contract: %+v", one)
		}
	})
}
