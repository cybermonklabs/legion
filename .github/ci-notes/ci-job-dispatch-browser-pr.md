# Notes for the dispatch-browser-pr job

The derivations of the `dispatch-browser-pr` job of `.github/workflows/ci.yaml` that a `# why:`
line of that job names. The suite's own notes are in `.github/ci-notes/dispatch-browser.md`, and
the router's in `.github/ci-notes/ci.md`.

## When it starts

Only on a `workflow_dispatch` request at the exact head that names it, or names a job that needs
it. Its `if:` holds its own flag, the request term with its own id,
`contains(needs.changes.outputs.requested_jobs, '"dispatch-browser-pr"')`, and the merge-group
rerun term, and no event test. No other run writes `requested_jobs`, so a pull-request push,
labelled or not, a merge group, a scheduled run, a dispatch of `main` and an approval's call start
none, whatever its filter says; a request of `dispatch-browser-pr` writes its flag and
`requested_jobs` and starts it alone. The quotes round the id keep a request of
`dispatch-browser-pr-report`, whose `requested_jobs` names both, apart from one that names neither.

Its output, `dispatch_browser_pr`, carries the pull-request hold term the slow suites' outputs
carry (.github/ci-notes/ci.md#requesting-a-held-back-slow-suite-on-a-pull-request), so ci-ok reads
the job as not run at this head on a pull request whose paths select it, and names the request
that runs it there (.github/ci-notes/ci-job-ci-ok.md#a-request-only-jobs-verdict). On a merge
group, a scheduled run or a dispatch of `main` the output still reads its filter, or every job,
and the job still does not start: ci-ok's request-only class judges it on a request alone.

Why (R1 of dispatch://INFRA-7844/spec): the runner-capacity report of 2026-12-04 estimated that this
job and dispatch-references used about 200,000 runner-minutes in a week, 6.1 per cent of it, on
pull-request heads a later push replaced. A check that needs the pull-request lane's rows requests
the job at the head it reads, and the merge queue's full lane (dispatch-browser) runs every one of
those rows before main in any case.

The request term is a form of rule 29's list
(.github/ci-notes/ci.md#dispatch-and-request-conditions-and-rule-29), which accepts it with the
job's own id beside its own flag and refuses it with another job's id.

## Its leg check names

`dispatch-browser-pr / shard (1)` to `dispatch-browser-pr / shard (6)`, and
`dispatch-browser-pr / embedder`
(.github/ci-notes/dispatch-browser.md#the-leg-check-names-each-request-supplies).
