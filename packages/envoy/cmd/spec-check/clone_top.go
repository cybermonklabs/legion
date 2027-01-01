package main

import (
	"cmp"
	"errors"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

func cloneTop(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("specgraph: the top of a clone: no directory is named, so git would read the clone of the working directory of the process")
	}
	cmd := exec.Command("git", "-C", dir, "--no-replace-objects", "rev-parse", "--show-toplevel")
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New(gitReason(err))
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func gitReason(err error) string {
	reason := err.Error()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n")
		reason = cmp.Or(line, reason)
	}
	return strconv.Quote(specgraph.Cut(reason))
}
