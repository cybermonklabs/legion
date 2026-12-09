# Notes for the steps of the test and tooling-checks jobs

Derivations of `.github/workflows/ci-job-test.yaml`.
The citations that point here name the sections below.

## What the shared-reader differential compares

The release-credential harness, `.github/scripts/check-release-credentials.test.sh`, keeps a miniature-repository fixture for each credential case.
Its last case runs `shell_reader_forms.py --base` against a materialized `.github/scripts` directory from the checkout's actual merge base.
The test job fetches the comparison commit with `edited-migrations-base.sh --require-ancestor` before starting pooled commands.
That commit is the merge base with main on a merge group and on a branch dispatch that names no `migration-base`, the `migration-base` a dispatch names, which both callers in ci.yaml forward, and the checked commit's first parent on any other event.
For a named `migration-base`, `--require-ancestor` deepens the shallow HEAD until that commit is its ancestor, and refuses one that is not.
The harness resolves `git merge-base HEAD` with that commit and archives its actual scripts.
Without the CI value, a local run uses the fetched `origin/main` ref and refuses an unavailable base.
Each tree's readers load in a separate Python process: the current scanner supplies the head verdicts, and only readers present at the base supply baseline verdicts.
The generated forms include here-documents inside substitutions, case patterns inside here-document substitutions, and alias inner and outer command words.
Each recording stand-in prints a first line and then the mark on a line of its own, as a server reply of more than one line reaches its consumer.
An exposure is any line of stdout, or any line of stderr outside a stop-commands block, that starts with the mark, since the runner reads a workflow command only at a line's start.
The unchanged stderr over-read bounds are base ≤ 261, nonarithmetic ≤ 48 and path ≤ 602.
An unreadable reader or a timed-out Bash execution is unknown, not a passing or failing control.
An observed regression, unlisted miss, stale row or broken bound fails the run even beside an unknown form; a run whose only problems are unknown forms ends unknown.
Before the forms run, the generator probes only the runners that a path known-miss row names, with `<prefix>/<name> true` (an interpreter's `-c true`) at each absolute prefix of that row's forms.
Such a runner is unavailable only when every probe of it fails and Bash ran none of its forms, so its rows read "not applicable on this host" and are neither used nor failed as unused.
Every run, `--only` included, prints one `shell_reader_forms: unavailable runners: …` line.
The differential does not establish safety for later prints of retained values, downstream diagnostics, dynamic bindings, inherited tracing, cross-file shadowing or unread non-shell programs.
