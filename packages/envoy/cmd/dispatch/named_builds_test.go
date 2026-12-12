//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go. This file holds the
// preparation and evidence helpers for named builds. Ordinary comparisons require distinct
// commits and clean source. prepareRestoreBuilds instead records the checkout and its exact changes.
//
// A run names each commit by its full id in an environment variable: HEAD_SHA for the head,
// BASELINE_SHA for the baseline (testbaseline.Variable), ROLLBACK_SHA for a rollback, and
// RESTORE_PRODUCER_SHA for the legacy producer. A test reads the last two only
// when it asks for them. Whoever starts the run gives each commit as that input.
// The baseline, a rollback and the legacy producer are binaries the run builds before the test,
// each from its commit's own source and stamped with it, at $TMPDIR/base-dispatch,
// $TMPDIR/rollback-dispatch and $TMPDIR/restore-producer-dispatch (releaseBinary). The legacy producer
// makes legacy state and is never substituted for the comparison baseline. A tree that holds the
// testhooks build tag is built with -tags testhooks, as dispatchd-test, and a tree from before the
// tag with no tag, since the run starts every process with the end-to-end tests' settings, which
// the production build of a tree that holds the tag refuses: the procedure below decides the tag by
// the rule scripts/build-dispatch-build.sh gives. An ordinary comparison
// runs from a clean checkout of the named head. Restore also accepts a recorded patch, including
// a baseline-red copy with HEAD_SHA=BASELINE_SHA. Use Bash from packages/envoy, with TMPDIR
// outside the checkout and the test's name for <Test>:
//
//	(
//		set -e
//		set -o pipefail
//		export BASELINE_SHA="<the baseline's full commit id>"
//		HEAD_SHA=$(git rev-parse HEAD)
//		export HEAD_SHA
//		source=$(mktemp -d "${TMPDIR:?}/named-build-source.XXXXXX")
//		trap 'rm -rf -- "$source"' EXIT
//		mkdir "$source/tree"
//		git -C ../.. archive --format=tar "$BASELINE_SHA" > "$source/source.tar"
//		tar -xf "$source/source.tar" -C "$source/tree"
//		tags=
//		if grep -qE '^//go:build (.*[^[:alnum:]_.])?testhooks([^[:alnum:]_.]|$)' "$source/tree/packages/envoy/cmd/dispatch/"*.go; then tags=testhooks; fi
//		(cd "$source/tree/packages/envoy" && GOWORK="$source/tree/go.work" GOTOOLCHAIN=auto go build ${tags:+-tags "$tags"} -ldflags "-X main.buildCommit=$BASELINE_SHA" -o "$TMPDIR/base-dispatch" ./cmd/dispatch)
//		log="$TMPDIR/<Test>.log"
//		DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" EVIDENCE_DIR="$TMPDIR/evidence" go test -tags basebuild -timeout 30m ./cmd/dispatch -run '^<Test>$' -count=1 -v 2>&1 | tee "$log" &&
//			grep -q '^--- PASS: <Test> ' "$log" &&
//			! grep -q -- '--- SKIP' "$log"
//	)
//
// The run passes only where all three hold: go test exits 0, which pipefail keeps through the tee,
// so a test that passes before a TestMain teardown that fails still fails the run; the log holds
// the test's own --- PASS: line; and it holds no --- SKIP. The shell options affect only the subshell.
// HEAD_SHA is the commit the checkout's files are: in a jj checkout whose working-copy commit is
// empty, git rev-parse HEAD names that commit's parent, the commit the files are.
//
// The head is this checkout's own build, dispatchd-test (stampedDispatchdTest: cmdtest.BuildStamped
// with HEAD_SHA and -tags testhooks), since the test harness starts every process with the
// end-to-end tests' settings, which the production build refuses. So the run holds the
// checkout's files to HEAD_SHA's tree before that build and after it (sourceCheckout.requireTree).
// It compares the files with the tree rather than git's HEAD with the commit: in a jj checkout git's
// HEAD names the working-copy commit's parent, and the working-copy commit is never HEAD_SHA itself,
// so `jj new HEAD_SHA` and `jj edit HEAD_SHA` both leave HEAD_SHA's files where git's HEAD names two
// commits. A file that differs from the tree, or one beside it that git does not ignore, fails the
// run: a changed tree is never called HEAD_SHA.
//
// Restore requires git rev-parse HEAD to equal HEAD_SHA. It records the full-index binary patch
// against that commit, even when empty, and every untracked source path and content digest.
// It checks that snapshot after building and after running, including on failure.
// Its head keeps headBuildStamp, separate from its source commit. The baseline and producer keep
// their pinned full-commit stamps. Each stamp is read from the actual binary's build information.
// The restore command and head server both run that recorded head binary.
//
// An input that is missing or unusable fails the test with lines that each open `could not run:`
// and name the input, before anything is built: the run never skips, and no other binary or
// commit stands in for one, since a comparison that did not run reads as one that held.
//
// The run records, for each build, its role, its commit, the SHA-256 of its binary, the SHA-256 of
// its public source archive - `git archive --format=tar <commit> | sha256sum`, which reads the
// commit and never the working copy - and the commit its process serves on /healthz, and logs that
// manifest when the test ends. Where EVIDENCE_DIR is set, it also writes the manifest there, with
// every answer a test read through the run (namedBuildRun.get), each whole in a file of its own,
// under a directory the test makes: whether the test passed or not, since a failed comparison is
// evidence as much as a passed one.

