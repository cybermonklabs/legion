package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pprofListeningAddress(output string) (string, bool) {
	loopback := netip.AddrFrom4([4]byte{127, 0, 0, 1})
	for _, line := range dispatchlog.ServerLines(output) {
		if line.Message != "dispatch: pprof listening" {
			continue
		}
		addr, ok := line.Field("addr")
		if !ok {
			continue
		}
		if parsed, err := netip.ParseAddrPort(addr); err == nil && parsed.Addr() == loopback {
			return addr, true
		}
	}
	return "", false
}

func (p *dispatchProcess) profiled(t *testing.T, path string) []byte {
	t.Helper()
	address := testwait.Until(t, "Dispatch's line naming its profiler's address", func() (string, bool) {
		return pprofListeningAddress(p.Output.String())
	})
	request, err := http.NewRequestWithContext(testwait.ReadingContext(t), http.MethodGet, "http://"+address+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s on Dispatch's profiler: %v", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s on Dispatch's profiler: %d, %v: %.200q", path, response.StatusCode, err, body)
	}
	return body
}

func (p *dispatchProcess) goroutines(t *testing.T) []string {
	t.Helper()
	stacks := string(p.profiled(t, "/debug/pprof/goroutine?debug=2"))
	if !strings.HasPrefix(stacks, "goroutine ") {
		t.Fatalf("Dispatch's profiler answered no goroutine stacks: %.300q", stacks)
	}
	return strings.Split(strings.TrimSpace(stacks), "\n\n")
}

func (p *dispatchProcess) roomFigures(t *testing.T) docs.RoomFigures {
	t.Helper()
	body := p.profiled(t, "/debug/vars")
	var vars struct {
		Rooms *docs.RoomFigures `json:"dispatch_rooms"`
	}
	if err := json.Unmarshal(body, &vars); err != nil || vars.Rooms == nil {
		t.Fatalf("read the rooms Dispatch holds: %v: %.200q", err, body)
	}
	return *vars.Rooms
}

func (p *dispatchProcess) goroutinesIn(t *testing.T, frames ...string) []string {
	t.Helper()
	return holding(p.goroutines(t), frames...)
}

func holding(traces []string, frames ...string) []string {
	var held []string
	for _, trace := range traces {
		if !slices.ContainsFunc(frames, func(frame string) bool { return !strings.Contains(trace, frame) }) {
			held = append(held, trace)
		}
	}
	return held
}

func functionName(function any) string {
	named := func(function any) string { return runtime.FuncForPC(reflect.ValueOf(function).Pointer()).Name() }
	if own, ours := strings.CutPrefix(named(function), strings.TrimSuffix(named(functionName), "functionName")); ours {
		return "main." + own
	}
	return named(function)
}

func TestDispatchRoomsReportsTheRoomsHeld(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"DISPATCH_PPROF_PORT": "0"},
	})
	process.waitHealthy(t)
	address, listening := pprofListeningAddress(process.Output.String())
	if !listening {
		t.Fatalf("Dispatch logged no line naming the profiler's address:\n%s", process.Output.String())
	}
	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"ROOM","name":"Rooms"}`, http.StatusCreated)
	for _, spec := range []string{"first", "second"} {
		var issue struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		created := process.call(t, http.MethodPost, "/api/v1/issues", `{"project":"ROOM","title":"Room `+spec+`","spec":"`+spec+`"}`, http.StatusCreated)
		if err := json.Unmarshal(created, &issue); err != nil || issue.PrimaryArtifactID == "" {
			t.Fatalf("create issue: %v: %s", err, created)
		}
		process.openEditor(t, issue.PrimaryArtifactID, spec+"\n")
	}

	response, err := http.Get("http://" + address + "/debug/vars")
	if err != nil {
		t.Fatalf("GET /debug/vars on the profiler: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	var vars map[string]json.RawMessage
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &vars) != nil {
		t.Fatalf("GET /debug/vars on the profiler = %d %.200q, want the process's expvar variables", response.StatusCode, body)
	}
	exported, ok := vars["dispatch_rooms"]
	if !ok {
		t.Fatalf("/debug/vars serves no dispatch_rooms variable")
	}
	var rooms struct {
		ResidentRooms *int `json:"resident_rooms"`
		Connections   *int `json:"connections"`
	}
	if err := json.Unmarshal(exported, &rooms); err != nil {
		t.Fatalf("decode dispatch_rooms %s: %v", exported, err)
	}
	if rooms.ResidentRooms == nil || *rooms.ResidentRooms != 2 || rooms.Connections == nil || *rooms.Connections != 2 {
		t.Fatalf("dispatch_rooms = %s, want resident_rooms 2 and connections 2 with two editors in two documents", exported)
	}
}

func TestPprofListeningAddressRequiresLoopback(t *testing.T) {
	t.Parallel()
	for _, valid := range []struct {
		name, line, want string
	}{
		{"text", `time=2026-12-18T17:50:20.860Z level=INFO msg="dispatch: pprof listening" addr=127.0.0.1:6060` + "\n", "127.0.0.1:6060"},
		{"slog_json", `{"time":"2026-12-18T17:50:20.860Z","level":"INFO","msg":"dispatch: pprof listening","addr":"127.0.0.1:6061"}` + "\n", "127.0.0.1:6061"},
		{"cloud_json", `{"time":"2026-12-18T17:50:20.860Z","severity":"INFO","message":"dispatch: pprof listening","addr":"127.0.0.1:6062"}` + "\n", "127.0.0.1:6062"},
		{"skips_non_loopback_then_reads_loopback",
			`time=2026-12-18T17:50:20.860Z level=INFO msg="dispatch: pprof listening" addr=0.0.0.0:6060` + "\n" +
				`time=2026-12-18T17:50:20.861Z level=INFO msg="dispatch: pprof listening" addr=127.0.0.1:6063` + "\n",
			"127.0.0.1:6063"},
	} {
		t.Run("accepts_"+valid.name, func(t *testing.T) {
			t.Parallel()
			got, ok := pprofListeningAddress(valid.line)
			if !ok || got != valid.want {
				t.Fatalf("pprofListeningAddress(%q) = %q, %t; want %q, true", valid.line, got, ok, valid.want)
			}
		})
	}
	for _, addr := range []string{"0.0.0.0:6060", "10.0.0.1:6060", "127.0.0.2:6060", "[::1]:6060", "example.com:6060", "127.0.0.1:http", "127.0.0.1:6060x", "127.0.0.1:", "127.0.0.1:70000"} {
		for _, form := range []struct{ name, line string }{
			{"text", `time=2026-12-18T17:50:20.860Z level=INFO msg="dispatch: pprof listening" addr=` + addr + "\n"},
			{"slog_json", `{"time":"2026-12-18T17:50:20.860Z","level":"INFO","msg":"dispatch: pprof listening","addr":"` + addr + `"}` + "\n"},
			{"cloud_json", `{"time":"2026-12-18T17:50:20.860Z","severity":"INFO","message":"dispatch: pprof listening","addr":"` + addr + `"}` + "\n"},
		} {
			t.Run("rejects_"+form.name+"_"+addr, func(t *testing.T) {
				t.Parallel()
				if got, ok := pprofListeningAddress(form.line); ok {
					t.Fatalf("pprofListeningAddress(%q) = %q, true; want rejected", form.line, got)
				}
			})
		}
	}
}
