# Scripts for the browser checks of INFRA-10588, pull request 22999

## c-changes: the series of ten runs (start here)

From any pod or box that has `$LEGION_REMOTE_TEST`, with both commits on GitHub:

    bash check-scripts/cluster/start.sh 0e43270af32015517739ec71e0cb3c96ff0be027 81aa4dd5281e09240996ae6fd333bf1e41cf1664 "$TMPDIR/series.log" "1 series" "2 series" "3 series" "4 series" "5 series"

It builds both pages, fills one database, and runs the old page and the new one in turn, five times each, on one machine (`build-timing-c4d`, 6 CPUs, and 2 for PostgreSQL). The Job may take four hours (`DEADLINE=<seconds>` changes that). Do not repeat it to get a pass.

The result is at the end of the log: one line for each run, one `PASS` or `FAIL` for each rule, and `RESULT:`. After each pair of runs the log holds the result so far. Each run's JSON and log are stored when that run ends (the `rt-store` lines of the log name the address), so a Job that is cut off keeps them, and all of them again as `artifacts.tar.gz` at the end. `python3 -I check-scripts/cluster/proof/series.py <directory>` computes the result again from those files.

What one run does, on a fresh copy of the data:

1. One change a second for 300 seconds in the project's table: title, rank, status, parent, priority and close, in turn. A row that was changed, and the two rows that a moved row goes between, take no further change until the page shows this one or its 30 s are over. A moved row goes only between two rows that stand directly one below the other. The window is 2,000 pixels tall on both pages, so that enough rows are left (`PROOF_HEIGHT` changes that). A change that finds no free row is printed as `not made`.
2. A priority for an issue whose children have children of their own. Printed; it decides nothing.
3. The end of the agent that holds an issue. The page asks for the agents every 15 s, so run 1 to 5 end it 1.5, 4.5, 7.5, 10.5 and 13.5 s after such a request, the same on both pages. Two times: when the agent's name goes, and when "not running" comes ("not within 90 s" counts as 90 s).
4. Sixty new titles at once. The times are of the rows on the screen; all rows are compared with a fresh load after.
5. Three rounds of the last ten changes. Each round starts two minutes after the last whole read, on both pages alike, so that the budget of background reads is full again: one uncounted title change, the whole read, and then ten changes, one a second. After each round the table is compared with a fresh load, before the next whole read. The run's line says how many of the 30 background starts the page had left before that whole read and after it. Before it, both pages should have 30. After it the new page has about ten fewer, because its whole read is ten pages.

"All changes" in the rules is the 300 of step 1 and the thirty of step 5. A change that is not shown within 30 s counts as 30 s; on the new page it also fails the check. For such a change the result names the neighbour of a moved row, and the place on the page (-1: not drawn), the status and the rank of each row at the end of the 30 s; the JSON also holds the order of all drawn rows. Two lines decide nothing but may say `TELL THE ARCHITECT`: an uncounted change on the new page that waits longer than the limit for the longest change, and a mean of the last ten alone that is more than 1 s slower on the new page.

Why the last ten come three times: all background reads of a browser share one queue, 30 starts at once and then one each 750 ms. A change that comes just after the read of changed rows has started waits for the whole queue, up to about 12 s, on both pages. With few rounds the longest wait would be decided by luck.

The script at `7c2289d04124` and before could make a change impossible to see: it could close a moved row's neighbour, or change the same row again, before the page showed the first change, and it could send a row between two rows that had a third between them. It could also name the place where the row already stood: such a change moved nothing, counted as shown in less than 0.1 s and made the mean too good on both pages. `provoke.py` makes the first and the third happen on purpose. To repeat the comparison of both scripts:

    git show 7c2289d04124:check-scripts/cluster/proof/changes.ts > check-scripts/cluster/proof/changes-old.ts
    CLASS=build-timing-n4d bash check-scripts/cluster/start.sh <new full sha> <old full sha> "$TMPDIR/provoked.log" "1 old-leave" "1 leave" "1 old-between" "1 between"

`CLASS` names the machine type; without it, `build-timing-c4d`. Use another type while a series runs.

