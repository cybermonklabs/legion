package main

import (
	"fmt"
	"regexp"
)

var pinnedVersion = regexp.MustCompile(`(?m)^const GolangciVersion = "v([0-9]+\.[0-9]+\.[0-9]+)"$`)
var reportedVersion = regexp.MustCompile(`\bversion ([0-9]+\.[0-9]+\.[0-9]+)\b`)

func checkGolangciVersion(versionOutput string, pinSource []byte) error {
	pin := pinnedVersion.FindSubmatch(pinSource)
	if pin == nil {
		return fmt.Errorf("cannot read golangci-lint version pin")
	}
	reported := reportedVersion.FindStringSubmatch(versionOutput)
	if reported == nil {
		return fmt.Errorf("cannot read golangci-lint version from %q", versionOutput)
	}
	if reported[1] != string(pin[1]) {
		return fmt.Errorf("golangci-lint %s does not match pinned %s", reported[1], pin[1])
	}
	return nil
}
