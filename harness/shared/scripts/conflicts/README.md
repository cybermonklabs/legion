# Conflict measurement script

`measure.ts` counts the merge conflicts Legion's pull request branches hit when they merge main, over a window of time, so a change meant to remove them can be measured before and after.
It is the Bun port of the Python script that took the before measurement, `conflict-baseline.py`, kept on this pull request's issue in Dispatch.

It needs git 2.38 or later (`git merge-tree --write-tree`) and a `gh` CLI signed in to GitHub with read access to the repository.

## Flags

- `--since <bound>`

  The window's start, required for a live run: `YYYY-MM-DD` (from `00:00:00Z`) or an RFC 3339 instant taken exactly.

- `--until <bound>`

  The window's end, inclusive: `YYYY-MM-DD` (through `23:59:59Z`) or an RFC 3339 instant.
  Default: now.

- `--repo <owner/name>`

  The repository measured.
  Default `cybermonklabs/legion`.

- `--workdir <dir>`

  Where the bare clone (`legion.git`) and the raw records go.
  Default `$TMPDIR/conflicts`, else `./conflicts`.

- `--no-fetch`

  Use the bare clone as it is; it is still cloned when missing.

- `--from-json <file>`

  Summarise an earlier run's raw records instead of reading GitHub.
  `--since` and `--until` do not apply: the file carries its window.

- `--jobs <n>`

  Pull requests fetched and analysed at once.
  Default 8.

- `--branch-prefix <prefix>`

  Count only pull requests whose head branch starts with it (`legion/` for Legion's).
  Default: every pull request.

- `--fixed '<glob>=<commit>'`

  Repeatable.
  The commit on main that fixed the files the glob (`Bun.Glob` syntax) matches; see fix states below.
  The text after the last `=` is the commit.

- `--compare-with <file>`

  An earlier run's raw records (the Python run's included); prints before → after after the report, with the same `--branch-prefix`.

The report is markdown on stdout.
A live run writes its raw records to `<workdir>/conflicts-<since>_<until>.json` and names the file on stderr.
The exit code is 0 for a report, 2 for a usage error (a bad flag or window, `--since` missing from a live run, an unreadable or invalid raw-records file, a `--fixed` commit git cannot resolve or that is not on main) and 1 for a failed run (git, `gh`, a list's cap).
A bad flag, or a live run's bad window, is refused before any git or `gh` call.

## Fix states

With `--fixed`, each conflicted file a glob matches, in each conflicting merge of the first section, gets a state by ancestry (committer dates are not used, since jj rewrites them):

- `before`: the fix is not in the merge's upstream parent: the conflict predates the fix.

- `transition`: the fix is in the upstream parent but not in the branch parent: the branch still held edits made before the fix.

- `after`: the fix is in both parents: the fix did not prevent this conflict.

The by-file table gains `before`, `transition` and `after` columns for the matched files, and the comparison shows the after run's states.
The first matching glob wins.
A glob also totals zero when an earlier `--fixed` glob takes every path it matches:
with `packages/*/CHANGELOG.md` given before `packages/envoy/CHANGELOG.md`, the second totals 0, so give narrower globs first.
Fix states need git, so `--fixed` with `--from-json` uses the bare clone in `--workdir`, fetched unless `--no-fetch`.

## Examples

Reproduce the before measurement from the Python run's raw records (no network but Dispatch's):

```bash
dispatch doc-read --issue <KEY> --artifact conflict-baseline-2026-10-20-to-27-json \
  | tail -n +3 > "$TMPDIR/before.json"
bun scripts/conflicts/measure.ts --from-json "$TMPDIR/before.json" --branch-prefix legion/
```

Measure a window live from GitHub:

```bash
bun scripts/conflicts/measure.ts --since 2026-10-20 --until 2026-10-27T11:21:00Z \
  --branch-prefix legion/
```

Measure the 7 days after a fix and compare them with the before run, with each fix's merge commit:

```bash
bun scripts/conflicts/measure.ts --since <merge time> --until <merge time + 7 days> \
  --branch-prefix legion/ --compare-with "$TMPDIR/before.json" \
  --fixed 'packages/*/CHANGELOG.md=<changelog fix commit>' \
  --fixed 'packages/claude-envoy/{dist,legion}/**=<generated files fix commit>'
```
