package testenvoy

import (
	"crypto/sha256"
	"debug/buildinfo"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"testing"
)

// The listener release production runs, which the daemon's live-proof rig runs in place of this
// checkout's: a check on the rig holds the head's daemon and plugins against the listener every
// issue pod's sessions register with, not against one the same change could have moved too.
//
// Each is read again the same way when production moves.
// PinnedImage is `envoyImage` in the deployment repository's envoy-cluster/Pulumi.prod.yaml.
// GHCR tags that digest with the commit the image was built from, which
// `gh api --paginate "/orgs/cybermonklabs/packages/container/legion%2Fenvoy/versions?per_page=100"`
// lists beside it: PinnedRevision. PinnedRelease is the release tag at that commit, which
// `gh api repos/cybermonklabs/legion/git/ref/tags/<release>` answers with PinnedRevision.
const (
	PinnedImage    = "ghcr.io/cybermonklabs/legion/envoy@sha256:ac00a0034882625f315cd1339aa8a5cda6fec901fd9fc1b11a3009dbd60402e4"
	PinnedRevision = "6cece6d2631cdcae657df24b08c873a9acc6e08d"
	PinnedRelease  = "legion-envoy-v36.7.0"
)

// The envoy-infra release whose NATS grants production renders, which the rig's nats-server gives
// its users: scripts/e2e/lib/live-rig-grants.go runs in that release's packages/envoy/infra. It is
// not the listener's commit. The deployment repository renders the hub's users with the
// envoy-infra package it pins, which moves apart from the listener's image, so grants read at the
// listener's commit need not be the ones production's users hold.
//
// Each is read again the same way when production moves.
// PinnedGrantsRelease is the `envoy-infra:` line of the deployment repository's
// envoy-cluster/Pulumi.yaml (`envoy-infra@<version>`), whose tag is `envoy-infra-v<version>`, and
// `gh api repos/cybermonklabs/legion/git/ref/tags/<release>` answers that tag with
// PinnedGrantsRevision.
const (
	PinnedGrantsRevision = "0fb5a4e54f900ac50764bae4c96562f185fb394c"
	PinnedGrantsRelease  = "envoy-infra-v10.130.0"
)

// PinnedBuild is the command scripts/e2e/lib/live-rig.sh builds the listener with, in
// packages/envoy, as the image's own Dockerfile (packages/envoy/docker/Dockerfile at
// PinnedRevision) builds it, with the same -ldflags stamping the commit. The script builds in a git
// repository of the run's own, which it fetches PinnedRevision into and checks it out detached in,
// never in a worktree of the checkout, whose git it does not write. Before the build it runs, in
// the image's order, `bun install --frozen-lockfile --ignore-scripts --filter './' --filter
// './packages/contracts'` at that tree's root and `bun run gen:go` in its packages/contracts, which
// writes the Go contracts again from their schemas and must leave the tree unmodified, so that the
// binary's vcs.modified is false (CheckPinned).
const PinnedBuild = `CGO_ENABLED=0 go build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=` + PinnedRevision + `" -o <binary> ./cmd/listener`

// PinnedListenerEnv names the binary that build wrote, which the script hands the driver.
const PinnedListenerEnv = "LEGION_E2E_ENVOY_LISTENER"

// listenerPackage is the main package a listener binary is built from.
const listenerPackage = "github.com/sjawhar/envoy/cmd/listener"

// The published amd64 tarball is pinned by MODULE.bazel. The release builder
// stamps the commit with ldflags but does not embed the checkout's VCS fields.
const releasedListenerSHA256 = "b086839e97152c63a66d5744da65fe967a6ca08e9711b6399c2dda9804f8231d"

// CheckPinned verifies the published binary's digest under Bazel and the
// clean checkout revision for the listener the manual proof builds.
func CheckPinned(path string) error {
	if os.Getenv("LEGION_E2E_RELEASE_LISTENER") != "" {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		sum := sha256.New()
		if _, err := io.Copy(sum, file); err != nil {
			return err
		}
		if got := fmt.Sprintf("%x", sum.Sum(nil)); got != releasedListenerSHA256 {
			return fmt.Errorf("%s: listener SHA-256 %s, want %s for %s", path, got, releasedListenerSHA256, PinnedRelease)
		}
		return nil
	}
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

// PinnedBinary is the pinned listener the script built, checked (CheckPinned). With none named
// the test skips, naming the script that builds it: a proof that says it runs production's
// listener must not run another one. A binary named and refused fails the test.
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
