## For the reviewer

**Outcome:** A CI setup step of cybermonklabs/legion that hangs fails at a time limit of its own, below its job's, and a fetch outlasts a short fault of the network and stops at once on an answer that a retry cannot change.
**Why:** In the 7 days to 2026-12-04T05:00Z, setup faults removed 11 entries from the merge queue: hung `apt-get update` in "Install tmux", failed image reads and downloads, 502 answers to a GitHub read, a stalled `bun install` and a filters fault (INFRA-7846).
**Change:**
- Work in progress: this draft holds the step inventory tool and the reading of each step's runs; the fetch changes and the step limits follow. This body is kept true at each push.
**Proven by:** not yet: each check of the issue's Verification document is run and recorded before the pull request leaves draft.
**Size:** see the diff.

## The reading

T0 is 2026-12-04T17:00:00Z. The step limits come from each workflow's runs of `[T0 − 7 d, T0)`, read with `python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z"` from the tree of commit 387918ad, then `step-limits.py limits` over that cache. The output goes to INFRA-7846 as `step-limits-reading.md`.

## Verification

**Threads:** 0.

**Checks:** not yet recorded.

**Fast-follow:** none.

**Chain:** not stacked. It was stacked on `legion/LINUX-2412`; cybermonklabs/legion#6900 merged as 2dcdc1fc, GitHub retargeted this pull request to `main`, and `main` is merged forward at b37a639d.

Dispatch: INFRA-7846


