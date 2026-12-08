# Notes for the dispatch-ui targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from dispatch-ui.
A value's own arithmetic stays beside the value.

[Source context for “The commit a change is measured against” copied from ci.md](ci.md#the-commit-a-change-is-measured-against)
[Source context for “The budgets measured from CI's own runs” copied from dispatch-unit-repeat.md](dispatch-unit-repeat.md#the-budgets-measured-from-cis-own-runs)
[Source context for “Notes for the repeated Dispatch unit suite” copied from dispatch-unit-repeat.md](dispatch-unit-repeat.md#notes-for-the-repeated-dispatch-unit-suite)

## dispatch-ui/clones

### The commit a change is measured against

The clone target runs the existing check:clones
command in the checkout with the pinned Bun/install and its inherited four-minute bound.

## dispatch-ui/dispatch-ui-harness

### The budgets measured from CI's own runs

`packages/dispatch/e2e/__tests__/unit-repeat-budgets.test.ts`, which the dashboard job of
`ci.yaml` runs on every change to the workflow, holds each lane's three budgets to exactly those
rules, and holds the job and the step to the matrix's values. So a budget raised or cut with no
new measurement fails it, and so does a measurement written with no budget set again from it.
Its controls plant each fault in a parsed copy of the workflow, a step above and a step below
each budget's rule as worked out from that lane's own measurements, and name the lane and the
rules that fail. They repeat no measured number. So a new reading changes the matrix and [the repeat-workflow
notes](dispatch-unit-repeat.md#the-budgets-measured-from-cis-own-runs) and no line of the test.
