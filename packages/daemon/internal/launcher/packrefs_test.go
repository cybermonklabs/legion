package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

const packRefsEnv = "LEGION_LAUNCHER_PACK_REFS"

func init() {
	helperChildVariables = append(helperChildVariables, packRefsEnv)
}

// RoleCover.systemRoot is unexported, so the helper plan must carry it separately through JSON.
type packRefsHelperPlan struct {
	Config     PackRefsConfig `json:"config"`
	SystemRoot string         `json:"systemRoot"`
}

func packHelperLaunch(t *testing.T) packLauncher {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return func(cfg PackRefsConfig) ([]string, []string, error) {
		body, err := json.Marshal(packRefsHelperPlan{Config: cfg, SystemRoot: cfg.systemRoot})
		if err != nil {
			return nil, nil, err
		}
		return append([]string{self}, reentry(t, "TestPackRefsHelper")...), []string{packRefsEnv + "=" + string(body)}, nil
	}
}

func usePackHelper(t *testing.T) {
	t.Helper()
	launch := packHelperLaunch(t)
	withLauncher(t, func(cfg *Config) { cfg.gitLock.launch = launch })
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestPackRefsHelper(t *testing.T) {
	body := os.Getenv(packRefsEnv)
	if body == "" {
		return
	}
	var plan packRefsHelperPlan
	if err := json.Unmarshal([]byte(body), &plan); err != nil {
		fmt.Fprintln(os.Stderr, "pack-refs: what this init was given:", err)
		os.Exit(PackRefsSetupFailedExit)
	}
	plan.Config.systemRoot = plan.SystemRoot
	plan.Config.Stdout, plan.Config.Stderr = os.Stdout, os.Stderr
	if err := PackRefs(plan.Config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(PackRefsSetupFailedExit)
	}
	exitHelper(t)
}
