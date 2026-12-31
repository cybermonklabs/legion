package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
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
		{"internal/dispatch/store", "relayPoolSize", 0},
		{"internal/dispatch/store", "ListenerConnections", 0},
		{"internal/dispatch/store", "ListenerConnections - 1", 0},
		{"internal/dispatch/store", "LargeTableBytes", 0},
		{"internal/dispatch/store", "SmallIndexBuildBudget", 30 * time.Second},
		{"internal/dispatch/api/platform", "IndexBuildOverdueAfter", 6 * time.Hour},
		{"internal/dispatch/api/platform", "IndexBuildOverdueEvery", time.Hour},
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
