package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func attachCheckout(ctx context.Context, dir, payload string) (string, error) {
	var target workspace.Checkout
	if err := json.Unmarshal([]byte(payload), &target); err != nil {
		return "", fmt.Errorf("read launch checkout: %w", err)
	}
	git, jj := CompiledOnPath("git"), CompiledOnPath("jj")
	if git == "" || jj == "" {
		return "", errors.New("session checkout needs compiled git and jj executables")
	}
	run := workspace.NewPodRunnerEntering(roleSetupStarter, workspace.CommandTimeout,
		map[string]string{"git": git, "jj": jj}, enterRoleUserNamespace(0))
	copy, err := workspace.Attach(ctx, run, dir, os.Getenv(workspace.GitBaseURLVariable), target, func(line string) {
		fmt.Fprintln(os.Stderr, "role-init: "+line)
	})
	if err != nil {
		return "", err
	}
	if err := os.Setenv("LEGION_WORKSPACE", copy.Dir); err != nil {
		return "", err
	}
	for _, v := range copy.Variables(git) {
		if err := os.Setenv(v[0], v[1]); err != nil {
			return "", err
		}
	}
	return copy.Dir, os.Unsetenv(workspace.CheckoutLaunchEnv)
}
