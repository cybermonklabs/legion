# Notes for the changes job

This note holds the comments that stood on the `changes` job of `.github/workflows/ci.yaml`, each
in its own words, in the order they stood there.

## The job's timeout

The limits of the steps each event runs sum to 44 on a pull request and an approval's call, 41 on
a merge group, 40 on the release comparison, 35 on a schedule and a dispatch of main, and 34 on a
request or a refusal (.github/scripts/ci_router_outputs.py --step-limits).

## The outputs with a hold term

why, for each output below with a hold term:
.github/ci-notes/ci.md#requesting-a-held-back-slow-suite-on-a-pull-request

## `matched_filters`

The step gates of the test and tooling-checks jobs, all in one: the paths filter's own list of the
filters that matched, out of which each harness step and the guides' layout step read their own;
`all` on a run that selects every job, on a request and when the filters fell open, but never on a
refused request.

## `dispatch_ui`

The dashboard's and the proof editor's fast checks: no hold term, only their own scope flag, so
they come back on every push.

## `text_checks`

The checks whose subject is text, in a job with no database: no hold term, only its own scope
flag, since it is one of the cheapest jobs of the file.

## `airlock_lean`

The Lean model's own job, which is minutes rather than tens of them: no hold term, so it comes
back on every push that selects it, as the two suites above do.

## Main's objects

Main's objects, one commit deep, as a push to main left them: the checkout then fetches only what
this run's commit adds to them.

## The base's filters

The base's filters as the push of that commit to main computed them, which the generation reads
rather than generating the base tree again.
