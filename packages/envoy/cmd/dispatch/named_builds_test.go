//go:build basebuild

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

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testbaseline"
)

const (
	headVariable     = "HEAD_SHA"
	rollbackVariable = "ROLLBACK_SHA"
	evidenceVariable = "EVIDENCE_DIR"
	shownDifferences = 20
)

type buildRole struct {
	name, variable, release, what string
	pinnedCommit                  string
}

var (
	headBuild     = buildRole{name: "head", variable: headVariable}
	baselineBuild = buildRole{name: "baseline", variable: testbaseline.Variable, release: "base-dispatch", what: "base release"}
	rollbackBuild = buildRole{name: "rollback", variable: rollbackVariable, release: "rollback-dispatch", what: "rollback release"}

	restoreProducerBuild = buildRole{
		name:         "restore-producer",
		variable:     "RESTORE_PRODUCER_SHA",
		release:      "restore-producer-dispatch",
		what:         "legacy producer",
		pinnedCommit: "e0bf5265e3e2287d5370c810804873390272ed94",
	}
)

var fullCommitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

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

type namedBuildRun struct {
	builds     []*namedBuild
	answers    []namedAnswer
	evidence   string
	testedHead *testedHead
}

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
	binaries[headBuild.name] = cmdtest.BuildStamped(t, "envoy-dispatch", commits[headBuild.name], serverTag)
	checkout.requireTree(t, commits[headBuild.name], "after the head's build")
	for _, role := range roles {
		run.recordBuild(t, checkout, role, commits[role.name], binaries[role.name])
	}
	if rollback := os.Getenv(rollbackVariable); rollback != "" && !slices.Contains(roles, rollbackBuild) {
		t.Logf("%s=%s names a rollback build this test compares with nothing: it reads the head and the baseline alone", rollbackVariable, rollback)
	}
	return run
}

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
	if os.Getenv("ENVOY_TEST_GO_OVERLAY") != "" {
		missing = append(missing, "ENVOY_TEST_GO_OVERLAY is set, so the head would be built from sources other than HEAD_SHA's: unset it")
	}
	return commits, binaries, missing
}

func (c sourceCheckout) namedBuildProblems(roles []buildRole, commits map[string]string) []string {
	var problems []string
	for _, role := range roles {
		if err := c.holds(commits[role.name]); err != nil {
			problems = append(problems, fmt.Sprintf("%s=%s: %v", role.variable, commits[role.name], err))
		}
	}
	return problems
}

func (c sourceCheckout) directoryPlacementProblems() []string {
	var problems []string
	for _, variable := range []string{"TMPDIR", evidenceVariable} {
		if dir := os.Getenv(variable); dir != "" && c.contains(dir) {
			problems = append(problems, fmt.Sprintf("%s=%s is inside the checkout %s: name a directory outside it", variable, dir, c.root))
		}
	}
	return problems
}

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
		head.Binary = cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp, serverTag)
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

func rawAnswer(answer httpAnswer) []byte {
	var raw bytes.Buffer
	fmt.Fprintf(&raw, "HTTP/1.1 %d %s\r\n", answer.status, http.StatusText(answer.status))
	_ = answer.header.Write(&raw)
	raw.WriteString("\r\n")
	raw.Write(answer.body)
	return raw.Bytes()
}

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

type sourceCheckout struct {
	root, dir string
	env       []string
}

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

func sourceControlEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
	}
}

func (c sourceCheckout) command(extra []string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", c.root}, args...)...)
	cmd.Dir = c.dir
	cmd.Env = append(slices.Clone(c.env), extra...)
	return cmd
}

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

func (c sourceCheckout) output(extra []string, args ...string) (string, error) {
	out, err := c.read(extra, args...)
	return strings.TrimSpace(string(out)), err
}

func (c sourceCheckout) contains(path string) bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(c.root, absolute)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (c sourceCheckout) holds(commit string) error {
	named, err := c.output(nil, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
	if err != nil || named != commit {
		return fmt.Errorf("names no commit the checkout %s holds (%v): fetch it, which a shallow clone may lack", c.root, err)
	}
	return nil
}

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

func (c sourceCheckout) differences(commit string) ([]string, error) {
	scratch, err := os.MkdirTemp(c.dir, "tree-")
	if err != nil {
		return nil, err
	}
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}
	if _, err := c.read(index, "read-tree", commit); err != nil {
		return nil, err
	}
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

func legionPlanted435() {
	x := 435
	x = x // planted 435
	_ = x
}
