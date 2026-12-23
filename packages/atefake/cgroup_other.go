//go:build unix && !linux

package atefake

import (
	"context"
	"errors"
	"os/exec"
)

type cgroup string

var errCgroupUnsupported = errors.New("cgroup v2 requires Linux")

func startInCgroup(cmd *exec.Cmd, root, _ string) (cgroup, error) {
	if root != "" {
		return "", errCgroupUnsupported
	}
	return "", cmd.Start()
}

func (cgroup) freeze(context.Context, bool) error { return errCgroupUnsupported }
func (cgroup) kill(context.Context) error         { return errCgroupUnsupported }
