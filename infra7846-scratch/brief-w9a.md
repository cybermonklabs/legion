# W9a: the limits of the bounded steps (the part of W9 that needs no reading)

## Target

Plan item W9 (plan-v13.md, "W9. The limits on every step") and W2's bullet on bounded steps (decision D11: no job's `timeout-minutes` rises), for the steps whose limit comes from their own bound alone: each step that `step-limits.py`'s `BOUNDS` table matches (`match_bound`), at its current arguments. The 7-day reading of the other steps is still running; a later item (W9b) gives every other `in` step its limit from that reading. Do not touch the other steps' `timeout-minutes`.

Files in scope: every workflow file under `.github/workflows` that holds such a step, the composite actions where the step's `uses:` is local and the bound belongs on the calling step (a composite action's inner step takes no limit of its own unless it has one now), `.github/scripts/check-workflow-files.sh` only if rule 6 needs it, new `.github/ci-notes/step-limits.md` (the part below), `.github/scripts/step-limits.py` only for a `BOUNDS`/`match_bound` gap you find (say which).

## Change

1. List the bounded steps: run `python3 .github/scripts/step-limits.py list` at the working tree and take each row whose disposition is bounded (its bound and formula are printed; read `step-limits.py`'s `BOUNDS` for the formula of each). For each, its limit is `ceil(bound_seconds / 60)` minutes, at least 2 (`BoundSpec.min_minutes`), as `step-limits.py` computes it; use the tool's number, never your own arithmetic.
2. The step's smallest applicable job limit (a matrix leg's own where legs differ, the job's `timeout-minutes`, else 360): the step's limit must be at most that less 1. Where it is not, do not raise the job (D11): `step-limits.py`'s `bounded_limit` gives the smaller bounds that fit (fewer attempts or a shorter window, for `install-frozen-bun.sh` a smaller B); apply them to the step's arguments and name the step with its bounds before and after. Where the smaller bounds would leave no second attempt, or `bounded_limit` gives none, change nothing at that step and report it (the implementer sends it to the architect).
3. Write `timeout-minutes: <n>` on the step (the step that uses the local action, or the step that runs the command), its arithmetic as a comment on the same line (`timeout-minutes: 4 # 2 × (90 + 5) + 10 = 200 s`), except in `ci.yaml`, where the line is bare (decision D10 as updated: `ci.yaml` gains only limits and its one `# why:` pointer). A step that already has a `timeout-minutes` takes the computed value. Each file you give a limit gets one `# why: .github/ci-notes/step-limits.md#the-reading` line directly above its `jobs:` key (one per file, not per step).
4. A step that reaches `gh-read.sh` sets `STEP_TIMEOUT_MINUTES` equal to its limit (`check-workflow-files.sh` rule 6 names each one it misses).
5. `.github/ci-notes/step-limits.md`: a file whose first section is headed "The reading" (anchor `the-reading`), holding for now: the rule (each install or download step has a limit of its own below its job's; a bounded step's limit is its bound, two attempts and their grace; no job's limit rises), the bounded steps by bound (one line per bound with its formula and the number of steps), and each step named under rule 2. W9b adds the reading's part to it later; write it so a section can be added below.
6. `ci.yaml#changes`'s "Install dependencies": its `install-frozen-bun.sh 90` takes `2 × (90 + 5) + 10 = 200 s` = 4 minutes; its `timeout-minutes: 3` is a defect (it cuts the second attempt): it takes the bound's limit, or smaller bounds where the job's limit does not hold it.

## Acceptance

- `python3 .github/scripts/step-limits.py check` at the working tree: paste its output; it names only steps of the reading's kind (no limit yet), none of the bounded steps. If `check` cannot tell the two apart, say so and paste the rows of the bounded steps from `list`.
- `.github/scripts/check-workflow-files.sh`, actionlint (`go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck='uvx --from shellcheck-py@0.11.0.1 shellcheck'`), `python3 .github/scripts/ci_citations.py`, `.github/scripts/step-limits.test.sh` pass; `wc -c` of each workflow you touched stays below 64,000 (report `ci.yaml` and `release.yaml`).
- The list of bounded steps with their limits, and the steps named under rule 2, pasted in your report.
