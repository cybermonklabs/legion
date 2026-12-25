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
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGoAndBrowserAgreeOnSchemaAdmission(t *testing.T) {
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
	type versions struct{ version, creatable int }
	cases := []struct {
		name, page string
		a, b       versions
		writable   bool
	}{
		{"v44 reads and writes beside v45", v44, versions{23, 18}, versions{22, 18}, true},
		{"v37 cannot read what v45 creates", v37, versions{23, 18}, versions{16, 16}, false},
		{"equal read and create bounds are writable", v37, versions{23, 16}, versions{16, 16}, true},
		{"a live server cannot read what v44 creates", v44, versions{17, 17}, versions{22, 18}, false},
		{"neither live server can create what v44 creates", v44, versions{23, 17}, versions{22, 17}, false},
		{"a zero create version never writes", zero, versions{1, 1}, versions{1, 1}, false},
	}
	type browserCase struct {
		Build string `json:"build"`
		Rows  string `json:"rows"`
	}
	browserCases := make([]browserCase, 0, len(cases))
	for _, c := range cases {
		browserCases = append(browserCases, browserCase{
			Build: c.page,
			Rows:  fmt.Sprintf("a|%d|%d\nb|%d|%d", c.a.version, c.a.creatable, c.b.version, c.b.creatable),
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
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			manifest := readManifest(t, filepath.Join(c.page, manifestPath))
			writer := documentSide{manifest: manifest, page: manifest.page(pageSendsCreatable(t, filepath.Join(c.page, "web")))}
			fleet := fleetNumbers{
				minVersion:   min(c.a.version, c.b.version),
				maxCreatable: max(c.a.creatable, c.b.creatable),
				live:         2,
			}
			goWritable := admittedScope(writer, reader, fleet) == writableScope
			if goWritable != c.writable || browser[i] != c.writable {
				t.Errorf("writable: Go=%v, TypeScript=%v, want %v", goWritable, browser[i], c.writable)
			}
		})
	}
}
