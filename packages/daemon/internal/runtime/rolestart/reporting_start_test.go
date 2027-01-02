package rolestart

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReportingStartSeparatesPreparation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	agentFlag, setupFlag := filepath.Join(dir, "agent"), filepath.Join(dir, "setup")
	entry := filepath.Join(dir, "omp")
	if err := testexec.WriteFile(entry, []byte("#!/bin/sh\nprintf 'agent\\n' >\"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	agent := []string{entry, agentFlag, "--", "--resume=as-data"}
	setup := []string{"/bin/sh", "-c", `echo setup >"$1"`, "setup", setupFlag}
	straight := StartArgv(dir, 4, nil, "", nil, agent, 1)
	prep, target, ok := shimwire.SplitAgentStart(straight, agent[0])
	if !ok || prep != nil || !slices.Equal(target, agent) {
		t.Fatalf("direct launch divided into setup %q and target %q, selected %t", prep, target, ok)
	}
	wrapped := StartArgv(dir, 4, nil, "", setup, agent, 1)
	prep, target, ok = shimwire.SplitAgentStart(wrapped, agent[0])
	if !ok || !slices.Equal(target, agent) || len(prep) != 5+len(setup) || !slices.Equal(prep[5:], setup) {
		t.Fatalf("setup launch divided into setup %q and target %q, selected %t", prep, target, ok)
	}
	run := func(argv []string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(prep); err != nil {
		t.Fatalf("the generated preparation failed: %v\n%s", err, out)
	}
	if data, err := os.ReadFile(setupFlag); err != nil || string(data) != "setup\n" {
		t.Fatalf("preparation ran no setup: %q, %v", data, err)
	}
	if _, err := os.Stat(agentFlag); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preparation started its target before release: %v", err)
	}
	if out, err := run(target); err != nil {
		t.Fatalf("the target failed after release: %v\n%s", err, out)
	}
	if data, err := os.ReadFile(agentFlag); err != nil || string(data) != "agent\n" {
		t.Fatalf("the released target did not run: %q, %v", data, err)
	}

	plugins := StartArgv(dir, 4, testPlugins(), "", nil, agent, 1)
	prep, target, ok = shimwire.SplitAgentStart(plugins, agent[0])
	if !ok || len(prep) != 5 || !strings.Contains(prep[2], "legion_install") || !slices.Equal(target, agent) {
		t.Fatalf("plugin launch divided into setup %q and target %q, selected %t", prep, target, ok)
	}
}

func TestReportingStartRefusesDifferentTargetOrShellGrammar(t *testing.T) {
	t.Parallel()
	const entry = "/image/bin/omp"
	wrapped := StartArgv("/state", 4, nil, "", []string{"/bin/true"}, []string{entry, "--rpc"}, 1)
	for _, row := range []struct {
		name  string
		index int
		value string
	}{
		{"wrong shell", 0, "/bin/bash"},
		{"wrong sentinel", 3, "unrelated-start"},
		{"wrong script", 2, "set -eu\nexec \"$@\"\n"},
		{"trailing statement", 2, wrapped[2] + "echo more\n"},
		{"negative count", 4, "-1"},
		{"noncanonical count", 4, "01"},
		{"missing agent", 4, "3"},
		{"wrong agent", 6, "/image/bin/other"},
	} {
		t.Run(row.name, func(t *testing.T) {
			argv := slices.Clone(wrapped)
			argv[row.index] = row.value
			if prep, agent, ok := shimwire.SplitAgentStart(argv, entry); ok || prep != nil || agent != nil {
				t.Fatalf("selected modified launch with setup %q and agent %q", prep, agent)
			}
		})
	}
}
