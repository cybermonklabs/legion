# A workflow file holds the structure of its jobs, and nothing else

A file of `.github/workflows/` names its jobs, their triggers, their conditions, their runners and what they call.
No workflow consults path filters for CI selection: the `.github/workflows/ci.yaml#targets` job selects tests from the Bazel graph after bazel-diff over the change's base and head, and each test leg runs its part with `bazel test`.
The [targets notes](ci-job-targets.md#graph-selection-and-partitioning) explain selection; the [test-leg notes](ci-job-test-arm64.md) explain execution.
A `run:` body of more than 10 lines is a script under `.github/scripts/`, run by its path, with each budget comment on the line it sizes, but for two kinds of job.
A body stays inline where its job makes no checkout, and where its job holds a credential of a release workflow, as `release.yaml`'s publish job does, because `.github/scripts/check-release-credentials.sh` refuses a credentialed job that runs any script under a `scripts/` directory but `.github/scripts/release-push.sh` and `.github/scripts/check-private-names.sh`, each run by its path behind `$GITHUB_WORKSPACE/`.
The longer bodies of `ci.yaml` are moved, and so are those of `dispatch-browser.yaml`, of `release.yaml` and of `tool-fallback.yaml`, but for those two kinds of job.
The bodies of the other workflow files are not moved yet, and a file that reaches the size limit moves its bodies then, as the size check's refusal says.
A server's text reaches a job's log only through `.github/scripts/ci-log-guard.sh`: a command whose output can carry it runs under `ci_log_guard` or `ci_log_guard_stderr`, inside a block where the runner acts on no workflow command, and a value it quotes in the step's own `::error::` goes through `ci_log_first_line`.
A line that prints a value captured from such a command, from a server's headers or from a file a download wrote runs under `ci_log_guard`, quotes the value through `ci_log_first_line` in the step's own workflow command, or prints a value that a check admitting no line break, no `[` and no leading `::` after white space held first; Python and TypeScript write the same two forms themselves, one line in their own command or their own stop-commands markers.
In a step with a block, the step's own workflow commands go to standard error, since the runner gives no order between the two streams and a command on standard output beside a block can be lost.
A step with no checkout, with a checkout of a commit that may predate the library, or of a credentialed job that check-release-credentials.sh reads, defines the two functions inline, and `.github/scripts/ci-log-guard.test.sh` drives each inline copy it finds in a workflow or an action.
Writes to `$GITHUB_ENV` and `$GITHUB_PATH` use the sourced POSIX shell library `.github/scripts/ci-file-command.sh`.
`ci_file_env NAME VALUE` writes a random-delimiter record; `ci_file_path PATH` refuses LF or CR because GitHub's path file has no delimited form.
For programs that print `NAME=value` lines, `ci_file_env_lines NAME...` validates the entire expected set before writing: unknown, repeated or missing names fail without writing.
`ci_file_command_read NAME...` performs the same validation without writing, so a caller can select one validated variable without exporting the others.
These line-based interfaces admit no multiline value; a program with such a value must pass it directly to `ci_file_env`.
The two files of `go-install-archive.sh` are not runner file commands: its model-build and browser-timing callers read them as shell text and a plain path, including from older checkouts.
`.github/scripts/ci-file-command.test.sh` executes the real workflow and action step text with planted values and helper-removed controls, and can also run merge-base controls with `--base <revision>`.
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
