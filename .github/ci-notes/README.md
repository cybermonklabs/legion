# A workflow file holds the structure of its jobs, and nothing else

A file of `.github/workflows/` names its jobs, their triggers, their conditions, their runners and what they call.
No workflow consults path filters for CI selection: the `.github/workflows/ci.yaml#targets` job selects tests from the Bazel graph after bazel-diff over the change's base and head, and each test leg runs its part with `bazel test`.
The [targets notes](ci-job-targets.md#graph-selection-and-partitioning) explain selection; the [test-leg notes](ci-job-test-arm64.md) explain execution.
A `run:` body of more than 10 lines is a script under `.github/scripts/`, run by its path, with each budget comment on the line it sizes, but for two kinds of job.
A body stays inline where its job makes no checkout, and where its job holds a credential of a release workflow, as `release.yaml`'s publish job does, because `.github/scripts/check-release-credentials.sh` refuses a credentialed job that runs any script under a `scripts/` directory but `.github/scripts/release-push.sh` and `.github/scripts/check-private-names.sh`, each run by its path behind `$GITHUB_WORKSPACE/`.
The longer bodies of `ci.yaml` are moved, and so are those of `dispatch-browser.yaml`, of `release.yaml` and of `tool-fallback.yaml`, but for those two kinds of job.
The bodies of the other workflow files are not moved yet, and a file that reaches the size limit moves its bodies then, as the size check's refusal says.
Every `run:` step runs under a shell template of `.github/scripts/ci-log-templates.txt`, whose prelude opens a stop-commands block before the step's first line, so the runner acts on no workflow command that a step prints ([the run-step templates](#the-run-step-templates)).
A step's own workflow commands go out only through the writer, `.github/scripts/ci-log-command`, which escapes each one and writes it to the step's sink; the inline bodies of the two kinds of job above, `release-push.sh`, `check-private-names.sh`, `gh-read.sh`, `release-bump.sh` and `packages/envoy/internal/tests3/one-collection.sh` source no file for it, and run the writer at `$CI_LOG_STEP_WRITER` directly.
The `ci_log_guard` and `ci_log_guard_stderr` routes that scripts take through `.github/scripts/ci-log-guard.sh`, and the inline copies of the two functions in workflows and actions, change nothing inside a step: a block opened inside the step's block is never registered, so its markers print as plain text.
`.github/scripts/ci-log-guard.test.sh` drives each inline copy it finds in a workflow or an action.
No committed check holds every run step to a template, and none looks for a workflow command written outside the writers or for a redirection of a step's own standard error.
Three scans, kept out of the repository, are the proof instead, run by hand with their output in the records of the change that runs them: one requires each run step's effective shell to be exactly one of the four templates, t-sh only in a container job and t-bash-shared only in the two shared actions, with every copy equal to its line in the file; one reports each line outside the writers, the tests, the docs and the comments that writes a workflow command, and each call of the writer by its bare name; and one reports each redirection of the main shell's standard error in a run step, in a script the step execs, and in each file they source.
So nothing in CI refuses a run step added later with a plain shell, a template copy edited apart from the file, or a redirection of the main shell's standard error, outside the few steps whose text a test reads or runs, such as `release.yaml`'s legion version step (`check-legion-release-paths.sh`), the steps of `dispatch-results` (`ci-report`'s action test) and the steps that `ci_file_command_test`'s rows run.
Writes to `$GITHUB_ENV` and `$GITHUB_PATH` use the sourced POSIX shell library `.github/scripts/ci-file-command.sh`.
`ci_file_env NAME VALUE` writes a random-delimiter record; `ci_file_path PATH` refuses LF or CR because GitHub's path file has no delimited form.
For programs that print `NAME=value` lines, `ci_file_env_lines NAME...` validates the entire expected set before writing: unknown, repeated or missing names fail without writing.
`ci_file_command_read NAME...` performs the same validation without writing, so a caller can select one validated variable without exporting the others.
These line-based interfaces admit no multiline value; a program with such a value must pass it directly to `ci_file_env`.
The two files of `go-install-archive.sh` are not runner file commands: its model-build and browser-timing callers read them as shell text and a plain path, including from older checkouts.
`.github/scripts/ci-file-command.test.sh` executes the real workflow and action step text with planted values and helper-removed controls.
A derivation or a history goes in `.github/ci-notes/<the workflow file's name without its suffix>.md`, and the step it belongs to keeps one comment line, `# why: .github/ci-notes/<file>.md#<the section's anchor>`, that names it; a value's own arithmetic stays on its line in the workflow file.
`ci.yaml` has no omnibus notes file: a fact its code does not show stays beside the step or in narrowly scoped notes for that job.
The graph jobs use ci-job-targets.md, ci-job-test-arm64.md, ci-job-test-x86_64.md and ci-job-test-browser.md.
A derivation that belongs to test targets rather than to a step of a workflow goes in a note named for those targets, as envoy-go-tests.md holds the derivations of Envoy's Go test targets.
`.github/scripts/check-workflow-files.sh` holds each workflow file to 64,000 bytes and 45 unique reusable workflow calls.
It also checks YAML, timeout bookkeeping, Postgres service settings, reusable workflow permissions, required check names and conditions, Bun test reporting, cache save and restore pairs, and the go test lines of the jobs that report results to Dispatch; its header describes the checks.
It also refuses, in every action file under `.github/actions`, a `${{` outside `runs`, an input's `default` and an output's `value`: the runner reads it there as an expression with no context, and fails to load the action for every job that uses it.
The number is 64,000 because GitHub starts no run at all for a workflow file above its cap of 500 KB and signals that only as a run with no jobs in it, so the limit a reader is held to is a readable file rather than a parser's limit.
The Bazel test `//.github/scripts:check_workflow_files` (declared in `.github/scripts/families/workflow_checks.bzl`) runs the check in a test leg of ci.yaml wherever a change reaches it, and `.github/workflows/workflow-files.yaml` runs it a second time in a file small enough to start when `ci.yaml` is too large to.
actionlint 1.7.12 checks every workflow file in those same two places, with `.github/actionlint.yaml`, and the shellcheck 0.11.0 it hands each inline `run:` body reads at warning severity, so a finding of either fails the pull request.
Run what CI runs before you push a workflow change, from the root of a git checkout, since actionlint finds no project outside one: the `docker run` of `.github/workflows/workflow-files.yaml`'s step "Check every workflow file with actionlint", whose image carries that actionlint and that shellcheck.

The shared YAML loader used by the workflow checks separately refuses scalar keys with repeated raw text (excluding merge-tagged keys) and key-position aliases of merge-tagged scalars, including in action metadata and program-check specs read through that loader.
It does not refuse every alias key.
Rule 4's alias-key refusal in `.github/scripts/check-workflow-files.sh` applies to workflows, not action metadata.
The checker reports the shared loader's action-input refusals without discarding previously collected workflow errors or repeating read and syntax errors already reported by rule 11.

## The run-step templates

`.github/scripts/ci-log-templates.txt` holds the four custom shell strings, one a line.
t-default replaces the runner's `bash -e {0}`, t-bash replaces `shell: bash`, and t-sh replaces `sh -e {0}`, the runner's shell for a step of a container job that names none.
t-bash-shared is t-bash that keeps the calling job's problem matchers, for `architecture-check` and `spec-check`, the actions other repositories use.
A workflow names its template in `defaults.run.shell` or in a step's `shell:`; a template that more than one step or job of a file names is written once as a YAML anchor and then by its alias, and each run step of a composite action holds the whole text in its `shell:`.
Each copy is the text after the template's name on its line of the file, byte for byte.
The prelude draws a token into a new 0600 file under `$RUNNER_TEMP` and exports only that file's path, `CI_LOG_STEP_TOKEN_FILE`, so a child that sends its environment to a server sends no token.
It decodes the writer into a new 0700 directory under `$RUNNER_TEMP` and exports the writer's path, `CI_LOG_STEP_WRITER`.
That directory stays off `PATH`: `.bazelrc` passes `PATH` into every test (`--test_env=PATH`), so a new directory on it in each step would change the cache key of every test the step runs.
It sends standard output to standard error and exports `/proc/<its pid>/fd/2`, its own standard error, as `CI_LOG_STEP_SINK`, so every line of the step reaches the runner on one pipe in the order it was written.
It holds no other descriptor on that pipe, so a process the step leaves running, such as a Bazel server, does not keep the step open.
Then it removes the problem matchers of `setup-go` and `setup-node`, since a matcher still turns a line inside a block into an annotation, writes `::stop-commands::<token>`, and execs the step's script with the shell and options it replaces.
The runner keeps the stop state for each step, so the block ends with the step and no line closes it.
The writer writes `::<token>::`, the escaped command and `::stop-commands::<token>` to the sink in one write, so no other line falls inside its window.
The writer opens the sink by its path, so a capture with `$(…)` or a redirection on a child command does not catch the window; but while the step's main shell redirects its own standard error, as `exec 2>file` does, or `2>` on a group, a loop, an `if`, a function call or a builtin that runs in the main shell, the window goes where that redirection points.
A command whose name is an expansion is such a function call when the expansion names a shell function: `"$@" 2> "$dir/err"` in `gh-read.sh`'s `_gh_read_run` would send to that file the window of a writer call the named function makes, and its callers pass the `gh` program, not a function.
A builtin's redirection holds only while the builtin runs, but `wait $! 2>/dev/null` runs while a background writer can write, and sends that writer's whole window to `/dev/null`.
The writer appends, so in a file that the main shell opened with `2>` the lines already there stay and the window follows them; but the shell writes on at its own offset, which the window did not move, so its next write overwrites the window from its start, the resume line first.
With `2>>`, the shell writes after the window, which acts when the file is printed to the log.
With no token file, as in a builds Job, a local run or a Bazel test, the writer writes the plain command on standard error.
Shell calls it through `ci_log_command` (`.github/scripts/ci-log-command.sh`), Python through `ci_log_command.emit` (`.github/scripts/ci_log_command.py`) and TypeScript through `writeCiLogCommand` (`packages/dispatch/scripts/ci-log-command.ts`), and `packages/envoy/cmd/cipher/result_grant.go` writes its mask through it.
A test runner that a step starts clears `CI_LOG_STEP_TOKEN_FILE`, `CI_LOG_STEP_SINK` and `CI_LOG_STEP_WRITER` for the tests it starts, so a test's command makes no annotation and no mask.
`.github/scripts/ci-log-command.test.sh` checks the writer and each template's prelude.

## The workflow boundary harnesses

The Bazel test `//.github/scripts:check_workflow_files_test` runs `.github/scripts/check-workflow-files.test.sh` for GitHub's 500,000-byte cap, the local 64,000-byte and 45-call limits at their boundaries, invalid YAML, repeated and aliased keys, reusable-workflow permission grants, workflow-command escaping and the runner's action-metadata expression contexts.
It also checks the `private-names` check's conditions and permitted posting jobs, so another job cannot substitute a passing check for the private-name guard.
The harness symlinks the real checker into miniature repositories and uses `.github/scripts/test-lib.sh`, as the other shell harnesses do.
It does not test timeout bookkeeping, Postgres test settings or ordinary CI check-name conventions.
`//.github/scripts:ci_workflow_rules_test` runs `.github/scripts/ci-workflow-rules.test.sh` for rules 12 to 14 and 18.

`//.github/scripts:workflow_paths_test` runs `.github/scripts/workflow_paths.test.sh` only for the YAML loader's duplicate-key and aliased-merge-key refusals and its valid alias/merge controls, not for the CI path model.
YAML requires unique mapping keys and treats an alias as another occurrence of its node ([YAML 1.2.2, representation graph](https://yaml.org/spec/1.2.2/#321-representation-graph)); a written key may override a merged key ([YAML merge type](https://yaml.org/type/merge.html)).
The loader excludes merge-tagged keys from raw-text comparison, so it accepts two written merge keys; that acceptance is not a subject of the harness.
The published workflow-parser probe results are summarized with rule 4 in `.github/scripts/check-workflow-files.sh`.
The two boundary harnesses are Bazel tests, so a test leg runs each wherever a change reaches it.
