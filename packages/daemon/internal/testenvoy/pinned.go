package testenvoy

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"runtime/debug"
	"testing"
)

const (
	PinnedImage    = "ghcr.io/cybermonklabs/legion/envoy@sha256:fec22319acbdeef28812059eed1944477051ca3eff942136f413dd1c5c00a3cf"
	PinnedRevision = "781f505eb33a2c1944b8bcfc0d840880b0e5bd73"
	PinnedRelease  = "legion-envoy-v36.9.0"
)

const (
	PinnedGrantsRevision = "8ab38252238f5c627bc406cd5e0a08d33d7ad2be"
	PinnedGrantsRelease  = "envoy-infra-v10.181.0"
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
