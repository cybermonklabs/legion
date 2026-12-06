# Notes for the changes job's steps

The derivations of the `changes` job of `.github/workflows/ci.yaml` that a `# why:` line of that
job names. The rest of the router's notes are in `.github/ci-notes/ci.md`. A value's own
arithmetic stays beside the value.

## The changes job's timeout, below the sum of its steps' own

`changes` sets `timeout-minutes: 40` (and `JOB_TIMEOUT_MINUTES: 40` for `gh-read.sh`'s wait, held
equal by `check-workflow-files.sh`), the ceiling it has on `main`. The ceiling bounds the job, not
the sum of its steps' own timeouts, which is higher on some events. The steps' own timeouts: 9 for
`generate` (`ci-filters-generate.sh` stops this tree's run at 300 s and kills it 15 s later, and
bounds the base's fetch at 65 s and its install at 125 s, so it ends within 505 s); 5 for `scope`
(`.github/scripts/ci-scope.sh`, with `STEP_TIMEOUT_MINUTES: 5` for `gh-read.sh`); 3 each for the
two cache restores, the checkout, the Go install, Bun's setup and install, the merge base, the
upload and the paths filter; and 1 each for `ref`, `schedule` and the statement of what decided
each slow suite. The steps that can run on each event sum to:

- a pull request, an approval's call and a merge group, which run every step: 44 (a merge group
  runs the merge base too, since it measures its change from main's commit under it,
  .github/ci-notes/ci.md#the-commit-a-change-is-measured-against);
- the release comparison, which skips the paths filter and the statement: 40;
- a scheduled run and a dispatch of `main`, which skip the merge base, the second cache restore
  and the paths filter: 35;
- a request and a refusal, which also skip the statement: 34.

`.github/scripts/ci_router_outputs.py --step-limits` prints these steps for an event, each with its
limit, and their sum, and `.github/scripts/ci-router-outputs.test.sh` holds which steps each event
runs.

The job's own time is far below its ceiling. On 20 successful `changes` jobs of recent runs, the
job took a median of 47 s and at most 89 s; its slowest step, the filter computation, took at most
63 s, and `scope` took at most 7 s on a request. A step that reaches its own timeout fails the job
at once; the ceiling stops only a job whose steps each stay within their own limits and together
run past 40 minutes, as in a sustained outage.
