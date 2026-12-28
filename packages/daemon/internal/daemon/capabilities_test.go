package daemon

import (
	"bytes"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var reserved = config.Reservation{CPU: "500m", CPURequest: "500m", Memory: "1Gi", MemoryRequest: "1Gi"}

var bursting = config.Reservation{CPU: "1", CPURequest: "1000m", Memory: "32Gi", MemoryRequest: "8Gi"}

var spelledApart = config.Reservation{CPU: "1", CPURequest: "1000m", Memory: "1Gi", MemoryRequest: "1024Mi"}

func TestDeploymentReadsTheConfigurationAlone(t *testing.T) {
	t.Parallel()
	decided := map[capabilities.Name]string{capabilities.Secrets: "dispatch://LEGION-205 enrolls pods later"}
	kubernetes := func(resources config.PodResources, agentSecrets *config.AgentSecretsConfig, launch config.ControllerLaunch) config.Config {
		return config.Config{
			Runtime:          config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{Resources: resources, AgentSecrets: agentSecrets}},
			ControllerLaunch: launch,
			Capabilities:     config.Capabilities{Decided: decided},
		}
	}
	for _, tc := range []struct {
		name string
		cfg  config.Config
		want capabilities.Deployment
	}{
		{"tmux", config.Config{Runtime: config.Runtime{Name: "tmux"}, Capabilities: config.Capabilities{Decided: decided}},
			capabilities.Deployment{Runtime: "tmux", Decided: decided}},
		{"nothing reserved, no broker", kubernetes(config.PodResources{}, nil, config.ControllerLaunchOperator),
			capabilities.Deployment{Runtime: "kubernetes", Decided: decided, UnreservedPods: []capabilities.Pod{capabilities.PodIssue}}},
		{"the issue pod reserved, a broker configured", kubernetes(config.PodResources{Issue: reserved},
			&config.AgentSecretsConfig{URL: "https://secrets.internal.example"}, config.ControllerLaunchOperator),
			capabilities.Deployment{Runtime: "kubernetes", Decided: decided}},
		{"the issue pod missing one quantity, and the controller under controller: daemon", kubernetes(config.PodResources{Issue: config.Reservation{CPU: "2"}}, nil, config.ControllerLaunchDaemon),
			capabilities.Deployment{Runtime: "kubernetes", Decided: decided, UnreservedPods: []capabilities.Pod{capabilities.PodIssue, capabilities.PodController}}},
		{"both pods requesting less than their limits", kubernetes(config.PodResources{Issue: bursting, Controller: bursting}, nil, config.ControllerLaunchDaemon),
			capabilities.Deployment{Runtime: "kubernetes", Decided: decided, BurstablePods: []capabilities.Pod{capabilities.PodIssue, capabilities.PodController}}},
		{"a Burstable controller the daemon does not launch", kubernetes(config.PodResources{Issue: reserved, Controller: bursting}, nil, config.ControllerLaunchOperator),
			capabilities.Deployment{Runtime: "kubernetes", Decided: decided}},
		{"a request spelled apart from its equal limit", kubernetes(config.PodResources{Issue: spelledApart, Controller: spelledApart}, nil, config.ControllerLaunchDaemon),
			capabilities.Deployment{Runtime: "kubernetes", Decided: decided}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Deployment(tc.cfg); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Deployment(cfg) = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestReportCapabilitiesLogsAtBootAndOnChangeAlone(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	s := &supervision{
		cfg:         config.Config{Runtime: config.Runtime{Name: "tmux"}},
		log:         slog.New(slog.NewTextHandler(&logged, nil)),
		refreshGate: supervise.NewRefreshGate(0),
	}
	warnings := func() int { return strings.Count(logged.String(), "level=WARN") }

	if got, want := s.reportCapabilities(), []string{"secrets", "model-fallback", "resource-limits"}; !slices.Equal(got, want) {
		t.Fatalf("reportCapabilities at boot = %v, want %v", got, want)
	}
	if warnings() != 3 {
		t.Fatalf("boot logged %d warnings, want one per open row (3):\n%s", warnings(), logged.String())
	}
	for _, want := range []string{
		`msg="capability secrets is open: the tmux runtime enrolls no process with the secrets broker; to record a decision, add to legion.yaml: capabilities.decided.secrets: \"<reason>\""`,
		`configLine="capabilities.decided.model-fallback: \"<reason>\""`,
	} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the boot report lacks %s:\n%s", want, logged.String())
		}
	}

	s.reportCapabilities()
	if warnings() != 3 {
		t.Fatalf("an unchanged set logged again (%d warnings):\n%s", warnings(), logged.String())
	}

	s.imageReport.ModelFallback = "on"
	if got, want := s.reportCapabilities(), []string{"secrets", "resource-limits"}; !slices.Equal(got, want) {
		t.Fatalf("reportCapabilities after the read = %v, want %v", got, want)
	}
	if warnings() != 5 {
		t.Fatalf("the changed set logged %d warnings in all, want 3 then 2 (5):\n%s", warnings(), logged.String())
	}
	if strings.Count(logged.String(), "capability model-fallback is open") != 1 {
		t.Fatalf("model-fallback was logged after it closed:\n%s", logged.String())
	}
}

func TestReportCapabilitiesCarriesTheProbesCapacityWaits(t *testing.T) {
	t.Parallel()
	reason := "probe pod legion-probe-legion-1d10089a0000 is Unschedulable: 0/83 nodes are available: 25 Insufficient cpu"
	decided := map[capabilities.Name]string{capabilities.Secrets: "dispatch://LEGION-205 enrolls pods later"}
	cfg := config.Config{
		Runtime:      config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{Resources: config.DefaultResources()}},
		Capabilities: config.Capabilities{Decided: decided},
	}
	var logged bytes.Buffer
	s := &supervision{cfg: cfg, log: slog.New(slog.NewTextHandler(&logged, nil)), probed: true,
		imageReport: bootprobe.ImageReport{ModelFallback: "on", CapacityWaits: 2, CapacityReason: reason},
		refreshGate: supervise.NewRefreshGate(0)}

	if got, want := s.reportCapabilities(), []string{"pool-capacity"}; !slices.Equal(got, want) {
		t.Fatalf("reportCapabilities = %v, want %v", got, want)
	}
	if want := "the image probe pod was Unschedulable 2 time(s) at boot before it scheduled: " + reason; !strings.Contains(logged.String(), want) {
		t.Fatalf("the open row was logged without the count and the reason:\n%s", logged.String())
	}

	decided[capabilities.PoolCapacity] = "the pool is sized for the trees; the probe waits"
	if got := s.reportCapabilities(); len(got) != 0 {
		t.Fatalf("reportCapabilities with the row decided = %v, want none open", got)
	}

	s.imageReport.CapacityWaits, s.imageReport.CapacityReason = 0, ""
	if got := states(s.deployment().Report())[capabilities.PoolCapacity]; got.Status != capabilities.StatusPresent || got.Detail != "the image probe pod scheduled at its first attempt" {
		t.Fatalf("pool-capacity with no wait = %s (%s), want present", got.Status, got.Detail)
	}
}

