package testenvoy

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"strings"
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
	PinnedImage    = "ghcr.io/cybermonklabs/legion/envoy@sha256:743cf2bcf68436a817be9ad29523b93b522e0111d1b2f73cde7ffcb03f90e98e"
	PinnedRevision = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"
	PinnedRelease  = "legion-envoy-v35.131.0"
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

// CheckPinned refuses a binary that is not the listener built from PinnedRevision with an
// unmodified tree, read from the build information Go stamps into it (vcs.revision and
// vcs.modified, which a build in a git repository carries). A binary with no such information says
// nothing about where it came from, and is refused as well.
func CheckPinned(path string) error {
	pkg, settings, err := listenerBuild(path)
	if err != nil {
		return fmt.Errorf("%s carries no Go build information, so nothing says it was built from %s: %w", path, PinnedRevision, err)
	}
	if pkg != listenerPackage {
		return fmt.Errorf("%s is %s, not the listener (%s) built from %s", path, pkg, listenerPackage, PinnedRevision)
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

// CandidateListenerEnv names a listener built from a candidate commit, which a run names in place
// of the pinned release, for a proof of a listener change production does not run yet. A build
// Job, not the run, builds it from the candidate's public commit as PinnedBuild builds the pinned
// one, with that commit in PinnedRevision's place. scripts/e2e/lib/live-rig.sh reads it, checks
// the binary it names in place of building the pinned release (its candidate-listener check), and
// hands the driver the binary's absolute path under the same name, with PinnedListenerEnv unset.
const CandidateListenerEnv = "LEGION_E2E_LISTENER_BIN"

// CheckCandidate answers the commit a candidate listener was built from, read from the build
// information Go stamps into it, and refuses, as CheckPinned does, a binary with no such
// information, one built from another main package than the listener's, and one built from a
// modified tree (vcs.modified), as well as one that names no full commit (vcs.revision). Any
// commit is taken: the run records the one it answers.
func CheckCandidate(path string) (string, error) {
	pkg, settings, err := listenerBuild(path)
	if err != nil {
		return "", fmt.Errorf("%s carries no Go build information, so nothing says which commit it was built from: %w", path, err)
	}
	if pkg != listenerPackage {
		return "", fmt.Errorf("%s is %s, not the listener (%s)", path, pkg, listenerPackage)
	}
	revision := settings["vcs.revision"]
	if len(revision) != 40 || strings.Trim(revision, "0123456789abcdef") != "" {
		return "", fmt.Errorf("%s names vcs.revision %q, which is no full commit, so nothing says which commit it was built from", path, revision)
	}
	if modified := settings["vcs.modified"]; modified != "false" {
		return "", fmt.Errorf("%s was built from %s with its tree modified (vcs.modified=%q), so it is not that commit's listener", path, revision, modified)
	}
	return revision, nil
}

// CandidateBinary is the candidate listener the run names (CandidateListenerEnv), checked
// (CheckCandidate), and the commit it was built from. With none named the test skips, naming the
// script that names it; a binary named and refused fails the test.
func CandidateBinary(t testing.TB) (path, revision string) {
	t.Helper()
	path = os.Getenv(CandidateListenerEnv)
	if path == "" {
		t.Skipf("%s is unset: scripts/e2e/lib/live-rig.sh names there the candidate listener its caller names", CandidateListenerEnv)
	}
	revision, err := CheckCandidate(path)
	if err != nil {
		t.Fatalf("%s: %v", CandidateListenerEnv, err)
	}
	return path, revision
}

// listenerBuild reads the Go build information of path: the main package it was built from, and
// its build settings by key.
func listenerBuild(path string) (string, map[string]string, error) {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	settings := map[string]string{}
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	return info.Path, settings, nil
}
