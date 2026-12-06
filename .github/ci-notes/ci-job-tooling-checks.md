# Notes for the tooling-checks job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `tooling-checks` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## guide_layout_files: The six guides and every docs/rollbacks/*.md file, the README among them,

The six guides and every docs/rollbacks/*.md file, the README among them,
that scripts/semantic-line-breaks.guides.test.ts reads, the checker it spawns and the test
itself: the guide-layout step's filter, guide_layout, is them, and the tooling-checks job's
filter names them too, since a job's `if:` tests one guarded scope/filter selection and that step runs in no
job the tooling_checks filter did not select. No other step of the job reads one of them, so
the step's own gate is what keeps it off every other change.

## tooling_checks: The tooling-checks job: the Claude Code plugin build, the changelog

The tooling-checks job: the Claude Code plugin build, check and pack, the plugin's build-input
list check, the changelog fragments' render check, the guides' layout step, and the lints and
typechecks of scripts/dispatch, scripts/github-apps, scripts/sessions, scripts/approval-eval
and scripts/e2e/lib, with the TypeScript drivers in scripts/e2e beside it. They were steps of
the test job, beside its harnesses; this filter names what they read and none of the harness
groups, which stay on the `test` filter.

## tooling_checks: The guides' layout step's own gate, named here so the job runs

The guide-layout step's own files: its gate is the guide_layout filter, and a guide-only
change has to select this job for it, since a job's `if:` tests one guarded scope/filter selection and a
step gate decides nothing in a job that was not selected.

## guide_layout: The guides' layout step of the tooling-checks job (ci-job-test.yaml's

The guides' layout step of the tooling-checks job (ci-job-test.yaml's
"Check the guides' semantic line breaks"), gated on exactly the files that step
reads, which the guide_layout_files group holds and the job's own filter names too.
The job's other steps read none of the guides, so a run that changed none of them skips
that step.

## What the tooling-checks job runs

The steps of the old test job that a pull request runs: the Claude Code plugin's build, check
and pack as the release runs them, the check that the plugin's build-input list covers what the
build reads, the render check of every changelog fragment with the changie it installs, the
guides' layout step behind its own guide_layout filter, read out of the same list of matched
filters (ci.md#one-list-for-the-test-jobs-step-gates), and the lints and typechecks of
scripts/dispatch, scripts/github-apps, scripts/sessions and scripts/approval-eval, with the
typecheck of scripts/e2e/lib's scripts, fixtures and tests and of the TypeScript drivers in
scripts/e2e beside it. They are builds, lints and typechecks, which a pull request runs
whatever their time, and they come to 1.0 minutes at the 90th percentile
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue).
The job shares ci-job-test.yaml with the test job
(.github/ci-notes/ci.md#two-jobs-that-call-one-file) and fails open as
that job does (.github/ci-notes/ci.md#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken).