func TestTheCapabilityReportReadsTheCachesHealth(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Runtime:      config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{Resources: config.DefaultResources()}},
		Capabilities: config.Capabilities{Decided: map[capabilities.Name]string{capabilities.Secrets: "dispatch://LEGION-205 enrolls pods later"}},
	}
	volume, roomy, full := uint64(20<<30), uint64(12<<30), uint64(107374182)
	repackFailed := time.Date(2026, 11, 19, 2, 15, 33, 0, time.UTC)
	const claimName = "cache-legion-legion-cache-acme-widgets-d782c874"
	gadgets := sandbox.CacheStatus{Repo: ghrepo.MustParse("acme/gadgets"), Sandbox: "legion-legion-cache-acme-gadgets-1b2c3d4e", State: "ready", Ready: true,
		Claim: "cache-legion-legion-cache-acme-gadgets-1b2c3d4e", Health: &repocache.Health{Ready: true, Repo: "acme/gadgets", Bytes: 3 << 30, VolumeBytes: &volume, AvailableBytes: &roomy}}
	widgets := func(health repocache.Health) sandbox.CacheStatus {
		health.Ready, health.Repo, health.Bytes, health.VolumeBytes = true, "acme/widgets", 20830591386, &volume
		return sandbox.CacheStatus{Repo: ghrepo.MustParse("acme/widgets"), Sandbox: "legion-legion-cache-acme-widgets-d782c874", State: "ready", Ready: true,
			Claim: claimName, Health: &health}
	}
	var statuses []sandbox.CacheStatus
	var logged bytes.Buffer
	s := &supervision{cfg: cfg, log: slog.New(slog.NewTextHandler(&logged, nil)), probed: true,
		imageReport: bootprobe.ImageReport{ModelFallback: "on"}, refreshGate: supervise.NewRefreshGate(0),
		cacheStatuses: func() []sandbox.CacheStatus { return statuses }}
	const opened = "capability repository-cache-room is open: "

	statuses = []sandbox.CacheStatus{gadgets, widgets(repocache.Health{AvailableBytes: &roomy})}
	if got := s.reportCapabilities(); slices.Contains(got, string(capabilities.RepositoryCacheRoom)) {
		t.Fatalf("reportCapabilities with no cache out of room = %v, want no %s", got, capabilities.RepositoryCacheRoom)
	}
	row := states(s.deploymentWith(statuses).Report())[capabilities.RepositoryCacheRoom]
	if row.Status != capabilities.StatusPresent || row.Source != capabilities.SourceCaches || !strings.Contains(row.Detail, "(2 caches read)") {
		t.Fatalf("the state's row with no cache out of room = %s from %q (%s), want present from the caches, counting the two read", row.Status, row.Source, row.Detail)
	}

	statuses = []sandbox.CacheStatus{gadgets, widgets(repocache.Health{AvailableBytes: &full, RepackOutOfSpaceAt: repackFailed})}
	for tick := range 2 {
		if got, want := s.reportCapabilities(), []string{string(capabilities.RepositoryCacheRoom)}; !slices.Equal(got, want) {
			t.Fatalf("reportCapabilities at tick %d with a cache whose repack ran out of room = %v, want %v", tick, got, want)
		}
	}
	if count := strings.Count(logged.String(), opened); count != 1 {
		t.Fatalf("the open row was logged %d times over two ticks, want once:\n%s", count, logged.String())
	}
	var line string
	for logLine := range strings.Lines(logged.String()) {
		if strings.Contains(logLine, opened) {
			line = logLine
		}
	}
	for _, want := range []string{
		"acme/widgets",
		claimName,
		`configLine="capabilities.decided.repository-cache-room: \"<reason>\""`,
		`source=caches`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("the open row's warning lacks %s:\n%s", want, logged.String())
		}
	}

	statuses = []sandbox.CacheStatus{gadgets, widgets(repocache.Health{AvailableBytes: &roomy})}
	if got := s.reportCapabilities(); slices.Contains(got, string(capabilities.RepositoryCacheRoom)) {
		t.Fatalf("reportCapabilities once the read no longer carries the failure = %v, want no %s", got, capabilities.RepositoryCacheRoom)
	}
	if count := strings.Count(logged.String(), opened); count != 1 {
		t.Fatalf("the closed row was logged again (%d times in all):\n%s", count, logged.String())
	}
}

func states(report []capabilities.State) map[capabilities.Name]capabilities.State {
	m := map[capabilities.Name]capabilities.State{}
	for _, state := range report {
		m[state.Name] = state
	}
	return m
}
