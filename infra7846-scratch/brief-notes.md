# The text that states step limits, made true at the head

## Target

The step limits of cybermonklabs/legion's CI changed in this pull request (W9b gave each install or download step its own `timeout-minutes` from the 7-day reading; `.github/ci-notes/step-limits.md` holds the rule and `$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv` each step's row). Text written before that still states the old numbers: job-budget comments that add up a job's step limits ("Above the sum of its steps' own timeouts, 39 minutes: …", "4 + 4 + 2 + 2 minutes", "an install step's 2 x 326 s -> 11 min"), notes under `.github/ci-notes/` that give a step's limit or a sum of them, and comments beside a step that give its old limit or the reason for it.

Files in scope: every file under `.github/workflows`, `.github/actions` and `.github/ci-notes`; no script and no test, except a test whose expected text is a note line you change (say which).

## Change

1. Find each such statement: `grep -rn -E 'timeout|minute|[0-9]+ ?\+ ?[0-9]+|sum of' .github/workflows .github/actions .github/ci-notes`, then read each hit; the limit lines' own trailing arithmetic (`timeout-minutes: N # …`) that W9b wrote is current and stays.
2. Make each one true at the head, with the head's numbers, keeping its meaning: where a comment says a job's limit is above the sum of its steps' limits, recompute the sum from the head's limits and say whether it still holds; where it no longer holds, say so plainly (no job's limit rises in this pull request: decision D11, dispatch://INFRA-7846/comment/76a6c445-1d5e-44ad-8ed5-eba2c07d3b27), and do not change any `timeout-minutes`. Where a statement restates what `.github/ci-notes/step-limits.md` already derives, replace the number with a pointer to it rather than a second copy.
3. `ci.yaml` gains no prose (decision D10): its job-budget comment above `changes`' `timeout-minutes` keeps its form and length within a line or two, numbers corrected.
4. Each workflow file stays below 64,000 bytes.

## Acceptance

- A list of each statement you changed (file:line, old, new) and each you read and left (with why).
- `.github/scripts/check-workflow-files.sh`, `python3 .github/scripts/ci_citations.py`, actionlint (`SHELLCHECK_OPTS=--severity=warning go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck='uvx --from shellcheck-py@0.11.0.1 shellcheck'`), `bun scripts/semantic-line-breaks.ts <each note you changed>` (no new finding on a line you wrote), and `python3 .github/scripts/step-limits.py check` pass.
