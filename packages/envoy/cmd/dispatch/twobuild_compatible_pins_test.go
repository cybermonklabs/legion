//go:build twobuild

package main

import (
	"fmt"
	"os"
	"strings"
)

const buildPinsFile = "../../scripts/dispatch-build-pins.txt"

var (
	compatibleBasePredecessor = buildPin("COMPATIBLE_BASE_PREDECESSOR_COMMIT")
	olderHostCommit           = buildPin("OLDER_HOST_COMMIT")
)

func buildPin(name string) string {
	if commit, set := os.LookupEnv(name); set {
		return commit
	}
	pins, err := os.ReadFile(buildPinsFile)
	if err != nil {
		return fmt.Sprintf("unknown (%v)", err)
	}
	for line := range strings.Lines(string(pins)) {
		if commit, found := strings.CutPrefix(strings.TrimSpace(line), name+"="); found {
			return commit
		}
	}
	return fmt.Sprintf("unknown (%s gives no %s)", buildPinsFile, name)
}
