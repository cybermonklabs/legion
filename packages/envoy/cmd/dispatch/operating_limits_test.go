package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/oplimit"
)

func TestOperatingLimitsExportsUsableBounds(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"operating-limits"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch operating-limits: exit %d, stderr %q", code, stderr.String())
	}
	var printed struct {
		Limits []oplimit.Row `json:"limits"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("read operating limits: %v", err)
	}
	declared := oplimit.All()
	if len(declared) == 0 {
		t.Fatal("no package of the server declares an operating limit, so the export proves nothing")
	}
	if !slices.Equal(printed.Limits, declared) {
		t.Errorf("operating-limits printed %d rows, want the %d the packages declare:\n got %+v\nwant %+v",
			len(printed.Limits), len(declared), printed.Limits, declared)
	}
	seen := map[[2]string]bool{}
	for _, row := range printed.Limits {
		key := [2]string{row.Package, row.Name}
		if seen[key] {
			t.Errorf("multiple rows for %s/%s", row.Package, row.Name)
		}
		seen[key] = true
		if strings.TrimSpace(row.Bounds) == "" {
			t.Errorf("%s/%s: %q has no explanation", row.Package, row.Name, row.Value)
		}
		if count, err := strconv.Atoi(row.Value); err == nil {
			if count <= 0 {
				t.Errorf("%s/%s: %q is not a positive count", row.Package, row.Name, row.Value)
			}
		} else if bound, err := time.ParseDuration(row.Value); err != nil || bound <= 0 {
			t.Errorf("%s/%s: %q is neither a positive count nor a positive duration", row.Package, row.Name, row.Value)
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
