package main

import (
	"bytes"
	"context"
	"os"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Not parallel: each case sets the process environment that the launcher's entry reads.
func TestTheLauncherTakesTheRecordedHandOffAtEntry(t *testing.T) {
	args := []string{"--connect", "tcp://127.0.0.1:1", "--sandbox", "legion-sandbox-1", "--roles-dir", "/var/run/legion/roles", "--role", "controller"}
	enter := func(t *testing.T) launcher.Config {
		t.Helper()
		var read *launcher.Config
		var stdout, stderr bytes.Buffer
		cmd := newLauncherCommandRunning(&stdout, &stderr, nil, func(_ context.Context, cfg launcher.Config) error {
			read = &cfg
			return nil
		})
		if code := clicmd.Execute(context.Background(), cmd, args); code != 0 || read == nil {
			t.Fatalf("legion launcher %q: exit %d, %q; want it read and handed on", args, code, stderr.String())
		}
		return *read
	}
	t.Run("hand-off", func(t *testing.T) {
		set := map[string]string{
			shimwire.RecordedIDVariable: "0f1e2d3c", shimwire.RecordedStartVariable: shimwire.SelectorResume,
			"AGENT_SESSION_POD_UID": "pod-uid-1", "AGENT_SESSION_POD_NAME": "controller-0", "AGENT_SESSION_POD_NAMESPACE": "legion",
			"AGENT_SESSION_POD_ANNOTATIONS_FILE": "/var/run/legion/roles/recorded-pod/annotations",
			shimwire.LaunchReportVariable:        "3",
		}
		for name, value := range set {
			t.Setenv(name, value)
		}
		cfg := enter(t)
		want := launcher.Bootstrap{SessionID: "0f1e2d3c", Start: shimwire.SelectorResume, PodUID: "pod-uid-1", PodName: "controller-0", PodNamespace: "legion"}
		if cfg.Bootstrap != want {
			t.Fatalf("the launcher's bootstrap = %+v, want %+v", cfg.Bootstrap, want)
		}
		for _, name := range shimwire.ReservedLaunchNames {
			if value, held := os.LookupEnv(name); held {
				t.Errorf("the launcher's environment still holds %s=%s after its entry", name, value)
			}
		}
	})
	t.Run("operator-setting", func(t *testing.T) {
		t.Setenv(shimwire.RecordedIDVariable, "standalone")
		t.Setenv(shimwire.LaunchedAgentVariable, "1:2")
		cfg := enter(t)
		if cfg.Bootstrap.SessionID != "standalone" || cfg.Bootstrap.Start != "" {
			t.Fatalf("the launcher's bootstrap = %+v, want the operator's ID read and no hand-off", cfg.Bootstrap)
		}
		if got := os.Getenv(shimwire.RecordedIDVariable); got != "standalone" {
			t.Errorf("the launcher removed the operator's %s, which reaches the role as before: %q", shimwire.RecordedIDVariable, got)
		}
		if _, held := os.LookupEnv(shimwire.LaunchedAgentVariable); held {
			t.Errorf("the launcher kept %s, which only the launch chain sets", shimwire.LaunchedAgentVariable)
		}
	})
}

func TestRoleInitReadsTheReportDescriptorTheLauncherNames(t *testing.T) {
	t.Parallel()
	written := launcher.RoleInitConfig{
		RoleCover: launcher.RoleCover{
			RolesDir: "/var/run/legion/roles", Home: "/home/legion",
			HomeMounts: "/var/run/legion/home", FixedRoot: "/var/run/legion", TempDir: "/legion/.role-tmp", HomeLayers: "/legion/.role-homes/pod-1",
		},
		Role: "controller", Generation: 3, StatusFD: 3, ReportFD: 4,
		Argv: []string{"legion", "worker-shim", "--" + shimwire.LaunchGenerationFlag + "=3", "--", "omp"},
	}
	argv, err := launcher.RoleInitArgv(written)
	if err != nil {
		t.Fatal(err)
	}
	var read *launcher.RoleInitConfig
	var stdout, stderr bytes.Buffer
	cmd := newRoleInitCommandRunning(&stdout, &stderr, func(_ context.Context, cfg launcher.RoleInitConfig) error {
		read = &cfg
		return nil
	})
	cmd.SetArgs(argv[3:])
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	if err := cmd.ExecuteContext(context.Background()); err != nil || read == nil {
		t.Fatalf("legion launcher role-init %q: %v, %q; want it read whole and handed on", argv[3:], err, stderr.String())
	}
	got := *read
	got.Stdout, got.Stderr = nil, nil
	if !reflect.DeepEqual(got, written) {
		t.Errorf("legion launcher role-init %q read back as %+v, want %+v", argv[3:], got, written)
	}
}
