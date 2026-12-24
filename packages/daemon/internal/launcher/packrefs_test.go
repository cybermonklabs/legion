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

type packRefsHelperPlan struct {
	Config     PackRefsConfig `json:"config"`
	SystemRoot string         `json:"systemRoot"`
}

func packHelperLaunch(t *testing.T) func(PackRefsConfig) ([]string, []string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := roleSystemRoot
	return func(cfg PackRefsConfig) ([]string, []string, error) {
		body, err := json.Marshal(packRefsHelperPlan{Config: cfg, SystemRoot: root})
		if err != nil {
			return nil, nil, err
		}
		return append([]string{self}, reentry(t, "TestPackRefsHelper")...), []string{packRefsEnv + "=" + string(body)}, nil
	}
}

func usePackHelper(t *testing.T) {
	t.Helper()
	previous := packLaunch
	packLaunch = packHelperLaunch(t)
	t.Cleanup(func() { packLaunch = previous })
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
	roleSystemRoot = plan.SystemRoot
	plan.Config.Stdout, plan.Config.Stderr = os.Stdout, os.Stderr
	if err := PackRefs(plan.Config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(PackRefsSetupFailedExit)
	}
	exitHelper(t)
}
