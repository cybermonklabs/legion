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

func TestOperatingLimitsPrintsEveryDeclaredLimit(t *testing.T) {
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

	found := make(map[[2]string]string, len(printed.Limits))
	for i, row := range printed.Limits {
		key := [2]string{row.Package, row.Name}
		found[key] = row.Value
		if strings.TrimSpace(row.Bounds) == "" {
			t.Errorf("%s: %q needs bounds", row.Package, row.Name)
		}
		if i > 0 {
			prev := printed.Limits[i-1]
			if prev.Package > row.Package || (prev.Package == row.Package && prev.Name > row.Name) {
				t.Errorf("%s/%s printed before %s/%s out of order", prev.Package, prev.Name, row.Package, row.Name)
			}
		}
	}

	for _, group := range []struct {
		pkg       string
		durations bool
		names     []string
	}{
		{"cmd/dispatch", false, []string{"healthPoolSize", "listenerConnections", "listenerConnections - 1", "connectionsPerProcess", "2 * connectionsPerProcess"}},
		{"internal/dispatch/store", false, []string{"HealthRetirementAllowance", "SharedPoolSize"}},
		{"internal/dispatch/githubapp/ratelimit", false, []string{"2 * GraphQLLanePoolSize"}},
		{"internal/dispatch/docs", false, []string{"RoomsPoolSize", "RoomAppendsPoolSize", "CompactionPoolSize"}},
		{"internal/dispatch/duty", false, []string{"LeasePoolSize"}},
		{"internal/dispatch/outbox", false, []string{"PoolSize", "RelayPoolSize"}},
		{"internal/dispatch/texttreefill", false, []string{"PoolSize"}},
		{"internal/dispatch/events", false, []string{"HorizonPoolSize"}},
		{"internal/dispatch/processes", false, []string{"RegistryPoolSize"}},
		{"internal/dispatch/hnswfreeze", false, []string{"Connections"}},
		{"internal/dispatch/delivery", false, []string{"attributionCandidateBound"}},
		{"internal/dispatch/delivery", true, []string{"intakeHoldTTL", "intakeHoldRenew", "durableBindInterval"}},
		{"internal/dispatch/processes", true, []string{"HeartbeatInterval", "LiveWindow", "LiveWindow + HeartbeatInterval"}},
		{"internal/pgmigrate", true, []string{"LockTimeout"}},
	} {
		for _, name := range group.names {
			value, ok := found[[2]string{group.pkg, name}]
			if !ok {
				t.Errorf("%s: missing row %q", group.pkg, name)
				continue
			}
			if group.durations {
				if _, err := time.ParseDuration(value); err != nil {
					t.Errorf("%s: %q = %q, want a duration: %v", group.pkg, name, value, err)
				}
			} else if count, err := strconv.Atoi(value); err != nil || count <= 0 {
				t.Errorf("%s: %q = %q, want a positive integer", group.pkg, name, value)
			}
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
