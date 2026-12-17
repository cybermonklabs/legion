package cievidence

// The failed-target file: what one failed test leg of a CI run says of its failure. CI's writer
// (tools/bazelci/cmd/failed-targets) writes it for each failed leg of a merge group or a merge-bot
// staging run, and the merge bot's cause reader (Dispatch's mergebot.FindCause) reads it to find
// which member of a group a failure reaches. The leg uploads the file, alone, as the artifact
// FailedTargetsArtifactPrefix + "<the leg's check run id>", the id GitHub gives that job's check
// run, which is new on each attempt.
const (
	FailedTargetsArtifactPrefix = "bazel-failed-"
	FailedTargetsName           = "failed-targets.json"
	// FailedTargetsVersion is the version of the format. A change to what a field means takes a
	// new version. Version 2 holds complete to the sandbox and shared-server limits; the reader
	// reads a version-1 file (FailedTargetsVersionOne) as incomplete, and names no cause from a
	// file of any other version.
	FailedTargetsVersion = 2
	// FailedTargetsVersionOne is the version whose complete did not hold those limits.
	FailedTargetsVersionOne = 1
	// FailedTargetsLimit bounds the file and its artifact's zip: the reader holds a larger one as a
	// read error, and the writer keeps the file within it.
	FailedTargetsLimit = 32 << 20
)

// FailedTargetsFile is the failed-target file's JSON object. Its fields:
//
//   - version: FailedTargetsVersion.
//   - complete: true when every target the leg asked for ran to a result, so each target that
//     failed is in targets and every other target passed, and each failed target's result
//     depends on its declared inputs alone. The ordinary run's build events post every event they
//     announce and hold the command's start, its finish and the stream's last event; Bazel ended
//     SUCCESS (exit 0) or TESTS_FAILED (exit 3, with a failed test named); every configured
//     target completed, and every test has a summary of its own result, except a target skipped
//     as incompatible with the platform; no target or pattern was aborted for another reason; the
//     canonical command line names the deleted packages; each failed target's inputs read and
//     resolve to files of the checkout; and no failed target can read a state no input shows: no
//     tag or attribute runs it outside Bazel's sandbox (the tags no-sandbox and local, the rule's
//     local = True), lets it reach the network (requires-network), or gives it a server the job's
//     tests share (job-service=<service>). A build failure stops the command, so targets after it
//     have no result: false. A missing field reads false.
//   - reason: why complete is false, in words for a person; empty when it is true.
//   - global_names, global_suffixes: the rule for a file that no graph edge reaches and whose
//     change can change every target's actions: a path whose base name is one of global_names, or
//     ends in one of global_suffixes (Bazel's own configuration, the Starlark files that define
//     rules, macros and module extensions, and the files the module extensions read).
//   - global_dirs: optional directories whose files reach every target. The producer
//     may write an empty list and add the files actually executed by CI to each target's inputs.
//   - packages: every Bazel package of the job's checkout, as the directory, relative to the
//     workspace, that holds its BUILD or BUILD.bazel file; "" is the root package. A directory the
//     command's --deleted_packages names is no package (its files are plain files of the package
//     above it), so it is left out.
//   - targets: each failed target whose inputs the producer read whole, sorted by label, with label
//     (as Bazel's build events name it), status (the test summary's overall status: FLAKY, FAILED,
//     TIMEOUT, REMOTE_FAILURE or FAILED_TO_BUILD; FAILED_TO_BUILD also for a target that is no test
//     and failed to build) and inputs: the repository files the target reads, sorted, relative to
//     the workspace. They must cover `bazel query 'deps(<the leg's failed targets>)'
//     --output=streamed_jsonproto` at the job's checkout: each source file of the main repository in
//     the target's transitive closure, and the BUILD file of each rule of the main repository in it;
//     each symlink those paths cross and the file each ends at, and each file under a directory
//     among them; and the files and tools executed by the staging CI, since changes there change
//     how the target runs. The reader removes a member that a target names alone, so a target
//     whose inputs did not read whole is left out (complete is then false), never written with
//     part of them.
//   - failed_input_keys: optional; the input keys of the target's failed attempts, which only the
//     reader's identical-input retry reads.
type FailedTargetsFile struct {
	Version        int            `json:"version"`
	Complete       bool           `json:"complete"`
	Reason         string         `json:"reason,omitempty"`
	GlobalNames    []string       `json:"global_names"`
	GlobalSuffixes []string       `json:"global_suffixes"`
	GlobalDirs     []string       `json:"global_dirs"`
	Packages       []string       `json:"packages"`
	Targets        []FailedTarget `json:"targets"`
}

// FailedTarget is one failed target of a FailedTargetsFile.
type FailedTarget struct {
	Label           string   `json:"label"`
	Status          string   `json:"status"`
	Inputs          []string `json:"inputs"`
	FailedInputKeys []string `json:"failed_input_keys,omitempty"`
}
