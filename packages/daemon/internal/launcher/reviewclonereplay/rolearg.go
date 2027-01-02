package main

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
)

// roleInitFlagsOf is the set of flags the role-init of the binary under test parses, read from its
// own help. This tree's launcher.RoleInitArgv writes every flag of this tree's cover, and a binary
// built before one of them was added refuses it before the shim runs.
func roleInitFlagsOf(legion string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), versionWait)
	defer cancel()
	help, err := exec.CommandContext(ctx, legion, "launcher", launcher.RoleInitSubcommand, "--help").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("read %s launcher %s --help: %w: %s", legion, launcher.RoleInitSubcommand, err, help)
	}
	known := map[string]bool{}
	for _, named := range helpFlag.FindAllStringSubmatch(string(help), -1) {
		known[named[1]] = true
	}
	if !known["roles-dir"] {
		return nil, fmt.Errorf("%s launcher %s --help names no --roles-dir flag, so its flags cannot be read from it: %s", legion, launcher.RoleInitSubcommand, help)
	}
	return known, nil
}

var helpFlag = regexp.MustCompile(`(?m)^\s+(?:-[A-Za-z], )?--([a-z0-9][a-z0-9-]*)`)

type coverFlagNames map[string]bool

func (n coverFlagNames) StringVar(_ *string, name, _, _ string) { n[name] = true }

// roleInitArgvFor leaves out of argv, role-init's argv as this tree writes it, each cover flag and
// its value that the binary under test does not parse, and says which. A flag that is not one of
// the cover's is kept whatever the binary parses, so a binary that lacks one of those still fails
// as it would in a pod.
func roleInitArgvFor(argv []string, known map[string]bool) ([]string, []string) {
	cover := coverFlagNames{}
	launcher.RoleCoverFlags(cover)
	kept := make([]string, 0, len(argv))
	var left []string
	for i := 0; i < len(argv); i++ {
		if argv[i] == "--" {
			kept = append(kept, argv[i:]...)
			break
		}
		name, flag := strings.CutPrefix(argv[i], "--")
		if flag && cover[name] && !known[name] && i+1 < len(argv) {
			left = append(left, name)
			i++
			continue
		}
		kept = append(kept, argv[i])
	}
	slices.Sort(left)
	return kept, left
}