package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testbaseline"
)

const (
	// headVariable names the head's commit, and rollbackVariable a rollback's, as
	// testbaseline.Variable names the baseline's.
	headVariable     = "HEAD_SHA"
	rollbackVariable = "ROLLBACK_SHA"
	// evidenceVariable names the directory the run keeps its manifest and its answers under.
	evidenceVariable = "EVIDENCE_DIR"
	// shownDifferences is how many of the files that keep the checkout from being HEAD_SHA's tree
	// a failure names; it counts them all.
	shownDifferences = 20
)

// buildRole is one build a run can compare: its name in the manifest and in every failure, the
// variable that names its commit, and, for a build the run is given rather than one it builds,
// its file under $TMPDIR and what releaseBinary calls it.
type buildRole struct {
	name, variable, release, what string
	// pinnedCommit restricts a historical fixture producer to its original release. It is a
	// required input's expected value, never a default for an absent input.
	pinnedCommit string
}

var (
	headBuild     = buildRole{name: "head", variable: headVariable}
	baselineBuild = buildRole{name: "baseline", variable: testbaseline.Variable, release: "base-dispatch", what: "base release"}
	rollbackBuild = buildRole{name: "rollback", variable: rollbackVariable, release: "rollback-dispatch", what: "rollback release"}

	// The pinned legacy producer's setAskServerAttributes writes selected and answer, and its
	// routes accept decisions.md.
	restoreProducerBuild = buildRole{
		name:         "restore-producer",
		variable:     "RESTORE_PRODUCER_SHA",
		release:      "restore-producer-dispatch",
		what:         "legacy producer",
		pinnedCommit: "e0bf5265e3e2287d5370c810804873390272ed94",
	}
)

// fullCommitID is a commit named by its whole id, SHA-1 or SHA-256, as git rev-parse prints it:
// the one name of a commit that nothing can move to another.
var fullCommitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// namedBuild is one build of the run as its manifest records it, and the process a test started of
// it. HealthCommit is null until a process of the build has served.
type namedBuild struct {
	Role                      string  `json:"role"`
	Commit                    string  `json:"commit"`
	Binary                    string  `json:"binary"`
	BinarySHA256              string  `json:"binary_sha256"`
	PublicSourceArchiveSHA256 string  `json:"public_source_archive_sha256,omitempty"`
	HealthCommit              *string `json:"health_commit"`
	BuildStamp                string  `json:"build_stamp,omitempty"`
	AnnouncementCommit        *string `json:"announcement_commit,omitempty"`
	HealthRead                string  `json:"health_read,omitempty"`
	AnnouncementRead          string  `json:"announcement_read,omitempty"`

	role    buildRole
	process *dispatchProcess
}

