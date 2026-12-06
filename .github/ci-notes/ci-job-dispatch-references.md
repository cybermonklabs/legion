# Notes for the dispatch-references job

The derivations of the `dispatch-references` job of `.github/workflows/ci.yaml` that a `# why:`
line of that job names. What the job runs, and why it gates nothing, is in
`.github/ci-notes/ci.md#the-reference-rows-preview-job`; the lane's own notes are in
`.github/ci-notes/dispatch-browser.md#the-third-lane-references`.

## When it starts

Only on a `workflow_dispatch` request at the exact head that names it, or names a job that needs
it, as dispatch-browser-pr does
(.github/ci-notes/ci-job-dispatch-browser-pr.md#when-it-starts): its `if:` holds its own flag, the
request term with its own id, `contains(needs.changes.outputs.requested_jobs, '"dispatch-references"')`,
and the merge-group rerun term, and no event test, and its output, `dispatch_references`, carries
the pull-request hold term.

Its `if:` no longer holds `needs.changes.outputs.dispatch_browser != 'true'`, the term that kept
the preview off a run whose full lane ran. On a request the scope step writes every flag that the
`if:` of a job of the request's closure tests, so with that term a request of dispatch-references
would turn dispatch_browser on, start the full lane and hold the preview back; and a test of an
output for not 'true' is no form of rule 29's list. A request names the one job it runs, so a run
that requests dispatch-references runs no full lane beside it unless it names dispatch-browser
too, which a request cannot.

It stays outside ci-ok's accounting (CI_OK_EXEMPT,
.github/ci-notes/ci.md#the-jobs-outside-ci-oks-accounting): a request of it passes or fails its own
check runs, and `ci-ok (dispatch)` says that ci-ok does not need it.

## Its leg check names

`dispatch-references / shard (1)` to `dispatch-references / shard (6)`
(.github/ci-notes/dispatch-browser.md#the-leg-check-names-each-request-supplies).