`"3 trial"` in place of the series is the same run with 20 seconds instead of 300. `"3 lasts"` is step 5 alone, with two rounds.

Not for `main`. The scripts expect to lie in `$TMPDIR/impl10588.n5Bp`, and that directory is written into them:

    mkdir -p $TMPDIR/impl10588.n5Bp && cp -r check-scripts/* $TMPDIR/impl10588.n5Bp/

`S` below is that directory. Start one `chromium --headless --no-sandbox --dump-dom about:blank` first: the first start of Chromium in a pod fails under Playwright.

## c-picker and c-races on the cluster, with their controls

    bash check-scripts/cluster/start.sh <new full sha> <old full sha> <log file> "1 full before after search closed" "1 races after races"

After the round and the case come the builds, `before after` where none is named. Three builds are broken on purpose (`cluster/proof/mutate.py`): `search` is a picker that does not send the typed text, `closed` calls a chosen issue closed when it is not among the loaded ones, and `races` takes a list without comparing its total and lets the board say that it is empty. Each must fail its case. There is no `races` on the old page, which has none of these requests.

## Stacks

1. Worktrees: `$TMPDIR/parent10588` at the merge base `81aa4dd5281e`, `$TMPDIR/control10588` at the head. Run `bun install` in each.
2. `rebuild.sh` builds the server of both and the old web app. `bun run build:web` in `packages/dispatch` of the workspace builds the new one.
3. Data, once: start a stack on an empty database, then run `bun stack/seed.ts <base>`, `psql -f stack/fill.sql`, `psql -f stack/spread.sql` and `bun stack/extras.ts <base>`. This order is from memory: read the four files before you use them. Name that database `proof_seed` and make the others with `create database proof_before template proof_seed`.
4. `proof/up.sh before proof_before`, `proof/up.sh after proof_after`. The ports are in `proof/<name>.env`, which also holds credentials: never print or commit it.

These stacks run inside the pod of the issue and end with it: none of them is a stack of `dev-stack-pod.sh`. The servers, the database and the browser then share one pod. For times, use stacks in pods of their own, as the plan says.

## Checks (run with `node`, in `proof/`)

- c-lists: `PROOF_DOC=/projects/LEAN/documents/lists node lists.ts <before> <after> <out.json> 5`, read with `show.py`. Run it before the checks below, which change data. Each address is timed once. The project's open issues are one list: the script times it once, then compares its keys in both orders, sorted by key and as the page opens.
- c-picker: `node picker.ts <base> <fake Envoy port> <out.json> full`. Ran at the head.
- c-races: `node races.ts <base> <database url> <out.json> both`. Each half ran once at the head.
- c-changes: use the series above. `changes.ts` in this directory is an older one for a stack in the pod.

## Times on a machine of the build cluster (`cluster/`)

`cluster/start.sh <new full sha> <old full sha> <log file> "<round> <case>" …` builds both versions, fills one database and runs each case on the old and the new build in turn, all on one machine (`build-timing-c4d`, 6 CPUs, and 2 for PostgreSQL). Both commits must be on GitHub. Start it from a pod or box that has `$LEGION_REMOTE_TEST`. The log ends with a summary, and names the address of `artifacts.tar.gz`, which holds `<case>-<before|after>-<round>.json`. Each file is also stored when its run ends. `tails.py <directory>` reads those: percentiles, slow changes, and the same change on both builds.

Cases (`cluster/proof/run.sh`):

- `changes`: one change a second for 120 seconds in a project's table, six kinds in turn. `long`: the same for 300 seconds.
- `list`: 90 new titles, one a second, in a priority's list of 5,000 issues. Ninety, because the first background whole read starts about a minute after the page opened. `list20`: 20 titles, which end before that whole read.
- `agent`: the time until a list shows that an agent ended, 12 samples. `picker`, `single`, `rest`: see the files.

Any other list: set `PROOF_LIST` to its address and `PROOF_KINDS` to the kinds of change, such as `PROOF_KINDS=title`, before `node changes.ts <base> <fake Envoy port> <out.json> <seconds> stream`.
