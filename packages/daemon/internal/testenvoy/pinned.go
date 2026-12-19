package testenvoy

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"runtime/debug"
	"testing"
)

// The listener release the deployment pins, which the daemon's live-proof rig runs in place of
// this checkout's: a check holds the head's daemon and plugins against that listener, not one the
// same change could have moved too.
//
// Each is read again the same way when production moves.
// PinnedImage is `envoyImage` in the deployment repository's envoy-cluster/Pulumi.prod.yaml.
// GHCR tags that digest with the commit the image was built from, which
// `gh api --paginate "/orgs/cybermonklabs/packages/container/legion%2Fenvoy/versions?per_page=100"`
// lists beside it: PinnedRevision. PinnedRelease is the release tag at that commit, which
// `gh api repos/cybermonklabs/legion/git/ref/tags/<release>` answers with PinnedRevision.
const (
	PinnedImage    = "ghcr.io/cybermonklabs/legion/envoy@sha256:9a2dee9ec12cc4d11750dcdffec3961edad8520df2e5f26a1476fc8637c0e342"
	PinnedRevision = "9e78cb990a2efe948a5a6f99921e11fcb0d1f243"
	PinnedRelease  = "legion-envoy-v38.2.0"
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
	PinnedGrantsRevision = "8ab38252238f5c627bc406cd5e0a08d33d7ad2be"
	PinnedGrantsRelease  = "envoy-infra-v10.181.0"
)

// A different registry age exercises a different role-expiry boundary.
const (
	PinnedSessionAge       = "2h"
	PinnedSessionAgeSource = "input tree e27ee4108c82d29c7bf5306ee86331d19cd1894b, apply 49010195516, listener input version 1797096814744559013"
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

// PinnedFixtureBucketsEnv names the optional bucket provisioner from the listener's own tree.
// Older listener releases create their own buckets and have no such command.
const PinnedFixtureBucketsEnv = "LEGION_E2E_ENVOY_FIXTUREBUCKETS"

// listenerPackage is the main package a listener binary is built from.
const listenerPackage = "github.com/sjawhar/envoy/cmd/listener"

// CheckPinned refuses a binary that is not the listener built from PinnedRevision with an
// unmodified tree, read from the build information Go stamps into it (vcs.revision and
// vcs.modified, which a build in a git repository carries). A binary with no such information says
// nothing about where it came from, and is refused as well.
func CheckPinned(path string) error {
	return checkPinnedProgram(path, listenerPackage)
}

func checkPinnedProgram(path, mainPackage string) error {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s carries no Go build information, so nothing says it was built from %s: %w", path, PinnedRevision, err)
	}
	if info.Path != mainPackage {
		return fmt.Errorf("%s is %s, not %s built from %s", path, info.Path, mainPackage, PinnedRevision)
	}
	return checkPinnedBuildInfo(path, info)
}

// checkPinnedBuildInfo refuses build information that does not name PinnedRevision with an
// unmodified tree.
func checkPinnedBuildInfo(path string, info *debug.BuildInfo) error {
	settings := map[string]string{}
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	switch built := settings["vcs.revision"]; {
	case built == "":
		return fmt.Errorf("%s names no vcs.revision, so nothing says it was built from %s", path, PinnedRevision)
	case built != PinnedRevision:
		return fmt.Errorf("%s was built from %s, not from %s, the commit the pinned listener image %s carries", path, built, PinnedRevision, PinnedImage)
	case settings["vcs.modified"] != "false":
		return fmt.Errorf("%s was built from %s with its tree modified (vcs.modified=%q), so it is not that commit's program", path, PinnedRevision, settings["vcs.modified"])
	}
	return nil
}

// PinnedBinary is the pinned listener the script built, checked (CheckPinned). With none named
// the test skips, naming the script that builds it: a proof of the configured listener must not
// run another one. A binary named and refused fails the test.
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

// PinnedFixtureBuckets takes no replacement from this checkout: provisioning must match the
// pinned listener, including when it copies a different set of buckets.
func PinnedFixtureBuckets(t testing.TB) string {
	t.Helper()
	path := os.Getenv(PinnedFixtureBucketsEnv)
	if path == "" {
		return ""
	}
	if err := checkPinnedProgram(path, "github.com/sjawhar/envoy/internal/testnats/cmd/fixturebuckets"); err != nil {
		t.Fatalf("%s: %v", PinnedFixtureBucketsEnv, err)
	}
	return path
}
