# Fixtures for `gh-read.test.sh`

What the real gh printed, which `.github/scripts/gh-read.sh#_gh_read_permanent` reads an unread command's answer from.
The other answers the harness reads come from the real gh run against its stand-in GitHub (`gh-read-stand-in.py`), so they need no fixture.

- `gh-run-list-404.stderr`: the stderr of `gh run list --repo cybermonklabs/legion --workflow 999999999999999 --limit 1`, run with gh 2.98.0 on 2026-12-04, which exited 1 and printed nothing on stdout.
  It is the `HTTP <code>: ` shape gh prints as its first line for a command other than `gh api`.
  Copied from `.github/scripts/testdata/gh-read/` of cybermonklabs/legion#7157 (dispatch://INFRA-7846), whose README gives the same command.
  The case "composed, a gh run list answered `HTTP 404: …` makes one request" has a stand-in gh print it.
