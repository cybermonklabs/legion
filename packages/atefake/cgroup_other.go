//go:build unix && !linux

package atefake

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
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

func processGroupMembers(ctx context.Context, pgid int) ([]groupMember, error) {
	output, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=", "-o", "ppid=", "-o", "pgid=", "-o", "state=").Output()
	if err != nil {
		return nil, err
	}
	group := strconv.Itoa(pgid)
	var members []groupMember
	for line := range strings.SplitSeq(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[2] != group {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, err
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, err
		}
		members = append(members, groupMember{pid: pid, parent: parent, stopped: stoppedTask(fields[3][0])})
	}
	return members, nil
}
