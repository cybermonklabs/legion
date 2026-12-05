## For the reviewer

**Outcome:** A CI setup step of cybermonklabs/legion that hangs now fails at a time limit of its own, below its job's, and a fetch outlasts a short fault of the network and stops at once on an answer that a retry cannot change (INFRA-7846).
**Why:** In the 7 days to 2026-12-04T05:00Z, setup faults removed 11 entries from the merge queue: hung `apt-get update` in "Install tmux", failed image reads and downloads, 502 answers to a GitHub read, a stalled `bun install` and a filters fault (INFRA-7846).
**Change:**
- Each install or download step of every workflow has its own `timeout-minutes`, sized from that step's own runs over the 7 days before 2026-12-04T17:00Z (1.5 times its longest successful run), or from the bounds of its own attempts, and always at least 1 minute below its job's limit; no job's limit rises.
- Image pulls, tool and file downloads, registry reads and GitHub reads (`gh_read`, which now carries every git network read of CI) try again on a dropped connection, a timeout or a 5xx for up to 2 minutes, and stop at once on a 404, a denial or a digest that does not match; a registry read right after its own step's write also reads again on `manifest unknown`.
- zsh and tmux install from pinned Ubuntu 24.04 packages with no apt index read, on amd64 and arm64.
- Every frozen `bun install` runs in two bounded attempts; the `changes` job fails on a last failed install instead of writing a fail-open filters file.
- A second checkout or a second artifact read runs only when the runner's own trace says its first step's limit cut it.
**Proven by:** the issue's checks, each recorded at the head below; the hang, stall, pin, second-path and annotation controls ran on scratch pull requests (#7139, #7212) on GitHub runners.
**Size:** SIZE_LINE
