# Scripts for the browser checks of INFRA-10588, pull request 22999

Not for `main`. The scripts expect to lie in `$TMPDIR/impl10588.n5Bp`, and that directory is written into them:

    mkdir -p $TMPDIR/impl10588.n5Bp && cp -r check-scripts/* $TMPDIR/impl10588.n5Bp/

`S` below is that directory. Start one `chromium --headless --no-sandbox --dump-dom about:blank` first: the first start of Chromium in a pod fails under Playwright.

## Stacks

1. Worktrees: `$TMPDIR/parent10588` at the merge base `81aa4dd5281e`, `$TMPDIR/control10588` at the head. Run `bun install` in each.
2. `rebuild.sh` builds the server of both and the old web app. `bun run build:web` in `packages/dispatch` of the workspace builds the new one.
3. Data, once: start a stack on an empty database, then run `bun stack/seed.ts <base>`, `psql -f stack/fill.sql`, `psql -f stack/spread.sql` and `bun stack/extras.ts <base>`. This order is from memory: read the four files before you use them. Name that database `proof_seed` and make the others with `create database proof_before template proof_seed`.
4. `proof/up.sh before proof_before`, `proof/up.sh after proof_after`. The ports are in `proof/<name>.env`, which also holds credentials: never print or commit it.

These stacks run inside the pod of the issue and end with it: none of them is a stack of `dev-stack-pod.sh`. The servers, the database and the browser then share one pod. For times, use stacks in pods of their own, as the plan says.

## Checks (run with `node`, in `proof/`)

- c-lists: `PROOF_DOC=/projects/LEAN/documents/lists node lists.ts <before> <after> <out.json> 5`, read with `show.py`. Run it before the checks below, which change data.
- c-picker: `node picker.ts <base> <fake Envoy port> <out.json> full`. Ran at the head.
- c-races: `node races.ts <base> <database url> <out.json> both`. Each half ran once at the head.
- c-changes: `node changes.ts <base> <fake Envoy port> <out.json> 120 stream,family,priority,agent,sixty,last`. `agent` measures finding 12. It has never run to its end, so expect to repair it.
- Controls: `controls.sh` builds both at the head of `control10588`. Start them with `up.sh control1 <database>`. They have not been run against a check.

## Times on a machine of the build cluster (`cluster/`)

`cluster/start.sh <new full sha> <old full sha> <log file> "<round> <case>" …` builds both versions, fills one database and runs each case on the old and the new build in turn, all on one machine (`build-timing-c4d`, 6 CPUs, and 2 for PostgreSQL). Both commits must be on GitHub. Start it from a pod or box that has `$LEGION_REMOTE_TEST`. The log ends with a summary, and names the address of `artifacts.tar.gz`, which holds `<case>-<before|after>-<round>.json`. `tails.py <directory>` reads those: percentiles, slow changes, and the same change on both builds.

Cases (`cluster/proof/run.sh`):

- `changes`: one change a second for 120 seconds in a project's table, six kinds in turn. `long`: the same for 300 seconds.
- `list`: 90 new titles, one a second, in a priority's list of 5,000 issues. Ninety, because the first background whole read starts about a minute after the page opened. For 20 titles, change `90` to `20` in `run.sh`; such a run ends before that whole read.
- `agent`: the time until a list shows that an agent ended, 12 samples. `picker`, `single`, `rest`: see the files.

Any other list: set `PROOF_LIST` to its address and `PROOF_KINDS` to the kinds of change, such as `PROOF_KINDS=title`, before `node changes.ts <base> <fake Envoy port> <out.json> <seconds> stream`.
