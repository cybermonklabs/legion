//go:build twobuild

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGoAndBrowserAgreeOnSchemaAdmission(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s must name the Postgres test server", storetest.DatabaseURLEnv)
	}
	fixtures := runtimeFixture(t, "packages/dispatch/e2e/fixtures/schema-admission")
	v44, v37 := filepath.Join(fixtures, "legion-envoy-v44.1.0"), filepath.Join(fixtures, "legion-envoy-v37.0.0")
	manifestPath := filepath.Join("pmdoc", "schema", "blocks.json")
	reader := documentSide{manifest: readManifest(t, filepath.Join(v44, manifestPath))}
	zero := t.TempDir()
	for path, content := range map[string]string{
		manifestPath:         `{"version":1,"nodes":[{"name":"doc","creatable_since":2}],"types":[]}`,
		"web/assets/page.js": `export const schema_creatable = 0;`,
	} {
		path = filepath.Join(zero, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const (
		instanceA = "00000000-0000-4000-8000-000000000001"
		instanceB = "00000000-0000-4000-8000-000000000002"
	)
	type versions struct{ version, creatable int }
	cases := []struct {
		name, page string
		a, b       versions
		wantFleet  fleetNumbers
		writable   bool
	}{
		{"v44 reads and writes beside v45", v44, versions{23, 18}, versions{22, 18}, fleetNumbers{22, 18, 2}, true},
		{"v37 cannot read what v45 creates", v37, versions{23, 18}, versions{16, 16}, fleetNumbers{16, 18, 2}, false},
		{"equal read and create bounds are writable", v37, versions{23, 16}, versions{16, 16}, fleetNumbers{16, 16, 2}, true},
		{"a live server cannot read what v44 creates", v44, versions{17, 17}, versions{22, 18}, fleetNumbers{17, 18, 2}, false},
		{"neither live server can create what v44 creates", v44, versions{23, 17}, versions{22, 17}, fleetNumbers{22, 17, 2}, false},
		{"a zero create version never writes", zero, versions{1, 1}, versions{1, 1}, fleetNumbers{1, 1, 2}, false},
	}
	type browserCase struct {
		Build string `json:"build"`
		Rows  string `json:"rows"`
	}
	browserCases := make([]browserCase, 0, len(cases))
	for _, c := range cases {
		browserCases = append(browserCases, browserCase{
			Build: c.page,
			Rows: fmt.Sprintf("%s|a|%d|%d\n%s|b|%d|%d",
				instanceA, c.a.version, c.a.creatable, instanceB, c.b.version, c.b.creatable),
		})
	}
	raw, err := json.Marshal(browserCases)
	if err != nil {
		t.Fatal(err)
	}
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), bun, filepath.Join(fixtures, "go-parity.ts"))
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"HOME=" + cmd.Dir, "TMPDIR=" + cmd.Dir}
	cmd.Stdin = bytes.NewReader(raw)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run the browser harness's schema check: %v\n%s", err, output)
	}
	var browser []bool
	if err := json.Unmarshal(output, &browser); err != nil || len(browser) != len(cases) {
		t.Fatalf("read %d browser decisions, got %q: %v", len(cases), strings.TrimSpace(string(output)), err)
	}
	database := storetest.Open(t)
	builds := &twoBuilds{dispatchPair: &dispatchPair{database: database}}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			if _, err := database.Pool.Exec(ctx, `truncate server_processes`); err != nil {
				t.Fatalf("clear the fixture registry: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into server_processes (instance, commit, schema_version, schema_creatable,
					started_at, heartbeat_at, owner_lock_protocol)
				values ($1::uuid, 'a', $3, $4, now() - interval '20 seconds', now() - interval '10 seconds', $7),
					($2::uuid, 'b', $5, $6, now() - interval '20 seconds', now() - interval '10 seconds', $7),
					('00000000-0000-4000-8000-000000000003', 'aged-low', 1, 1,
						now() - interval '20 seconds', now() - interval '20 seconds', $7),
					('00000000-0000-4000-8000-000000000004', 'aged-high', 24, 23,
						now() - interval '20 seconds', now() - interval '20 seconds', $7)`,
				instanceA, instanceB, c.a.version, c.a.creatable, c.b.version, c.b.creatable, store.OwnerLockProtocol,
			); err != nil {
				t.Fatalf("seed the fixture registry: %v", err)
			}
			manifest := readManifest(t, filepath.Join(c.page, manifestPath))
			writer := documentSide{manifest: manifest, page: manifest.page(pageSendsCreatable(t, filepath.Join(c.page, "web")))}
			fleet, err := builds.fleetWithin(ctx, processes.LiveWindow)
			if err != nil {
				t.Fatal(err)
			}
			if fleet != c.wantFleet {
				t.Errorf("live fleet: got %+v, want %+v", fleet, c.wantFleet)
			}
			goWritable := admittedScope(writer, reader, fleet) == writableScope
			if goWritable != c.writable || browser[i] != c.writable {
				t.Errorf("writable: Go=%v, TypeScript=%v, want %v", goWritable, browser[i], c.writable)
			}
			t.Logf("live fleet: %+v; writable: Go=%v, TypeScript=%v", fleet, goWritable, browser[i])
		})
	}
}
