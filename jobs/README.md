# jobs: the remote checks of the textarea list keys

Five checks of Dispatch's textarea list keys: `web` and `compare`, each in one Job; `browser`, in one Job per shard of its rows; `census`, each of the two key censuses of `zz-compare/reader-steps.ts` in one Job per shard of the set's texts; and `old-new`, `zz-compare/old-new.ts`'s comparison of the list keys of two commits, in one Job per shard of one set's texts.
At `--shard 1/1`, the default, the browser check, a census set or an old-new set runs in one Job.
The deployment's `legion-remote-test.sh` makes the Job and stores its outputs.
This directory holds what the Job runs, nothing of the runner: the runner, the namespace and the project are inputs.

`launch.sh` starts one check, or one shard of the browser check, of a census set or of an old-new set, from the machine where the runner runs.
It tests an exact pushed commit of the application (`--head`) with the scripts of an exact commit of the tools branch (`--tools`), which holds this directory and `zz-compare/`.

## Inputs

| Flag | Required | Meaning |
| --- | --- | --- |
| `--kind web\|browser\|compare\|census\|old-new` | yes | the check |
| `--head <sha>` | yes | the pushed application commit to test, 40 hex |
| `--base <sha>` | yes | the base commit, 40 hex: `web` compares pmdoc's writers against it, `browser` builds `main`'s client from it, so give the tip of `main` that `--merge-with` names, and `old-new` takes it as the old commit |
| `--tools <sha>` | yes | the pushed tools-branch commit, 40 hex |
| `--runner <path>` | yes | the deployment's `legion-remote-test.sh` |
| `--namespace <name>` | yes | the namespace the runner makes the Job in |
| `--project <key>` | yes | the Job's project label |
| `--out <file>` | yes | the log file the runner writes |
| `--merge-with <sha>` | no | a commit merged into `--head` before the first step, such as the base branch's tip |
| `--texts <regex>` | no, `compare` only | compare only the generated texts whose id matches |
| `--shards <n>` | no, `compare` only | collect processes of the head comparison (default 4) |
| `--set 1\|2`, `--set generated\|census1\|census2` | `census` and `old-new` only, and required there | the census set; old-new's set of texts |
| `--shard <i>/<n>` | no, `browser`, `census` and `old-new` only | run shard i of n of the browser rows or of the set's texts, 1 ≤ i ≤ n (default `1/1`, every row or text); [browser](#browser), [census](#census) and [old-new](#old-new) say which rows or texts |
| `--rows <regex>` | no, `browser` only | of the shard's rows, run only those whose label the Python regex finds; such a run proves those rows alone, so the shard rule below refuses it |
| `--cpus`, `--mem`, `--work-disk`, `--expect-secs`, `--deadline` | no | the Job's size (below) |
| `--title <text>`, `--owner <login>` | no | passed to the runner; a census or old-new Job adds ` set <set>`, a shard of n > 1 ` shard i/n` and a run with `--rows` ` narrowed` to the title, its default `<kind> <head's first 12>` or the one given |
| `--dry-run` | no | the runner renders and checks the Job and makes none |

`launch.sh` refuses (exit 64) a missing required input, a commit that is not 40 lower-case hex, `--texts` or `--shards` outside `compare`, `--set` outside `census` and `old-new`, a `census` without `--set 1` or `--set 2`, an `old-new` without `--set generated`, `census1` or `census2`, `--shard` outside `browser`, `census` and `old-new` or not `i/n` with 1 ≤ i ≤ n, `--rows` outside `browser`, and an `--expect-secs` above `--deadline`.

Default sizes, for `browser`, `census` and `old-new` those of each shard's Job; each is a choice for one run, not a limit on what a check covers.
A request is the test container's; PostgreSQL's memory request follows it, its CPU request stays 1, and the runner's NATS asks 0.25 CPU and 512Mi.
A given `--cpus` or `--mem` sets that request to its limit.

| Check | CPUs (request) | Memory (request) | PostgreSQL memory request | Work disk | Expected seconds | Deadline |
| --- | --- | --- | --- | --- | --- | --- |
| `web` | 3 (1) | 8Gi (7Gi) | 1Gi | 6Gi | 2400 | 7200 |
| `browser` | 2 (1) | 6Gi (5Gi) | 3Gi | 20Gi | 3300 | 10800 |
| `compare` | 4 (2) | 22Gi (22Gi) | 1Gi | 16Gi | 14400 | 21600 |
| `census`, set 1 | 2 (1) | 6Gi (2Gi) | 1Gi | 8Gi | 3600 | 10800 |
| `census`, set 2 | 2 (1) | 6Gi (1Gi) | 512Mi | 8Gi | 3600 | 10800 |
| `old-new` | 3 (2) | 6Gi (1792Mi) | 512Mi | 6Gi | 3800 | 10800 |

