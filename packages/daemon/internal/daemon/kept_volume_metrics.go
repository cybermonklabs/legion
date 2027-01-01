package daemon

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
)

const (
	keptVolumeClaimsMetric   = "legion_kept_volume_claims"
	keptVolumeLimitMetric    = "legion_kept_volume_limit"
	keptVolumeRefusalsMetric = "legion_kept_volume_limit_refusals_total"
)

var metricLabelEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func withKeptVolumeMetrics(inner http.Handler, project string, read func() (sandbox.KeptVolumes, bool)) http.Handler {
	if inner == nil || read == nil {
		return inner
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(w, r)
		if r.Method != http.MethodGet || r.URL.Path != "/metrics" || r.URL.EscapedPath() != "/metrics" {
			return
		}
		if kept, keeps := read(); keeps {
			writeKeptVolumeMetrics(w, project, kept)
		}
	})
}

func writeKeptVolumeMetrics(w io.Writer, project string, kept sandbox.KeptVolumes) {
	labels := `{project="` + metricLabelEscape.Replace(project) + `"}`
	family := func(name, kind, help string, value int64) {
		_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s%s %d\n", name, help, name, kind, name, labels, value)
	}
	family(keptVolumeClaimsMetric, "gauge", "Issue Sandboxes of the project that own a kept volume claim, read from the daemon's Sandbox store", int64(kept.Claims))
	if kept.Limit != nil {
		family(keptVolumeLimitMetric, "gauge", "The project's runtime.kubernetes.sandbox.microvm.keep_volume_limit; absent while no limit is set", int64(*kept.Limit))
	}
	family(keptVolumeRefusalsMetric, "counter", "Refusals of a kept volume at the project's limit that this daemon process told: an issue Sandbox made with a pod-owned disk, or a wait of a launch under codex_issues", kept.Refusals)
}
