package testenvoy

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"runtime/debug"
	"testing"
)

const (
	PinnedImage    = "ghcr.io/cybermonklabs/legion/envoy@sha256:ac00a0034882625f315cd1339aa8a5cda6fec901fd9fc1b11a3009dbd60402e4"
	PinnedRevision = "6cece6d2631cdcae657df24b08c873a9acc6e08d"
	PinnedRelease  = "legion-envoy-v36.7.0"
)

// Task E c-silence fixture (INFRA-9487, production-intended settings): the rig's NATS users take the grants of the
// composed candidate itself, which carry the delivery gate's, the feed receipts' and the native task's subjects that
// envoy-infra-v10.130.0 (0fb5a4e54f900ac50764bae4c96562f185fb394c) lacks.
const (
	PinnedGrantsRevision = "85a7dac019dfbbb8b290eb619de9ed5c65011ba8"
	PinnedGrantsRelease  = "task-e-composition"
)

const PinnedBuild = `CGO_ENABLED=0 go build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=` + PinnedRevision + `" -o <binary> ./cmd/listener`

const PinnedListenerEnv = "LEGION_E2E_ENVOY_LISTENER"

const listenerPackage = "github.com/sjawhar/envoy/cmd/listener"

func CheckPinned(path string) error {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s carries no Go build information, so nothing says it was built from %s: %w", path, PinnedRevision, err)
	}
	return checkPinnedBuildInfo(path, info)
}

func checkPinnedBuildInfo(path string, info *debug.BuildInfo) error {
	if info.Path != listenerPackage {
		return fmt.Errorf("%s is %s, not the listener (%s) built from %s", path, info.Path, listenerPackage, PinnedRevision)
	}
	settings := map[string]string{}
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	switch built := settings["vcs.revision"]; {
	case built == "":
		return fmt.Errorf("%s names no vcs.revision, so nothing says it was built from %s", path, PinnedRevision)
	case built != PinnedRevision:
		return fmt.Errorf("%s was built from %s, not from %s, the commit production's listener image %s carries", path, built, PinnedRevision, PinnedImage)
	case settings["vcs.modified"] != "false":
		return fmt.Errorf("%s was built from %s with its tree modified (vcs.modified=%q), so it is not that commit's listener", path, PinnedRevision, settings["vcs.modified"])
	}
	return nil
}

func PinnedBinary(t testing.TB) string {
	t.Helper()
	path := os.Getenv(PinnedListenerEnv)
	if path == "" {
		t.Skipf("%s is unset: scripts/e2e/lib/live-rig.sh builds the listener of %s (%s) and names it there", PinnedListenerEnv, PinnedRelease, PinnedRevision)
	}
	if err := CheckPinned(path); err != nil {
		t.Fatalf("%s: %v", PinnedListenerEnv, err)
	}
	return path
}