The requests ask at most about twice what the whole pod used in the runs at `43330afc`, as the runner's usage line reads it from the gVisor sandbox, and each work disk about twice what its work directories held when the run ended (`/work/out` not counted but for `compare`, whose output is large); `old-new`'s come from [Old-new shards](#old-new-shards) instead:

| Check | Mean cores | Busiest minute | Memory peak | Work directories at the end |
| --- | --- | --- | --- | --- |
| `web` | 1.50 | 3.58 | 4.43 GiB | 3.2 GiB |
| `browser`, each shard of three | 1.52 to 1.54 | 3.14 to 3.20 | 4.57 to 4.93 GiB | 6.8 GiB |
| `compare`, the whole set | 1.85 to 2.00 | 4.39 to 4.55 | 17.26 to 19.61 GiB | 6.4 GiB, and 2.4 GiB of `/work/out` |
| `census`, set 1, each shard of six | 1.01 to 1.03 | 1.36 to 1.42 | 2.00 to 2.14 GiB | 2.3 GiB |
| `census`, set 2, each shard of two | 1.04 to 1.05 | 1.33 to 1.42 | 1.10 to 1.13 GiB | 2.3 GiB |

Two floors of the runner hold a pod above twice its use: PostgreSQL and NATS each take 1Gi of ephemeral storage beside the work disk, in every Job; and a census Job asks 2.25 CPU, since the runner takes whole CPUs for the test container and PostgreSQL and starts PostgreSQL and NATS for every Job, though the census uses neither.
A whole-set `compare` run peaked near 20 GiB at `43330afc`, so with less memory its four collect processes end at the memory limit.
Each collection now makes its presses in a press child of its own (`zz-compare/README.md`, Presses over a bound), which holds about 0.3 GiB beside a collect process about 0.05 GiB smaller, so at `SHARDS=4` the children add about 1 GiB to that peak, and a runaway press up to its child's memory bound (512 MiB, or 1.5 times its peak during one read of a long text); the Job asks 22Gi, not 20Gi, for them.
The `browser` shard that holds the timing rows also checks out, installs and builds `main`'s client, so its work disk has room for a second checkout beside the measured 6.8 GiB.
A census Job's work disk is 8Gi: its checkout takes 2.0 GiB and the runner's Go cache up to 1.5 GiB beside it, and census Jobs on a 4Gi work volume were evicted when it filled.

## How a Job runs

`launch.sh` calls the runner with `--ref <head>`, `--sh <command>`, `--artifacts /work/out`, `--browser` for `browser`, and the inputs above.
The runner checks out `--head` at `/work/src` and runs the command there as the test user.
`/work` itself is root's; the run writes only to the directories the runner gives the test user: `/work/src`, `/work/tmp`, `/work/cache`, `/work/out` (through `--artifacts`) and `RUNNER_TEMP` (`/work/runner-temp`, set for every step).
The command:

1. exports the inputs as `JOB_KIND`, `JOB_HEAD`, `JOB_BASE`, `JOB_TOOLS`, `JOB_MERGE_WITH`, `JOB_SHARDS`, `JOB_TEXTS`, `JOB_SHARD` (`1/1` when `--kind browser`, `census` or `old-new` has no `--shard`, empty for the other kinds) and `JOB_SET` (empty outside `census` and `old-new`);
2. stops unless `RUNNER_TEMP` names a directory;
3. fetches `--tools` by its SHA from the repository the runner cloned into `$RUNNER_TEMP/tools`, and stops unless that is the exact commit;
4. runs `python3 -u $RUNNER_TEMP/tools/jobs/<kind>.py`.

`lib/job.py`, which each kind script uses, stops unless `/work/src` is `--head`.
With `--merge-with`, it fetches both commits' history without blobs until they share an ancestor, and merges with `git merge --no-ff`.
The merge commit's author, committer and message are fixed and its time is the later parent's committer time, so the same two commits give the same merge commit.
The log prints `MERGED {"head", "merge_with", "commit", "tree"}`, and then, with or without a merge, `TESTED {"commit", "tree", "parents"}`: the tree every step tests.

Every step prints `RUN <name>: <command>` and `EXIT <name>: <code>`, and writes its output to `logs/<name>.log`.
The last line of the command's output is `RESULT <json>`: the kind, the exit, the tested commit, the failure if any, and the check's verdicts.
Scratch goes to `/work/tmp` (checkouts of other commits under `/work/tmp/checkouts/`), `/work/cache`, and for `browser` `$RUNNER_TEMP/pg`.

The origin URL goes only to git's transport: `set_origin` in `lib/job.py` writes it into a remote's configuration outside any step, so no `RUN` line or `results.json` command holds it, and every step's output, each failure message, and `launch.sh`'s tools fetch name the repository alone (`owner/repo`), with each spelling git writes of the URL (with or without its scheme, user, password, `.git` and closing slash) replaced.
`origin-smoke.py` checks this with a URL on 127.0.0.1 port 9, where nothing listens, so no outside service is contacted. It also runs `jobs.main` through an unexpected script exception and a collection exception that each holds the origin: the failure and collection fields and the full traceback must name `owner/repo` alone; a raw traceback is the failing control.

### web

Each step must exit 0; the first that does not ends the run.

1. `install-head`, `contracts`: `bun install --frozen-lockfile`; `bun run build:contracts` in `packages/dispatch`.
2. `lint`, `harness-metadata` (`e2e/__tests__/zero-wait-probes.test.ts` and `row-map.test.ts`), `typecheck`. Before typecheck, copy the tools' `container-boundaries.e2e.ts` and `editor-sample.e2e.ts` into the checkout, so Dispatch's normal project build checks the added browser rows with their referenced programs.
3. `helper-<file>`: `bun run test:web` on every `textarea-list-*.test.ts` under `web/src/features/conversation/` that the checkout holds, and on `list-item-writers.test.ts`, one file a step.
4. `agent-view-<file>`: the same on the five agent-view files.
5. `merged-composer-<stem>`: the same on the three composer files `conversation/MentionComposer.test.tsx`, `issue-page/IssueComposer.test.tsx` and `issue-page/threads/MessageBox.test.tsx`, one file a step.
6. `rows-driver-tests`: `scripts/e2e/lib/dispatch-browser-rows-job.test.ts` and `start-settings.test.ts`.
7. `web-build`: Dispatch's web build of the tested tree.
8. `proof-typecheck`, `proof-<file>`, `proof-copies`: the Proof editor's typecheck, its eight test files `task-enter`, `list-tab`, `list-tab-exit`, `empty-list-paragraph`, `hard-break-before-html`, `typing-over-task-words`, `span-escape` and `textarea-block-reading`, one file a step, and `check:copies`. Named files use the package's `--timeout 47000 --preload @legion/test-fixtures/row-deadline`, not Bun's five-second default.
9. `writer-rows`, `fixture-check`: pmdoc's three named writer tests (`go test -count=1`) and `gen.ts --check`.
10. `checkout-base`, `install-base`, `compare-writers`: a checkout of `--base`, its install, and `gen/compare-writers.ts --base <base checkout> --head /work/src`.

### browser

#### Shards

`--shard i/n` runs shard i of n of the browser rows, each shard in a Job of its own; `1/1`, the default, runs every row in one Job, as before shards.
Every row of `browser-groups.json`, `browser-probe-groups.json` and `browser-controls.json` has one position in one list, those three files in that order and each file in its own order: the order `1/1` runs them in, from position 0.
Shard i takes the rows at positions i−1, i−1+n, i−1+2n and so on, with one exception: each row of a same-runner group goes to the shard of the group's first row in that list (`shard` in `browser.py`).
The one same-runner group, `key-response-timing` (`SAME_RUNNER` in `browser.py`, by row label), holds the tested client's `outline-key-response-observation`, `outline-key-response-40-enter`, `outline-key-response-40-tab`, `alternating-key-response-enter`, `alternating-key-response-tab`, `quoted-key-response` and its four paragraph rows `paragraph-key-response-<20000|32000>-<plain|marks>`, `main`'s client's `main-outline-key-response-40-enter`, `main-outline-key-response-40-tab`, `main-alternating-key-response-enter`, `main-alternating-key-response-tab` and `main-paragraph-key-response-<20000|32000>-<plain|marks>`, the old clients' `observe-outline-key-response-85c61a7c`, `observe-outline-key-response-e8f39140` and `observe-alternating-key-response-3b38c073`, and the slow-key client's `control-slow-key-outline-40-enter` and `control-slow-key-outline-40-tab`.
Each head reading at 40 and on a paragraph is judged against `main`'s reading of the same Job (step 7), and the old clients' readings are read beside them, all measured on one machine, so these twenty-three rows run in one Job under every n.
Each head timing row and its `main` row are next to each other in `browser-probe-groups.json`, so they run back to back: head, main, head, main.
The run stops before `install-head` when the group names a label that no manifest holds, so a renamed row cannot leave the group unseen.
The rows are dealt round-robin, not cut into contiguous slices, because the rows of `browser-groups.json` and `browser-probe-groups.json` come first in the list and hold most of the frozen titles: round-robin spreads them over every shard, where slices would leave them all to the first shard.
The cost is that most shards build most of the control clients.

A shard builds only the control clients that its own rows run against (step 2), `main`'s client where one of its rows runs against `dist-main`, and always the tested tree's client and the server.
Before `install-head`, after the checkout and any merge, it prints `BROWSER_SHARD {"shard": "i/n", "manifest_rows": <rows of the three manifests>, "labels": [...]}`, with the label of each row it selected in run order, and keeps that record as `shard` in `results.json`.
A shard's verdict, its `BROWSER_RESULT`, `RESULT` and exit, covers its own rows alone.
The browser check passes when, for one n, each of the n shards `1/n` to `n/n` exits 0, all at the same `--head`, `--tools` and `--merge-with` (so their `TESTED` commit and tree are the same), and the union of their `BROWSER_SHARD` labels is every row of the three manifests at that tools commit, each once.
[Commands](#commands) gives the launches and a check of this rule.
Choose n so that one shard's run takes less than half of `--deadline`, so that the runner's retry of a lost pod still fits.

#### Steps

Steps 1 to 4 end the run at the first failure; steps 5 and 6 run every row of the shard; step 7 judges the key-response readings once the rows have run.

1. `install-head`, `contracts`.
2. Of twenty control clients, each that a row of the shard runs against, each `bun run build:web` with helper changes that are restored afterward, the build moved to `web/dist-<name>`:
   - `nopaste`: without the two lines `"insertFromPaste",` and `"insertFromPasteAsQuotation",`;
   - `nodrop`: without the line that keeps a drop's data (`dropping = { data, value: field.value }`);
   - `blank`: replaced by `textarea-list-tab.ts` of `50d32843f4c13983c0836f815f4b9cf5de7b706f`;
   - `r14`: replaced by `textarea-list-tab.ts` of `16fbb6d4e759aac7ab7208ad640914d0c5a5217a`.
   - `marker-padding`: all non-test `textarea-list-*.ts` helper modules from `634779c1727272e71e6ad8b5a02d2ace7c88df21`, before marker-line tab expansion.
   - `new-item-marker`: all non-test `textarea-list-*.ts` helper modules from `aa58e87cdbede464772719b1f6bdccf4abcc6dda`, before single-space new markers and outer-quote padding normalization.
   - `reader-boundaries`: all non-test `textarea-list-*.ts` helper modules from `6d686219bead33453530945ed76be5d76e3c0cca`, before the split-column, inline-code boundary and empty-quote tab fixes.
   - `kept-task-state`: all non-test `textarea-list-*.ts` helper modules from `2aa6ba1b1fde735f976fa5e33136a8a43d04e726`, which writes a plain empty item where the editor holds an unchecked task above the kept box.
   - `pre-v90`: all non-test `textarea-list-*.ts` helper modules from `18d74b3b32fbbb185761de95f6cf22b45928caa1`, before the newline key refused where typed words would change a later block.
   - `v87-rule`: all non-test `textarea-list-*.ts` helper modules from `163b964a324cea0e8d973e6c631b14ab6877e8ea` (branch `legion/LINUX-2760.v87-control`), the head with spec v87's rule, under which typed words join no paragraph.
   - `pre-indented-code`: all non-test `textarea-list-*.ts` helper modules from `8c7ffe1002e448c3f0050447a8c52f8da7c16fad`, without the newline key's empty-item read-back after indented code.
   - `pre-same-line-quote`: all non-test `textarea-list-*.ts` helper modules from `807dc7b5de8a8a2c993a08cbf612975b9200be82`, before the same-line quote kept its preceding block.
   - `pre-reader-operation`: all non-test `textarea-list-*.ts` helper modules from `85c61a7c9833495eb41e67d04e479c1321df1c30`, before the newline key read the whole candidate for an empty marker after a definition and kept the space after each quote.
   - `pre-raw-baseline`: all non-test `textarea-list-*.ts` helper modules from `e8f39140b364326075a801a3c4406358cf9fbea8`, whose newline check compares the raw reader's depth with the box reader's depth under a chain-held item.
   - `pre-chain-lift`: all non-test `textarea-list-*.ts` helper modules from `3b38c0733bad81450ac7569ea781d99db5e4c17a`, whose newline key refuses the empty chain-held ancestor, which the key now splits as intent table v44's O3 says.
   - `pre-intent-contract`: all non-test `textarea-list-*.ts` helper modules from `f3a772b6c0cd2e134b48e6dfd58373627e10c05b`, whose split, lift and later-paragraph paths fail the intent rows.
   - `overbroad-indented-code`: all non-test `textarea-list-*.ts` helper modules from `807dc7b5de8a8a2c993a08cbf612975b9200be82`, with its indented-code read-back replaced by a refusal of every emptied first marker after parser-identified indented code, so Dispatch's reading is never asked.
   - `prior-absorption`: the checkout's current helper modules, with only the validated prior-absorption acceptance of the newline key's reader check disabled.
   - `slow-key`: the checkout's current helper modules, with 250 ms of busy work, a loop until `performance.now()` has moved 250 ms, at the start of `textareaListKey` and of `textareaListNewline` in `textarea-list-keys.ts`: each `export function <name>(` becomes an exported `<name>` that spins and then calls the original, renamed `<name>AfterSpin`.
   - `no-link-preview`: the checkout's own client, with the document editor given no link-preview drawer (its `drawLinkPreview: gitHubSnippetPreviews,` line in `web/src/features/doc/editor.ts` taken out), so a GitHub line link alone in its paragraph draws no snippet.

   Full-helper controls enumerate the helper filenames at their pinned commit, remove current-only modules for the build, and restore both original bytes and original absence afterward, including when staging or building fails.
   Historical-only modules do not remain in the current client, and a missing historical dependency never falls back to a current implementation.
   Each replacement passage must occur exactly once in its selected source: the pinned newline module for `overbroad-indented-code`, the current reader check (`textarea-list-newline-reader-check.ts`) for `prior-absorption`, and each of the two declarations in the current `textarea-list-keys.ts` for `slow-key`.
   Each historical control commit is fetched by its SHA (`fetch-control-<name>`).
   Then `helper-restored` (`git diff --exit-code` of every helper module).
   Where a row of the shard runs against `dist-main`, `main`'s whole client: `checkout-main`, a checkout of `--base` (`JOB_BASE`, the tip of `main` the run merges with) under `/work/tmp/checkouts/main`, `install-main`, `contracts-main` and `web-build-main`, its whole web build moved to `web/dist-main` of the checkout under test, not a helper swap; the run prints `MAIN_CLIENT {"commit", "dist"}` and keeps it as `main_client` in `results.json`.
   Then `web-build` and `harness-server` (the dispatch-e2e server).
3. `initdb`, `pg-start`: a PostgreSQL of the run's own at `127.0.0.1:5433`, its data and socket under `$RUNNER_TEMP/pg`, with `pg_textsearch` preloaded, from `/usr/lib/postgresql/18/bin`.
4. The files of `browser-probes/` copied into `packages/dispatch/e2e/` (the run stops where one would replace a file of the checkout): `tester-r17-probe.e2e.ts`, last round's probes; `tester-kept-task-red.e2e.ts`, the tester's five kept-task cases, as they were written; `marker-padding.e2e.ts`, which drives Enter and Tab on marker lines whose padding or block indent holds tabs; `new-item-marker.e2e.ts`, which checks later blocks after padded markers and outer-quote padding; and `container-boundaries.e2e.ts`, which checks nested markers, literal quote tabs, Enter before a tab-padded empty sublist, and plain moves without added blank lines. Its Tab rows move an empty item before a fence, a quote, indented code, a heading, HTML, a table, a thematic break or a list from 2. Its Shift+Tab rows cover the five lift shapes and preserve tab bytes on nonempty adopted lines whose columns do not change, with and without an outer quote. Empty moved marker lines instead get one space, with empty nested descendants included; an unmoved tab ending at the content column keeps its bytes and its child when words follow. The HTML rows check the block's exact value and item owner after typing at a marker moved by Tab or Shift+Tab. The newline rows check outside-block refusals at the end of words and at a line end inside a continued paragraph, and their inside-block and no-later-block move controls.
   A line whose column, marker and words do not change keeps its bytes, even when an empty sibling enters a different item; the nested-adopted row checks this without converting its tabs.
   The five `newline preserves a chain-held raw sublist: H-chain-*` rows drive the comment textarea with the exact end, numbered-end, quoted-end, blank-separated-end and start inputs.
   Each checks the actual text, focus, collapsed selection, the raw GFM sublist held by Bravo and one native Undo restoring the original text.
   The start case requires a blank line before the new empty marker; Alpha already reads as a heading before the key, so the rows assert Bravo's sublist rather than the absence of headings throughout the text.
   The eight `newline splits a chain-held empty ancestor before its descendants: H-lift-*` rows cover Enter at the marker and end of the empty ancestor line, with bullet, numbered, quoted and internally blank-separated descendants: a new empty item goes right before the ancestor, which keeps them.
   Each asserts the initial input and offset, observes the real keydown's `isTrusted`, and immediately reads the actual text, both selection ends and focus after Enter.
   The raw GFM item tree must contain Alpha and the lifted empty item at depth 1, Bravo under the empty item at depth 2 and Charlie under Bravo at depth 3.
   Real keyboard typing of `Zed` at the returned caret must give exactly the v40 `typedItems` reading: Alpha and Zed at depth 1, Bravo at depth 2 and Charlie at depth 3, with the same parent links.
   Native Undo removes the typed characters and then restores the complete pre-Enter text in one further step.
   The blank variant keeps the blank line inside Bravo; no blank is added between the lifted item and Bravo.
   The tested client must pass all thirteen H rows, including the five existing descendant moves.
   The fourteen `newline keeps a new item in its raw context: N1-*` and `N2-*` rows drive v43's exact N1 and N2 inputs and offsets, and the three `newline separates a new chain item with a blank line: N-chain-num-*` rows drive v43's N-chain rows.
   Each asserts the initial input, offset and focus, observes the real keydown's `isTrusted`, and immediately reads the actual text, both selection ends and focus after Enter.
   Dispatch's raw reading of the result must give the row's items, each as its first paragraph's words with their soft line breaks and its depth, the projection with which `zz-compare/preflight.ts` checks `typedItems`.
   Its headings must be the input's, so `B` of `N2-para-sublist` stays a paragraph.
   At the seven end rows, real keyboard typing of `Zed` at the returned caret must give exactly v43's `typedItems`; native Undo removes each typed character and then restores the input in one further step.
   At the seven start rows the caret stays before the later item's words, and one native Undo restores the input.
   Where the new marker is held by an empty chain item that Dispatch's reader would read as words, the blank line goes before that chain item's line: in `N2-num-start`, `N2-star-start`, `N2-plus-start`, `N2-star-chain-dash` and the N-chain rows, the reader then reads the chain item, the new empty item under it and the later item beside the new one, as the box does.
   The N-chain rows require `- a` / blank / `  1.<TAB>` / `     - ` / `     - kid` and caret 26 before `kid`; v43 gives them no `typedItems`, since words typed at that caret join `kid`.
   Home and ArrowLeft then take the caret to the end of the new empty item's line, where typed `Zed` must read as an item beside `kid` under the chain item `1.`, before the same Undo steps.
   The tested client must pass all seventeen of these rows.
   Six outline key-response rows cover Enter and Tab at 20, 40 and 80 topics: the two 40-topic titles say `within 200 ms`, and the four 20/80-topic titles say `observation`.
   Each warms both keys on two-topic inputs, then presses its key ten times, each time on a fresh outline of `- Topic i` / `  - ` pairs, followed by `- Last a <fresh UUID>` for Enter or `- Last b <fresh UUID>` for Tab.
   The 40-topic input has exactly 81 lines.
   Two more rows, `outline key response on alternating chains within 200 ms: 40 copies, Enter` and `…, Tab`, time the alternating outline the same ten times: `- a`, then 40 copies of the lines `  - - ` and `  b`, then `- Last a <fresh UUID>` for Enter or `- Last b <fresh UUID>` for Tab, 82 lines.
   They warm both keys on two-copy inputs ending in `- Last warm` and `- Last warm2`.
   On either outline, Enter at the end must add `\n- `; Tab must indent only the final `- Last b` line by two spaces.
   Both must keep focus, put both selection ends at the new end and permit one native Undo to restore the original text.
   Four rows time `main`'s client on the same inputs, with the same warm-up and ten presses: `outline key response on main's client: 40 topics, Enter` and `…, Tab`, and `outline key response on alternating chains on main's client: 40 copies, Enter` and `…, Tab`.
   There Enter is the browser's own newline, which must add `\n`, and Tab is `main`'s own list Tab (`textareaListKey` of its `textarea-list-tab.ts`), which must indent the final line by two spaces; the caret, focus and Undo checks are the same.
   A window-capture listener starts the page's `performance.now()` clock on that trusted keydown, before React handles it; the key's effect ends the measure: the textarea's `input`, where the client takes the key as an edit, or its `focusout`, where Tab leaves the box, whichever comes first, then one animation-frame reading of the actual text, selection and focus.
   The reading records which of the two ended it (`effect`), and each row asserts the path its client takes: `input` for both keys on both clients, so a client whose Tab left the box fails the row with `focusout` in its record.
   The `OUTLINE_KEY_TIMING` JSON record of each press holds `workload` (`topic`, `alternating`, `quoted - -` or `quoted 1. 1.`), `count` (its topics or copies), `lines` (the measured input's actual line count, which each row requires to be 41, 81 or 161 topic lines, 82 alternating lines, or 3K+2 quoted lines), `key`, `effect`, the keydown, effect and frame times (`startedAt`, `effectAt`, `finishedAt`), elapsed milliseconds and the actual field state.
   After its ten presses each row prints one `OUTLINE_KEY_P90` record with `workload`, `count`, `key`, all ten `times` and `ninth`, the ninth-fastest of the ten: their 90th percentile, the statistic for the answer to a press.
   Each press asserts the measured state and native Undo; only the tested client's two 40-topic rows, its two alternating rows and its four paragraph rows (below) require `ninth` at most 200 ms, and step 7 judges those eight readings against `main`'s.
   The 20/80-topic readings and `main`'s readings are reporting evidence, not extra latency limits.
   Sixteen `outline key response on quoted chains, observation: <inner>, <K> copies, <key>` rows time ten presses each of `- a`, then K copies of `  - - ` (trailing space kept), `    > <inner>` and `  b`, then `- Last <fresh UUID>`, with `<inner>` `- -` or `1. 1.`, K 3, 6, 12 and 24, and Enter and Tab.
   They use the same exact post-key text, caret, focus and trusted-event checks, then require one native Undo to restore the original text and keep focus.
   They set no latency limit.
   Four rows, `paragraph key response within 200 ms: <characters> characters, plain split` and `…, split inside marks` at 20000 and 32000 characters (32,000 is the box's limit, `DISPATCH_EVENT_BODY_MAX`), time Enter ten times on one paragraph item of exactly that many characters, each time a fresh text: a plain split, `- <fresh UUID> words words … x y`, and a split inside marks, `- *a _b *c _d <fresh UUID> words … x y_ c* b_ a* [r][1]` / blank / `[1]: /u`, with the caret right after `x`.
   They warm Enter once on the same shape at 400 characters. The text and caret Enter must leave are the checkout's own newline edit (`listNewlineEdit`, which the spec imports) applied to the text, so the rows time the key whatever it writes, with the same trusted-event, focus and Undo checks.
   Four `paragraph key response on main's client: <characters> characters, <shape>` rows press the same texts on `main`'s client, whose Enter is the browser's own newline at the caret.
   Their `OUTLINE_KEY_TIMING` and `OUTLINE_KEY_P90` records name `workload` `paragraph` or `marked paragraph`, with the characters as `count`; a press's record holds the text's length (`actualLength`) instead of the text.
   Five rows, `nest key response within its reads plus 2 s: <shape>, deepest nest in 32,000 characters` for `starUnder`, `strongUnder`, `sameStarGlued`, `sameStrongGlued` and `drop`, time Enter at the caret inside nested marks at the deepest nest of the shape whose text fits 32,000 characters, which the spec computes from the shape's builder: after one warm Enter on the same shape at depth 8, three presses, on the shape's text with its letters moved one, two and three places on in the alphabet, are held to the checkout's `listNewlineEdit` result with the same trusted-event, focus and Undo checks.
   The slowest of the three must take at most `OWN_WORK_MS` (2,000 ms) plus `READS_PER_PRESS` (3, the whole-text GFM reads the checkout's read-count rows hold for these shapes) times `readMs`, the median time the checkout's reader (`micromarkBlocks`) takes to read each of the three texts once in the test's own process, after one untimed read of the same shape.
   Each such row adds twice that bound per press to its `test.slow()` budget, since the test works out each press's edit before pressing it.
   Their `OUTLINE_KEY_TIMING` records name `workload` `nest <shape>`, with the depth as `count`, and add `readMs` and `readsPerPress`; they print no `OUTLINE_KEY_P90` record, and step 7 does not read them.
   Timing includes neither seeding nor Playwright transport, and the rows add no sleep or timing-unit test. Each timing row takes Playwright's `test.slow()`, three times the 60 s budget, since ten presses of an old client's slowest key take about 30 s.
   The browser Job runs each row alone with one worker and no retries. The web tests assert the current reader's deterministic count bound; no old-client count control runs in this Job, and old-client timing rows are observations.
   `editor-sample.e2e.ts` checks the comparison's headless editor against the real one, on the cases of `zz-compare/browser-sample.json` (`zz-compare/README.md`, "The browser sample"), which every row reads from the tools checkout through `DISPATCH_EDITOR_SAMPLE`.
   Each case is a test of its own, titled `headless editor sample <part>/4: <case id> [<classes>]`: it creates a spec of the case's text (its placeholder seed where the headless editor had one, whose placeholders it then empties in one transaction Undo does not take back), opens it, and waits until the real editor's document holds the headless document's nodes and text before the key. The sample holds only cases whose seed the server takes as a new spec; its `skipped` names the texts left out for the server's refusal.
   It puts the editor's selection at the headless run's positions, as a `TextSelection` through the page's editor handle (`window.__dispatchEditorHandles`), asserts that selection and the focus, presses the case's key (Enter, Tab or Shift+Tab), waits for the stored text to change where the real document changed and then to stay the same for 750 ms, and asserts that the Markdown the server stores (`GET /api/v1/artifacts/{id}/text`) equals the headless Go rendering.
   Each test attaches the case, the headless readings, the real editor's `getMarkdown()` before and after the key and the stored Markdown before and after it.
   `PROBES` also names the sample's sha256 as `browser-sample.json`.
5. Rows that must pass: the 32 groups of `browser-groups.json` and the 31 of `browser-probe-groups.json`, each against the tested tree's client but the eight `main-*` rows, which name `dist-main`: `kept-task-cases` (`e2e/tester-kept-task-red.e2e.ts`), `marker-padding-cases` (`e2e/marker-padding.e2e.ts`), `new-item-marker-cases` (`e2e/new-item-marker.e2e.ts`), `container-boundary-cases` (`e2e/container-boundaries.e2e.ts`, excluding the timing titles), `outline-key-response-observation` (that spec's four 20/80-topic observation titles), `outline-key-response-40-enter`, `main-outline-key-response-40-enter`, `outline-key-response-40-tab`, `main-outline-key-response-40-tab`, `alternating-key-response-enter`, `main-alternating-key-response-enter`, `alternating-key-response-tab` and `main-alternating-key-response-tab` (one timing title each, in that order), `quoted-key-response` (its sixteen quoted-chain observation titles), `paragraph-key-response-<characters>-<split>` and `main-paragraph-key-response-<characters>-<split>` for 20000 and 32000 characters and `plain` and `marks` (one timing title each, head then main), `nest-key-response-<shape>` for the five nest shapes (one timing title each) and `editor-sample-1` to `editor-sample-4` (`e2e/editor-sample.e2e.ts`, each the sample's titles of its part, which `zz-compare/browser-sample.ts` writes into the manifest).
   The `link-preview-keys` group holds the three tests of `e2e/list-keys-link-preview.e2e.ts`: Tab, Shift+Tab and Enter at a list item whose words are only a GitHub line link, with its snippet drawn between the item's paragraph and its sublist.
   The `r16-*` groups hold every test of the application's spec files they name, each test in one group: a file's tests in file order, split into four consecutive groups (`r16-ta-*`, `r16-tc-*`, `r16-doc-*`, `r16-rich-*`) or held in one (`r16-tm-1`, `r16-tt-1`, `r16-tx-1`, `r16-help`).
   In `new-item-marker-cases`, the eight padded bullet/numbered indented-code rows require the original value, focus and caret: a word at the proposed empty marker would change the code's reading under R7.
   The other 43 rows retain their move, block and native-undo assertions.
6. The control rows of `browser-controls.json`, each against its control client (`DISPATCH_E2E_SERVER_WEB_DIST`): `expect` 0 must pass and 1 must fail. The marker-padding client must still continue a bullet list (`grid: comment: newline key by keydown`, which reads the text, caret and focus after the key and no Undo: that client's Undo leaves a selection where the tested client's leaves a caret) but must fail the Enter-code, Tab-code and Enter-quote block-preservation assertions. The new-item-marker client must keep task-item code but must fail the rows the file names for it, among them bullet-item code, numbered-item fences, outer-quote padding, Tab at a tab-padded nested marker, Tab over a lazy literal quote tab, Enter before a tab-padded empty sublist, Tab moving an empty item before its first fence or quote without adding a blank (`control-container-boundary-fence-blank`, `control-container-boundary-quote-blank`), each of Shift+Tab's five lift shapes (`control-lift-*`), which the old helper fails by adding one, both typed-HTML empty-marker rows, the empty-quote tab row, which it fails by keeping the tab, and Shift+Tab on the inner item of an indented line of two markers, which it fails by adding a blank line before the emptied outer item.
   It must also fail the newline key after a task whose box a tab follows (`control-new-task-space`), which it fails by copying the tab into the new empty task, and the newline key at the end of `- a` before a blank line and `  ===` (`control-new-item-marker-typed-heading`), which it fails by moving, so that typed words would make a heading.
   All eight padded-code refusals have individual controls against the pinned new-item-marker client, which must fail each by moving.
   The reader-boundaries client must fail the split-owner (`P-code`) and inline-code (`I-code-blank`) rows, which the tested client's container-boundary group must pass. It already writes an empty quote line's tab as spaces, as spec v86 asks, so it is no control for that row.
   It must also fail Shift+Tab over a quote whose tab a boundary cuts before HTML, where it leaves the text unchanged, and pass Tab over a whole quote tab before HTML, which it already writes as the quote's space.
   The kept-task-state client must fail both task probes on their task-state assertions. The ten-flow probe compares the real editor document through its existing test handle, including item order, list kind, task state, every paragraph and every list or quote block. Unmapped blocks, inline atoms or marks fail rather than disappearing. The textarea recognizes only the literal empty-task spellings `[ ]` and `[x]`; uppercase, escaped, marked or code-only boxes bypass that mapping, and ordinary GFM tasks retain their checked state.
   The pre-v90 client must fail the three refusal rows `B-blank-split-code`, `E-end-code-moves` and `P-lift-para` (`control-pre-v90-*`), which it fails by moving, and Enter at the start of task words (`control-pre-v90-task-start`), which it fails by copying the tab into the new empty task.
   The v87-rule client must fail `X-para-control` (`control-v87-rule-para`), which it fails by refusing the move whose later paragraph becomes the new item's first.
   The pre-indented-code client must fail `K-code-bullet` by splitting where the empty marker reads as a word; the overbroad-indented-code client must fail `E-code-after-list` by refusing where the empty item reads as an ordered item.
   The pre-same-line-quote client, the application head right before the same-line quote fix, must fail `Q-code-same-line`, where the quote opens on the same line as the marker after indented code, and `P-para-quote`, where the split needs the existing blank-line rule after a paragraph.
   The tested client's earlier-line code and paragraph controls must still move.
   The pre-reader-operation client must fail each of the ten `D-def-*` and `Q-nospace-*` rows (`control-reader-operation-*`), where it leaves an empty item that reads as words or outside its quote; the tested client must pass them and keep the exact `D-def-blank` and `Q-space-start` moves.
   The pre-raw-baseline client must fail each of those five `H-chain-*` rows on an assertion (`control-raw-baseline-h-chain-*`), not on an error or timeout.
   The no-link-preview client must fail the Tab test of `e2e/list-keys-link-preview.e2e.ts` (`control-no-link-preview`) at its assertion that the preview is drawn.
   Their entries select each exact title with an end-anchored grep and use `dist-pre-raw-baseline`.
   The separate `pre-chain-lift` client must fail each of the eight `H-lift-*` rows on an assertion (`control-chain-lift-h-lift-*`), not on an error or timeout.
   Each entry selects one exact title with an end-anchored grep and uses `dist-pre-chain-lift`; the immediate actual-text assertion rejects its unchanged value.
   The five existing E8 controls remain bound to `dist-pre-raw-baseline`, independently of these eight controls.
   The same `pre-chain-lift` client must fail each of the fourteen N1/N2 rows and the three N-chain rows on an assertion (`control-chain-lift-n1-*`, `control-chain-lift-n2-*` and `control-chain-lift-n-chain-num-*`), not on an error or timeout.
   Each entry selects one exact title with an end-anchored grep and uses `dist-pre-chain-lift`, the client already built for the H-lift controls.
   That client leaves the ordinary N1 rows unchanged but edits the two two-marker N1 rows to the wrong text; it writes the N2 and N-chain rows' new marker with no blank line before it. Each immediate actual-text assertion rejects the corresponding wrong result.
   The two `observe-outline-key-response-*` rows select only the six `outline key response baseline observation: <topics> topics, <key>` titles, with `expect` 0 and all six titles frozen.
   Each row gets a fresh page and the same two-key warm-up, ten presses on fresh inputs, page-clock measurement, value/caret/focus/Undo assertions and `OUTLINE_KEY_P90` record as its current-client counterpart, but no latency limit.
   `observe-outline-key-response-85c61a7c` uses `dist-pre-reader-operation` (`85c61a7c9833495eb41e67d04e479c1321df1c30`); `observe-outline-key-response-e8f39140` uses `dist-pre-raw-baseline` (`e8f39140b364326075a801a3c4406358cf9fbea8`).
   `observe-alternating-key-response-3b38c073` selects only the two `outline key response on alternating chains, baseline observation: 40 copies, <key>` titles with `dist-pre-chain-lift` (`3b38c0733bad81450ac7569ea781d99db5e4c17a`), `expect` 0 and both titles frozen: the alternating rows' warm-up, fresh input, measurement and assertions, but no latency limit.
   The shard that holds the same-runner group `key-response-timing` therefore records, in one Job on one runner, the six topic readings of each of those two old clients, the two alternating readings of `3b38c073`, the tested client's six topic, two alternating and four paragraph readings, `main`'s four readings at 40 and four paragraph readings, and the slow-key client's two topic readings at 40, with a latency limit only on the tested client's readings at 40 and on paragraphs and on the slow-key client's readings.
   Row labels and client bindings identify each log's head; no environment flag can disable the tested client's 200 ms assertions.
   `control-slow-key-outline-40-enter` and `control-slow-key-outline-40-tab` run the tested client's `outline key response within 200 ms: 40 topics, <key>` rows against `dist-slow-key`, with `expect` 1: each must fail on its 200 ms assertion, and step 7 must give its reading the verdict `fail`, not `void` or `pass`, against `main`'s unchanged client.
   `control-editor-sample-planted-word` runs the sample's one planted case against the tested client (`dist`), with `expect` 1: a changed case of an unchanged seed whose expected Markdown has its first `Alpha` replaced by `Planted`, so the stored Markdown must fail its last assertion.
   The 27 `control-intent-*` rows use `dist-pre-intent-contract` and each select one exact title with an end-anchored grep.
   Each must fail on an assertion, not a timeout or setup error.
   The corresponding positive rows compare exact text and caret, focus, trusted keys, nested raw block ownership and values, typed `Zed`, and native Undo.
   Two further boundary rows keep quoted and nested-item paragraphs separate from the outer item's split.
   Four adjacent-list rows cover both bullet directions and three- and four-marker prefixes, keeping the existing lists separate, their later bytes unchanged and the returned caret before the split words.
   Three absorbed-child rows split at the start of star, numbered and mixed-marker items whose unchanged descendant lines were already part of Dispatch's paragraph or setext heading; they keep that exact reading and descendant bytes, type at the returned caret and restore the original selection with native Undo.
   `newline preserves a completed hard-break run: O2-hard-break-carrier` drives the reported full input at caret 23 and requires the ordinary `[]()` carrier, with caret 36 before More.
   Its exact nested blocks keep Alpha as ancestor, both breaks in Zed's old paragraph, Bravo and Para in More's new item, and Charlie at the root.
   The paragraph-inline comparison keeps every raw inline property except source positions: both parsed `break` nodes and the exact zero-child empty link remain visible, and no HTML, image, mark or nonempty wrapper is ignored.
   Typing `Zed` changes only More's paragraph to ZedMore; both breaks, the carrier and all later blocks remain.
   `newline closes a prior fence without dropping separators: O7-closing-fence` presses Enter at 55 on the bare root marker and requires its replacement by `  ```\n\n\n`, keeping the original newline too, with caret 62.
   Its preceding code stays empty in the Zero item, the later checked ZedBravo item stays at the root, and typing `Zed` creates a root paragraph between the lists without changing their content.
   Both rows use the existing trusted-key, exact-text, focus, collapsed-selection, typed-ownership and native-Undo checks; the browser Job must observe their outcomes.
   Two `control-intent-o2-hard-break-carrier` and `control-intent-o7-closing-fence` rows select those exact titles against the already-built `dist-pre-intent-contract`, with expected assertion failures rather than setup errors.
   The historical split has no empty-link carrier, and its empty-root-item removal adds no closing fence; these source differences motivate the controls, not a claim that their browser failures have been observed.
   The container group freezes 197 non-timing titles; its six topic timings, two alternating timings, sixteen quoted-chain observations, four paragraph timings, five nest timings, eight `main` timings and eight old-client observations keep their own identities and thresholds.
7. The key-response verdict, once the rows have run, in the shard that holds a row on `dist-main` (`key_response` in `browser.py`).
   It reads the `OUTLINE_KEY_P90` records from the Playwright reports of the shard's `key-response-timing` rows, takes the ninth-fastest of each record's ten times, and prints, per workload, count and key judged (topic and alternating at 40, Enter and Tab; paragraph and marked paragraph at 20000 and 32000 characters, Enter), one line: `KEY_RESPONSE <workload> <count> <key>: head <ms>, main <ms>, ratio <head/main>, reference: <ms or none>, verdict: <verdict>`, and one more for each slow-key reading (topic, Enter and Tab), marked `(control, must be fail)`.
   The verdict is `pass` where the head's ninth-fastest is at most 200 ms; otherwise `void` where `main`'s ninth-fastest is more than 1.25 times its reference, a runner too slow to judge the head on, and `fail` where it is not; `missing` where either reading is missing.
   A head reading at most 200 ms passes on a slow runner too.
   The reference of a workload and key is the median of `main`'s ninth-fastest over the runs `key-response-reference.json` names for it, each run as `{"run": <run id>, "ninth": <ms>}`; while it names none, as for the four paragraph readings until their timing runs are named, the line says `reference: none` and the verdict stands on the 200 ms bound alone.
   The run checks that file before `install-head` and stops where it is not one entry per workload and key with such runs.
   A head verdict other than `pass`, or a slow-key verdict other than `fail`, fails the run; each verdict goes to `results.json` as `key_response`.

Each row (`row-<label>`) is one spec file, with the grep after `::` in its entry, run by `bunx playwright test --workers=1 --retries=0 --reporter=line,json` on a database of its own.
`row_verdict` of `scripts/e2e/lib/dispatch-browser-rows-job.py` in the tools checkout checks the exit and line report.
`browser.py` also reads Playwright's JSON report for every row that must pass.
A row that must pass holds on exit 0 when Playwright's JSON report holds exactly the row's `titles`, each once and each passed: no listed title missing or failed, no test skipped, run twice or not listed.
A title in a start line, log, error or source excerpt does not count: its JSON test outcome must be `expected`, its expected status `passed`, and every recorded result `passed`.
Every row that must pass, the control rows with `expect` 0 included, carries its `titles` in its manifest, frozen from the specs' identities; a row without them does not hold, and the verdict never reads the expected titles from the tests that ran, so a deleted or renamed test stays a missing title.
A row that must fail holds on exit 1 with at least one test failed, each failed test's report naming an assertion's error, and no test interrupted or unrun.
The run prints one `ROW <label> exit=… expect=… held=…` line per row of its shard and `BROWSER_RESULT {"failed": [groups], "wrong_controls": [rows], "key_response": [verdicts]}`, and fails when any of the three lists is not empty.
After each row that does not hold, it prints `ROW_ERRORS <label> [...]`: each failed test with each error's spec line and the start of its message, colour codes removed, so that a run cut off by its deadline still keeps the cause of each failure.

### compare

Each step must answer as stated; the first that does not ends the run.

1. `install-head`, `contracts`.
2. `preflight`: `zz-compare/preflight.ts /work/src zz-compare/reviewer-contracts-v45.json` in `packages/proof-editor`, the bounded controls and all 240 reviewer contracts, their actual typed-item readings and independent model/coverage controls; exit 0.
3. `fetch-reader-sequential`, `fetch-reader-current`: exact source bytes at e8f39140 and 3b38c073. `reader-equivalence-control` runs `reader-equivalence.ts --control raw` on two real chain witnesses, the second beside a footnote definition, and must exit 1 with different expected/actual readings for each, not a setup error. `reader-equivalence-line12-control` runs `--control line12`, which reads each text pinned in `zz-compare/reader-equivalence-line12.json` with e8f39140's reader; it must exit 1, every pinned text reading otherwise, and must have read at least one pin.
4. `reader-equivalence`: all 51,864 audit entries, every generated text, eight known counterexamples and 64 supplemental outlines; exit 0. Agreeing pinned readers are both required; explicit editor evidence selects a reader only where the references disagree. Quality-review uses 3b38c073; seed-7 and quoted cascades K1–6 use e8f39140. Unresolved disagreement exits 2. The 30 texts of `zz-compare/reader-equivalence-line12.json`, whose box reading the application's reader changes alter, are compared with those pins instead of the references (plan v241). Whole-text counts cover 32 families at 10/20/40, including rejected prefixes, the quoted lazy tail, and intervening bullet or numbered marker-only lines both directly and through quotes inside dependent chains. Choices, exceptions and growing work are recorded distinctly in `compare/reader-equivalence.json`.
5. `reader-steps`: `zz-compare/reader-steps.ts /work/src /work/out/compare/reader-steps.json`, every generated Enter at its exact offset. It counts the actual form 1–4, named refusal X1–X4 or browser-owned Enter from copied-helper instrumentation, and compares every copied output, text and caret with the real exported key. Any unlisted result, exception, press over a bound (`hangs`), coverage error or shadow mismatch fails; exit 0 requires the full set. `--texts <regexp>` is bounded feedback only and exits 3 on a clean partial run, never full qualification.
   The same census over sets 1 and 2 runs in the census check ([census](#census)), in Jobs of its own that can run at the same time as this one.
6. `fixtures`: `bun $RUNNER_TEMP/tools/zz-compare/fixtures.ts /work/src` in `packages/proof-editor`, the tool's fixtures and classifier controls; exit 0.
7. `fixtures-oracle`: `bun $RUNNER_TEMP/tools/zz-compare/fixtures-oracle.ts /work/src` in `packages/proof-editor`; exit 0. The controls reject held keys when the editor moved without a read-back witness, catch key/helper/listener throws, and require one native command to reproduce each changed key or typing rewrite. Correct held keys, ordinary browser input and one-command edits must still pass.
8. `fixtures-classifier`: `bun $RUNNER_TEMP/tools/zz-compare/fixtures-classifier.ts /work/src` in `packages/proof-editor`; exit 0. Each row keeps a seed's real case of a reading the classifier gained beside a misapplied one that must not take it: a first item or first level the box's reading decides, held whatever the editor does; difference (8)'s blocks held by their place; a task's blanks at the start of its words for the newline key; difference (2) on chains the box alone reads, on later items it sinks, over respelled lifted markers and over an empty item Dispatch read as words under held code; and `interlocked-chains`, with its single-line, non-interlocking and wrong-chain controls.
9. For each negative control below: `checkout-<stem>` (the control commit), `install-<stem>`, `<stem>-expected-failure` (`run-job.sh` on the control's texts with `SHARDS=1`, which must exit 1; its observed exit goes to `compare/<name>/run-job-exit`), and `<stem>-proof` (`lib/compare_proofs.py <name>`, which must find that exit, a failing gate and the failures the control is for).
10. `compare`: `run-job.sh /work/src` with `SHARDS=<shards>`. Over the whole generated set it must exit 0 (`GATE: PASS`). With `--texts`, over those texts alone, it must exit 3 (`GATE: PARTIAL` with no failing case among them).
    A case whose textarea press passed a bound, 2 seconds plus nine reads of its text by the checkout's GFM parser, or the larger of 512 MiB and 1.5 times its press process's peak during one such read, is a failing case of the gate, never a skip (`zz-compare/README.md`, Presses over a bound).
    A key press that makes more than nine whole-text GFM reads fails the gate apart from its unnamed differing count (`too-many-reads`, `zz-compare/README.md`, Whole-text reads).

| Name | Stem | Commit | Texts | The proof requires |
| --- | --- | --- | --- | --- |
| `negative` | `control` | `4dfd60d898e9d5ad1c4037985be1217127579091` | `^(bullet/flat\|bullet/empty-child-middle)$` | an Enter case failing in each of both texts |
| `paths` | `control-paths` | `10a030c2fe2187d7296169074bd14dbc889ad15a` | `^[a-z]+/two-markers(-empty)?$` | `Zed` failing along paste, drop and composition |
| `blank` | `control-blank` | `50d32843f4c13983c0836f815f4b9cf5de7b706f` | `^[a-z]+/two-markers(-empty)?$` | `" Zed"` failing along paste, drop, insert-text and composition |
| `r14` | `control-r14` | `16fbb6d4e759aac7ab7208ad640914d0c5a5217a` | `^[a-z]+/(two-markers-child\|tester-two-markers-nested\|blank-empty-child)$` | a failing case in each of the three bullet texts |
| `marker-padding` | `control-marker-padding` | `634779c1727272e71e6ad8b5a02d2ace7c88df21` | the two Verification v37 tab-after-marker texts | a failing gate, and a failing key-stage comparison for Enter at `1:line-end` and Tab at `2:words-start` |
| `kept-task` | `control-kept-task` | `d464bd5699b536581dc8c89cd71acc308f0cc784` | `^task/(empty-line-blank-box\|empty-box-no-space(-unchecked\|-nested\|-quoted)?)$` | a failing gate, and in each of the five texts an Enter case whose new item above the kept box fails after typing along all five paths |

A failing case is one whose class is `differs`, `path-differs`, `taken-differs` or `render-error`.
The first four proofs read each case's comparison right after the key and its typed comparisons at the key's caret (`typing.target` `key-caret`).
Every proof first needs one failing gate (`failing_gate`): the observed exit 1 in `run-job-exit`, and as the last gate line of `compare-go/summary.txt` either `GATE: FAIL (N unnamed differing cases…)` or `GATE: PARTIAL (...; N unnamed differing cases among those compared)`, with N greater than zero in both. A run that stopped before its comparison, or a gate that fails on coverage alone with no unnamed differing case, does not count as the control's failure.
It prints one `KEPT_TASK_OFFENDING {"textId", "cases": [{"id", "scope", "failing_paths", "emitted_paths"}]}` line per text, and writes each failing case, as the tool wrote it, to `compare/kept-task/kept-task-offending.jsonl`.

### census

The census of compare's step 5 over two more sets of texts, which the compare check ran as its steps `reader-steps-set1` and `reader-steps-set2` until set 1 alone outlasted that check's deadline.
Each Job runs one shard of one set, `--set k --shard i/n`; the shards of both sets and the compare check can run at the same time.
Each step must answer as stated; the first that does not ends the run.

1. `install-head`, `contracts`.
2. `reader-steps-set<k>`: `zz-compare/reader-steps.ts /work/src /work/out/census/reader-steps-set<k>-<i>-of-<n>.json --set <k> --slice <i>/<n>` in `packages/proof-editor`, the census over slice i of n of set k's texts.
   Set 1 presses Enter at every caret, 0 through the text's length, of the 37,953 texts frozen in `zz-compare/key-census-set1.json.gz` (1,757,052 carets); set 2 presses it at each candidate start of the words, inside them and at their end on every list item line of the 51,864 audit entries, the generated texts and the reviewer's 40,813 probe-data LF texts. Both press each text in its LF form, as a textarea's value holds it, and record each text that held CR; `zz-compare/README.md` defines both.
   A throw from the real key or the copied key is an unlisted result, recorded with its text, caret and error.
   A press over 2 seconds plus nine reads of its text by the checkout's GFM parser, or one during which the census's press process passes the larger of 1024 MiB and 1.5 times its peak during one such read, is a failure of its own, `hangs`, recorded with its text, caret and key; the census goes on with the presses after it, and its verdict is FAIL (`zz-compare/README.md`, Presses over a bound).
   So is a press that makes more than nine whole-text GFM reads (`too-many-reads`, counted cold), a mark the check's pairing arithmetic reads alike where GFM reads it otherwise (`confirm-disagreements`), and an escape batch whose confirm read disagrees (`escape-fallbacks`), each listed with its text, caret and key (`zz-compare/README.md`, Whole-text reads).
   At `1/1` the slice is the whole set, which must exit 0 (`PASS`): no unlisted result, shadow mismatch or coverage gap.
   A slice of n > 1 must exit 3 (`PARTIAL`): no unlisted result, shadow mismatch or coverage gap among its texts, and the rest of the set left out.

#### Slices

`--slice i/n` deals the texts of the set into n slices of about the same cost (`slicePlans` in `reader-steps.ts`).
A text costs its Enter rows times 341 plus its length in UTF-16 units: in the eight set-1 census Jobs at tools `f82f2421`, one Enter took about 4.9 ms plus 14.5 µs per unit of its text, so set 1's few texts of several thousand units outweigh thousands of short ones.
Costliest first, the earlier in the set on a tie, each text goes to the slice whose cost is the lowest so far, the lower slice on a tie; each slice presses its texts in the set's order.
The slices of one n are disjoint and together hold every text of the set once, and the rule reads nothing but the set, so every shard at the same tested tree and tools commit deals the same slices.
Cut by position instead, the slices would spread set 1's long texts unevenly: under the same costs, round-robin slices of set 1 at n = 6 range from 1,617 s to 4,010 s, where the slices dealt by cost take 3,128 s each.

The census's `READER_STEPS` log line holds `set`, `slice` (`{"count", "index"}`), `coverage.all` and `coverage.expected` (the set's and the slice's texts and Enter rows), and `idSums`: `all` and `selected`, the sum modulo 2^256 of the SHA-256 of each text id of the set and of the slice.
The census check of set k passes when, for one n, each of the n shards `1/n` to `n/n` of set k exits 0, all at the same `--head`, `--tools` and `--merge-with` (so their `TESTED` commit and tree are the same), their `READER_STEPS` lines name set k and the same `coverage.all` and `idSums.all`, and their slices' texts, Enter rows and `idSums.selected` add up to the set's.
Counts alone would also add up if one text were left out and another pressed twice; the id sums would then add up too only by a chance of about 2^-256.
[Commands](#commands) gives the launches and a check of this rule.

Choose n so that one shard's run takes less than half of `--deadline`, so that the runner's retry of a lost pod still fits.
By the same costs, set 1 takes about 18,800 s of census in one process and set 2 about 2,900 s; each Job adds about 3 minutes of setup, install, contracts and reading its set, and one f82f2421 Job took 39% longer than its cost.
Six shards of set 1 and two of set 2 take about 3,300 s and 1,650 s each, under 4,600 s even 40% slower, within half of the default 10,800 s deadline.

### old-new

`zz-compare/old-new.ts` over one shard of one set of texts: it calls the textarea's list keys of `--base`, the old commit, and of the tested tree (`--head`, merged with `--merge-with` where that is given), the new one, on the same inputs, and compares every result; `zz-compare/README.md` (Old against new) says which keys, places and sets.
It checks that a change meant to keep the keys' behaviour, such as a split by module, kept it.
Each Job runs one shard of one set, `--set generated|census1|census2 --shard i/n`; the shards of every set can run at the same time.
Each step must answer as stated; the first that does not ends the run.

1. `install-head`: `bun install --frozen-lockfile` at `/work/src`. Nothing the keys load needs Dispatch's built contracts, so no `contracts` step runs.
2. `checkout-base`: `--base`, fetched by its SHA, at `/work/tmp/checkouts/base`.
3. `link-base`, where both commits' `bun.lock` are the same: the old checkout takes the packages installed at `/work/src` without a second install. `node_modules/.bun`, the store, becomes a link to `/work/src`'s, and every other `node_modules` directory of `/work/src` is copied with the links it holds, which are relative, so `@legion/proof-editor`, `@legion/contracts` and every other workspace package resolve to the old checkout's own copy. Where the lockfiles differ, `install-base` installs the old checkout instead.
4. `old-new-<set>`: `zz-compare/old-new.ts /work/tmp/checkouts/base /work/src <set> <i>/<n> /work/out/old-new/<set>-<i>-of-<n>.jsonl` at `/work/src`, which must exit 0: no result differs. Exit 1 fails the run with the count of differences, each a line of that file.

#### Old-new shards

`old-new.ts` deals the units of the set, runs of at most 256 carets of one text with the selections that start in them, into n shards of about the same cost, by the rule `zz-compare/README.md` gives; every shard at one tools commit deals the same units.
Its `OLD_NEW` log line holds `set`, `shard`, the set's `setUnits` and `setCarets`, the shard's `units`, `calls` by key and `differences`, and `idSums`: `all` and `selected`, the sum modulo 2^256 of the SHA-256 of each unit's key, of the set and of the shard.
The old-new check of a set passes when, for one n, each of the n shards `1/n` to `n/n` exits 0, all at the same `--head`, `--base`, `--tools` and `--merge-with`, their `OLD_NEW` lines name the set and the same `setUnits`, `setCarets` and `idSums.all`, and their `units` add up to `setUnits`, their `calls.Enter`, one a caret, to `setCarets`, and their `idSums.selected` to `idSums.all`.
[Commands](#commands) gives the launches and a check of this rule.

Measured in the issue pod at 810b8d60 against a copy of itself, both roots' threads sharing that pod's 2.5 CPUs: a `generated` shard of 1/60 (38 texts, 1,631 carets) took 15 s; a `census1` shard of 1/200 (200 units, 9,775 carets) 64 s; a `census2` shard of 1/400 (105 texts, 4,184 carets) 47 s, about 29 s of which read the set; peak memory 1.3 GiB.
In two Jobs, `generated` shard 60/60 at 810b8d60 against itself (39 units, 1,763 carets) took 10 s of `old-new-generated` and 82 s of command in all, install and checkout included, with 2.6 GiB in its work directories at the end (`/work/src` 2.0 GiB, `/work/tmp` 0.6 GiB); and shard 1/60 of the control below (38 units, 1,631 carets) took 39 s of `old-new-generated`. So a Job ran from 0.7 to 2.6 times the pod's time. The two threads keep two CPUs busy, so the Job asks two and may take three.
In the nineteen Jobs of `b247d270` against `810b8d60`, a shard used 1.97 to 2.13 cores on average, peaked at 0.46 to 0.90 GiB and ended with 2.8 GiB in the work directories the runner measures, and the longest, a `census1` shard, ran 3,743 s; so a Job asks 1792Mi of memory and states 3,800 s. Its work disk stays 6Gi: on a 5Gi work volume every shard was evicted while the old root's copies of the checkout's `node_modules` were written, which the runner's end-of-run figure does not show.
Set 1's twelve texts of over 5,000 units cost far more than the rule says, an Enter taking up to 0.56 s on its text of 5,252 units (8 carets sampled on each of the 40 longest texts): about 10,700 s together, of which the rule counts about 6,000 s.
So at the pod's speed the generated set takes about 700 s, set 1 about 17,500 s and set 2 about 8,000 s.
One shard of `generated`, twelve of `census1` and six of `census2` take about 700 s, 1,460 s and 1,330 s each, plus a few minutes of install and checkout; at 2.6 times that, about 1,800 s, 3,800 s and 3,500 s, under the 10,800 s deadline, the census shards near half of it.

#### The old-new control

The check must see a change where there is one.
`cfc4e15f34ee7acbfa2b4fb9eb0525e4ff083184`, a split of the newline key by module, against its parent `53199de10822e42eec5fe647e84988772fb7292c` makes the newline key throw on a footnote definition inside an item, as at carets 23 to 25 of `set1/930ea149066a5f9385c8` (`- P\n  - [^n]: note\n- Q[^n]\n`, where the parent writes a new item), a shape no generated text holds.
The same commit also changed Tab (`laterParagraph`, `sinkToken`), so Tab, Shift-Tab and selection differences show in every set.
Run the control at the same `--tools` and shard counts as the real run ([Commands](#commands)); every census shard must exit 1, the census shards together must report `Enter` differences, and the generated shard must report none for `Enter`.

## Outputs

- `--out`: the runner's copy of the Job's log, with every line above, ending `LEGION_REMOTE_TEST_EXIT=<code>`.
- The runner stores `/work/out` as the run's `artifacts.tar.gz`; its log names the object and its sha256. It holds:
  - `results.json`: the inputs, the tested commit, tree and parents, each step's name, command, directory, log, exit, expected exit where that is not 0, and seconds, `failure` where the run failed, and the check's own records: `shard` (the `BROWSER_SHARD` record), `rows` (with required, passed, missing and skipped titles for rows that must pass), `entries` (each built client's entry bundle), `probes` (each probe's sha256, and the browser sample's), `main_client` (the `MAIN_CLIENT` record, where the shard built it) and `key_response` (step 7's verdicts, each with its client, workload, count, key, both readings, ratio, reference, verdict and the verdict it must be) for `browser`, `controls` and `comparison` for `compare`, `census` (the set and slice that ran clean) for `census`, and `old_new` (the `OLD_NEW` record) for `old-new`;
  - `logs/<step>.log`, and `logs/postgres.log` for `browser`;
  - `web/contracts-dist/`, `web/web-dist/` for `web`;
  - `browser/test-results/<row>/` for `browser`: Playwright's output, traces of failed tests among it;
  - `browser/reports/<row>.json` for `browser`: Playwright's structured test outcomes, written separately from its line report;
  - `browser/build/` for `browser`, after the server and the tested tree's client are built: `dispatch-e2e`, `web-dist/`, `contracts-dist/` and `tested.json` (the tested commit, tree and parents), so another run can drive that exact build.
  - `compare/<control>/` and `compare/head/` for `compare`: everything `run-job.sh` wrote, `compare-go/results.jsonl` and `summary.txt` among it, and `compare/reader-steps.json`;
  - `census/reader-steps-set<k>-<i>-of-<n>.json` for `census`: the census output of the slice, which `zz-compare/README.md` describes, with `slice` and `idSums` as in [Slices](#slices);
  - `old-new/<set>-<i>-of-<n>.jsonl` for `old-new`: each result that differs, one line each, as `zz-compare/README.md` (Old against new) describes;
  - the runner's own files, such as `usage.tsv`.

## Exit statuses

`launch.sh` exits with the runner's exit, which is the Job command's once the Job ran:

| Exit | Meaning |
| --- | --- |
| 0 | every step answered as stated: each check passed and each control failed where it must |
| 1 | a step failed, a control answered otherwise, or a row did not hold; `results.json`'s `failure` and the `FAILED:` line say which |
| 2 | the kind script refused an input (`JOB_INPUT_REFUSED`); `launch.sh` checks `RUNNER_TEMP` first and exits 90 if it is missing |
| 64 | `launch.sh` or the runner refused its inputs |
| 65 | the runner found no such commit on GitHub |
| 70 | the runner read no exit line: a setup failure, an OOM kill, the deadline or an eviction |
| 90 | `RUNNER_TEMP` is unset or names no directory, or the tools commit could not be fetched or checked out (`JOB_STAGE_FAILED tools-fetch`) |
| 91 | `$RUNNER_TEMP/tools` is not the tools commit (`JOB_STAGE_FAILED tools-commit`) |
| 92 | `/work/src` is not `--head` |
| 93 | the merge of `--merge-with` failed |

## Commands

Push the application commit and the tools commit first: the Job fetches both from GitHub.
`<runner>`, `<namespace>` and `<project>` are the deployment's.

While iterating, compare one small family, here the five kept-task texts, with one collect process:

```sh
bash jobs/launch.sh --kind compare --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <log> \
  --texts '^task/(empty-line-blank-box|empty-box-no-space(-unchecked|-nested|-quoted)?)$' --shards 1
```

The fixtures and the six negative controls run in this run too; only the head comparison is narrowed.

To run only some browser rows, such as a new group and its control, name their labels:

```sh
bash jobs/launch.sh --kind browser --rows '^(link-preview-keys|control-no-link-preview)$' --head <head> --base <base> \
  --merge-with <base> --tools <tools> --runner <runner> --namespace <namespace> --project <project> --out <log>
```

It builds only the control clients those rows name.

Before the work is complete, run each check once over everything, the browser check on the head merged with the base branch's tip, and the census at the compare run's `--head`, `--tools` and `--merge-with`.
The browser check runs in n shards, here three, set 1 of the census in six and set 2 in two ([Slices](#slices) says why); all these Jobs may run at the same time:

```sh
bash jobs/launch.sh --kind web --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <web log>
bash jobs/launch.sh --kind browser --shard 1/3 --head <head> --base <base> --merge-with <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <browser log 1>
bash jobs/launch.sh --kind browser --shard 2/3 --head <head> --base <base> --merge-with <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <browser log 2>
bash jobs/launch.sh --kind browser --shard 3/3 --head <head> --base <base> --merge-with <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <browser log 3>
bash jobs/launch.sh --kind compare --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <compare log>
bash jobs/launch.sh --kind census --set 1 --shard 1/6 --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <set 1 log 1>
bash jobs/launch.sh --kind census --set 1 --shard 2/6 --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <set 1 log 2>
bash jobs/launch.sh --kind census --set 1 --shard 3/6 --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <set 1 log 3>
bash jobs/launch.sh --kind census --set 1 --shard 4/6 --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <set 1 log 4>
bash jobs/launch.sh --kind census --set 1 --shard 5/6 --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <set 1 log 5>
bash jobs/launch.sh --kind census --set 1 --shard 6/6 --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <set 1 log 6>
bash jobs/launch.sh --kind census --set 2 --shard 1/2 --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <set 2 log 1>
bash jobs/launch.sh --kind census --set 2 --shard 2/2 --head <head> --base <base> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out <set 2 log 2>
```

Read each run's exit from `launch.sh` itself, not through a pipe, and its verdict from the `RESULT` line and `results.json`.
A shard that ends with no verdict (exit 70) is launched again alone, with the same inputs.

Then, at the root of a checkout of the tools commit, check the browser rule of [Shards](#shards) over the n logs:

```sh
python3 - <browser log 1> <browser log 2> <browser log 3> <<'EOF'
import json, sys
sys.path.insert(0, 'jobs')
import browser

def last(log, prefix):
    lines = [line for line in open(log).read().splitlines() if line.startswith(prefix)]
    assert lines, log + ' has no ' + prefix + 'line'
    return lines[-1][len(prefix):]

logs = sys.argv[1:]
inputs = {last(log, 'JOB_INPUTS ') for log in logs}
assert len(inputs) == 1, 'the shards ran with different inputs'
assert len({last(log, 'TESTED ') for log in logs}) == 1, 'the shards tested different trees'
shards = {record['shard']: record['labels'] for record in (json.loads(last(log, 'BROWSER_SHARD ')) for log in logs)}
assert sorted(shards) == sorted(f'{i}/{len(logs)}' for i in range(1, len(logs) + 1)), 'not the shards 1/n to n/n of one n'
for name, labels in shards.items():
    groups, controls = browser.shard(name)
    assert labels == [row['label'] for row in groups + controls], name + ' ran other rows than its rule gives'
manifest = [row['label'] for row in browser.GROUPS + browser.PROBE_GROUPS + browser.CONTROL_ROWS]
assert sorted(label for labels in shards.values() for label in labels) == sorted(manifest), 'the shards do not hold every row once'
assert all(json.loads(last(log, 'RESULT '))['exit'] == 0 for log in logs), 'a shard did not pass'
print('BROWSER_SHARDS_PASS ' + str(len(logs)) + ' shards, ' + str(len(manifest)) + ' rows, ' + inputs.pop())
EOF
```

It exits 0 and prints `BROWSER_SHARDS_PASS` with the shards' common inputs only when the rule holds; check that those inputs name the tools commit of this checkout.

Check the census rule of [Slices](#slices) once over the six logs of set 1 and once over the two of set 2; this check needs no checkout:

```sh
python3 - <set 1 log 1> <set 1 log 2> <set 1 log 3> <set 1 log 4> <set 1 log 5> <set 1 log 6> <<'EOF'
import json, sys

def last(log, prefix):
    lines = [line for line in open(log).read().splitlines() if line.startswith(prefix)]
    assert lines, log + ' has no ' + prefix + 'line'
    return lines[-1][len(prefix):]

logs = sys.argv[1:]
inputs = {last(log, 'JOB_INPUTS ') for log in logs}
assert len(inputs) == 1, 'the shards ran with different inputs'
assert next(iter(inputs)).startswith('kind=census '), 'the logs are not census logs'
assert len({last(log, 'TESTED ') for log in logs}) == 1, 'the shards tested different trees'
assert all(json.loads(last(log, 'RESULT '))['exit'] == 0 for log in logs), 'a shard did not pass'
census = [json.loads(last(log, 'READER_STEPS ')) for log in logs]
assert len({record['set'] for record in census}) == 1, 'the shards ran different sets'
slices = sorted((record['slice']['index'], record['slice']['count']) for record in census)
assert slices == [(i, len(logs)) for i in range(1, len(logs) + 1)], 'not the slices 1/n to n/n of one n'
assert len({json.dumps([record['coverage']['all'], record['idSums']['all']], sort_keys=True) for record in census}) == 1, 'the shards read different sets'
whole = census[0]['coverage']['all']
for count in ('texts', 'enterRows'):
    assert sum(record['coverage']['expected'][count] for record in census) == whole[count], 'the slices do not add up to the set in ' + count
selected = sum(int(record['idSums']['selected'], 16) for record in census) % 2 ** 256
assert selected == int(census[0]['idSums']['all'], 16), 'the slices do not hold each text of the set once'
verdict = 'PASS' if len(logs) == 1 else 'PARTIAL'
assert all(not record['failures'] and record['verdict'] == verdict for record in census), 'a slice did not run clean'
print('CENSUS_SHARDS_PASS set ' + census[0]['set'] + ', ' + str(len(logs)) + ' shards, ' + str(whole['texts']) + ' texts, '
      + str(whole['enterRows']) + ' Enter rows, ' + inputs.pop())
EOF
```

It exits 0 and prints `CENSUS_SHARDS_PASS` with the set, its size and the shards' common inputs only when the rule holds; check that those inputs are the compare run's and name the tools commit meant.

Compare a change meant to keep the list keys' behaviour with its old commit, here with the shard counts of [Old-new shards](#old-new-shards); `<new>` is the change's pushed commit and `<old>` the one it must agree with, and all nineteen Jobs may run at the same time:

```sh
bash jobs/launch.sh --kind old-new --set generated --head <new> --base <old> --tools <tools> \
  --runner <runner> --namespace <namespace> --project <project> --out old-new-generated-1.log &
for i in $(seq 1 12); do
  bash jobs/launch.sh --kind old-new --set census1 --shard "$i/12" --head <new> --base <old> --tools <tools> \
    --runner <runner> --namespace <namespace> --project <project> --out "old-new-census1-$i.log" &
done
for i in $(seq 1 6); do
  bash jobs/launch.sh --kind old-new --set census2 --shard "$i/6" --head <new> --base <old> --tools <tools> \
    --runner <runner> --namespace <namespace> --project <project> --out "old-new-census2-$i.log" &
done
wait
```

The control of [The old-new control](#the-old-new-control) is the same nineteen launches with `--head cfc4e15f34ee7acbfa2b4fb9eb0525e4ff083184 --base 53199de10822e42eec5fe647e84988772fb7292c`, at the same `--tools`, each with its own `--out`.

Check the rule of [Old-new shards](#old-new-shards) once over the logs of each set; this check needs no checkout:

```sh
python3 - old-new-census1-*.log <<'EOF'
import json, sys

def last(log, prefix):
    lines = [line for line in open(log).read().splitlines() if line.startswith(prefix)]
    assert lines, log + ' has no ' + prefix + 'line'
    return lines[-1][len(prefix):]

logs = sys.argv[1:]
inputs = {last(log, 'JOB_INPUTS ') for log in logs}
assert len(inputs) == 1, 'the shards ran with different inputs'
assert next(iter(inputs)).startswith('kind=old-new '), 'the logs are not old-new logs'
assert len({last(log, 'TESTED ') for log in logs}) == 1, 'the shards tested different trees'
runs = [json.loads(last(log, 'OLD_NEW ')) for log in logs]
assert len({run['set'] for run in runs}) == 1, 'the shards ran different sets'
shards = sorted(tuple(map(int, run['shard'].split('/'))) for run in runs)
assert shards == [(i, len(logs)) for i in range(1, len(logs) + 1)], 'not the shards 1/n to n/n of one n'
assert len({json.dumps([run['setUnits'], run['setCarets'], run['idSums']['all']]) for run in runs}) == 1, 'the shards dealt different sets'
assert all(run['filter'] is None for run in runs), 'a shard ran with --texts'
assert sum(run['units'] for run in runs) == runs[0]['setUnits'], 'the shards do not add up to the set in units'
assert sum(run['calls']['Enter'] for run in runs) == runs[0]['setCarets'], 'the shards do not press every caret once'
assert sum(int(run['idSums']['selected'], 16) for run in runs) % 2 ** 256 == int(runs[0]['idSums']['all'], 16), 'the shards do not hold each unit once'
differences = sum(run['differences'] for run in runs)
enter = sum(run['differencesByKey'].get('Enter', 0) for run in runs)
print('OLD_NEW_SHARDS set ' + runs[0]['set'] + ', ' + str(len(logs)) + ' shards, ' + str(runs[0]['setUnits']) + ' units, '
      + str(runs[0]['setCarets']) + ' carets, ' + str(differences) + ' differences, ' + str(enter) + ' of them Enter, ' + inputs.pop())
assert differences == 0 and all(json.loads(last(log, 'RESULT '))['exit'] == 0 for log in logs), 'a shard did not pass'
print('OLD_NEW_SHARDS_PASS')
EOF
```

It prints `OLD_NEW_SHARDS` with the set, its size, the differences and the shards' common inputs once the shards hold the set once, and then exits 0 with `OLD_NEW_SHARDS_PASS` only when no result differs; check that those inputs name the commits and the tools commit meant.
For the control, the `OLD_NEW_SHARDS` lines must show differences, `Enter` ones in each census set among them, and the check then exits 1.

After the checkout's dependencies are installed, run the narrow verdict smoke in a remote runner Job:

```sh
python3 -B "$RUNNER_TEMP/tools/jobs/review-smoke.py" --checkout /work/src
```

It feeds real Playwright line and JSON reports to the verdict, checks complete, missing, renamed, skipped, log-only, duplicate and unlisted titles, and preserves the assertion-only negative-control checks.
It also checks that the previous line-only predicate accepts the missing, renamed, skipped, duplicate and unlisted cases.
The temporary specs start no Dispatch server and open no browser page; this smoke does not replace the browser Job above.

The origin smoke needs only git, bash and Python, and contacts no outside service:

```sh
python3 -B jobs/origin-smoke.py
```

It first shows that git's own failure repeats the URL, then that `lib/job.py`'s checkout and file fetch and `launch.sh`'s tools fetch, each failing, print and keep only `owner/repo`, with the origin's host and host:port forms removed too.

The writer checks' negative controls run in one Job of the runner, at the head and against a checkout of the base branch's commit, with `jobs/writer-controls.sh`.
The runner's `--sh` runs at the head's checkout, which holds no tools, so the command carries the script's text, from the root of this checkout.
Each `CTL-` line gives a control's exit, broken and restored, and the counts it read:

```sh
<runner> --ref <head> --cpus 3 --mem 8Gi --work-disk 10Gi --deadline 3600 \
  --namespace <namespace> --project <project> --out <log> \
  --sh "CTL_MAIN=<base> bash -c $(printf '%q' "$(cat jobs/writer-controls.sh)")"
```

## Against the previous round's scripts

The previous round ran each check as a Python payload with a source archive staged in a bucket.
These scripts keep its steps and controls, fetch every commit by SHA from GitHub, and leave the outputs to the runner's `--artifacts`.

| Previous step | Here |
| --- | --- |
| source archive, `checkout-head`, the head check | the runner's checkout of `--head`; `lib/job.py` checks it and merges `--merge-with` |
| `install-head`, `contracts` (every kind) | the same, in each kind |
| web: `lint`, `harness-metadata`, `typecheck`, `helper-*` (16 files), `agent-view-*`, `rows-driver-tests`, `proof-*`, `proof-copies`, `writer-rows`, `fixture-check`, `checkout-base`, `install-base`, `compare-writers` | the same, with a `helper-<file>` step for every `textarea-list-*.test.ts` of the checkout and `list-item-writers.test.ts`, the three `merged-composer-*` steps and five more `proof-*` files added |
| web: `web-build-nopaste`, `-nodrop`, `-blank`, `-r14`, `helper-restored` (clients for the browser check) | moved to the browser check, which builds its own control clients |
| web: `web-build` | the same |
| browser: the web job's client archive, `harness-server` | `web-build-<control>`, `helper-restored`, `web-build`, `harness-server` |
| browser: `initdb`, `pg-start` | the same |
| browser: the probe file written from the payload | `browser-probes/tester-r17-probe.e2e.ts`, byte for byte |
| browser: the 30 groups, judged by exit 0 | the same 30 and `r16-tm-1`, for the tests that moved to `e2e/textarea-list-tab-moves.e2e.ts` (`browser-groups.json`), judged by the line verdict plus the exact frozen-title JSON check; `kept-task-cases`, `marker-padding-cases`, `new-item-marker-cases`, `container-boundary-cases`, the key-response rows of the tested client and `main`'s client, `quoted-key-response` and `editor-sample-1` to `editor-sample-4` added (`browser-probe-groups.json`) |
| browser: the 11 control rows, judged by exit 0 or not | the same 11 (`browser-controls.json`), judged by `row_verdict`, those that must pass also by their frozen titles, plus the marker-padding, new-item-marker and container-boundary control rows |
| compare: `checkout-control*`, `install-control*`, `control*-expected-failure`, `control*-proof` for 4dfd60d8, 10a030c2, 50d32843 and 16fbb6d4 | the same steps, texts and proofs (`lib/compare_proofs.py`), the typed comparisons read at the key's caret |
| — | compare: `fixtures`, and the kept-task control at d464bd56 |
| compare: `compare` with `SHARDS=4` | `compare` with `SHARDS=<shards>` (default 4), over the whole set or `--texts` |
