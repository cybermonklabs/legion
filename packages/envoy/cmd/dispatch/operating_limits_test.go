package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/oplimit"
)

func TestOperatingLimitsExportsUsableBounds(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"operating-limits"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch operating-limits: exit %d, stderr %q", code, stderr.String())
	}
	var printed struct {
		Limits []struct {
			Package string `json:"package"`
			Name    string `json:"name"`
			Value   string `json:"value"`
			Bounds  string `json:"bounds"`
		} `json:"limits"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("read operating limits: %v", err)
	}

	for _, example := range []struct {
		pkg, name string
		maximum   time.Duration
	}{
		{"internal/dispatch/processes", "HeartbeatInterval", 15 * time.Second},
		{"internal/pgmigrate", "LockTimeout", 30 * time.Second},
		{"internal/pgmigrate", "IndexBuildStatementTimeout", 10 * time.Minute},
		{"internal/dispatch/outbox", "RelayPoolSize", 0},
		{"cmd/dispatch", "listenerConnections", 0},
		{"cmd/dispatch", "listenerConnections - 1", 0},
	} {
		found := false
		for _, row := range printed.Limits {
			if row.Package != example.pkg || row.Name != example.name {
				continue
			}
			if strings.TrimSpace(row.Bounds) == "" {
				t.Errorf("%s/%s: %q has no explanation", example.pkg, example.name, row.Value)
			}
			if example.maximum == 0 {
				if count, err := strconv.Atoi(row.Value); err != nil || count <= 0 {
					t.Errorf("%s/%s: %q is not a positive count", example.pkg, example.name, row.Value)
				}
			} else if bound, err := time.ParseDuration(row.Value); err != nil || bound <= 0 || bound > example.maximum {
				t.Errorf("%s/%s: %q is not a positive duration at most %s", example.pkg, example.name, row.Value, example.maximum)
			}
			if found {
				t.Errorf("multiple rows for %s/%s", example.pkg, example.name)
			}
			found = true
		}
		if !found {
			t.Errorf("missing %s/%s", example.pkg, example.name)
		}
	}
}

func TestOperatingLimitsRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), []string{"operating-limits", "extra"}, envGetter(nil), &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `"extra"`) {
		t.Errorf("envoy-dispatch operating-limits extra: exit %d, stdout %q, stderr %q; want exit 2 naming the argument", code, stdout.String(), stderr.String())
	}
}

// Each pool's operating-limits row answers the constant its package sets (a pool's size, or the
// connections the registry, the HNSW freeze and the listeners hold), and the rows sum to
// cmd/dispatch's connectionsPerProcess row: a row removed, renamed or built from another value, or
// a connectionsPerProcess row that the listed constants do not sum to, fails here.
// TestDeclaredPurposePoolsSumToConnectionsPerProcess holds connectionsPerProcess to the Purposes it
// lists and to the registry's, the HNSW freeze's and the listeners' connections.
func TestThePoolRowsSumToConnectionsPerProcess(t *testing.T) {
	t.Parallel()
	rows := make(map[[2]string]string)
	for _, row := range oplimit.All() {
		rows[[2]string{row.Package, row.Name}] = row.Value
	}
	pools := []struct {
		pkg, name string
		size      int
	}{
		{"internal/dispatch/store", "SharedPoolSize", store.SharedPoolSize},
		{"internal/dispatch/docs", "RoomsPoolSize", docs.RoomsPoolSize},
		{"internal/dispatch/docs", "RoomAppendsPoolSize", docs.RoomAppendsPoolSize},
		{"internal/dispatch/docs", "CompactionPoolSize", docs.CompactionPoolSize},
		{"internal/dispatch/duty", "LeasePoolSize", duty.LeasePoolSize},
		{"internal/dispatch/outbox", "PoolSize", outbox.PoolSize},
		{"internal/dispatch/outbox", "RelayPoolSize", outbox.RelayPoolSize},
		{"internal/dispatch/texttreefill", "PoolSize", texttreefill.PoolSize},
		{"internal/dispatch/events", "HorizonPoolSize", events.HorizonPoolSize},
		{"internal/dispatch/githubapp/ratelimit", "2 * GraphQLLanePoolSize", 2 * ratelimit.GraphQLLanePoolSize},
		{"cmd/dispatch", "healthPoolSize", healthPoolSize},
		{"internal/dispatch/store", "HealthRetirementAllowance", store.HealthRetirementAllowance},
		{"internal/dispatch/processes", "RegistryPoolSize", processes.RegistryPoolSize},
		{"internal/dispatch/hnswfreeze", "Connections", hnswfreeze.Connections},
		{"cmd/dispatch", "listenerConnections", listenerConnections},
	}
	sum := 0
	for _, pool := range pools {
		if got, want := rows[[2]string{pool.pkg, pool.name}], strconv.Itoa(pool.size); got != want {
			t.Errorf("%s limit %q = %q, want %q", pool.pkg, pool.name, got, want)
		}
		sum += pool.size
	}
	if got, want := rows[[2]string{"cmd/dispatch", "connectionsPerProcess"}], strconv.Itoa(sum); got != want {
		t.Errorf("the pool rows sum to %s, and cmd/dispatch's connectionsPerProcess row is %q", want, got)
	}
	if got, want := rows[[2]string{"cmd/dispatch", "listenerConnections - 1"}], strconv.Itoa(listenerConnections-1); got != want {
		t.Errorf("cmd/dispatch limit %q = %q, want %q", "listenerConnections - 1", got, want)
	}
}
