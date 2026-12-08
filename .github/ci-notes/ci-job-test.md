# Notes for the test and tooling-checks steps

In the moved text, "this file", "here" and "below" refer to `.github/workflows/ci-job-test.yaml`.

## Why test and tooling-checks share a workflow

The steps of `.github/workflows/ci.yaml#test` and `.github/workflows/ci.yaml#tooling-checks` jobs are in a file of their own.
ci.yaml's job of each id calls this file and passes its own id as `job`, and the job of this file named for it runs while the other is skipped.
Each caller keeps `needs: changes` and the whole `if:` that decides whether its job runs, so the `if:` here only picks which of the two that is.
The two share a file because ci.yaml already calls as many reusable workflows as .github/scripts/check-workflow-files.sh allows it (.github/ci-notes/ci.md#two-jobs-that-call-one-file).

The split is for the filters.
Each job's filter names this file beside ci.yaml, so a change to these steps selects these two jobs alone, where a change to ci.yaml selects every job.

The two are the halves of what was one job, and no step of either reads the event or a label: each step runs wherever its job runs, but those gated on their own filter below.
tooling-checks builds and checks this repository's own tooling: the Claude Code plugin build and its build-input list, the changelog fold, the guides' layout, and the lint and typecheck of the script directories that are no workspace.
Those are build, lint and typecheck checks, which run on a pull request whatever their time.
test runs the tests: the `*.test.sh` harness of each script under .github/scripts (and of scripts/daemon-contract-order.sh and scripts/red-at-base.sh), the Bun suites of scripts/ and the live proofs' libraries.
Its `test` output is held back on a pull request without the label lane:test, so it runs in the merge queue (.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue).

The daemon's Go tests, which the test job used to carry, are .github/workflows/ci-job-daemon-go.yaml's.
The session message-wait suite, the one step here that needed a database, is .github/workflows/ci-job-sessions-script.yaml's, and no step of either job needs one now.
check-private-names-port.test.sh, the one harness here that built a binary of this head, is .github/workflows/ci-job-private-names-port.yaml's.
It was the only harness whose reads were a whole Go closure on the test filter.

Each harness step of the test job, and tooling-checks' guides step, runs behind a filter of its own, which names that harness and the script it tests: so a change to one script runs one harness instead of all of them.
A step of a called workflow cannot read `needs.changes.outputs.<name>` - inside a reusable workflow the only context carrying a caller's value is `inputs` - so each calling job of ci.yaml hands this file one input, `matched-filters`: the paths filter's own list of the filters that matched, or `all` on a run that selects every job and on one whose filters fell open.
Each gated step reads its own filter out of it, `inputs.matched-filters == 'all' || contains(inputs.matched-filters, '"<filter>"')`, the quotes matching one whole name of the list, and `.github/scripts/check-ci-filters.sh` resolves that through the caller's `with:` and holds the step to that shape (its rule 23).
A gate added here costs ci.yaml nothing (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates).

ci.yaml keeps both jobs running when `changes` did not succeed, "so this buys signal", and the list is empty then.
So each gated step reads `changes-result` too and runs whenever `changes` failed, which is what the job did before the gates were written; lint spells the same term for its own two steps.
A gated step added here takes all three terms.

Each job's last step reports ci-ok for its caller: on a merge-group run the job's own result decides, it posts the failing ci-ok at once (.github/actions/ci-ok-report), as every job of ci.yaml ends.
`ci-ok-changes` carries `.github/workflows/ci.yaml#toJSON(needs.changes)` for it.
