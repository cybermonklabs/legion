package bus

import (
	"regexp"
	"strings"
)

// CalloutConnectionName is the name the auth callout dials its hub with; the connection's build
// follows it.
const CalloutConnectionName = "envoy-broker-callout"

var namedBuildPattern = regexp.MustCompile(`^(legion@[0-9a-f]{40}|@sjawhar/(pi-envoy|claude-envoy|codex-envoy)@[0-9]+\.[0-9]+\.[0-9]+)$`)

// NamedBuild is the build that a NATS connection name ends with, before a trailing
// PrivacyRequiredSuffix, or "" where the name names none or cannot be read. build_token in
// packages/envoy/scripts/lib/legacy-subjects-gate-forms.jq reads the same two forms.
func NamedBuild(name string) string {
	if !readableName(name) {
		return ""
	}
	client, _ := strings.CutSuffix(name, PrivacyRequiredSuffix)
	build := client[strings.LastIndexByte(client, ' ')+1:]
	if !namedBuildPattern.MatchString(build) {
		return ""
	}
	return build
}
