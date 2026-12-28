package nogofilter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestCodeRulesReportInEnvoyFilesAndTheirControlCopiesAlone(t *testing.T) {
	const (
		ordinary = "bazel-out/k8-fastbuild-ST-64c6774b9f81/bin/"
		mapped   = "bazel-out/cfg/bin/"
	)
	reported := map[string]bool{
		"packages/envoy/internal/x/x.go":       true,
		"packages/envoy/infra/main.go":         false,
		"packages/envoy/infra/gcp/gcp.go":      false,
		"packages/daemon/internal/x/x.go":      false,
		"tools/models/cmd/models/main.go":      false,
		"packages/envoyage/x.go":               false,
		"external/m/packages/envoy/x.go":       false,
		"packages/daemon/packages/envoy/x.go":  false,
		mapped + "packages/envoy/x/zz_gen.go":  false,
		mapped + "packages/envoy/infra/gen.go": false,
	}
	for _, root := range []string{ordinary, mapped} {
		reported[root+"packages/envoy/internal/x/x_control_sources.patched/packages/envoy/internal/x/x.go"] = true
		reported[root+"packages/envoy/x_control_sources.patched/packages/envoy/x.go"] = true
		reported[root+"packages/envoy/infra/gcp/gcp_control_sources.patched/packages/envoy/infra/gcp/gcp.go"] = false
		reported[root+"packages/daemon/x/x_control_sources.patched/packages/daemon/x/x.go"] = false
		reported[root+"tools/x/x_control_sources.patched/tools/x/x.go"] = false
		reported[root+"packages/envoy/x/x.patched/packages/envoy/x/x.go"] = false
	}

	content, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("NOGO_SETTINGS_RUNFILE")))
	if err != nil {
		t.Fatal(err)
	}
	var rules map[string]struct {
		OnlyFiles    map[string]string `json:"only_files"`
		ExcludeFiles map[string]string `json:"exclude_files"`
	}
	if err := json.Unmarshal(content, &rules); err != nil {
		t.Fatal(err)
	}
	if len(rules) == 0 {
		t.Fatal("the emitted nogo config names no code rule")
	}
	matches := func(patterns map[string]string, path string) bool {
		for pattern := range patterns {
			if regexp.MustCompile(pattern).MatchString(path) {
				return true
			}
		}
		return false
	}
	for rule, files := range rules {
		for path, want := range reported {
			if got := matches(files.OnlyFiles, path) && !matches(files.ExcludeFiles, path); got != want {
				t.Errorf("%s reports in %s: %t, want %t", rule, path, got, want)
			}
		}
	}
}
