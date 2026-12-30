package sandbox

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestIssuePodCodegraphConfigurationReachesBothProcesses(t *testing.T) {
	t.Parallel()
	cases := manifestCases(t)
	const pair = "us-west1=west-example,us-central1=central-example"
	const defaultConfig = "/legion/scratch/data/codegraph-shared/shared.json"
	for _, mode := range []string{"root", "root-microvm", "root-microvm-virtual"} {
		for _, tc := range []struct {
			name, buckets, override, wantConfig string
		}{
			{name: "configured", buckets: pair, wantConfig: defaultConfig},
			{name: "operator override", buckets: pair, override: "/custom/store/shared.json", wantConfig: "/custom/store/shared.json"},
			{name: "disabled"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				opts := goldenOptions()
				opts.Pod.Env = map[string]string{}
				if tc.buckets != "" {
					opts.Pod.Env["CODEGRAPH_BASES_BUCKETS"] = tc.buckets
				}
				if tc.override != "" {
					opts.Pod.Env["CODEGRAPH_SHARED_CONFIG"] = tc.override
				}
				r, err := configure(opts)
				if err != nil {
					t.Fatal(err)
				}
				shape := cases[mode]
				shape.apply(r)
				l := launchOf(t, r, shape.spec)
				pod := r.podTemplate(l).Spec
				init := slices.IndexFunc(pod.InitContainers, func(c corev1.Container) bool { return c.Name == "workspace-init" })
				if init < 0 {
					t.Fatal("the issue pod has no workspace-init container")
				}
				start := launcherCommand(l, r)
				env := envOf(pod.InitContainers[init])
				for _, variable := range []struct{ name, want string }{
					{"CODEGRAPH_SHARED_CONFIG", tc.wantConfig},
					{"CODEGRAPH_BASES_BUCKETS", tc.buckets},
				} {
					if got, present := env[variable.name]; got != variable.want || present != (variable.want != "") {
						t.Errorf("workspace-init %s = %q (present %v), want %q", variable.name, got, present, variable.want)
					}
					prefix := variable.name + "="
					var entries []string
					for _, entry := range start.Env {
						if strings.HasPrefix(entry, prefix) {
							entries = append(entries, entry)
						}
					}
					var want []string
					if variable.want != "" {
						want = []string{prefix + variable.want}
					}
					if !slices.Equal(entries, want) {
						t.Errorf("worker-shim %s entries = %q, want %q", variable.name, entries, want)
					}
				}
			})
		}
	}
}

func TestLauncherEnablesNativeCodegraphRetirementForLocalMicroVMCheckout(t *testing.T) {
	t.Parallel()
	cases := manifestCases(t)
	for _, tc := range []struct {
		name         string
		warm, native bool
	}{
		{name: "root", warm: true},
		{name: "root-microvm", warm: true, native: true},
		{name: "root-microvm-virtual", warm: true},
		{name: "controller-microvm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := configure(goldenOptions())
			if err != nil {
				t.Fatal(err)
			}
			mode := cases[tc.name]
			mode.apply(r)
			start := launcherCommand(launchOf(t, r, mode.spec), r)
			dash := slices.Index(start.Argv, "--")
			if dash < 0 {
				t.Fatalf("launcher did not delimit the shim arguments: %q", start.Argv)
			}
			args := start.Argv[:dash]
			if warm, native := slices.Contains(args, "--warm-codegraph"), slices.Contains(args, "--native-codegraph-retirement"); warm != tc.warm || native != tc.native {
				t.Fatalf("warm and native flags = %v and %v, want %v and %v; shim argv %q", warm, native, tc.warm, tc.native, args)
			}
		})
	}
}
