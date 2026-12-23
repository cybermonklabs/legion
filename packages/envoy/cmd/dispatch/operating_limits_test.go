package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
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
		{"internal/dispatch/store", false, []string{
			"sharedPoolSize", "RoomsPoolSize", "roomAppendsPoolSize", "healthPoolSize", "healthRetirementAllowance", "LeasePoolSize",
			"outboxPoolSize", "relayPoolSize", "compactionPoolSize", "textTreePoolSize", "registryPoolSize", "horizonPoolSize",
			"2 * githubGraphQLLanePoolSize",
			"listenerConnections", "HNSWFreezeConnections", "ConnectionsPerProcess", "2 * ConnectionsPerProcess", "listenerConnections - 1",
			"LargeTableBytes",
		}},
		{"internal/dispatch/store", true, []string{"SmallIndexBuildBudget"}},
		{"internal/dispatch/api", true, []string{"IndexBuildOverdueAfter", "IndexBuildOverdueEvery"}},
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
