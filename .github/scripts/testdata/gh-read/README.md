# Fixtures for `gh-read.test.sh`

What the real gh printed, which `gh-read.sh`'s `gh_read` reads a failed attempt's status from.
The other answers the harness reads come from the real gh and the real git, run against its stand-in GitHub (`gh-read-stand-in.py`), so they need no fixture.

## Source commands

- `gh-run-list-404.stderr`: the stderr of `gh run list --repo cybermonklabs/legion --workflow 999999999999999 --limit 1`, run with gh 2.98.0 on 2026-12-04, which exited 1 and printed nothing on stdout.
  It is the `HTTP <code>: ` shape gh prints for a command other than `gh api`, the form that reaches `gh_read` from `cancel-started-act.sh`'s run lists.
  The case "a gh run list answered `HTTP 404: …` makes one request" has a stand-in gh print it.
