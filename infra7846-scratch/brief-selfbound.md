# Steps that bound their own run take the limit of their bound

## Problem

W9b gave each of the 730 `in` steps a limit; 494 of them took 1.5 times their longest successful run. Some of those steps bound their own run with a time of their own that is longer than that, by design, and the new limit cuts it:

- `ci.yaml#changes` "Compute every filter from what each job reads" went from 9 to 3 minutes. `.github/scripts/ci-filters-generate.sh` gives itself `LIMIT` 300 s and a 15-s kill, plus its base fetch's `timeout -k 5 175`, and writes the fail-open file when it runs out; at 3 minutes the step is cut first and the job fails instead (in the pod the generation took 285 s).
- `ci.yaml#ci-ok` "Hold a failing verdict until this group is the front of the queue" went from 175 to 91 minutes; `.github/scripts/ci-ok-hold.sh` holds up to `CI_OK_HOLD_AGE_SECONDS` 10,200 s by design.
- The forced-order steps of `ci-job-daemon-go.yaml` and `ci-job-envoy-go-race.yaml` got 2 to 4 minutes; `forced-order.sh` runs `go test -timeout 10m`, whose timeout prints the goroutine dump that a step cut does not.

The plan's rule (plan-v13.md, quoted by the architect in D14, dispatch://INFRA-7846/comment/62b73c10-7bac-4397-b01e-dcc2563b2026): "A step that bounds its own attempts takes the limit of its bounds, not the 1.5 rule".

## Change

1. Find every such step: for each `in` step whose rule is `1.5x` (the TSV `$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv`, column `rule`), read its `run:` text and each script it runs (the reach `step-limits.py` already computes) for a time bound of its own: `timeout <n>` / `timeout -k …`, `go test -timeout`, `--max-time`, a deadline or age variable with a default (`*_LIMIT`, `*_SECONDS`, `*_AGE_*`), a `sleep`/poll loop bounded by such a value. List each with its bound and whether that bound exceeds the step's new limit. Steps already in `BOUNDS` are not in scope.
2. For each one whose own bound is larger than its new limit, add a `BOUNDS` row (`match_bound`): "alone" where the bound covers the whole step (`ci-filters-generate.sh`: 300 + 15 + 175 + 5 s, or what its header derives; `ci-ok-hold.sh`: its age plus its last read's ladder, as its header derives the 175), "other work" where the bound covers part of the step and the rest is sized from the reading (`forced-order.sh`: its `go test -timeout` plus the 5-s kill grace, with the module download and the compile as the other work). Each row's note cites the line that sets the bound. A case in `step-limits.test.sh` for each kind.
3. Re-run `limits` from the cache (`python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z" --cache-30 "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" > "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"`; its logs are cached, so it makes few calls), and write each changed limit back with `/legion/scratch/tmp/w9b.PIMfSQ/apply_limits.py` (W9b's writer: read its usage first) or by hand, with each line's arithmetic and `STEP_TIMEOUT_MINUTES` where the step reaches `gh-read.sh`. No job's limit rises (D11); a bound that does not fit below its job's limit less 1 takes smaller bounds as `bounded_limit` does, or the D15 rule.
4. The text that the previous commit (2d4e7b13) wrote about these steps' new limits (`ci.yaml`'s hold comment near line 1155 and its `changes` budget comment near line 67, `ci.md` near lines 4635-4643, `ci-job-daemon-go.yaml` near lines 119-122, `ci-job-envoy-go-race.yaml` near lines 68-71, `ci-filters-generate.sh` lines 64-68, and any other place `git show 2d4e7b13` touched about them) says what is true after your change; `ci.yaml` keeps its form (no new prose, decision D10). `.github/ci-notes/step-limits.md` counts the rows by rule again and names each step that now takes its own bound.

## Acceptance

- The list of step 1 (each step, its bound, the line, over or under its new limit), pasted.
- `python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"` passes; `.github/scripts/step-limits.test.sh`, `.github/scripts/check-workflow-files.sh`, `python3 .github/scripts/check-workflow-secrets.py`, `python3 .github/scripts/ci_citations.py`, `.github/scripts/ci-ok-hold.test.sh` and `.github/scripts/check-ci-filters.test.sh` if their files changed, actionlint (`SHELLCHECK_OPTS=--severity=warning go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck='uvx --from shellcheck-py@0.11.0.1 shellcheck'`) pass; `wc -c` of each workflow below 64,000.
- `PATH=/usr/local/bin:/usr/bin:$PATH` for every harness; run `.github/scripts/setup-fetch.test.sh` too, since its cases read workflow limits.
