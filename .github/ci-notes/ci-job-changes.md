# Notes for the changes job

This note holds the comments that stood on the `changes` job of `.github/workflows/ci.yaml`, each
in its own words, in the order they stood there.

## The job's timeout

Above the sum of its steps' own timeouts, 39 minutes: the filter generation's 9
(ci-filters-generate.sh stops this tree's run at 300 s and kills it 15 s later, and bounds the
base's fetch at 65 s and its install at 125 s, so it ends within 505 s), 3 each for the two cache
restores, the checkout, the Go install, Bun's setup and install, the merge base, the upload and
the paths filter, and 1 each for the ref, the scope and the statement of what decided each slow
suite.

## The outputs with a `lane:` term

why, for each output below with a `lane:` term:
.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request and
.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request

## `matched_filters`

The step gates of the test and tooling-checks jobs, all in one: the paths filter's own list of the
filters that matched, out of which each harness step and the guides' layout step read their own;
`all` on a run that selects every job and when the filters fell open.

## `dispatch_ui`

The dashboard's and the proof editor's fast checks: no label term, only the every-job one above,
so they come back on every push.

## `text_checks`

The checks whose subject is text, in a job with no database: no label term, only the every-job
one above, since it is one of the cheapest jobs of the file.

## `airlock_lean`

The Lean model's own job, which is minutes rather than tens of them: no label term, so it comes
back on every push that selects it, as the two suites above do.

## Main's objects

Main's objects, one commit deep, as a push to main left them: the checkout then fetches only what
this run's commit adds to them.

## The base's filters

The base's filters as the push of that commit to main computed them, which the generation reads
rather than generating the base tree again.
