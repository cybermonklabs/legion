package main

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/podview"
)

const podViewProject = "example-project"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_POD_VIEW_PROJECT": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.PodView.Enabled() {
			t.Errorf("no DISPATCH_POD_VIEW_PROJECT: PodView = %+v, want none", boot.PodView)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": " " + podViewProject + " "}); boot.PodView.Project != podViewProject {
			t.Errorf("DISPATCH_POD_VIEW_PROJECT: project = %q, want the trimmed id", boot.PodView.Project)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": "Example_Project"}, `DISPATCH_POD_VIEW_PROJECT: "Example_Project" is not a Google Cloud project id`)
	},
	"DISPATCH_POD_VIEW_LOCATIONS": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject,
			"DISPATCH_POD_VIEW_LOCATIONS": " example-cluster/example-sessions , ,example-other/example-sessions"})
		want := []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}, {Cluster: "example-other", Namespace: "example-sessions"}}
		if !slices.Equal(boot.PodView.Locations, want) {
			t.Errorf("DISPATCH_POD_VIEW_LOCATIONS: locations = %v, want %v", boot.PodView.Locations, want)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_LOCATIONS": "example-cluster"},
			`DISPATCH_POD_VIEW_LOCATIONS: "example-cluster/" is not a cluster/namespace pair of Kubernetes names`)
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_LOCATIONS": "example-cluster/example-sessions"}, "DISPATCH_POD_VIEW_LOCATIONS: read only beside the pod view's project")
	},
	"DISPATCH_POD_VIEW_EVICTIONS": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject,
			"DISPATCH_POD_VIEW_EVICTIONS": "example:evictions_a, ,example_evictions_b"})
		if !slices.Equal(boot.PodView.Evictions, []string{"example:evictions_a", "example_evictions_b"}) {
			t.Errorf("DISPATCH_POD_VIEW_EVICTIONS: evictions = %q, want the two names", boot.PodView.Evictions)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_EVICTIONS": `x{pod=~".*"}`}, "not a Prometheus metric name")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_EVICTIONS": "example_evictions"}, "DISPATCH_POD_VIEW_EVICTIONS: read only beside the pod view's project")
	},
	"DISPATCH_POD_VIEW_OOM_KILLS": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_OOM_KILLS": " example:oom_kills "})
		if boot.PodView.OOMKills != "example:oom_kills" {
			t.Errorf("DISPATCH_POD_VIEW_OOM_KILLS: counter = %q, want the trimmed name", boot.PodView.OOMKills)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_OOM_KILLS": "kills[1h]"}, "not a Prometheus metric name")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_OOM_KILLS": "example_oom_kills"}, "DISPATCH_POD_VIEW_OOM_KILLS: read only beside the pod view's project")
	},
	"DISPATCH_POD_VIEW_DISK_VOLUME": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_DISK_VOLUME": " work "})
		if boot.PodView.DiskVolume != "work" {
			t.Errorf("DISPATCH_POD_VIEW_DISK_VOLUME: volume = %q, want the trimmed name", boot.PodView.DiskVolume)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_DISK_VOLUME": `work"}`}, "not a Kubernetes volume name")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_DISK_VOLUME": "work"}, "DISPATCH_POD_VIEW_DISK_VOLUME: read only beside the pod view's project")
	},
	"DISPATCH_POD_VIEW_GUEST_DISK_USED": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_DISK_VOLUME": "work",
			"DISPATCH_POD_VIEW_GUEST_DISK_USED": " example:guest_used "})
		if boot.PodView.GuestDiskUsed != "example:guest_used" {
			t.Errorf("DISPATCH_POD_VIEW_GUEST_DISK_USED: distribution = %q, want the trimmed name", boot.PodView.GuestDiskUsed)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_DISK_VOLUME": "work",
			"DISPATCH_POD_VIEW_GUEST_DISK_USED": "used[5m]"}, "not a Prometheus metric name")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_GUEST_DISK_USED": "example_guest_used"},
			"DISPATCH_POD_VIEW_GUEST_DISK_USED: read only beside the disk volume")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_GUEST_DISK_USED": "example_guest_used"}, "DISPATCH_POD_VIEW_GUEST_DISK_USED: read only beside the pod view's project")
	},
	"DISPATCH_POD_VIEW_GUEST_DISK_TOTAL": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_DISK_VOLUME": "work",
			"DISPATCH_POD_VIEW_GUEST_DISK_USED": "example:guest_used", "DISPATCH_POD_VIEW_GUEST_DISK_TOTAL": " example:guest_total "})
		if boot.PodView.GuestDiskTotal != "example:guest_total" {
			t.Errorf("DISPATCH_POD_VIEW_GUEST_DISK_TOTAL: distribution = %q, want the trimmed name", boot.PodView.GuestDiskTotal)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_DISK_VOLUME": "work",
			"DISPATCH_POD_VIEW_GUEST_DISK_TOTAL": `total{pod_name=~".*"}`}, "not a Prometheus metric name")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_GUEST_DISK_TOTAL": "example_guest_total"},
			"DISPATCH_POD_VIEW_GUEST_DISK_TOTAL: read only beside the disk volume")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_DISK_VOLUME": "work",
			"DISPATCH_POD_VIEW_GUEST_DISK_TOTAL": "example_guest_total"}, "DISPATCH_POD_VIEW_GUEST_DISK_TOTAL: read only beside the guest's used bytes")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_GUEST_DISK_TOTAL": "example_guest_total"}, "DISPATCH_POD_VIEW_GUEST_DISK_TOTAL: read only beside the pod view's project")
	},
	"DISPATCH_POD_VIEW_SPEND_TABLE": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_SPEND_TABLE": "example-project.spend.why_v"})
		if boot.PodView.SpendTable != "example-project.spend.why_v" {
			t.Errorf("DISPATCH_POD_VIEW_SPEND_TABLE: table = %q, want the value", boot.PodView.SpendTable)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_SPEND_TABLE": "spend.why_v"}, "not a BigQuery table name")
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_SPEND_TABLE": "example-project.spend.why_v"}, "DISPATCH_POD_VIEW_SPEND_TABLE: read only beside the pod view's project")
	},
	"DISPATCH_POD_VIEW_CALLS_TABLE": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_CALLS_TABLE": "example-project.spend.calls"})
		if boot.PodView.CallsTable != "example-project.spend.calls" {
			t.Errorf("DISPATCH_POD_VIEW_CALLS_TABLE: table = %q, want the value", boot.PodView.CallsTable)
		}
		refusedWith(t, map[string]string{"DISPATCH_POD_VIEW_PROJECT": podViewProject, "DISPATCH_POD_VIEW_CALLS_TABLE": "example-project.spend.calls`; drop"}, "not a BigQuery table name")
	},
})