// namedAnswer is one answer a test read through the run, as the manifest lists it: the build that
// answered, the request, the answer's status, type and body digest, and the file under the
// evidence directory that holds the whole answer, where there is one.
type namedAnswer struct {
	Sequence    int    `json:"sequence"`
	Role        string `json:"role"`
	Commit      string `json:"commit"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	BodySHA256  string `json:"body_sha256"`
	File        string `json:"file,omitempty"`
}

// restoreSource identifies the checkout's bytes, not just its committed tree.
type restoreSource struct {
	Commit            string                `json:"commit"`
	SourcePatchFile   string                `json:"source_patch_file"`
	SourcePatchSHA256 string                `json:"source_patch_sha256"`
	UntrackedSource   []untrackedSourceFile `json:"untracked_source"`
}

type untrackedSourceFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Mode   string `json:"mode"`
}

// restoreSourceRead keeps each observed snapshot, including a changed or unreadable source.
type restoreSourceRead struct {
	Phase string `json:"phase"`
	restoreSource
	Error string `json:"error,omitempty"`
}

type testedHead struct {
	restoreSource
	Binary       string              `json:"binary"`
	BinarySHA256 string              `json:"binary_sha256"`
	BuildStamp   string              `json:"build_stamp"`
	SourceReads  []restoreSourceRead `json:"source_reads"`
}

// namedBuildRun is one test's builds, the answers it read through them, and the directory it keeps
// them in, empty where EVIDENCE_DIR is unset.
type namedBuildRun struct {
	builds     []*namedBuild
	answers    []namedAnswer
	evidence   string
	testedHead *testedHead
}

// prepareNamedBuilds keeps ordinary comparisons on distinct commits and strict clean source.
// Restore has its own source contract in prepareRestoreBuilds.
func prepareNamedBuilds(t *testing.T, also ...buildRole) *namedBuildRun {
	t.Helper()
	roles := append([]buildRole{headBuild, baselineBuild}, also...)
	commits, binaries, missing := readNamedBuildInputs(roles)
	for index, role := range roles {
		commit := commits[role.name]
		for _, other := range roles[:index] {
			if commit != "" && commits[other.name] == commit {
				missing = append(missing, fmt.Sprintf("%s and %s both name %s: each build of the run is of a commit of its own, and a build compared with itself compares nothing",
					other.variable, role.variable, commit))
			}
		}
	}
	couldNotRun(t, missing...)

	checkout := openCheckout(t)
	couldNotRun(t, append(checkout.namedBuildProblems(roles, commits), checkout.directoryPlacementProblems()...)...)
	run := &namedBuildRun{evidence: evidenceDirectory(t)}
	t.Cleanup(func() { run.keep(t) })

	checkout.requireTree(t, commits[headBuild.name], "before the head's build")
	binaries[headBuild.name] = stampedDispatchdTest(t, "dispatchd-test", commits[headBuild.name])
	checkout.requireTree(t, commits[headBuild.name], "after the head's build")
	for _, role := range roles {
		run.recordBuild(t, checkout, role, commits[role.name], binaries[role.name])
	}
	if rollback := os.Getenv(rollbackVariable); rollback != "" && !slices.Contains(roles, rollbackBuild) {
		t.Logf("%s=%s names a rollback build this test compares with nothing: it reads the head and the baseline alone", rollbackVariable, rollback)
	}
	return run
}

// readNamedBuildInputs reads required identities and binaries without imposing a comparison's
// distinct-commit rule on a restore source copy.
func readNamedBuildInputs(roles []buildRole) (map[string]string, map[string]string, []string) {
	var missing []string
	commits := make(map[string]string, len(roles))
	binaries := make(map[string]string, len(roles))
	for _, role := range roles {
		commit := strings.TrimSpace(os.Getenv(role.variable))
		switch {
		case commit == "":
			missing = append(missing, fmt.Sprintf("%s is unset: name the %s build's commit by its full id", role.variable, role.name))
		case !fullCommitID.MatchString(commit):
			missing = append(missing, fmt.Sprintf("%s=%q is no full commit id: name the %s build's commit as git rev-parse prints it, which no branch or tag can move",
				role.variable, commit, role.name))
		case role.pinnedCommit != "" && commit != role.pinnedCommit:
			missing = append(missing, fmt.Sprintf("%s=%s is not the %s build's required original producer %s",
				role.variable, commit, role.name, role.pinnedCommit))
		}
		commits[role.name] = commit
		if role.release != "" {
			binary, err := releaseBinary(role.what, role.release, role.variable)
			if err != nil {
				missing = append(missing, fmt.Sprintf("%s: %v", role.variable, err))
			}
			binaries[role.name] = binary
		}
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		missing = append(missing, fmt.Sprintf("%s is unset: name the Postgres server the builds' database is made on, as %s=\"$LEGION_TEST_PG_DSN\"",
			storetest.DatabaseURLEnv, storetest.DatabaseURLEnv))
	}
	// An overlay builds sources that neither source contract records.
	if os.Getenv("ENVOY_TEST_GO_OVERLAY") != "" {
		missing = append(missing, "ENVOY_TEST_GO_OVERLAY is set, so the head would be built from sources other than HEAD_SHA's: unset it")
	}
	return commits, binaries, missing
}

// namedBuildProblems checks that the checkout holds each named commit without requiring clean source.
func (c sourceCheckout) namedBuildProblems(roles []buildRole, commits map[string]string) []string {
	var problems []string
	for _, role := range roles {
		if err := c.holds(commits[role.name]); err != nil {
			problems = append(problems, fmt.Sprintf("%s=%s: %v", role.variable, commits[role.name], err))
		}
	}
	return problems
}

// directoryPlacementProblems refuses run-owned directories inside the source checkout.
func (c sourceCheckout) directoryPlacementProblems() []string {
	var problems []string
	for _, variable := range []string{"TMPDIR", evidenceVariable} {
		if dir := os.Getenv(variable); dir != "" && c.contains(dir) {
			problems = append(problems, fmt.Sprintf("%s=%s is inside the checkout %s: name a directory outside it", variable, dir, c.root))
		}
	}
	return problems
}

// recordBuild records an immutable build's binary and committed source archive.
// It is not a description of the restore head's patched source.
func (run *namedBuildRun) recordBuild(t *testing.T, checkout sourceCheckout, role buildRole, commit, binary string) *namedBuild {
	t.Helper()
	build := &namedBuild{Role: role.name, Commit: commit, Binary: binary, role: role}
	var err error
	if build.BinarySHA256, err = fileSHA256(build.Binary); err != nil {
		couldNotRun(t, fmt.Sprintf("the %s build's binary %s cannot be read: %v", role.name, build.Binary, err))
	}
	if build.PublicSourceArchiveSHA256, err = checkout.archiveSHA256(build.Commit); err != nil {
		couldNotRun(t, fmt.Sprintf("the public source archive of %s=%s cannot be read from the checkout %s: %v", role.variable, build.Commit, checkout.root, err))
	}
	t.Logf("the %s build is %s, of %s=%s: binary sha256 %s, public source archive sha256 %s",
		role.name, build.Binary, role.variable, build.Commit, build.BinarySHA256, build.PublicSourceArchiveSHA256)
	run.builds = append(run.builds, build)
	return build
}

// prepareRestoreBuilds accepts exactly the source snapshot it records. The fixture producer is
// distinct from both source identities, but HEAD_SHA may equal the fixed comparison baseline.
func prepareRestoreBuilds(t *testing.T) *namedBuildRun {
	t.Helper()
	roles := []buildRole{headBuild, baselineBuild, restoreProducerBuild}
	commits, binaries, missing := readNamedBuildInputs(roles)
	checkout := openCheckout(t)
	if problems := checkout.directoryPlacementProblems(); len(problems) != 0 {
		couldNotRun(t, append(missing, problems...)...)
	}
	run := &namedBuildRun{evidence: evidenceDirectory(t), testedHead: &testedHead{}}
	t.Cleanup(func() { run.keep(t) })
	if err := run.recordRestoreSource(t, checkout, commits[headBuild.name], "before-build"); err != nil {
		missing = append(missing, err.Error())
	} else {
		t.Cleanup(func() {
			if err := run.recordRestoreSource(t, checkout, commits[headBuild.name], "after-run"); err != nil {
				couldNotRun(t, err.Error())
			}
		})
	}
	if actual := run.testedHead.Commit; actual != commits[headBuild.name] {
		missing = append(missing, fmt.Sprintf("%s=%s is not the checkout's actual HEAD %s", headVariable, commits[headBuild.name], actual))
	}
	const restoreBaseline = "db3dc1a40c24cf7cae401d611683e515de2ca8ad"
	if commits[baselineBuild.name] != restoreBaseline {
		missing = append(missing, fmt.Sprintf("%s=%s is not the restore comparison baseline %s",
			baselineBuild.variable, commits[baselineBuild.name], restoreBaseline))
	}
	if commits[headBuild.name] == commits[restoreProducerBuild.name] {
		missing = append(missing, fmt.Sprintf("%s and %s must name distinct commits", headVariable, restoreProducerBuild.variable))
	}
	missing = append(missing, checkout.namedBuildProblems(roles, commits)...)
	couldNotRun(t, missing...)
	for _, role := range roles[1:] {
		build := run.recordBuild(t, checkout, role, commits[role.name], binaries[role.name])
		build.requireBuildStamp(t, build.Commit)
	}
	head := &namedBuild{Role: headBuild.name, Commit: run.testedHead.Commit, role: headBuild}
	run.builds = append(run.builds, head)
	func() {
		defer func() {
			if err := run.recordRestoreSource(t, checkout, commits[headBuild.name], "after-build"); err != nil {
				couldNotRun(t, err.Error())
			}
		}()
		defer func() { run.testedHead.BuildStamp = head.BuildStamp }()
		head.Binary = stampedDispatchdTest(t, "dispatchd-test", headBuildStamp)
		run.testedHead.Binary = head.Binary
		var err error
		if head.BinarySHA256, err = fileSHA256(head.Binary); err != nil {
			couldNotRun(t, fmt.Sprintf("read the tested head binary %s: %v", head.Binary, err))
		}
		run.testedHead.BinarySHA256 = head.BinarySHA256
		head.requireBuildStamp(t, headBuildStamp)
	}()
	return run
}

// requireBuildStamp reads the linker stamp recorded in the binary's own Go build information.
// Runtime identity is checked separately, since a source commit is not necessarily a build stamp.
func (build *namedBuild) requireBuildStamp(t *testing.T, expected string) {
	t.Helper()
	info, err := buildinfo.ReadFile(build.Binary)
	if err != nil {
		couldNotRun(t, fmt.Sprintf("read the build information of %s: %v", build.Binary, err))
	}
	var stamps []string
	for _, setting := range info.Settings {
		if setting.Key != "-ldflags" {
			continue
		}
		flags := strings.Fields(setting.Value)
		for index := 0; index < len(flags); index++ {
			value := strings.Trim(flags[index], "'\"")
			if value == "-X" && index+1 < len(flags) {
				index++
				value = strings.Trim(flags[index], "'\"")
			} else if !strings.HasPrefix(value, "-X=") {
				continue
			} else {
				value = strings.TrimPrefix(value, "-X=")
			}
			if stamp, found := strings.CutPrefix(value, "main.buildCommit="); found {
				stamps = append(stamps, stamp)
			}
		}
	}
	if len(stamps) == 1 {
		build.BuildStamp = stamps[0]
	}
	if len(stamps) != 1 || !fullCommitID.MatchString(stamps[0]) || stamps[0] != expected {
		couldNotRun(t, fmt.Sprintf("the binary %s records build stamps %q, want exactly %s in its Go build information", build.Binary, stamps, expected))
	}
}

// requireRecordedBinary refuses a replaced or missing binary before a recorded build runs.
func (build *namedBuild) requireRecordedBinary(t *testing.T) {
	t.Helper()
	digest, err := fileSHA256(build.Binary)
	if err != nil {
		couldNotRun(t, fmt.Sprintf("read the recorded %s binary %s: %v", build.Role, build.Binary, err))
	}
	if digest != build.BinarySHA256 {
		couldNotRun(t, fmt.Sprintf("the %s binary %s has SHA-256 %s, not its recorded %s", build.Role, build.Binary, digest, build.BinarySHA256))
	}
}

// recordRestoreSource keeps the exact patch and untracked digests before comparing snapshots.
// It returns errors after retaining the partial receipt, so input failures can be reported together.
// Cleanup records another snapshot after a successful first read, even when a build or run fails.
func (run *namedBuildRun) recordRestoreSource(t *testing.T, checkout sourceCheckout, commit, phase string) error {
	t.Helper()
	read := restoreSourceRead{Phase: phase}
	var patch []byte
	var err error
	read.Commit, err = checkout.output(nil, "rev-parse", "--verify", "HEAD")
	if err == nil && !fullCommitID.MatchString(commit) {
		err = fmt.Errorf("%s=%q is no full commit id", headVariable, commit)
	}
	if err == nil {
		patch, err = checkout.read(nil, "-c", "core.quotePath=true", "diff", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", commit, "--")
	}
	if err == nil {
		digest := sha256.Sum256(patch)
		read.SourcePatchSHA256 = hex.EncodeToString(digest[:])
		previousPatch := ""
		for index := len(run.testedHead.SourceReads) - 1; index >= 0; index-- {
			if previous := run.testedHead.SourceReads[index].SourcePatchSHA256; previous != "" {
				previousPatch = previous
				break
			}
		}
		if read.SourcePatchSHA256 != previousPatch {
			t.Logf("the restore source %s tracked patch (%d bytes):\n%s", phase, len(patch), patch)
		}
		if run.evidence != "" {
			file := "source-" + phase + ".patch"
			if err = os.WriteFile(filepath.Join(run.evidence, file), patch, 0o644); err == nil {
				read.SourcePatchFile = file
			}
		}
	}
	if err == nil {
		read.UntrackedSource, err = checkout.untrackedSource()
	}
	if phase == "before-build" {
		run.testedHead.restoreSource = read.restoreSource
	} else if err == nil {
		before := run.testedHead.restoreSource
		if read.Commit != before.Commit || read.SourcePatchSHA256 != before.SourcePatchSHA256 ||
			!slices.Equal(read.UntrackedSource, before.UntrackedSource) {
			err = fmt.Errorf("an unrecorded source change differs from the before-build snapshot")
		}
	}
	if err != nil {
		read.Error = err.Error()
	}
	run.testedHead.SourceReads = append(run.testedHead.SourceReads, read)
	if err != nil {
		return fmt.Errorf("record the restore source %s: %w", phase, err)
	}
	return nil
}

// untrackedSource uses Git's source-path selection, without reading or changing its index.
func (c sourceCheckout) untrackedSource() ([]untrackedSourceFile, error) {
	paths, err := c.read(nil, "ls-files", "--others", "--exclude-standard", "-z", "--")
	if err != nil {
		return nil, err
	}
	files := []untrackedSourceFile{}
	for path := range strings.SplitSeq(strings.TrimSuffix(string(paths), "\x00"), "\x00") {
		if path == "" {
			continue
		}
		absolute := filepath.Join(c.root, path)
		info, err := os.Lstat(absolute)
		if err != nil {
			return files, err
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return files, fmt.Errorf("untracked source %s has no file content to digest: %s", path, info.Mode())
		}
		var digest string
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(absolute)
			if err != nil {
				return files, err
			}
			sum := sha256.Sum256([]byte(target))
			digest = hex.EncodeToString(sum[:])
		} else {
			digest, err = fileSHA256(absolute)
			if err != nil {
				return files, err
			}
		}
		files = append(files, untrackedSourceFile{Path: path, SHA256: digest, Mode: info.Mode().String()})
	}
	return files, nil
}

// couldNotRun fails the test where problems names any input it lacks, one line for each, each
// opening `could not run:`, and ends it there. It never skips: a run that could not compare
// reads as one that did not run, never as one that held.
func couldNotRun(t *testing.T, problems ...string) {
	t.Helper()
	if len(problems) == 0 {
		return
	}
	for _, problem := range problems {
		t.Errorf("could not run: %s", problem)
	}
	t.FailNow()
}

// evidenceDirectory makes the directory of t's own under EVIDENCE_DIR that the run keeps its
// evidence in, and answers it, or the empty string where EVIDENCE_DIR is unset. The directory is
// named after the test and made anew by each run, so no two runs write over each other's.
func evidenceDirectory(t *testing.T) string {
	t.Helper()
	root := os.Getenv(evidenceVariable)
	if root == "" {
		return ""
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		couldNotRun(t, fmt.Sprintf("%s=%s cannot be made: %v", evidenceVariable, root, err))
	}
	dir, err := os.MkdirTemp(root, strings.ReplaceAll(t.Name(), "/", "_")+"-")
	if err == nil {
		err = os.Mkdir(filepath.Join(dir, "answers"), 0o755)
	}
	if err != nil {
		couldNotRun(t, fmt.Sprintf("%s=%s takes no directory of this test's own: %v", evidenceVariable, root, err))
	}
	t.Logf("the run keeps its evidence under %s", dir)
	return dir
}

// build is the run's build of role, readied by prepareNamedBuilds or prepareRestoreBuilds.
func (run *namedBuildRun) build(t *testing.T, role buildRole) *namedBuild {
	t.Helper()
	for _, build := range run.builds {
		if build.role == role {
			return build
		}
	}
	t.Fatalf("the run readied no %s build: name it to prepareNamedBuilds", role.name)
	return nil
}

// start starts a process of role's build over databaseURL under options, which names no binary of
// its own, and waits for it to serve. Every build carries one DISPATCH_SIGNING_KEY,
// previousBuildSigningKey, unless options names another: a process whose key a live peer does not
// share refuses to start (processes.Register). It then reads the process's /healthz through get,
// records the runtime stamp it serves, and refuses a stamp that differs from the recorded build's.
// A restore head's stamp is distinct from its source commit, which the source snapshots record.
func (run *namedBuildRun) start(t *testing.T, role buildRole, databaseURL string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	build := run.build(t, role)
	if run.testedHead != nil {
		build.requireRecordedBinary(t)
	}
	if options.Binary != "" {
		t.Fatalf("the run starts the %s build's own binary, %s, and options name %s", role.name, build.Binary, options.Binary)
	}
	options.Binary = build.Binary
	if options.SigningKey == "" {
		options.SigningKey = previousBuildSigningKey
	}
	build.process = startDispatchProcessWith(t, databaseURL, options)
	build.process.waitHealthy(t)
	health := run.get(t, role, "/healthz")
	if run.testedHead != nil {
		build.HealthRead = string(rawAnswer(health))
	}
	var served struct {
		Commit *string `json:"commit"`
	}
	if health.status != http.StatusOK {
		couldNotRun(t, fmt.Sprintf("the %s build's /healthz answers %s", role.name, health))
	}
	if err := json.Unmarshal(health.body, &served); err != nil {
		couldNotRun(t, fmt.Sprintf("decode the %s build's /healthz: %v: %s", role.name, err, health))
	}
	commit := ""
	if served.Commit != nil {
		commit = *served.Commit
	}
	build.HealthCommit = &commit
	expected := build.Commit
	if build.BuildStamp != "" {
		expected = build.BuildStamp
	}
	if commit != expected {
		couldNotRun(t, fmt.Sprintf("the %s build %s serves %q on /healthz, want build stamp %s (source %s=%s)",
			role.name, build.Binary, commit, expected, role.variable, build.Commit))
	}
	t.Logf("the %s build serves stamp %s on port %d (source %s=%s)", role.name, commit, build.process.port, role.variable, build.Commit)
	return build.process
}

// get reads path from the process of role's build as the test's person (dispatchProcess.send)
// and keeps the answer, in the run's manifest and, under EVIDENCE_DIR, whole in a file of its
// own (rawAnswer). A comparison reads every answer through it, so the evidence holds each build's
// answer as it came, the baseline's as much as the head's.
func (run *namedBuildRun) get(t *testing.T, role buildRole, path string) httpAnswer {
	t.Helper()
	build := run.build(t, role)
	if build.process == nil {
		t.Fatalf("no process of the %s build serves: start one (namedBuildRun.start) before reading %s", role.name, path)
	}
	answer := build.process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
	digest := sha256.Sum256(answer.body)
	kept := namedAnswer{
		Sequence: len(run.answers) + 1, Role: role.name, Commit: build.Commit, Method: http.MethodGet, Path: path,
		Status: answer.status, ContentType: answer.header.Get("Content-Type"), BodySHA256: hex.EncodeToString(digest[:]),
	}
	if run.evidence != "" {
		kept.File = filepath.Join("answers", fmt.Sprintf("%03d-%s.http", kept.Sequence, role.name))
		if err := os.WriteFile(filepath.Join(run.evidence, kept.File), rawAnswer(answer), 0o644); err != nil {
			t.Fatalf("keep the %s build's answer to GET %s: %v", role.name, path, err)
		}
	}
	run.answers = append(run.answers, kept)
	return answer
}

// rawAnswer is answer as an HTTP/1.1 response: its status line, its headers and its body, byte for
// byte as the client read it.
func rawAnswer(answer httpAnswer) []byte {
	var raw bytes.Buffer
	fmt.Fprintf(&raw, "HTTP/1.1 %d %s\r\n", answer.status, http.StatusText(answer.status))
	_ = answer.header.Write(&raw)
	raw.WriteString("\r\n")
	raw.Write(answer.body)
	return raw.Bytes()
}

// keep logs the run's builds and, under EVIDENCE_DIR, writes them with the answers read through
// them to manifest.json. It runs as the test ends, whether it passed or not.
func (run *namedBuildRun) keep(t *testing.T) {
	builds, err := json.MarshalIndent(run.builds, "", "  ")
	if err != nil {
		t.Errorf("encode the named builds' manifest: %v", err)
		return
	}
	t.Logf("the named builds' manifest:\n%s", builds)
	if run.testedHead != nil {
		head, err := json.MarshalIndent(run.testedHead, "", "  ")
		if err != nil {
			t.Errorf("encode the tested head's provenance: %v", err)
		} else {
			t.Logf("the tested head's provenance:\n%s", head)
		}
	}
	if run.evidence == "" {
		return
	}
	manifest, err := json.MarshalIndent(struct {
		Test       string        `json:"test"`
		Builds     []*namedBuild `json:"builds"`
		Answers    []namedAnswer `json:"answers"`
		TestedHead *testedHead   `json:"tested_head,omitempty"`
	}{Test: t.Name(), Builds: run.builds, Answers: run.answers, TestedHead: run.testedHead}, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(run.evidence, "manifest.json"), append(manifest, '\n'), 0o644)
	}
	if err != nil {
		t.Errorf("keep the named builds' manifest under %s: %v", run.evidence, err)
		return
	}
	t.Logf("kept the manifest and %d answer(s) under %s", len(run.answers), run.evidence)
}

// fileSHA256 is the hex SHA-256 of the file at path.
func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// sourceCheckout is the checkout the test runs in, as git reads it, which a Git checkout and a jj
// checkout git also reads (a Legion workspace) both are: root is its top. Every git command it
// starts runs in dir, a directory of the test's own, names root with -C, and gets env and nothing
// else of the caller's environment (sourceControlEnv).
type sourceCheckout struct {
	root, dir string
	env       []string
}

// openCheckout is the checkout the test's directory is in, or the run could not run: it reads
// every commit and the head's files through git.
func openCheckout(t *testing.T) sourceCheckout {
	t.Helper()
	here, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the test's directory: %v", err)
	}
	dir := t.TempDir()
	checkout := sourceCheckout{root: here, dir: dir, env: sourceControlEnv(dir)}
	root, err := checkout.output(nil, "rev-parse", "--show-toplevel")
	if err != nil {
		couldNotRun(t, fmt.Sprintf("the test's directory %s is in no checkout git reads (%v): the run reads each commit, and the head's files against HEAD_SHA's tree, through git", here, err))
	}
	checkout.root = root
	return checkout
}

// sourceControlEnv is the whole environment of every git command the run starts: PATH to find git
// by, a home of the test's own, and no configuration or attributes of the machine's or of its
// user's. A pod hands every process GIT_DIR, GIT_CONFIG_* pairs and the like, which outrank -C and
// change what git reads (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md),
// so none of the caller's environment is passed on.
func sourceControlEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
	}
}

// command is git args on the checkout, with extra added to its environment.
func (c sourceCheckout) command(extra []string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", c.root}, args...)...)
	cmd.Dir = c.dir
	cmd.Env = append(slices.Clone(c.env), extra...)
	return cmd
}

// read runs git args on the checkout and answers what it printed, or its failure with what it
// printed to stderr.
func (c sourceCheckout) read(extra []string, args ...string) ([]byte, error) {
	var stderr strings.Builder
	cmd := c.command(extra, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// output is read's answer as one trimmed line.
func (c sourceCheckout) output(extra []string, args ...string) (string, error) {
	out, err := c.read(extra, args...)
	return strings.TrimSpace(string(out)), err
}

// contains reports whether path is root or a path under it.
func (c sourceCheckout) contains(path string) bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(c.root, absolute)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// holds answers why the checkout does not hold commit, a full commit id, or nil where it does.
func (c sourceCheckout) holds(commit string) error {
	named, err := c.output(nil, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
	if err != nil || named != commit {
		return fmt.Errorf("names no commit the checkout %s holds (%v): fetch it, which a shallow clone may lack", c.root, err)
	}
	return nil
}

// requireTree fails the run as one that could not run unless the checkout's files are commit's
// tree, saying when it looked and naming up to shownDifferences of the files that differ.
func (c sourceCheckout) requireTree(t *testing.T, commit, when string) {
	t.Helper()
	differences, err := c.differences(commit)
	if err != nil {
		couldNotRun(t, fmt.Sprintf("compare the checkout %s with %s=%s's tree %s: %v", c.root, headVariable, commit, when, err))
	}
	if len(differences) > 0 {
		couldNotRun(t, fmt.Sprintf("the checkout %s is not %s=%s's tree %s, so its build would not be that commit's: %d file(s) differ, among them %s; "+
			"run from a checkout whose files are that commit's", c.root, headVariable, commit, when, len(differences),
			strings.Join(differences[:min(len(differences), shownDifferences)], "; ")))
	}
}

// differences is every file that keeps the checkout from being commit's tree: each file of the
// tree whose file in the checkout differs from it or is gone, and each file beside them that git
// does not ignore. It reads through an index of the test's own, which read-tree fills from commit
// and the refresh holds to the files, so it writes nothing to the repository or to its index.
func (c sourceCheckout) differences(commit string) ([]string, error) {
	scratch, err := os.MkdirTemp(c.dir, "tree-")
	if err != nil {
		return nil, err
	}
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}
	if _, err := c.read(index, "read-tree", commit); err != nil {
		return nil, err
	}
	// The index read-tree writes holds no file's stat, so the refresh hashes every file and keeps
	// the stat of each that matches its blob; -q goes on past those that do not.
	if _, err := c.read(index, "update-index", "-q", "--refresh"); err != nil {
		return nil, err
	}
	changed, err := c.read(index, "diff-files", "--name-only", "-z")
	if err != nil {
		return nil, err
	}
	untracked, err := c.read(index, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	var differences []string
	for path := range strings.SplitSeq(strings.TrimSuffix(string(changed), "\x00"), "\x00") {
		if path != "" {
			differences = append(differences, path+" differs from the tree")
		}
	}
	for path := range strings.SplitSeq(strings.TrimSuffix(string(untracked), "\x00"), "\x00") {
		if path != "" {
			differences = append(differences, path+" is no file of the tree")
		}
	}
	return differences, nil
}

// archiveSHA256 is the hex SHA-256 of commit's public source archive, `git archive --format=tar
// <commit>`, read as git writes it.
func (c sourceCheckout) archiveSHA256(commit string) (string, error) {
	digest := sha256.New()
	var stderr strings.Builder
	cmd := c.command(nil, "archive", "--format=tar", commit)
	cmd.Stdout, cmd.Stderr = digest, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git archive --format=tar %s: %v: %s", commit, err, strings.TrimSpace(stderr.String()))
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
