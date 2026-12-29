# The Inbox open press and Inbox thread parity

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## The Inbox open press

`e2e/acceptance/inbox-open-press.sh` is the driver of the check `c-open`:
it presses each kind of Inbox row (`e2e/inbox-open-press-seed.ts` lists the twelve:
comment threads on an issue, anchored to its spec, anchored to a project document and on a project document with no anchor, an answered ask's thread, an issue message, an agent message, an open question, an approval request, a decision block, the Reply row of an answered decision block and an ordinary decision question in a retired issue document) over owners as large as production's largest, and judges the press by the page's own `dispatch.inbox.open` mark.
The `retired-decision` rows use the decision rows' selector;
both seed sizes open their questions before converting their pre-mortem document through `POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert`, the server's retirement path.
It runs where Go and Bun are installed, a build Job, never an issue pod, from `packages/dispatch`:

```bash
OUT=<directory> [MODE=gate|profile] [SAMPLES=20] [KINDS=<kind>,<kind>] \
  [LAYOUTS=desktop,intermediate,phone] [SEED=production|small] [PG_DIAG=1] [PROBE=off|insertion] \
  [REPORT=on|off] [RUNNER_CLASS=<class>] [RUNNER_IMAGE=<image>] bash e2e/acceptance/inbox-open-press.sh
OUT=<directory> MODE=production INBOX_REPAIR=<manifest> \
  bash e2e/acceptance/inbox-open-press.sh -- <reader arguments>
```

`e2e/acceptance/browser-stack.sh`, which the driver runs before the build, names the run's browser and its PostgreSQL: a `PLAYWRIGHT_BROWSERS_PATH` or a `DISPATCH_E2E_PG_BIN` the caller set, else the image's own browsers or its `/usr/lib/postgresql/18/bin`, and for each the image has not got, the file Bazel lays the repository's own tool out as — `@playwright_chromium_linux_amd64//:browsers` and `//bazel/postgres:postgres`, the Chromium and the PostgreSQL 18 tree every browser target runs (`_HOST_BROWSER_TOOLS` in `packages/dispatch/BUILD.bazel`, `bazel/tools/defs.bzl`).
Where that machine has no `bazel` it fetches the one `.github/ci-tools.yaml` pins, and it stops the Bazel server before the press starts.
It writes those variables into `$OUT/browser-stack.env`, which the driver reads, and its own log into `$OUT/browser-stack.log`; a run whose browser or database it cannot name exits 2 with that log's tail.
The run needs the network the Bazel tools' archives are served from.
On the build service, from the repository root:

```bash
legion-remote-test.sh --ref <commit> --class build-nosandbox --cpus 6 --mem 12Gi \
  --work-disk 32Gi --deadline 5400 --artifacts /work/out \
  --sh "/work/bin/rt-npm-cache bun install --frozen-lockfile && cd packages/dispatch && \
  OUT=/work/out/press MODE=gate SEED=small bash e2e/acceptance/inbox-open-press.sh"
```

That run takes no `--browser`: the runner reads the browser image from `.github/ci-images.yaml`, which `main` no longer carries, so the browser and the database come from the Bazel tools above instead.

It builds the web app and runs `e2e/inbox-open-press.multiprocess.e2e.ts` on one worker against a
stack of two Dispatch processes of its own, the one stack that serves browser RUM: the page's marks
reach the round-robin proxy's receiver through Dispatch's forward (`GET /_proxy/rum` lists them).
For each layout (1440, 1024 and 390 px wide) and kind it takes `SAMPLES` first presses, each in a
fresh context once the list has settled, with alice's read marks as the seed left them, and as many
repeated presses in one context with the cache the earlier ones left, clicks and `j`, `k` and
Enter in turn.
The report requires both dispatched pointer and keyboard opens in each repeated sequence of at least 20 samples.
An already-focused list row opens with Enter; pressing an already-selected desktop reading-pane row is not another open.
The recorded input, not the requested mode, decides this coverage.
The modes:

- `gate` adds nothing to the page but what each press's evidence needs at little cost: its inputs'
  times, its `/api/` Resource Timing entries and long tasks, every element entry from the page's
  navigation, which an observer keeps and tags nothing, its marks with what the result showed at
  each, the comment IDs each comment read answered, and at the bound the pane's state and a
  screenshot.

- `profile` adds a CPU profile and a Chromium trace of each press, an Element Timing probe of the
  result, which tags its elements and so decides no gate, a timeline of what the result showed at
  each frame, and each JSON body's read and parse.
  Its percentiles hold the profiler's and the trace's own work, so the report prints them as not gating; its other gates decide as in a gate run.

- `production` runs the expert-path reader with `--inbox-repair "$INBOX_REPAIR"` and the arguments
  after `--`, as "Judge repaired Inbox opens with the expert-path reader" below runs it and
  describes the repair manifest, keeps its record in `$OUT/production.md`, and prints its two cohort verdict
  lines (`Inbox open configured verdict:`, `Inbox open all verdict:`), its
  `Inbox open speed condition:` line and its Inbox open rows.
  It exits 0 when the speed condition is `pass.`, 1 when it is `miss.`, 3 when it is `unknown.` or
  `pending.`, and 2 when the reader refused its input or its reads.

`SEED=small` writes small owners for a loop run.
`RUNNER_CLASS` and `RUNNER_IMAGE` only name the runner in the report's head.
`PG_DIAG=1` keeps, in `$OUT/postgres`, the stack's Postgres log with its lock waits past 50 ms, its statements of 100 ms or more, its autovacuums and its checkpoints, and a sample of its activity every 20 ms (`DISPATCH_E2E_PG_DIAG`, "The Postgres diagnostics a press run keeps" below), for a passing run too; no gate reads them.
`PROBE=insertion`, allowed in `gate` and `profile`, runs the insertion probe, which adds no profiler or trace: from before the first paint it tags, at insertion and inside the result, each element that `web/src/lib/inbox-open-end.ts`'s `INBOX_OPEN_HOLDER_KINDS` names for the run's build and that carries no `elementtiming`, with identifiers of its own, and records the insertions, the paints, the in-view demanded set at each mark with that mark's moment and, on the candidate, at its arming and in each frame in which that set changed, and what the page's layout moved into view (`watchMoves`, `e2e/inbox-open-press-record.ts`): for each element of the result painted out of view, its entering records, each kept only where the element showed as the record found it, and the time of every animation frame from the first such paint on.
Every run, the candidate gates included, also keeps the read-only record of each press's result (`LAYOUT_MOVE_SCRIPT`), which writes nothing to the page: its element paints, the insertions of their elements and the same entering records and frame times.
The build is the one `TIMING_SIDE` names (`candidate` or `base`), which `timing-job-launch.sh` exports, and the spec refuses a probe run without it; the eligibility control runs on the candidate side.
On each build the list names exactly what that build times: on the candidate, the painter's holders inside a body it paints timed and the owners' text boxes, which `web/src/lib/inbox-open-holder-kinds.test.tsx` holds equal to the set the application tags on real owners; on `main`, the counterparts in its own Markdown body and decision content.
The base gates and the eligibility control's gate run use it, so the base, which tags nothing, is timed by the same end rule (`inboxOpenEnd`) over the same words as the candidate, its credit for an element the layout moved into view taken from what the probe saw; the candidate gates run without it and are judged on the application's own mark through the same function.
A mark whose end the application credited from such a move (`moved_into_view`) keeps its time only where the press's read-only record bears out each credited element: painted out of view after its latest insertion, its first entering record after that paint at `entered_ms`, and `paint_id`'s entry painted in that record's frame at `render_ms`; a credit the record refutes fails `native`, and one a record made before the recorder kept it cannot check leaves the press of unknown time.
A probe run's own marks are frame estimates, shown as "frame estimate, not compared", which give only the decision moment; a missing observation of a run with no recorded holds stays unknown time, its lower bound one-sided; a probe record made before the probe kept its entering records gives no credit, so an element the layout moved into view leaves a missing observation of unknown time; a press that finds no fresh element gets no figure; and its percentile is not gating.
The end rule judges the set in view in the frame that held its decision moment (`probeDecisionMoment`), however late the mark arrived.
That moment is where the mark arrived, except for an estimate the candidate's application marked, which it sends only after waiting for a native entry, so that open completed at its press's start plus `duration_ms`; `main` writes no `element_timing` and sends its estimate at completion, so a base mark is read where it arrived.
An entry painted after its element was put in again past that moment belongs to that later draw and never ends the open.
Only the candidate's page, whose estimate arrives after that moment, reads the set in its frames, and only in a frame after a change that can move it (a mutation of the page, a scroll, a picture's load or failure, an animation's or transition's end), as the application's own watch samples; the base's page, like any record that kept no frames, is read at its mark, and the probe adds no view read to the base's frames, only the time of each frame while an element painted out of view is watched.
On the base, a kind that `main` cannot complete gets no figure for any press, with or without the probe, with the reason in the press's cause and the sequence's note, while each of its runs over the bound keeps the class its own evidence gives, so one whose result was in view at the bound is unexplained: `retired-decision`, whose room `main` refuses so it mounts no result (`BASE_CANNOT_COMPLETE` in the report, which reads the side from `run.json`'s placement).
A base press over the bound whose decision card stands below the scroller's view while another decision's card stands in it is late content, and its cause names `main`'s placement (the view left at that other card), so `c-causes` carries it.
The probe, the seed's rows and the snapshots at the mark and the bound read a press's result by `pressResultSelector` (`e2e/inbox-open-press-record.ts`): the application's own result selector (`inboxOpenResultSelector`), so an approval's result holds the pane head where Approve stands, and, for an ask, its decision block (`pressBlockClause`), where `main` draws the question; for an Agent thread, the line after it saying its session is not listed, where both builds draw it (`pressEndedLineClause`); for an approval on a phone, the request's state line under the replies, where `main` draws it outside its result (`pressRequestStateClause`); for a settled card or an approval request, the thread section `main` draws beside the record or under the question (`pressAskThreadClause`); and the block after `main`'s record that holds its Referenced by (`pressReferencedByClause`).
A decision kind names that block by the id the seed gave it (`data-dispatch-ask-block`, which `main`'s node view sets before the block is put in), so `main`'s question is tagged at its insertion; while the pane holds the candidate's own result (`data-inbox-decision`), the clause adds nothing.
In the pane's head the probe tags only the parts the application times there (`PANE_HEAD_TIMED`: Approve, each requested document's line, the lead document's chip and the earlier approval's line) and what they hold; a result is visible by a piece other than the head (`resultShown`), since the head stands outside the scroller; and a block named only by its card, which joins the result after its words were put in, is read again when the card comes.
`bun e2e/acceptance/inbox-open-press-report.ts --eligibility <control out> <candidate out>` prints, cell by cell, the control's probe ends beside the candidate's application ends, and flags a cell whose 90th percentiles differ by more than 5 ms as not like for like; it compares no cell where the control has fewer presses, and it decides nothing.
Just before the first timed press the spec takes a checkpoint, so the checkpoints the production seed's WAL requests are behind the presses rather than writing through them (`e2e/harness-postgres.ts`).
`head.json` names the node the run's pod ran on (`NODE_NAME`, else the instance the GCE metadata server names) and the pod;
`run.json` holds the node's pressure (`/proc/pressure/io`, `/proc/pressure/cpu`) and the run's own container's (its cgroup's `io.pressure`, `cpu.pressure`), read just before the first timed press and just after the last.
The report puts both beside its verdict, in `report.json`'s `pressure` and at the head of `report.md`: for each file's `some` and `full` line, its stall over the timed presses in microseconds and as a share of that time, and its avg10 and avg60 at each end, so a stall another tenant of the node caused shows in the run's own record; no gate reads them.
`e2e/acceptance/inbox-open-press-report.ts` reads the run (`e2e/inbox-open-press-record.ts` holds its shapes) and writes `$OUT/report.md` and `$OUT/report.json`;
given the web build it also attributes a profile run's CPU time to the source.
`REPORT=off`, the default where `TIMING_SIDE` is `base`, writes no report: the run exits 0 only when the spec passed and every press of `SAMPLES` x two sequences x `KINDS` x `LAYOUTS` wrote its record.
The judge is the head's code for both builds, and a base build's tree does not carry it, so the head's report, run from the head's tree as `bun e2e/acceptance/inbox-open-press-report.ts <the base run's OUT>`, judges a base run afterwards.
For each case, a layout and a kind, and each sequence, it holds:
every press made a mark that reached the receiver;
each measured mark is the paint of an element of the result (`render_source` `element`), at which the result was visible and held each turn of its thread;
the element that ended the mark is one `INBOX_OPEN_HOLDER_KINDS` names: the page keeps every element entry from its navigation (`MARK_END_SCRIPT` in `e2e/inbox-open-press-record.ts`, since element entries are not on the timeline and their buffer holds 150), and at each mark it keeps those whose element stands in view and demanded under the entry's identifier, each with its holder kind; the latest paint of the open's own generation among them ended the mark, and a mark that ended on a header, or on any element no holder kind names, fails `native`, as does one whose page kept no such entry, so a record made before the page kept them fails too;
each native mark showed its data whole (`whole`, the rule of `expectWholeHolders` in `e2e/inbox-open-completion-page.ts`), a candidate gate: the base sends frame estimates alone, and `MARK_HOLDERS_SCRIPT` reads the candidate's holder selectors alone. Every element of the open in view held at the mark the words it held when it last went into the page; each element in view that holds a post's body words (a `markdown` holder) or the pressed ask's question or options, but the form's own Other row, holds the whole of one block the seed wrote there (`seed.json`'s `texts`), while the other holder kinds (a picture's text, a deleted line, a card title, a preview, a record, a reason, a label and the approval's parts) take the first check alone; and no post in view holds its byline alone, with no shown, demanded element of its body's words or its deleted line, where a post is in view only by a line of its words or a loaded picture of it that meets the pane's view by 1 px or more (`postInView` in `MARK_HOLDERS_SCRIPT`, read from geometry, not by the application's own rule), so a post whose padding alone stands in the view is not in view. A record that kept no holders at the mark (`MARK_HOLDERS_SCRIPT` in `e2e/inbox-open-press-record.ts`), or a seed that kept no text of what is in view, is unchecked, a press of unknown time;
each run past the bound is explained by its evidence as late content or a missing paint observation, and on the candidate late content passes only with its recorded cause, its mark's own read still out at the bound (`request_pending` with `request_route`) or a piece of the result hidden in the page at the bound, else the gate names the evidence it lacked;
a press whose page made no mark is a failed attempt where its own read answered only errors, or an abandoned one where the page was hidden after its input, each of unknown time that the percentile gate places over 200 ms, and with neither it fails `marks` as unexplained; each other open's mark in the press's interval is placed by its receiver copy as the driver's move before the press, an abandoned open of a row the press's keys passed, or, failing `marks`, unexplained or never taken;
the production seed meets every figure of `SIZING` (`e2e/inbox-open-press-seed.ts`), the one table of production's figures: each list in each unit, each kind's longest thread in replies (`THREAD_FIGURE_KINDS`, its second row, counted from the seed's members or, for an ask with none, from the ask's replies `seed.json` holds) and, for an approval, a decision and a decision's Reply row, in its ask read's wire bytes (`WIRE_FIGURE_KINDS`), and the largest spec and decision documents in sections and in text bytes, where the seed's documents rise to the larger of 120 sections and either figure and grow their sections' made-up words until the spec, and the decisions and the retired decisions documents, reach their text figures, `seed.json` naming each document's text bytes;
each figure carries into `seed.json` its label (`measured`, `reconstructed`, `lower bound` or `unknown`), its source (one of the two permitted read-only reads, the deployment's request log with the implementer's own grant or a Dispatch GET with the session's own credential, what it read, with the reader's own access, the unit it measured and whether it ended complete, refused or partial), the Dispatch comment that records it, its time, encoding with display trees, read scope and limits, and no production identifier;
`coverage` fails a figure with any of them missing, a source not on that list or not read-only or used with any other access, a figure in a unit other than its read's, a measured figure from a refused or partial read, and an unknown figure with no reason or with a value; an unknown figure is no target, and the report prints it as unknown with its reason, saying that the case's largest is not proved, never as a maximum;
each list's size in a unit with a known figure must be a number, an unknown size never meeting its figure;
the spec and the project document each hold an anchored row within their first 2 and their last 2 sections, `seed.json` naming each anchored row's section;
alice's read of her conversations with the session holds more than the 50 it keeps whatever their read state, and her older unread conversation stands outside those 50 (`seed.json`'s `agentWindow`), so neither a display fold nor a read capped at 50 covers the seed whole;
a comment read that holds the selected thread holds nothing else, before the press too, and the report lists every `/api/` read the page made before each press with its wire and decoded bytes and its handler time from the access log, unknown where its line gives none, so an owner-wide preload shows on either build;
each press landed on its row; no lab record's missing observation carries a reader's scroll, a reader's resize of the window or a scroll the page could not tell from its own, since the driver never scrolls or resizes during an open; and the 90th percentile is at most 200 ms, decided only over a gate run of the production seed and at least 20 presses.
A missing observation whose hold kept part of the result from being shown past 200 ms (`missed_paint.lower_bound`, `kept_view`) counts above the target in that percentile and is never a measured time; the report gives how many opens were counted by their lower bound.
The script exits 0 when each holds, 1 when one fails or the spec failed, 2 when the build failed, and 3 when nothing failed but a percentile was not decided, which is never a pass.
An answered ask, comment thread, issue-message conversation or Agent conversation with deferred turns is judged against the page's complete thread read and the reader's Inbox row before the press.
Supported reads are `/api/v1/asks/{id}`, `/api/v1/comments/{id}`, `/api/v1/issues/{key}/messages/{id}` and `/api/v1/agents/{session}/messages`, including its `?root=` form.
Each drawn turn must carry the read's ID and words at its place in the normal order and fold.
Every undrawn turn needs a stand-in outside and below the viewport.
No intersecting body may wait on Markdown or display raw Markdown.
Missing read, row, view or required observations fail.
Whole-drawn records retain the strict seed-order and fold judgement only where the page's thread view at the mark was read, every turn is accounted for and every observed stand-in, pending-body and raw-Markdown count is zero; a record with no thread view at the mark is not complete.
Stored records retain their original marks; missing fields are not observations of zero.
Required comment-response bodies must prove membership: unavailable bodies fail rather than becoming empty ID lists.
The collector reads queued response bodies after the endpoint and profile stop, and drains them before another press.
`bun e2e/acceptance/inbox-open-press-report.ts --compare-stored <out>` prints original and final judgements without replacing `report.json`;
it exits zero only when judgement fields are unchanged.
`bun scripts/inbox-open-causes.ts <out>/press...`, given gate and profile Jobs' `out/press` directories (`run.json`'s `mode` tells them apart), prints `c-causes`' tables: for each build and sequence, each layout and kind's presses with a figure, at the bound and without a figure, and the medians of the press to the open's own read, that read, its decoded bytes, the read to the mark and the mark.
For a profile run it also prints each cell's attribution parts as the report ranks them, the own read's database wait and wire bytes, one row per read route for a cell none of whose presses made a read of its own, and the frame estimates counted by their page's `element_timing` support; an access line that gives no elapsed time or database wait gives no figure of it.
`bun scripts/inbox-open-cause-check.ts <record.md> --historical-marks <n> --configured-login-marks <n> --part-sum-tolerance-ms <ms> --deferred-issue <issue key> <out>/press...` holds the cause record to those runs and to what it answers to of its issue: the production record's count of all-people marks over the bound and the configured login's among them, the part-sum tolerance posted before the runs, and the issue a cause row may defer to.
It checks the script's tables unchanged, each tagged figure recomputed (a request aggregate over an access line with no elapsed time is no figure), each press's parts summing to its time within the tolerance with the time its transfer and body read share counted once, a trace or profile run and a disposition for each cause, each candidate cell listed whose 90th percentile can be over the target with each open of unknown time counted over the bound, and the historical marks and R2 records complete; runs with no candidate gate run, or a candidate gate run that judged no cell, are an offence.
It exits 0 with no offence, 1 naming each offence, and 2 on a missing input or a directory it cannot read.
`bun e2e/acceptance/artifact-leak-check.ts --forbidden <file outside the repository> <artifacts.tar.gz | parity.json | body file>...` fails a run's artifacts or the pull request body that hold a forbidden string, a credential form or a `production.md` or `production.err`, printing only counts; it reads a gzip attachment and a Playwright `trace.zip` inflated, each entry with its name, and exits 0 clean, 1 on a finding and 2 on an input or a compressed member it cannot read.

`e2e/inbox-ask-view-moves.multiprocess.e2e.ts` runs three rows: an answered ask, issue comment thread and Agent conversation, each with 335 replies.
Each opens beside the Inbox list at 1440 px and runs End, PageDown and one wheel turn, each from a fresh context.
Frames are held from the page's open mark through any batch already rendering, until the input; each move must still have deferred work at input.
Each move checks the completed thread view at the mark, at input and once still, plus every sampled movement frame.
Focus stays on the pane; the selected row, selection and draft in that thread's own composer stay unchanged.
Read routes answer 204 without changing the seed.
Comment and Agent read marks require the normal one-second, 75% readable-target dwell, including the tall-target container rule.
Positive End moves must exercise a readable newest turn.
It runs only where `INBOX_ASK_MOVES` is set, in two-process mode, the one stack that serves the mark, against a built web app, in a build Job, never in an issue pod:

```bash
cd packages/dispatch
bun run build:contracts && NODE_OPTIONS=--max-old-space-size=6144 bun run build:web
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_PROCESSES=2 INBOX_ASK_MOVES=on \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  --retries=0 --output <directory> e2e/inbox-ask-view-moves.multiprocess.e2e.ts
```

`INBOX_ASK_MOVES=no-view-flush` drops the staging input and scroll listeners before application scripts run.
Each kind passes only where End stops short of the completed thread's end or exposes deferred content in view, and fails where End shows neither.
A fully drawn thread at input invalidates the control rather than proving sensitivity.
Records are `<move>.json` under each row's output directory.

## Inbox thread parity

`e2e/inbox-thread-parity.e2e.ts` seeds the twelve press kinds (`SEED_KINDS`, `e2e/inbox-thread-parity-seed.ts`) and records the eleven whose base completes an open (`PARITY_KINDS`, every kind but `retired-decision`) against a real stack.
Its seed extends the small open-press fixture with SQL-only legacy reply edges and rows, direct `answers`, nested and equal-time replies, deleted intermediate posts, block replies, read folds and unread marks.
Its browser rows also record closed-owner actions, isolated readers, a reused context, API readback of sends, drafts, live add/edit/delete updates and the base's 75%-visible, 1,000 ms read dwell.
The Inbox does not render a reply-block excerpt in the base.
The reader check records that field from the content responses the browser receives, not an invented visible quote.
The frozen base is build B, the base the run's refs name: every command below that builds it or holds a read to it takes its commit as `DISPATCH_E2E_THREAD_BASE`, a 40-hex commit with no default, and stops, naming the variable, without one.

The expected result is always the base's completed result after placement settles, never its first visible frame or an intermediate stage.
Every direct open (`first`, `closed`, `deleted-root`, and every setup open before an interaction) records the candidate at its completed-result mark and again after placement settles.
Both candidate captures are compared with the base's completed result of that same open.
Setup opens have their own record keys, normally `<post-interaction-key>/setup`, with distinct keys for the own-send and reader-switch presses.
The existing `first` key is the setup open of `open` and `open-menu`.
A setup open that misses its mark or placement also fails the post-interaction record under that record's own key, and the row stops before that interaction.
The ordinary post-placement records are `open`, `open-menu`, `legacy-source`, `legacy`, reader, withdrawal and own-send records.
A fold or action click opens no thread and has no open mark of its own.
These ordinary interactions start after setup completes, and their capture uses the same state-settled rule in both builds, compared with the base after that same interaction.
These records do not replace the held-placement cases of the document-stage check.
Keep presentation held, scroll, type, change selection, fold, reply, answer and exercise every base placed AskBlockCard action in the completed early form before releasing placement.
After release, verify draft, focus, caret, selection, folds and pending-send/refusal continuity, and that older placement data delayed past a successful early reply or answer cannot overwrite it.
The equal-delivery paired proof still decides whether live updates appear no later than the base; an eventual settled snapshot cannot prove it.

Placement settles when every GET read of `/api/` started since the open's watch has answered with its whole body, the selected result is visible with text in every turn and no pending Markdown, the pane has no loading or early-placement state, and the surface and its position are unchanged over five consecutive animation frames.
An anchored document or spec comment must stand in the drawn document's thread slot, and a decision must stand in its drawn document block.
An unanchored document comment has no block to place and uses the completed thread-only result in both builds.
The 30-second instrument bound on waiting for placement is not a product placement deadline.
The candidate's missing or over-bound completed-result mark, or a placement still unsettled at that bound, is recorded as an explicit candidate failure, never as a missing capture.
A base whose result never settles supplies no expected result and fails its recording.
An open whose read fails, or whose row names what its document lacks (the `settles on the base's outcome` rows), may settle on no result: on a fall-back, a drawn document or a body of the pane's own words, by the same rule otherwise.
It never settles while a document stands in the pane undrawn: that document's first sync comes over its socket, which no read of `/api/` counts, and its own marks, such as its block reference counts, draw before its editor does.
The held-sync rows hold that socket's frames from the server: for 800 ms, where the missing-block rows must settle on the fall-back; never released, where neither build settles within the bound; and in a candidate until its mark, where the early stage must be recorded at the mark and the placement after the sync.

The `<kind>: at <layout> width the open shows the first unread reply and the comment's mark before the reader acts` rows open the `spec-comment` and `document-comment` threads at three widths: `desktop` (1280 x 720, the column beside the list), `intermediate` (1024 x 768, the reading view in place of the list) and `phone` (390 x 844).
Each waits for placement to settle under the rule above, with no action after the row's press, then records `<kind>/anchored-open/<layout>`: the top and bottom of the pane's scroller, of the comment's mark (the spans the document draws for the comment's `anchor.mark_id`), of the root and of the first reply drawn unread.
`anchoredOpenDifferences` holds a candidate to the placed stage's rule: the first unread reply's start is inside the column, and wherever the mark and that start fit in the column together, the mark is in view too, within 1 px.
The base's own offset is no oracle for it; a base recording keeps the rectangles, and the snapshot comparison applies the rule to the candidate's.
The control is a real candidate that leaves the mark out of view where both fit: the head with no mark passed to `keepTheirTurn` in `PaneDocument.tsx`, so placement keeps the reply's turn and makes no move toward the mark, must fail `spec-comment: at desktop width …` with `the comment's mark … is out of the column …, where it and the first unread reply's start fit together`.

`TIMING_MARK.inboxOpen` is emitted by `rumMark` through the RUM SDK's `DD_RUM.addAction`, not through `performance.mark`.
`inbox-thread-parity.e2e.ts` records one build at a time; it gives each build's page the same RUM configuration (`enableOpenMarks`) and answers the page's intake batches without sending them outside the test.
Before a candidate press it waits for SDK initialization and wraps `addAction` synchronously for that mark only, so the snapshot is in the call that completes the open, not a later observer callback.
The hook forwards the app's original name and context unchanged, including its original start, duration and `render_source`; it creates no performance mark or completion event.
Only measured completed-result marks count; an over-bound mark is a candidate failure.

At the mark, only a missing decision action named `Skip to the answer` is exempt.
In `ReadingPane.tsx`, at the frozen base (build B, the base the run's refs name, given as `DISPATCH_E2E_THREAD_BASE`) as in this tree, `onSkipToAnswer={document.showsDocument ? document.skipToBlock : undefined}` draws it only with the document shown.
`PaneDocument.tsx`'s `skipToBlock` calls `scrollBlockToTop` in `features/doc/scroll-block.ts` to scroll the document column to the answer block.
The source-named exemption is in `inbox-thread-parity-stage-rules.ts`; it never exempts thread content, ask actions or ask state, and the same action must be present after placement.
After placement, only the comparison's named content corrections may differ.

The `issue-comment: replies holding only a GitHub line link, in a paragraph and in a list item, open again with the snippets' lines drawn, and the open ends at a native paint` row draws GitHub line links' snippets in an Inbox thread.
It adds two replies from Bob to the `issue-comment` thread, each holding only a link to lines of `src/first.go` at a fixed commit of `acme/inbox-parity`: one as a paragraph of its own, whose figure takes the paragraph's place, and one as a tight list item, which stays around its figure.
The fake GitHub holds that public repository, and a project every person sees names it, so the snippet route answers Alice its lines through the App alone, with no linked account; `e2e/github-line-snippets.e2e.ts` holds what the route answers each reader.
Alice's read mark leaves the two replies the thread's only unread ones, so each open places them in view.
The row's first open reads the snippets and draws their figures.
The row then opens the thread again from the list, and the page draws the figures from the answers it kept as each reopened body is built, before that body first paints: in a candidate the snippet's lines and header groups take the tag of the paragraph or list item they replace.
Both builds record that open as `issue-comment/github-snippet`, and each reply's figure (its link, file, lines, commit, language and code) as `issue-comment/github-snippet/figures`; the row fails where a reply draws no such figure.
A candidate's open must hold each reply's lines at its completed-result mark, with both figures in view, and the mark must be timed by an element's native paint (`render_source` `element`), not by a frame estimate.
The row attaches the context of each such mark, read inside the page's own `addAction` call (`watchOpenMarks`), as `github-snippet-open-marks.json`.
Two controls must fail it.
A candidate that draws no snippet figure fails at the first open's figures.
A candidate whose snippet drawing does not give its parts the replaced holder's tag (`drawGitHubSnippets` copying no `elementtiming`) fails at the mark, which a frame estimate times: the list item keeps the tag, and Chromium credits the words to the figure's own boxes, so it never times the item.
The paragraph reply alone would not catch that control, since the figure's lines then replace the tagged paragraph whole and Chromium times another holder in view.

The `issue-comment: a session's reply whose byline is named only after its body painted opens with that name at the completed-result mark, as the base completes it` row adds a reply from a session no seeded turn names and holds the registry read that names it until the reply's body has painted, so the candidate's record at its mark (`issue-comment/late-byline@mark`) must name the byline as the base's completed result does.

The agent conversation exercises a live session reply and separately probes the issue-only `PATCH` and `DELETE /api/v1/messages/{id}` routes with that reply's author.
Their observed refusals must preserve both stored and drawn content.
Its withdrawal row stops turns through `POST /api/v2/agents/{session_id}/interrupts`, with the session's answer set through the `as=interrupt` test-hook arm of `POST /api/v1/agents/{session_id}/stream/_test/publish`.
Both checkouts must carry that arm.
A stop with no responder and a `nothing_to_stop` answer must change no delivery and append no `message.withdrawn` event.
A `stopped` answer must withdraw exactly its reported messages, append one event per message, deliver those events on the open page's live socket and mark each turn withdrawn without a reload.
The selected-conversation proof runs in `inbox-thread-old-client.multiprocess.e2e.ts`, where process B can execute frozen existing-server code.

The three `selected conversation:` rows cover retention/updates, a computed selected response delivered last, and a computed list response delivered last.
Every expected conversation read uses B's `GET /api/v1/messages/{root}` with `Dispatch-Trees: 1`.
Same-reader Inbox admission and unread state come separately from B's `/api/v1/me/replies?kind=agent&state=inbox`; registry names come from the registry owner.
The harness checks B's binary COMMIT and the proxy's response attribution.
An existing route on A is not an independent oracle: the candidate changes helpers shared by its generic and root-filter reads.

Compare after the eligible marks and every refresh, withdrawal and rename.
The selected result must match B's ordered bodies and deleted, edited, withdrawn and unread state.
A separate Bob context checks reader-specific admission and shaping.
Preserve current refusal/unavailable controls and compare with a nonempty same-reader base-page conversation for relative update application.
Both contexts receive corresponding live events together, with unheld HTTP responses.
A registry rename instead holds the actual responses carrying the new title and releases both together, without changing either page's poll cadence or manufacturing an event.
Body snapshots put spaces at semantic block boundaries and preserve inline text joins.
After that normalization, the comparison is exact: joining or splitting words fails.
An update wait names its stage and reports the last content differences.
On failure it writes `selected-update-<stage>.json` in the test's output directory, with the frozen expected result, last observation and observation history.
Registry renames read the selected session's `AgentName` link inside its `data-agent-name` wrapper on both builds.
Navigation links to the same live view do not name the session; a stale or missing name still fails the rename check.
The conversation read records include browser-clock `timing.startedAt`, `sentAt`, `responseStartAt` and `finishedAt`, plus the answering process.
Unavailable network phases are null.
`scope.registryRequests` and `evidence.controlReads.registryRequests` record each page's registry requests and the selected session's title in each answer.
Compare those requests with `releasedAt` (the common harness release), each application's `receipt.at` (actual in-page receipt), `contentAt` (matching DOM state), and `paintedAt` / `paintedFrame` (the first native frame whose PNG contains the matching-state witness).
A DOM commit or requestAnimationFrame callback alone is not paint.

Both pages finish navigation, automatic-selection prerequisites, target-row actionability, pointer positioning and watcher installation before either measured row press.
The harness then sends real pointer down/up commands concurrently, without per-side readiness waits inside dispatch.
`readSetup.press` and `native-paint-stages.json` retain that preparation and each page's actual input and query history.
Concurrent commands are not a claim of simultaneous browser receipt.
The same setup checks apply to winning and losing pairs; missing or invalid preparation makes the comparison unavailable.
The common-release frame verdict remains unadjusted: no input-skew subtraction, frame allowance, first-read alignment, cache reset, GET gate, waiting out the real refetch interval or retry-until-aligned.

Both pages of every two-process pair load no RUM SDK: the `selected conversation:` retention row, its one-pair probe and identical-build calibration, and every reply-pair row, probe and calibration.
In a two-process run only this tree's Dispatch A writes a RUM configuration into the pages it serves (`e2e/harness-listeners.ts`), since a frozen B binary may refuse the fixture's intake override.
The SDK works on every read a page makes, so a candidate page served by A would carry that work while its base page served by B does not.
So `controlledPaintPair` installs on each paired page, before its first navigation, an init script that removes `script#dispatch-rum-config` when the document turns `interactive`, the point at which `enableOpenMarks` inserts one and before the app's module reads it.
It installs no route and changes no clock, poll cadence or frame rule.
Each measured update's `readSetup.rum` records each page's RUM as the frame pump pauses for the release: whether the configuration is on the page (`config`) and whether the SDK has loaded (`sdk`, `window.DD_RUM`).
A pair whose pages differ there, or that records no RUM state, is `comparative proof unavailable`, in the reply pairs and the corrected selected-conversation proof alike (`pairDeliveryDifferences` in `inbox-thread-parity-compare.ts`).
The rows that read the app's real `DD_RUM.addAction` mark keep RUM: each `the candidate client handles the base server's window after …` row loads one candidate page from A, with A's RUM configuration, and compares no second page.

The retention row launches two independent Chromium headless-shell browsers with `--run-all-compositor-stages-before-draw`, one controlled target and GPU process per side.
A shared GPU controller rejects overlapping external frame requests from separate targets.
Each target is created with `Target.createTarget(enableBeginFrameControl: true)`.
Both browsers also get `--disable-blink-features=CompositeBGColorAnimation,CompositeClipPathAnimation`, so a background-color or clip-path animation runs on the main thread rather than as a compositor paint worklet.
Under frame control such a compositor animation asks for an impl-side invalidation tree on every commit, and Chromium's headless scheduler then deadlocks on a frame in which that tree and a main-frame commit both land: the frame command is never answered ("Another frame is pending").
Both builds get the same flags.
Both sides share a harness release and identical commanded `HeadlessExperimental.beginFrame` indices and ticks; their actual in-page receipts are recorded separately.
The interval reported to each compositor is 1,000/60 ms.
Each pair's paint frame count starts at that common release; recording a receipt never moves this origin.
Frame commands wait for both native completions; records retain each command time, completion time, renderer `Performance.Timestamp` sample taken after completion, PNG hash and witness pixel.
Slow capture/completion is therefore visible in the evidence; the tick count is not a wall-clock deadline.
The retention row holds each page's first agent read mark with a `page.route` until both are checked, then removes both routes before the draft, so refresh and withdrawal run with no route on either page.
The rename update holds the registry answer inside each page's own `fetch` (`installRegistryHold`, installed before navigation and before the pair observer on both pages, armed by `registryResponsePair`): a read of the session's registry row goes to the network as usual, the first answer naming the new title waits in the page, and one `page.evaluate` per page, started together, hands both to their apps at the common release; no other request is touched and no `page.route` is installed.
The calibration's rename uses the same hold.
For every measured update, `native-paint-stages.json` records each page's Playwright routes as `<update>/routes-at-release` and `<update>/routes-after-measure`: `page` and `context` count request routes, read from Playwright's own route lists, and `webSockets` counts socket routes, which pause no request.
A nonzero `page` or `context` count means every request of that page went through Playwright's interception during that update.
The same MutationObserver code on both pages changes a red witness to green in the microtask that first sees the complete expected state and a visible changed element.
Every measured update attaches before/paint PNG crops of that element and requires changed pixels in the witness frame.
Unsupported control or missing PNGs fails with `comparative proof unavailable`; there is no DOM/rAF fallback.
The live loop reconstructs only the PNG prefix needed for the exact green pixel at (2,2), including its preceding-row and filter dependencies.
After the live measurement stops, the full decoder checks every sampled PNG, including the baseline and every negative frame, against that prefix result.
Any mismatch or unsupported image makes the instrument unavailable; no later winning frame is selected instead.
Raw baseline and frame PNGs, their hashes and `<update>-native-samples.json` are retained; its status stays `unverified` if full verification fails.
Full reconstruction and crop work occur after the live measurement window.
The offline check is:

```bash
bun e2e/acceptance/inbox-thread-native-paint-check.ts \
  --out "${TMPDIR:-/tmp}/native-png-equivalence.json" <retained-PNG-or-directory>...
```

The report records every input path, SHA-256, dimensions, witness result and error, including non-green and unsupported inputs.
`native-paint-stages.json` records each setup stage, the first frame, any failed frame and cleanup.
A failure names the stages still waiting and the last protocol answer.
A setup frame that gets no answer within its bound ends the setup frame pump, and every later setup step of that row fails at once with `comparative proof unavailable: <side> beginFrame-<N> no answer`: a page waiting for animation frames cannot pass while no frame is commanded, and the row is a failure, never a pass.
CDP calls have a 5-second diagnostic bound; page setup, witness reads, event delivery and cleanup also have named bounds.
These limits stop an unavailable instrument; they are not product update deadlines.
A crashed comparison is unavailable evidence, not a product latency result.
The retention row has a 120-second observation budget and calibration has a separate 450-second budget, with bounded cleanup outside those budgets.

In the identical-build calibration and identical-build probes, both pages must finish their conversation reads and leave the app's minimum refetch interval before the common release.
Their pages open one after the other, and the wait keeps that harness order from leaving the two refreshes in different refetch states.
That setup tracks conversation requests from before navigation, waits until each side's last observed request start is at least that interval old, and makes the pair unavailable when a read restarts during baseline capture.
It changes no page clock, poll cadence or refresh policy.
The candidate/base rows release on their own schedule with no such wait, so a refetch interval that the candidate's own query cadence leaves running stays in the comparison.
Every measured update records `readSetup`: its `readStart` (`quiescent` or `scheduled`) and both sides' request paths, timing phases, answering process and in-flight count at release.
`observations.selected` and `observations.control` retain the actual row pointer/keyboard/click timestamps, API fetch-call history, event receipts and timer registration/firing times.
A websocket application's `receipt` names the observed event IDs and their last in-page receipt; a registry application's receipt names the in-page fetch-promise callback for the matching title-bearing answer.
Missing receipts are null and fail the check; release or hold forwarding timestamps cannot fill them.
`fetchFulfilledAt` is the JavaScript fetch-promise callback, not the browser's `responseStartAt`.
Request-to-responseStart intervals include transport and response-path work, not isolated server execution time.
Registry `requestedAt`, `arrivedAt` and `forwardedAt` are page-clock times in the page's registry hold: the app's call, the answer's parsed arrival, and the hand-over of the answer to the app's fetch promise; the page's receipt is the observer's callback on that promise.

The protocol contract is in Playwright's `playwright-core/types/protocol.d.ts`, `HeadlessExperimental.beginFrame` and `Target.createTarget`: beginFrame returns after completion and captures the resulting frame; target control requires headless shell.
See also <https://chromedevtools.github.io/devtools-protocol/tot/HeadlessExperimental/#method-beginFrame>.
The installed `playwright-core/browsers.json` names the pinned Chromium version; the snapshot records the actual `Browser.getVersion` result and launch flags.

One pair never decides whether the candidate paints later: two identical builds paint the same update a frame apart in some pairs.
The two-build rule judges a launch of pairs instead.
Each pair counts as its cell of the scoring table below says.
For each compared update kind, a one-sided Fisher exact test compares the candidate/base count of pairs counted later with the base/base count of the same launch.
Holm's correction runs across the fixed list of update kinds at a family level of 0.05.
The candidate fails a kind whose test Holm's correction rejects: its page paints that update later than an identical build does by chance.
Candidate/candidate frames are counted and decide nothing.
A pair's content is judged once both pages have settled, while its frames stay those of its first paint.
A second family of the same tests holds the candidate to base/base's rate of pairs whose pages drew different content in the frame both had painted in.

### Scoring each pair

The judge reads each pair's state from its record (`pairState` in `e2e/acceptance/inbox-thread-parity-judge.ts`).
The state and the pairing the pair ran in name one cell of `SCORING`, which this table repeats.
A pair is in the first state of the table, read from the top, that holds.
"Later" and "not later" count in the pairing's frame count, "excluded" leaves the count, "fail" fails the candidate's kind, and "no pass" makes the run no pass at the verdict step named.
"Cap" counts the pair toward both caps: more than 2% of a pairing's pairs over the run, or more than 5% of one kind's, makes the run no pass.

A pair's content is read once both pages have settled: no API read in flight on either page, none for 1.2 seconds, and at least 3 seconds since the release (`readsSettled` in `e2e/inbox-thread-pair-observations.ts`).
The reads counted are each page's API GETs and its `/auth/whoami` reads, from which an ask's turn line names its reader.
The read of the content itself, its turns, conversation or session name, counts the page's reads in flight in the same evaluate, and is made again while any is, up to the bound (`readQuietly`).
The agent registry poll's reads (`GET /api/v1/agents` and `/api/v1/agents/states`, `REGISTRY_POLL_PATHS`) are the one exception to the 1.2 seconds: the retention row's pages start one every second, so their end does not restart the quiet time, though one in flight still keeps a page from settling.
The poll is also the read that carries a rename, so in the retention row each page must have applied a registry poll answer whose request started after the release and that landed before its content was read (`freshRegistryAnswer`); a page with none has no usable answer, and the pair is **unsettled**.
A reply pair's content before the change is read the same way, once the reads have settled, except that no release comes before it: its wait has no 3-second floor, and its 15-second bound runs from the wait's start (`beforeSettledMs`).
A pair whose pages have not settled 15 seconds after the release, or before the change 15 seconds after that wait's start, has no usable answer and is **unsettled**, as is a pair whose record lacks either settle time.
The settle decides only when content is read; it moves no frame.

| State | candidate/base | base/base | candidate/candidate | delay control | seeded chosen | seeded unchosen |
| --- | --- | --- | --- | --- | --- | --- |
| no record | later, cap | excluded, cap | excluded, cap | excluded, cap | no pass (instrument) | excluded, cap |
| hook count wrong | no pass (harness) | no pass (harness) | no pass (harness) | no pass (instrument) | no pass (instrument) | no pass (instrument) |
| content differs | fail | no pass (harness) | fail | excluded, cap | no pass (instrument) | excluded, cap |
| unpainted, content differs | fail | no pass (harness) | fail | excluded, cap | no pass (instrument) | excluded, cap |
| unsettled | later, cap | excluded, cap | excluded, cap | excluded, cap | no pass (instrument) | excluded, cap |
| oracle unread | later, cap | excluded, cap | excluded, cap | excluded, cap | no pass (instrument) | excluded, cap |
| crash after read | later, cap | excluded, cap | excluded, cap | excluded, cap | no pass (instrument) | excluded, cap |
| paint not captured | later, cap | excluded, cap | excluded, cap | excluded, cap | no pass (instrument) | excluded, cap |
| check failed | later, cap | excluded, cap | excluded, cap | excluded, cap | no pass (instrument) | excluded, cap |
| later by one frame | later | later | later | later | later, exact lag | later |
| later by two or more frames | later | later | later | later | later, record-only count | later |
| not later | not later | not later | not later | not later | not later | not later |

The states:

- **no record:** the run recorded no pair: a crash or error before the drawn state was read, or a run or block that never ran.

- **hook count wrong:** the hook's own count on either page disagrees with the build and the seed.

- **content differs:** both pages painted, and their drawn states, read once the pages settled, differ, or a drawn state the pair's row read after its pairs differs.

- **unpainted, content differs:** a page never painted the change, and the drawn states read once the pages settled differ, the expected change being absent.

- **unsettled:** the pages' reads did not settle within 15 seconds of the release, or, for a reply pair, within 15 seconds of the start of the wait before the change, or a retention page applied no registry poll answer requested after the release before its content was read, so the pair's content is not judged.

- **oracle unread:** the drawn state was read, but the frozen oracle's read, at the pair's stage or at a stage of the pair's row, holds no answer to compare the page with, by its reader's column of the oracle table below; at the pair's own stage, an oracle message with no rendered words holds none too, unless the page drew another difference from the oracle, which makes the pair **content differs**.

- **crash after read:** a step after the drawn state was read failed, such as the control page's stage read after the selected page's, and the drawn states read are equal.

- **paint not captured:** the drawn states are equal, but a page's first paint of the change fell outside the capture.

- **check failed:** both pages painted the same content, but a delivery, setup or paint-evidence check, or a check of the pair's row after its pairs, failed, so the frames are no answer.

- **later by one frame**, **later by two or more frames** and **not later:** both pages painted the same content with every check passing, and the selected page painted that many frames after its partner, or in the same or an earlier frame.
  Pages that drew different content in the frame both had painted in, and the same content once settled, are scored this way too; only the witness safeguard below reads that difference.

The frozen oracle's read holds an answer to compare the page with only where every row of its reader's column holds (`oracleHoldsAnswer` in `e2e/acceptance/inbox-thread-parity-compare.ts`).
The selecting reader's stages are selected, read, edit-refused, refresh, withdrawn and registry-updated; the other reader's is other-reader.
Bob, the other reader, is not admitted, so his answered, unadmitted read is the answer his page is compared with, and his page must draw nothing.

| The read | The selecting reader's stages | The other reader's stage |
| --- | --- | --- |
| Conversation | for this conversation | for this conversation |
| Reader | for the selecting reader | for a reader other than the selecting reader |
| Admission | admitted | admitted or not admitted |
| Answer | answered (200) | answered (200), or refused or failed with no messages |
| Root | its first message is the root | its first message is the root, where admitted and answered |

"Seeded chosen" is a pair of the positive control's kind whose index its seed chose, and "seeded unchosen" every other positive-control pair.
The cells follow these rules:

- A pair with no usable answer counts as later in candidate/base, so a candidate that never paints cannot drop out.

- In base/base it leaves the count, so it cannot raise the bar the candidate is tested against.

- In both controls it also leaves the count, so a control fails only on frames it drew later.

- It counts toward the caps in every pairing, candidate/candidate included; a chosen seeded pair carries no cap, since it ends the run instead.

- Content is judged wherever the drawn state was read, whether or not each page painted the change.

- In base/base a pair whose content differs is a fault of the harness, and the run is no pass before any other verdict.

- In candidate/base or candidate/candidate it fails the candidate for that kind, since matching the base's content is required, and content that varies between two copies of the candidate depends on timing.

- In the full-frame control, and in the seeded control's unchosen pairs, it leaves the count and counts toward that control's caps, as a pair with no usable answer does.

- A chosen seeded pair is the control's evidence of power, so a chosen pair that is not a clean frame measurement makes the run no pass and carries no cap, whether it has no usable answer or its content differs.

- A crash or error before the drawn state was read leaves no record of the pair, so it is scored as no record: the harness records a pair's content only once its drawn state was read.

- The hook's own count makes the delayed pairs exactly the posted list.

- The judge reads it on both pages: a held draw on the selected page in each delay-control pair of its kind and each chosen pair, and none anywhere else, the partner page included.

- The harness sets each page's count to 0 before each update, so each count is that update's own.

- A count the build and the seed do not explain is a build fault in the candidate's pairings, as a candidate bundle holding the hook's markers is, and a control that does not do what it claims in the controls' pairings.

- One frame later and two or more frames later both count as later; the seeded control's chosen pairs keep the two apart for the exact-lag share and its record-only count.

The witness safeguard keeps a difference that only lasts until the pages settle from hiding behind the settle.
Each pair whose two pages both painted the change records whether they drew different content in the frame in which both had painted it, read before they settled; a pair with a page that never painted records no witness.
For each kind, a one-sided Fisher exact test compares candidate/base's count of such pairs with base/base's, over every pair that recorded that frame, whatever its state.
Holm's correction runs across the same fixed kind list, as a family of its own, at the witness family level of 0.01, while the frame tests stay at 0.05.
Joining the frame tests' family would lower each of their thresholds after the list and the level were fixed, and the controls show the frame test's power at those thresholds.
The candidate fails a kind whose witness test Holm's correction rejects; candidate/candidate's count decides nothing.
A kind none of whose candidate/base pairs, or none of whose base/base pairs, recorded that frame gives its test nothing to read, so the run is no pass.

The verdict is that of the first of these steps that finds anything, and the report lists every finding of every step (`VERDICT_STEPS`):

1. **Harness, no pass:** a base/base pair whose content differs, a hook count wrong in the candidate's pairings, a block whose other reader's page or edit attempt reached another build than its selected seat's, or a build record that is missing, of another ref, shows the hook in the candidate's bundle, lacks a control's own markers, or differs between Jobs.

2. **Content, fail:** a candidate/base or candidate/candidate pair whose content differs.

3. **Instrument, no pass:** another pair count than the fixed one, a control that does not fail its kind, a control pair in a no-pass cell, an exact-lag share below the fixed floor, a cap exceeded, a block whose records the summary refused, a block that started but stored no `pairs.json`, a block its Job never started because the Job stopped after recording its builds, a block that exited non-zero with no failure recorded in its pairs, a pair of a kind its arm does not run, or a kind whose candidate/base or base/base pairs recorded no frame both pages had painted in.

4. **Frames, fail:** a kind the candidate paints later than base/base beyond Holm's correction.

5. **Witness, fail:** a kind whose candidate/base pages drew different content in the frame both had painted in more often than base/base's, beyond the witness family's correction.

6. **Seats, no pass:** a pairing not balanced by seat where base/base's position effect is beyond chance.

The launch's own rules are these steps, not pair states, since none of them belongs to one pair.

### Recording each pair

A pair's content result is recorded with the pair: the thread before and after the change, a retired document against its oracle in candidate/base and candidate/candidate, and the name drawn for a renamed session, each read once the pages settled.
Each pair also records `settledMs`, how long after the release the reads settled, null where they did not within 15 seconds, and, where both pages painted, `witness`, each page's turns, or for a retention pair each page's drawn conversation and name, in the frame both had painted in.
A retention pair records each page's registry poll answer as `registryAnswers`: when its request started and when it landed, or null where no answer requested after the release landed before the content read.
For refresh, withdrawal and rename, the retention proof's stage after each update, read on both pages, writes where a page's drawn conversation differs from the frozen oracle into that pair's record as `mismatch` for the selected page and `controlMismatch` for its partner.
A stage that disagrees with no drawn difference records the oracle's failure as `oracleFailure` instead, and the row goes on.
A retention pair enters the record once its selected page's stage was read, and the row writes its record even when a later step fails, so the content result is never lost as a crash.
In a retention row, a failure after its first pair was recorded (a later update's included), a failed cleanup of its pages, and a record written before the row finished are each a check of every recorded pair of the row, so none of them is scored as measured.
A reply row keeps the pairs it measured before an update that fails.
Where the control page's stage read then fails, the pair keeps the selected page's content result, records the error as `crashedAfterRead`, and the row ends.
A reply pair whose step after the drawn read fails, such as the retired oracle after the change or the stored reply's check, keeps its content result and records the error as `crashedAfterRead`.
A page that drew no name for a renamed session records an empty name, which differs from its partner's name.
A row's own checks after its pairs are recorded on each of its records as `row`, and the judge reads them on each pair.
The selected, read and edit-refused stages must agree with the oracle before any pair is measured, so a failure there ends the row with no record of its pairs.
Each other failure of a stage the row read (the proof's own stages, the other reader's stage) goes by that stage's frozen oracle read: where it holds no answer to compare the page with, the failure is the pair's oracle failure, as **oracle unread** defines it; where it holds one, a drawn state that differs is content, and any other failure is a check, the drawn reader and an oracle message with no rendered words included.
The selected page's draft, caret and fold, where they changed, are content; a reload, a scoped read, the oracle's source, a read mark that left a page and a failed cleanup are checks.
The other reader opens the conversation the selected page shows, on the selected page's build, and the edit attempt goes to the selected page's server on that conversation, so base/base reads both on the base and each pairing judges its own builds.
The row reads the entry chunk the other reader's page loaded and the process that answered the edit attempt; where either is not the selected build's own, that is a check of every pair of the row, and the judge makes its block a harness no pass that names both.
A block whose records the summary cannot read or summarize writes them as refused, so the judge tells it apart from a block that never ran.
A Job stores each block's `started.json` before the block runs, so a block whose `pairs.json` was lost is told apart from one that never ran too.

### Fixed inputs and controls

The kind list, each pairing's pair count, the family level, the witness family level, both caps and the positive control's rate, seed and exact-lag share are fixed before the launch in `e2e/acceptance/inbox-thread-parity-launch.json`.
The file holds 450 candidate/base, base/base and positive-control pairs, and 90 full-frame delay control and candidate/candidate pairs.
A kind added after the counts are seen does not enter the correction.
The launcher runs only the file whose sha256 its `--expect-sha256` names, so the file posted before a launch cannot change after it.
Two controls run in the same launch, against the same base/base counts and under the same correction.
The candidate is the head under test built as production builds it, stamped with its commit, with no hook in its bundle.
Each control is that head with only its hook turned on at build time.
The full-frame delay control is built with `DISPATCH_E2E_DELAYED_EVENT=message.withdrawn` (`web/vite.config.ts`), and it must fail the withdrawal update.
It draws the Agent thread with the update that live event brings one animation frame after the update lands (`web/src/lib/e2e-delay.ts`), so the delay falls on the drawing step and no read or round trip can absorb it.
The positive control is built to draw the refresh update one frame late in one pair of each `1 / rate`, the one its seed picks from the pair's index in the launch (`web/src/lib/seeded-delay.ts`), and it must fail the refresh update.
The launcher writes and prints the seed and the chosen pair indices before the Jobs start, so they can be posted.
The hook counts each draw it holds in the page's `__dispatchE2EDelays`, and the harness records that count for every update.
If fewer than three quarters of all the chosen pairs (the fixed `exactLagShare`, 0.75) are later by one frame, the hook did not produce the claimed lag, and the run is no pass.
The report lists each chosen pair with the hook's count, its frame difference from the base and its state, and the share of chosen pairs that painted exactly one frame later.
It also counts the chosen pairs later by two or more frames; that count decides nothing.
If either control does not fail its kind, the run is no pass, and the pair count is not raised to get one.
Each Job records each bundle's digest, the frozen base server's sha256, each hook's commit, sources and build settings, and which of the hook's marker strings each bundle holds.
A candidate bundle holding a marker, a control bundle lacking its own, or Jobs that built different bundles make the run no pass.
Each pairing puts each page in the first browser in half its pairs.
The first browser is the one launched first, and its page also gets each frame command, the paired press and the held update's release first.
The judge records base/base's position effect, and a pairing that is not balanced by seat passes only where that effect is within chance.
There is no one-frame allowance, averaging or majority rule beyond this test.

### The rows and their calibration

The separate opt-in calibration below measures the instrument on five independent fixtures on frozen B/B as reader Alice; it is a diagnostic and decides nothing.
The selected-conversation calibration keeps separate conversations in B's list window and exercises refresh, withdrawal and rename (15 pairs).
The reply matrix has 34 add/edit/delete pairs, with additions only for Agent conversations; together with the four selected-conversation updates (refresh, withdrawal, rename and a reply) it gives 38 native-paint comparisons.
Its five-fixture calibration has 170 reply pairs, plus the 15 selected-conversation pairs.
The `decision-reply` fixture uses the answered decision's actual Reply row through `AskThreadPane` → `ThreadDocumentBody` → `DocumentPane` and the block-framed compact footer.
It is not the thread-only answered-ask presentation.
For the document-hosted kinds (`decision`, `decision-reply` and `retired-decision`), both pages open the thread's earlier-replies fold with a real click before the measured write.
Their reply list stays where placement put it until a reader acts, so without that click the witness's scroll does not bring the added reply into view on either build.
On both pages of every reply pair, an init script in the page's own `fetch` holds each read-mark write (a non-GET of `/api/v1/me/threads/{id}/read`, `/api/v1/me/inbox/read`, `/api/v1/me/documents/{id}/read` or `/api/v1/me/agents/{session_id}/state`) until its signal aborts, so the reader's marks stay as seeded; every other request goes to the browser untouched.
No `page.route` is installed there: with one, Playwright pauses every request of the page until the browser's UI thread hands it over, and that thread also encodes each frame capture, so a slow capture on one side delays that side's reads.
`native-paint-stages.json` records each page's held marks as `<kind>/<fixture>/<side>/held-read-marks`, and the row fails with `a read mark left a reply-pair page` if either page sends one.
`DISPATCH_E2E_THREAD_SEND_READ_MARKS=1` removes the hold and is that check's negative control: the row must then fail.
Before the measured update, each reply-pair page waits until it holds its reader's identity: an answered `/auth/whoami` and none in flight.
An ask's turn line names whom it waits on from that identity, so a page that read the thread before its identity landed draws different text from its partner.
That wait is setup on both pages before the measured update, not part of it, so both builds are treated the same.

For `retired-decision`, the candidate opens the actual document retired by the seed's pre-mortem conversion.
Frozen B opens a separate, real, unretired decision with the same open/unanswered state, question, options, reader, reply bodies and targets, and read-through state.
Session-authored mutations keep the open question waiting on its person (`comment_create.go:askReplyTurn`); the same author makes its permitted corrections on both threads.
Each update makes two real server writes and holds both pages' corresponding live events until the common release.
The live B surface supplies relative timing only, never expected retired content or permissions.
The claim is that the retired candidate applies these matched permitted mutations no later than frozen B applies them to the live control; this proves neither a retired-base opening nor the original press's 200 ms budget.
The retired-key B/B calibration opens only the real live control on both pages and is labelled `live-control-calibration`; it cannot discharge the retired result check.

`inbox-thread-retired.ts` independently reads the actual retired ask, its current document and served block, issue and Inbox membership as Alice from frozen B, retaining the full acting-reader answer.
It combines those reads with the stored retirement, the ask node's latest invalid-reason tuple and the registered schema versions.
A successful frozen text read bounds the document's required schema by that frozen version; the check requires the registered versions to agree and applies `schemaFleet.admits` to the page's recorded schema inputs.
Unknown, invalid, copied, inaccessible, closed or schema-read-only facts grant no controls and fail this fixture.
The candidate's observed readiness must independently match the retirement admission and selected block.
Question/options/state, complete expanded reply membership and order, body text and edited/deleted marks, primary action and composer choice are checked before and after updates.
The final retired menu census must match its owning rules and exclude Rewrite.
The helper records the exact frozen/server/editor rule paths; neither the live control nor candidate output supplies the expected question, replies or actions.
`proof-retired-missing-content`, `proof-retired-stale-content`, `proof-retired-actions` and `proof-retired-empty-control` mutate the actual retired proof and must fail.
`proof-missing-reply-pair` is the executable negative control for the reply proof's coverage.
`paint-calibration.json` preserves every pair, including incomplete observations, signed frame deltas, rejection counts and min/median/max per kind.
Any later or incomplete pair sets `summary.comparativeProofAvailable=false`: this is an instrument diagnostic, not a product pass or failure.
It has no retries and does not change the two-build rule.

The stale-response rows fetch and buffer the real old answer before changing state, then fulfill it after the newer selected result.
The old list must contain the selected root, older content and unread/New state before the eligible marks.
Record every subsequent DOM state as well as requestAnimationFrame observations: a temporary old-state overwrite still fails.
The rows also retain the draft, focus/caret, fold and selection and send the kept draft to check its stored parent and delivery target.

Capture conversation request paths, parameters and returned root/member IDs through these steps.
Extra pages, larger limits and unrelated hydration fail even if the final visible window is unchanged.
Ordinary reads must match a window read independently from B.
Pair this wire check with the Go statement/EXPLAIN scale check for server selection/hydration.
The reader rows attach redacted owner-list and focused-read responses.
They compare the same reader's status, seeded objects, focused reply-block fields and rendered Inbox outcome after project visibility changes.
A base refusal must remain a refusal; candidate-only exposure or loss fails.
They do not define private-project policy from a successful base response.
SQL deletion fixtures establish read parity, not live propagation.
Run the document-stage check beside this driver for document readiness, failed document/facts reads, missing blocks/anchors, placement and interaction continuity.

Build and run in CI or a build Job, never in an issue pod.
Run the same spec and fixture at the frozen base, the commit `DISPATCH_E2E_THREAD_BASE` names, plus only this harness and test-only hooks, and at the candidate.
The branch carrying this check must be present in both checkouts; it changes no product code.
Set `DISPATCH_E2E_THREAD_PARITY_BUILD=base` for the frozen base recording and `DISPATCH_E2E_THREAD_PARITY_BUILD=candidate` for the candidate.
The base records only completed results, while the candidate records both open stages.
From `packages/dispatch`, after installing dependencies, run the base first and keep its output directory, then the candidate with that directory and the frozen base's commit.
The browser and PostgreSQL come from `e2e/acceptance/browser-stack.sh`, as for the press and the old-client commands below:

```bash
bash e2e/acceptance/browser-stack.sh "${TMPDIR:-/work/tmp}/browser-stack.env" &&
  . "${TMPDIR:-/work/tmp}/browser-stack.env" &&
  bun run build:contracts && NODE_OPTIONS=--max-old-space-size=6144 bun run build:web &&
  DISPATCH_E2E_THREAD_PARITY_BUILD=candidate \
  DISPATCH_E2E_THREAD_PARITY_BASE_RESULTS=<the base run's output directory> \
  DISPATCH_E2E_THREAD_PARITY_FROZEN_BASE=<the commit the base run's checkout stood at> \
  bunx playwright test \
    --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
    --output /work/out/results e2e/inbox-thread-parity.e2e.ts
```

For the narrow capture check, add `--grep '(decision|document-comment|unanchored-document-comment):'`.
Use the same filter in both builds, replacing `candidate` with `base` for the frozen base.
Compare a narrow run with `--kinds=decision,document-comment,unanchored-document-comment`, the kinds its filter recorded: the comparison then needs those kinds alone, and still fails one of them that neither recording holds.
The `R4:` row's base run also writes `r4-base-reopen.json`: the base checkout's commit (`git rev-parse HEAD`), the spec file's sha256, the Chromium version and the viewport at the sampled reopen, the turn at the column's top in the reopened thread's first placed frame, its distance below the column's top, the read marks after the thread's first open, and each of the thread's tables by its sideways offset once the reopen settled, which the candidate's must equal.
The candidate's `R4:` row reads it from the directory that `DISPATCH_E2E_THREAD_PARITY_BASE_RESULTS` names, which must hold exactly one such file, and holds the record's commit to `DISPATCH_E2E_THREAD_PARITY_FROZEN_BASE`, which names the commit the base run's checkout stood at, and its spec file, Chromium and viewport to the candidate run's own; without either variable, or against a record that differs, the row cannot decide.

Each row writes and attaches `parity.json` under its own Playwright output directory.
Generated fixture IDs, including the document owner, use stable aliases in these snapshots.
Keep the complete output directory from each build.
The comparison reads either one JSON file or all `parity.json` files recursively under a directory:

```bash
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> <candidate-results> \
  --correction=selected-agent-current --selected-proof=<two-build-results>
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> <base-results> --base
```

The comparison exits 1 on a content, order, fold, mark, quote, action, read-set or access difference, a pair whose delivery or native paint evidence fails its checks, or a kind it needs that neither recording holds: each kind whose base completes an open, or each kind `--kinds=<kind>,...` names.
Whether an update paints later is the two-build judge's question, below.
It exits 2 on missing or malformed input; where it holds a frozen oracle read to the base, as `--selected-proof` does, an unset or malformed `DISPATCH_E2E_THREAD_BASE` is such input.
A base recording holding an intermediate mark-stage surface is rejected.
The only content exceptions are the selected legacy subtree's recovered turns and its resulting normal fold, and reply-block fields equal to that reader's focused API answer.
The legacy expectation comes from the base's expanded canonical thread under the legacy row's read mark.
A reference that changes an already drawn turn is rejected; it admits no ancestor or other branch.

For each negative control, run the comparison with `--control=<name> <output.json>` after the two input paths.
This writes the faulty candidate snapshot and must exit 1.
The names are `drop-descendant`, `drop-answer`, `other-branch`, `reader-excerpt`, `own-refresh`, `missing-action`, `forbidden-action`, `mount-read`, `wrong-read-set` and `failed-read`.
`missing-action`, `forbidden-action`, `mount-read`, `wrong-read-set` and `failed-read` also take a kind, `--control=<name>:<kind>`, and then change that kind's record alone.
Each control changes only its named evidence; the unit tests run all ten without a browser.
Use the base-derived expected candidate for controls before a candidate recording exists; that generated input is control data, never candidate evidence.

```bash
controls="$(mktemp -d "${TMPDIR:-/tmp}/inbox-parity-controls.XXXXXX")"
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> <base-results> \
  --expected-candidate "$controls/expected.json"
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> "$controls/expected.json" \
  --control=drop-descendant "$controls/drop-descendant.json"
```

Repeat the last command with each name above.
Each must report its named difference and exit 1.
Do not use the generated expected snapshot as a candidate run.

The correction's controls take the single-build candidate results and the paired proof artifacts.
Each must exit 1.
The controls are `selected-blank`, `selected-stale`, `selected-withdrawn`, `selected-deleted`, `selected-access` (403), `selected-not-found` (404), `selected-unavailable` (503), `selected-reader`, `selected-other-conversation`, `selected-cross-reader`, `proof-oracle` (the same wrong answer from candidate code), `proof-extra-page`, `proof-larger-limit`, `proof-unrelated-read`, `proof-stale-selected` and `proof-stale-list`.

```bash
bun e2e/acceptance/inbox-thread-parity-compare.ts <base-results> <candidate-results> \
  --correction=selected-agent-current --selected-proof=<two-build-results> \
  --control=proof-oracle "$controls/proof-oracle.json"
```

For old-client compatibility and the frozen selected-conversation proof, build the frozen base and give both its binary and web bundle to the two-process harness, with `DISPATCH_E2E_THREAD_BASE` exported: each row holds B's `COMMIT` file and every frozen oracle read to it, and fails naming it where it is unset or no 40-hex commit.
Run from the repository root in the same build Job, with the base's ancestor chain and the release-floor tag in the checkout.
A checkout without that tag fetches it from the GitHub remote before the build: `git fetch --filter=blob:none <github-remote> tag legion-envoy-v30.11.0`.
In a build Job each web bundle's build needs more than node's default heap, so the commands set it.
The browser and PostgreSQL come from `e2e/acceptance/browser-stack.sh`, as for the press: the build service's image has neither, and a ref without `.github/ci-images.yaml` takes no `--browser`.

```bash
export NODE_OPTIONS=--max-old-space-size=6144
export DISPATCH_E2E_THREAD_BASE=<build B's commit, the base the run's refs name>
packages/envoy/scripts/build-dispatch-build.sh \
  --commit "$DISPATCH_E2E_THREAD_BASE" --out "${TMPDIR:-/work/tmp}/base-dispatch"
cd packages/dispatch
bash e2e/acceptance/browser-stack.sh "${TMPDIR:-/work/tmp}/browser-stack.env" &&
  . "${TMPDIR:-/work/tmp}/browser-stack.env"
DISPATCH_E2E_RUM_FIXTURE=1 \
  DISPATCH_E2E_BINARY_B="${TMPDIR:-/work/tmp}/base-dispatch/envoy-dispatch" \
  DISPATCH_E2E_WEB_DIST_B="${TMPDIR:-/work/tmp}/base-dispatch/web" \
  bun run e2e:multiprocess -- inbox-thread-old-client.multiprocess \
    --project=chromium --workers=1 --retries=0 --output /work/out/old-client
```

To run only the native-paint rows, add `--grep 'frozen oracle, scoped reads and equal-delivery updates'` to the command above.
Start with the one-pair probe below, in place of the final command above.
It opens two independent frozen-B conversations and measures one real refresh with the same frame comparator.
A missing/incomplete paint or rejected identical-build pair fails this probe, with its stage evidence saved.
This does not reduce the five-fixture calibration.

```bash
DISPATCH_E2E_THREAD_PAINT_PROBE=1 DISPATCH_E2E_RUM_FIXTURE=1 \
  DISPATCH_E2E_BINARY_B="${TMPDIR:-/work/tmp}/base-dispatch/envoy-dispatch" \
  DISPATCH_E2E_WEB_DIST_B="${TMPDIR:-/work/tmp}/base-dispatch/web" \
  bun run e2e:multiprocess -- inbox-thread-old-client.multiprocess \
    --project=chromium --workers=1 --retries=0 \
    --grep 'one-pair native-paint refresh probe' --output /work/out/probe
```

For the predeclared identical-build calibration, use the same frozen B inputs and replace
the final command with:

```bash
DISPATCH_E2E_THREAD_PAINT_CALIBRATION=1 DISPATCH_E2E_RUM_FIXTURE=1 \
  DISPATCH_E2E_BINARY_B="${TMPDIR:-/work/tmp}/base-dispatch/envoy-dispatch" \
  DISPATCH_E2E_WEB_DIST_B="${TMPDIR:-/work/tmp}/base-dispatch/web" \
  bun run e2e:multiprocess -- inbox-thread-old-client.multiprocess \
    --project=chromium --workers=1 --retries=0 \
    --grep 'identical-build native-paint calibration' --output /work/out/calibration
```

With `DISPATCH_E2E_THREAD_PAINT_CENSUS=1`, each selected-conversation update and each reply-pair update also attaches `<update>-element-timing-census.json`.
For each page, from witness installation to the measured paint, it lists every pane mutation that adds, removes or sets an `elementtiming` element, and the `elementtiming` elements of the changed turn (a selected-conversation update) or of the changed thread (a reply pair) at the end.
No verdict reads it: it shows which elements an update that is not an open added, removed or tagged, long after the open completed.

With `DISPATCH_E2E_THREAD_PAINT_TRACE=1`, the selected-conversation retention row traces each side's browser from its draft step until its first measured update completes, or until the row fails, and attaches `retention-trace-selected.json.gz` and `retention-trace-control.json.gz`.
Each reply-pair update is traced the same way, from before its write until its measurement ends, as `<update>-trace-selected.json.gz` and `<update>-trace-control.json.gz`.
Chromium stops recording when its 64 MiB trace buffer fills.
The traces include V8's sampled JavaScript stacks (`disabled-by-default-v8.cpu_profiler`).
Each reply-pair update also attaches `<update>-read-timing.json`: for every API read either page starts after the release, Playwright's request timing, the page's own Resource Timing phases (`fetchStart`, `connectStart`, `connectEnd`, `requestStart`, `responseStart`, `responseEnd`, matched by URL and start), the proxy's attribution, the `X-Dispatch-E2E-Process` pin, and how many of the page's fetches were open when the app called it, together with the reads still open when recording began.
A wait before `requestStart` is the browser's own queue (six connections per origin over HTTP/1.1); a wait after it is the proxy's or the server's.
With either `DISPATCH_E2E_THREAD_PAINT_TRACE=1` or `DISPATCH_E2E_THREAD_PAINT_CENSUS=1`, so that a run can keep them without the trace's load, each reply-pair update also attaches `<update>-scroll-census.json` and `<update>-react-commits.json`, and the row copies each build's scripts (`assets/*.js`) and hidden source maps (`source-maps/*.js.map`, where the build's `hiddenSourceMaps` writes them beside `assets/`) into `source-maps/a/` and `source-maps/b/` of its output, so script positions can be named offline.
The scroll census is recorded on both pages from just before the witness's install until the measurement ends.
It holds the pane scroller's position and top turn at the install, at every witness read (one per commanded frame) and at the end, every scroll event inside the pane with the turn then at its top, and every `scrollIntoView`, `scrollTo`, `scroll`, `scrollBy` or `scrollTop` write on an element inside the pane with its caller's stack; when the measurement fails, it also holds each side's last witness state.
The React commit census is recorded on both pages from before the write until the measurement ends, through a React DevTools hook installed before navigation, which production React calls at every commit.
For each commit it lists the components that rendered or mounted, with their key and id-like props; a component is named by its minified name and the start of its function's source, which the copied source maps name.
These records, and the trace's sampled stacks, add work to both pages, so a recorded run's timings are evidence of where time goes, not a result.
No verdict reads the traces, the read timing or the censuses: they show why a native frame command got no answer, where a later read spent its time, what moved the pane and what rendered.

For the old-client rows, `dispatch-e2e-page=b` takes each page and asset from the frozen base, and `dispatch-e2e-api=a` takes its API, sockets and `/auth` from the candidate.
The spec checks those assignments in the proxy's request and socket records.
The server-wide test hooks enter A once, because the server already fans them out through the shared database.
In particular, the interrupt fixture must be configured on A: the frozen B build does not understand `as=interrupt`.
Process-local room hooks still reach both processes.

The same file also runs the candidate page against the frozen base server.
Its page stays on A.
With the API on A, it opens an older Agent conversation, marks its replies read, and sees A's session window leave out the root.
A read mark refreshes the Inbox rows, not the cached session window, so the writer adds one unrelated conversation on A to make that window read again.
That addition is not a reply to the selected root and cannot bring it back into the window.
The initial open must emit a completed RUM mark before this addition: the refresh can replace the open's result before its native-paint observation completes.
Over-bound marks do not count as completed opens.
The spec holds the resulting first read by `root` until the API moves to B, then rotates the live socket onto B.
Each row runs one change on a conversation still outside the window: a withdrawal, a registry rename, or a reply.
For each change it reads the protected refresh's answer and confirms through `/_proxy/requests` that B gave it.
B's window omits the root after a withdrawal and a rename, so the pane must show `NO_ROUTE_ROLLING_RELEASE_MESSAGE`, with no cached or empty conversation.
After a reply, B's window holds the root again, so the pane must draw that row exactly as B's authoritative read gives it.
While the API is on B, no read mark and no completed `dispatch.inbox.open` mark may be sent.
The rename row holds the candidate page's actual `/api/v1/agents/states?id=...` read; the frozen base serves that route, so the row checks that B answers it with 200 and the new title, that the pane still shows the release-in-progress presentation, and then probes B's root read.
Before that check it attaches `registry-routing`: the held read's status, proxy attribution and pin header, the context's page and API pin cookies, the proxy's records of every states read, and each states response the page received with its attribution.
It does not take B's window leaving out the root as an ended session.
With the API back on A, it waits for the renamed session in a successful registry response and in the pane; the reopened conversation must equal A's authoritative read, including the change.
The single-build registry stage accepts the base page's `/api/v1/agents` list or the candidate page's scoped states response, but only when it contains the selected session's new title.

### The two-build launch

`DISPATCH_E2E_THREAD_PAIRING` and `DISPATCH_E2E_THREAD_FIRST` set the pairing that the `selected conversation:` retention row and every `reply pairs: <kind>: equal-delivery` row run.
The pairing names the selected page's build, then its partner's: `ab` (candidate/base, the default), `bb` (base/base) or `aa` (candidate/candidate).
The first names the page in the first browser: `selected` (the default) or `control`.
A candidate page opens the thread itself (the evicted agent root, or the retired document), and a base page opens the base's control for it.
Every recorded pair holds its `seats`.
The retention proof's own checks run where the selected page is the candidate's; every pairing's updates are checked as pairs.

A launch is a set of build Jobs, each running `e2e/acceptance/inbox-thread-parity-job.sh` at the commit under test.
Each Job builds the frozen base, the commit `DISPATCH_E2E_THREAD_BASE` names, and the commit's web app three times, each stamped with the commit: the candidate, the full-frame delay control and the positive control.
Before those builds it names its browser and PostgreSQL with `e2e/acceptance/browser-stack.sh`, as the press does; the launch gives the runner no `--browser`, which the runner refuses at a ref without `.github/ci-images.yaml`.
It writes `builds.json`, with each bundle's digest, each hook's commit, sources and settings, and the hook's marker strings each bundle holds, and stores it in the launch's store.
It stops before any block if the candidate's bundle holds a marker.
It then runs its blocks: in each round, every pairing and both controls, each with each page first, in an order that turns by one each round and each Job.
A control's blocks run only the retention row, with A's web dist set to the control's build.
Before each block the Job stores the block's `started.json` in the launch's store, and stops if it cannot; the judge names each block of a Job that recorded its builds and never started.
After each block the Job writes the block's `pairs.json` and stores it in the launch's store.
`e2e/acceptance/inbox-thread-parity-launch.sh` starts the Jobs together in the namespace `TIMING_NAMESPACE` names, on the compute class `TIMING_CLASS` names, each through the timing launch path (below) on the candidate's side, so no two timing Jobs of the issue share a node, and each Job writes its placement into its `builds.json` after its last block.
A decisive launch's timed Jobs go to the cluster `TIMING_CLUSTER` names; the launch refuses a missing input before it starts any Job.
It takes build B's commit from its own `DISPATCH_E2E_THREAD_BASE`, refuses one that is unset or no 40-hex commit, and sets it at the front of each Job's command, `DISPATCH_E2E_THREAD_BASE=<commit> packages/dispatch/e2e/acceptance/inbox-thread-parity-job.sh --job <j> ...`; a Job without it stops before it builds anything.
It waits until the store and the manager show every Job collected, partial or never admitted, gathers every `builds.json`, `started.json` and `pairs.json` and runs the judge.
From the repository root of a checkout of the commit, first the seed and the chosen pairs to post, then the launch:

```bash
packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh --chosen --ref <commit> \
  --expect-sha256 <the fixed file's sha256> --out <new file>
DISPATCH_E2E_THREAD_BASE=<build B's commit> TIMING_KUBECONFIG=<manager kubeconfig> \
  LEGION_REMOTE_TEST=<legion-remote-test.sh> \
  TIMING_NAMESPACE=<namespace> TIMING_CLASS=<compute class> TIMING_CLUSTER=<cluster> \
  packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh --ref <commit> \
    --expect-sha256 <the fixed file's sha256> --jobs <n> --rounds <r> --out <new dir>
```

Both refuse a fixed file at `<commit>` whose sha256 is not the expected one.
Every form, `--gather` included, refuses a checkout whose judge, comparator, modules of this package they import, seeded-delay rule, fixed file or timing launch path is not the launch's commit's, since each decides the verdict.
The launch also writes the chosen pairs to `<dir>/chosen.json` and prints them before the Jobs start.
Each pairing's pair count is the fixed file's, and half of each count must split into the Jobs times the rounds.
The fixed plan runs as `--jobs 45 --rounds 1` where the class places 45 anti-affine pods without long waits, and as `--jobs 15 --rounds 3` otherwise.
Every Job runs every pairing and both controls in each of its rounds.
Each block's plan line gives the index of its first pair in its pairing (`DISPATCH_E2E_PAIR_OFFSET`), so each pair of a pairing has its own index in the launch.
`--pairs <p>` gives every pairing `<p>` pairs for a smoke launch, whose Jobs run `--untimed` and which the judge reports as no pass.
`--gather <dir>` gathers and judges a launch again.
The judge alone is:

```bash
bun e2e/acceptance/inbox-thread-parity-judge.ts <launch-dir> [--out <dir>]
```

It writes `judge.json` and `judge.md`: the verdict, every finding with its verdict step whichever step decided the verdict, on a no pass whether the excess toward the caps is in candidate/base alone or also in base/base, the fixed inputs and their sha256, how many pairs of each pairing were in each state, per kind every pairing's counts, p, the Holm threshold and the verdict, per kind and pairing the unavailable pairs by state (no record, unsettled, oracle unread, crash after read, paint not captured, check failed), per kind the witness safeguard's counts, p, threshold and verdict, each chosen pair of the positive control with its state and their exact-lag share, every pair in a state the frame count does not measure with its reasons, and each Job's builds.
It exits 0 on pass, 1 on fail, 3 on no pass and 2 on missing or malformed input.

## The timing launch path

Every Job of the Inbox open's issue is launched by `e2e/acceptance/timing-job-launch.sh` at a full 40-hex commit: timed, the `c-open` gates, profiles and controls, the `c-thread` single builds, the two-build Jobs and the app run; `--untimed`, the functional, Go-test, smoke and packing Jobs.
It renders the Job with `legion-remote-test.sh --dry-run` and adds what the runner has no option for:
the pod label `theorem.dev/timing-set`, whose one value for every Job of the issue is the one committed in `e2e/acceptance/timing-label`, which the launch script and the record check read and no launch can change; for a timed Job, a required pod anti-affinity on `kubernetes.io/hostname` against that label, so the scheduler places it on no node where another Job of the issue runs and no Job of the issue on its node, and a wait for a node is a wait, and `size.theorem.dev/held` with the reason the launch gives; and, from the downward API, the pod's node (`NODE_NAME`, `spec.nodeName`) and its CPU request after the admission policy (`TIMING_CPU_REQUEST_MILLIS`, `requests.cpu` with divisor `1m`).
Every Job runs in the namespace `TIMING_NAMESPACE` names, on the compute class `TIMING_CLASS` names: the launch passes both to the runner, refuses a runner argument that names either, and refuses a launch with either unset.
A timed Job, base and candidate, also runs on one machine type, the one committed in `e2e/acceptance/timing-instance-type`, since the build class alone lets the scheduler choose among several types.
The launch pins it with a node selector on `node.kubernetes.io/instance-type` and gives the Job to the cluster `TIMING_CLUSTER` names alone with the annotation `theorem.dev/cluster`: one whose build class takes that selector, which GKE Warden refuses on an Autopilot cluster, and holds that type; a Job with no free node of that type waits for one, and the launch refuses a timed Job with no `TIMING_CLUSTER`.
The Job's command runs through `e2e/acceptance/timing-placement.sh`, which writes the Job's placement, one object of the names the record checker reads (`job`, `runId`, `label`, `node`, `cpuRequestMillis`, `instanceType`, `cpuModel`, `builtCommit`, `side`, `timed`, `calibration`, `startedAt`, `endedAt`, `pressure`), to `placement.json` in the Job's `--artifacts` directory and prints it on a `placement-start:` line before the command, with no end, and on a `placement:` line after it; `inbox-open-press.sh` puts the ended object in `run.json` and on the first line of `report.md`, and `inbox-thread-parity-job.sh` in `builds.json`, which it copies into its artifacts.
`instanceType` is the type the Job's node selector names, since the pod cannot read its node's labels, and `cpuModel` is the processor's `model name` in the pod's `/proc/cpuinfo`, what the pod observes of its machine.
A node of the pinned type can still run the same product at half the speed of another, so a timed Job also runs `e2e/acceptance/timing-calibration.mjs`, a fixed piece of single-threaded JavaScript work in node, five times before its command starts the browser and five times when its placement ends after the last press; `calibration` holds each point's runs and their median, `before` and `after`.
`--record` names the Job's record inside the artifacts: `press/run.json`, `builds.json`, or `placement.json` for a Job with no record of its own; the runner packs the artifacts directory by its own name, so the archive holds the record under that name.
`launch` creates the Job on the manager that `TIMING_KUBECONFIG` names, tries a create the quota refused or the network cut off again after looking the Job up by its run label, and starts a follower in a session of its own, which the end of the caller's shell does not end.
`status` and `wait` decide a launch from the manager's record of the Job and the run's stored pod log and artifacts, never from a runner process: a launch is collected once its log has the exit line and its archive holds the record with an ended placement, so a build that failed or a spec that wrote no `run.json` is partial, and a step after `wait <dir>... &&` starts only once each launch is collected.
The archive stays in the store: `status` reads the record from it as it streams and keeps no copy in `<dir>`, since a two-build Job's archive is gigabytes, so a reader of the artifacts takes them from `gs://<bucket>/out/legion/<run>/artifacts.tar.gz`, both named in `<dir>/launch.json`.
`wait` keeps the last placement line of each launch's log as `<dir>/placement.json`; a placement whose command never ended takes the end of the manager's record of the Job (a `Failed` condition's `lastTransitionTime`, the `completionTime`, a `Complete` condition's `lastTransitionTime`, or the first read that found the Job gone), named in `endedFrom`, and only a launch the manager never showed keeps no end.
`e2e/acceptance/timing-record-check.ts` holds each timed record to the run terms: the committed label value, a 6 CPU request, the committed machine type, the CPU model of every other timed record, both calibration medians inside the bound the terms post (`--calibration-bound <low>,<high>`, in ms), a start after 2026-12-16T04:14:04Z or a later `--after`, a command that ended, the commit its side builds, and no other Job of the record set on its node in an overlapping window, a run with no end at all holding its node from its start on; an untimed record is never of record, so a set of records none of which is timed fails.
A record whose calibration falls outside the bound is never judged, and its Job is launched once more at the same head and terms.
From the repository root, a `c-open` gate at a head, then its record check:

```bash
TIMING_KUBECONFIG=<manager kubeconfig> LEGION_REMOTE_TEST=<legion-remote-test.sh> \
  TIMING_NAMESPACE=<namespace> TIMING_CLASS=<compute class> TIMING_CLUSTER=<cluster> \
  packages/dispatch/e2e/acceptance/timing-job-launch.sh launch --ref <head> --side candidate \
    --held "<reason>" --record press/run.json --out <new dir> -- \
    --cpus 6 --cpu-request 6 --work-disk 32Gi \
    --mem 12Gi --deadline 5400 --artifacts /work/out --sh "bun install --frozen-lockfile && \
    cd packages/dispatch && OUT=/work/out/press MODE=gate SEED=small bash e2e/acceptance/inbox-open-press.sh"
TIMING_KUBECONFIG=<manager kubeconfig> \
  packages/dispatch/e2e/acceptance/timing-job-launch.sh wait <dir> &&
  gcloud storage cat "gs://$(jq -r .bucket <dir>/launch.json)/out/legion/$(jq -r .run <dir>/launch.json)/artifacts.tar.gz" |
    tar -xz -C <dir> &&
  (cd packages/dispatch && bun e2e/acceptance/timing-record-check.ts \
    --head <head> <dir>/out/press/run.json)
```

## The open's timing record, the report formats and the production judgement

`main`'s #15881 cut `packages/dispatch/README.md` and `e2e/README.md` to how to build, test and
deploy. What follows is this change's own description of the code it ships, kept here beside the
drivers that run it rather than in those files.

### What a mark carries when no native paint ended the open

An Inbox open's frame estimate also carries `missed_paint`, the page's record of why no native paint ended the open, in two cases.
Where the page measured `element_timing: "supported"`, its native wait ran and ended at the estimate, as it does where the wait's decision step failed, where the open stopped being current during the wait (another row pressed, the tab hidden, a navigation), where the page gave its read up, and where the page stopped its watch with the result drawn.
Where the result was drawing again when the open stopped being current, the record names the hold still holding, and its lower bound is the moment the watch ended the open, under that hold, as for any hold still holding at the mark: leaving while the result draws never bounds the open below staying.
An open that ended because it was no longer current carries `left`, the reader having left it: `holding: true` where a hold still held then, so its lower bound is the moment the watch ended it, at or after the leaving, and `holding: false` where the result was complete but for its native paint.
An open the page ended while it was still current, its read given up among them, carries no `left`; the page makes no judgement of the 200 ms target there.
A selection that moves with no press, such as a filter that takes the selected row away or an answered row whose id changes, stops the open's watch while the open is still current, so its record carries no `left` and it stays in the population as any other missing observation does: never left out, though its reader left it.
An estimate the page would take at the 15 s bound or after it ends the open over its bound instead.
Where support is `unknown`, no native wait ran, and the record still names the open's lower bound.
It names the commit that armed the result watch (`commit_ms`), the completion check the watch's last pass stopped at (`incomplete`: `pending_markdown`, `picture_loading`, `body_without_target`, `no_body`, `later_shown`, `names_pending`, `target_unpainted` or `nothing_in_view`, a pass that got past every hold with no element demanded in view) and that pass's time (`checked_ms`), and the visible timed targets the pass found (`targets`), with the identifiers of those that had no accepted paint (`unpainted`).
`moved_unpainted` names those of them that Chromium painted out of view and the page's own layout then moved into view in a frame that painted no entry of the open, so no paint of that frame can time it.
A picture that has not finished loading and whose box lies in view stops the pass at `picture_loading`, as pending Markdown does, whatever its size: Chromium makes no entry for an image until it has loaded, and a picture nothing sizes lays out 0 × 0 until then, so no frame estimate is taken while one loads; a loading picture whose box lies outside the view holds nothing.
Markdown still formatting holds the same way, at `pending_markdown`, where its box is placed in view: a body, or a part of one such as an option's label, that waits for its engine stands empty at no size until it is drawn, and no frame estimate is taken meanwhile.
`names_pending` is a result with a session's byline in view whose session the agent registry has not yet settled (`data-inbox-open-naming`): its bodies' paints are kept, none of them completes the open until that session settles, and no frame estimate is taken while the byline holds (an estimate taken before it began to hold stands).
A byline out of view, or in a folded reply, holds nothing.
Where settling changes what a byline in view draws, its name or its state mark, the byline draws its name as a new element, whose paint the open's end counts; no body is drawn again.
An answer always turns the state mark from the dashed unknown to a known state, so a session the registry answers for always repaints its byline in view; a failed read leaves both as drawn until a later read answers.
`entries` lists each element entry the page's observer received from the press: its identifier after the open's own prefix (`id`), its `renderTime` from the press (`render_ms`), the first check of the result watch it failed or `accepted` (`check`), and `before_watch` where it arrived before the watch armed. `checks` counts every entry by its check.
`changes` lists the open's timed targets the watch saw put in or taken out of the page, or gain or lose their identifier, and `layout_changes` counts the page changes the watch counted.
`lower_bound` names the time from the press to the release of the last hold that kept the result from being complete (`ms`), that hold (`hold`, one of the completion checks above; a pass that stops at a missing body while a stand-in or an unsettled byline is in view holds at that stand-in's `later_shown` or that byline's `names_pending`), and whether it kept that part of the view from being shown (`kept_view: true`) or only delayed the mark (`kept_view: false`).
`reader_scroll` names the time (`at_ms`) of the reader's latest scroll of a scroller around an element in view that Chromium had painted out of view, made after that paint and before completion: a scroll that follows their wheel, touch, scroll key or scrollbar, or any scroll of the reading column the page did not write, such as find-in-page, a link to a block, an assistive tool or another script.
The page's own scrolls of the column, the browser's clamp of a column whose content got shorter and its scroll anchoring are the page's, never the reader's.
The page tells anchoring apart by what the column shows: anchoring moves the column by as far as what it showed moved down its content, so that stands where it stood in the view.
`ambiguous_scroll` names, in place of `reader_scroll`, the latest such scroll of the column that the page did not write and could not tell from anchoring (`at_ms`), and the limit it hit (`limit`): `mixed_frame`, where what the column showed moved down its content by another distance than the column scrolled; `text_anchor`, where the deepest box it showed that is still in the page changed height with its top still, so the browser may have anchored to text inside it or to a box put in it in place of one that left; `first_scroll`, where the page held nothing the column showed before the scroll and no reader's input came before it.
`reader_resize` names the time of the reader's latest resize of the window (`at_ms`) made after Chromium painted an element in view out of view and before completion.
Chromium makes no later entry for such an element, so an act after that paint is why the open has no measured time, and an act before it cannot have brought the element into view.
Where no act of a kind came after that paint, its field names the latest one before it instead, marked `before_paint: true`: that act explains nothing, and a field without `before_paint` names an act after the paint.
Times are ms from the press. Each list keeps at most 20 items, and its `_more` field counts the rest.
A native mark, a bound mark and an estimate whose support is `unsupported` carry none.
`web/src/lib/timing-contract.ts` (`InboxOpenMissedPaint`) names each check.

Chromium makes no new entry for an element it painted out of view that the page's own layout then moves into view, so the end rule credits such an element with the frame that moved it: the presentation of an entry of the open painted in that frame, placed by the element's first entering-view record after that paint and the animation frame that held it, and never for a move a reader's scroll or resize could have made.
A native mark whose end took such a credit carries `moved_into_view`: for each credited element, its identifier (`id`), when it entered the view (`entered_ms`), and the entry painted in that frame whose presentation the open took (`paint_id`, `render_ms`), at most 20 items, with `moved_into_view_more` counting the rest (`InboxOpenMovedIntoView`).

### The mark's request fields

The mark's request fields depend on how the run ends:

1. An Inbox open whose read answers on its first attempt names that request's `request_id`,
   `request_route` and `request_ms`. A decision question, whose facts come in its row, times its
   block's readiness read (`GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness`): its mark
   names that read where its early form is drawn from the answer, and at the bound names it as
   case 3 names a read, with `request_pending: true` while it is still out.
2. An Inbox open whose read fails and whose retry answers and draws the result names the
   answering attempt's `request_id`, `request_route` and `request_ms`, and `request_attempts`, the
   number of attempts the read took. Its whole step runs from the original press; its browser
   request and any server part are those of the attempt that answered.
3. An Inbox open whose result still waits at the bound for its thread's own read, while that read
   is out, sends its mark at the bound with `request_pending: true` and that read's
   `request_route`. Its own read is the ask, the comment thread, the issue-message conversation
   or the session's messages the open reads. That read can be one that was already out before the
   press, or the refetch of a list the cache held without the thread's root. Only a read the
   result still needs can be pending: a refetch made after the result had its data is not that
   read, even while it is still out at the bound. A document read the result also waits on is
   never named.
4. A measured Inbox open served by the cache or an untimed read names no request field. Untimed
   reads include one already out before the press and a refetch of a cached list. A read of the
   thread that a document's view sent in the page's read of several records
   (`GET /api/v1/reference-reads`), with no answer yet, never serves the open: the press takes it
   back and sends the open's own read, timed. A measured open whose own read's first attempt
   answered with no timing ID also names no request field. It never names another read's timing ID.
5. An open that has not sent its mark stops without one when its query finally fails. This
   applies to a cached-list refetch, whether the thread's root is missing or the result already
   has its data. An open whose page is hidden or left before its result draws and before its
   bound sends no mark. An open whose watch already took its frame estimate ends at that estimate
   instead, with its `missed_paint`.
6. A named write (an answer, a comment or a live-view Send) whose attempt fails and whose keyed
   retry succeeds and draws is one press. Its mark names the answering attempt's request fields

### The report formats

Current reports use `Timing report format: 7.` and include `Server GET /api/v1/comments/{id}`
and `Server GET /api/v1/issues/{key}/messages/{id}` for Inbox opens.
The checker still accepts formats 3–5 without either row and format 6 without the issue-message row.
The Inbox open's R1 production record uses `Timing report format: 8.`, which also times
`Server GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness`.

### Judge repaired Inbox opens with the expert-path reader

`--inbox-repair FILE` opts into the Inbox-open production measure.
Without it, the reader keeps the existing deployment-asset selection, join rules and day anchor.
This mode reads RUM and request logs alone.
Omit `--dispatch-url` and `--tq`; the reader refuses them and ignores an inherited `DISPATCH_URL`.
It starts no browser, reads no private bodies, sends nothing to RUM intake and writes nothing to production.
Its Datadog POST is the read-only events-search API.
Keep source-query and verdict evidence in the full Markdown record.

```bash
bun packages/dispatch/scripts/expert-path/expert-path-timing.ts \
  --rum --inbox-repair ./inbox-repair.json --merge "$REPAIR_SHA" \
  --deployments ./deployments.json --to "$LAST_COMPLETED_UTC_MIDNIGHT" \
  --rum-site "$DISPATCH_RUM_SITE" --rum-application "$DISPATCH_RUM_APPLICATION_ID" \
  --rum-environment "$DISPATCH_RUM_ENV" \
  --login "$EXPERT_LOGIN" --issue-a "$ISSUE_A" --issue-b "$ISSUE_B" \
  --log-file ./dispatch-requests.jsonl
```

The repair manifest fixes the repair commit and the first instant it served throughout.
`since` is read from the serving metadata linked by `proof`, not from a later unrelated deployment.
The window starts at the next UTC midnight, or at `since` when it is midnight.
The deployment file must cover that fixed window without a gap.
The reader checks the serving builds' repair ancestry separately from client provenance.
The window grows one completed day at a time until both cohorts hold 20 judged events, at most seven days.
An unrelated roll cannot reset this anchor.
Only a deployed repair of this press, linked to a cause in the preceding failed or unknown record, can start a new window.
Keep all preceding windows and their original verdicts in `previous` and retain their original records.

```json
{
  "commit": "<40-digit repair commit>",
  "since": "2026-01-01T15:00:00Z",
  "proof": "https://release.example.test/repair-serving-metadata",
  "cause": {
    "record": "https://records.example.test/preceding-failed-or-unknown-record",
    "cause": "The selected content had no native paint observation",
    "evidence": "https://profiles.example.test/repair-cause"
  },
  "assets": [
    {
      "browser": "/assets/index-Example.js",
      "commit": "<40-digit client build commit>",
      "buildRecord": "./independent-build-record.json",
      "buildRecordSha256": "<64-digit SHA-256 of that record's bytes>",
      "buildEvidence": "https://ci.example.test/immutable-build-artifact"
    }
  ],
  "previous": [],
  "bounds": [],
  "external": []
}
```

An independent build artifact has this shape:
`{"commit":"<40-digit client build commit>","assets":[{"path":"/assets/index-Example.js","sha256":"<64-digit asset SHA-256>"}]}`.
Read that artifact from the build system's immutable output, not from an assertion written for this measurement.
`buildRecord` is relative to the repair manifest.
The reader compares the build record's byte digest and build commit with the manifest, requires exactly one matching asset path and a 64-digit lowercase hexadecimal asset `sha256`, then checks the build commit's ancestry against the repair.
It does not read or hash the asset's bytes.
The independent artifact and its evidence link establish the asset-to-build association; Git establishes ancestry, not that association.
Neither a `--release-proof` URL nor the current entry chunk proves client provenance.
Missing, inconsistent or unknown provenance stays unknown evidence.

The RUM query includes every Inbox-open asset in the fixed window.
Every proven repaired asset is pooled from its original readings, including a tab loaded before an unrelated server roll and an asset absent from the current deployment entries.
Known pre-repair opens have diagnostic counts only.
Each qualifying client asset has its own cohort counts, median, p90 and maximum, with no figure below 20 judged events.
Other steps keep the selected deployment assets and their existing rules.

Native element paints and actual bound runs supply judged times.
A native end whose page credited an element its layout moved into view (`moved_into_view`) is a native time like any other; each cohort's `credited ends` line gives how many of its native ends took such a credit, so a credited end is never hidden among direct ones, and a mark whose credit record is out of its shape has unusable timing, never a direct end.
Bounds rank above native durations, never as a measured 15,000 ms paint.
Frame-bound opens have unknown result times.
A mark sent after the 15 s bound by a watch that waited for the native paint keeps an end that came before the bound: its `duration_ms` below 15,000 ms counts as it would in a mark sent before the bound.
Only `element_timing: "unsupported"` establishes an unsupported-browser estimate.
For frame-bound opens, supported, absent, invalid and unknown support records classify a missing observation instead.
The report counts these classes separately using the mark's page-measured support and RUM's available browser/version fields.
Those browser/version fields describe Dispatch's forwarding client, not the person's browser.
They cannot identify the person's platform or establish browser shares, even when present.
Support is measured on the page independently of entry success; absent or invalid support remains unknown and does not invalidate an otherwise valid native time.
An estimate or browser measurement limitation is never an external latency cause.
`request_start_ms` and `estimate_ms` have separate diagnostic rows and decide nothing.
A missing observation keeps its mark's `missed_paint` in the record's event evidence and gives one `Inbox missing observation` line, and a record out of its shape is left out.
So is a record whose `lower_bound` breaks the page's rule: its `kept_view` is not the one its hold has (`KEPT_VIEW` in `web/src/lib/timing-contract.ts`), or its `ms` lies before the press or after the mark's `press_to_mark_ms`.
Only its lower bound and its `left` decide anything, whatever the page measured of its support, `unknown` included: a missing observation whose `lower_bound` has `kept_view: true` and `ms` over 200 counts above the 200 ms target in the p90 verdict alone, never as a measured time, and stays out of the judged count.
A valid `unsupported` estimate carries no `missed_paint` and stays unknown time.
A lower bound of 200 ms or less, or one whose hold only delayed the mark, leaves the open's time unknown.
The exception is an open whose reader left it while a hold still held (`left.holding: true`), with a lower bound of 200 ms or less: they waited no longer than the target for a result not yet complete, which is evidence neither way, so it is no open of the population.
It counts in no p90 and in no cohort total, judged or eligible count, though its rows in the Server GET, frame-estimate and coverage counts stay; each cohort's `opens left before the target` line gives how many there are, and its own line says so.
Every other left open is judged as any missing observation is: above the target where its lower bound kept the view past 200 ms, and of unknown time otherwise.
A `missed_paint` with no `left`, from a page before the field, is judged as it was before.
An open of uncertain provenance whose lower bound passes 200 ms counts above the target in the miss-favouring p90 alone, and a known pre-repair open's bound decides nothing; its line says which.
An open that carries `reader_scroll`, `reader_resize` or `ambiguous_scroll` stays counted with unknown time and is never dropped for that act, so a verdict such opens could change is unknown.
Each cohort's `lower bounds and view changes` line gives the number of missing observations counted by their lower bound and the shares of the cohort's eligible opens that carry `reader_scroll`, `reader_resize` and `ambiguous_scroll` without `before_paint`, an act made before the out-of-view paint being no cause; the verdict line's `bound` counts only runs over the 15 s bound.
`--check-record` refuses an event whose `support` contradicts its observation: an `unsupported` observation needs `unsupported` support, and a missing observation cannot have it.
It also refuses a `missed_paint` that is not whole or stands on another observation than a missing one, and a `moved_into_view` that is not whole or stands on another than a native end.
It reads a format 8 record without the `lower bounds and view changes` lines, without the `credited ends` lines where none of its ends is credited, and without the `opens left before the target` lines where none of its opens is left out.
An element-sourced mark supplies no draw-estimate width.

A valid repaired whole-press timing survives a missing, ambiguous or mismatched server join.
Only a successful exact join supplies a handler sample.
Unusable own timing remains unknown-time evidence, never a favourable exclusion.
The report assesses uncertain eligibility, provenance and result time together, counting an event once.
It compares nearest-rank p90 under pass-favouring and miss-favouring assignments.
Required unknown times are placed fastest or slowest.
Uncertain-membership events join or leave those assignments according to which side of 200 ms favours that outcome.
These assignments bound the pass/fail answer, not necessarily the numerical p90 extrema.
Different answers leave the verdict unknown.
Fewer than 20 judged events or no native draw leaves it pending.
The report never averages row percentiles.

`bounds` entries name an exact RUM `event`, a `classification` of `late-content`, `missing-observation` or `unknown`, and an HTTPS `evidence` link.
Exact proof that content was visible before the bound adds `visibleBeforeBound: true` and `visibleAtMs`, the evidenced elapsed time below 15,000 ms.
That observation failure has unknown time instead of a bound ranking.
A timeout, unsupported browser or unevidenced assertion never supplies that exception.
An unexplained current bound, or an owner-list comment read that a mark's `request_route` names, joined to its log line or not, leaves the speed condition pending.

Each `previous` entry retains `repair`, UTC `from` and `to`, `verdict` (`miss`, `unknown` or `pending`), and its HTTPS `record` link.
Each `external` entry names one `cohort` (`configured` or `all`), `kind: "external-latency"`, `cause`, `owner`, an HTTPS latency `evidence` link, `whyUnchangeable`, and HTTPS `unchangeableEvidence`.
Only that cohort's decided numeric miss can use this alternative.
The report still says the cohort missed 200 ms.
Unknown timing, measurement limitations and changeable work do not qualify.
An evidence link is a source to review, not automated proof that the described cause is external.

The reader prints these exact standalone prefixes:
`Inbox open configured verdict:`, `Inbox open all verdict:`, `Inbox open configured lower bounds and view changes:`, `Inbox open all lower bounds and view changes:`, `Inbox open configured credited ends:`, `Inbox open all credited ends:` and `Inbox open speed condition:`.
The speed line is exactly `Inbox open speed condition: pass.`, `Inbox open speed condition: miss.`, `Inbox open speed condition: unknown.` or `Inbox open speed condition: pending.`.
The reader exits 0 after generating a valid report even for a miss or an unknown result; invalid input or a failed read exits 2.
An acceptance wrapper must distinguish report generation from a speed pass: pass maps to 0, miss to 1, unknown or pending to 3, and reader failure to 2.
Format 8 retains event-level verdict evidence so `--check-record` recomputes joint uncertainty and refuses a contradictory verdict, lower-bound count, or reader-scroll, reader-resize or ambiguous-scroll share, a dropped judged press or an invented server split.
Formats 3, 4 and 5 retain their original five Inbox server parts, so published records keep their own contracts.

### The Postgres diagnostics a press run keeps

`DISPATCH_E2E_PG_DIAG`, a directory, makes the binaries provider start each
stack's Postgres with what a run needs to say why a statement was slow: each
statement of 100 ms or more, each lock wait past 50 ms (`log_lock_waits` at
`deadlock_timeout=50ms`), every autovacuum and autoanalyze with its I/O time,
and every checkpoint, stamped in UTC. Each stack's server writes that log into
the directory as `postgres-<i>.log` rather than under the run's own directory,
and a psql named `dispatch-e2e-pg-activity` samples `pg_stat_activity` there
every 20 ms into `pg-activity-<i>.tsv` (its script is `pg-activity.sql`): each
backend that is not idle and each server process that is not resting, with its
wait event and, for a lock, the backends that block it, beside the sampler's
own row, whose gaps are time the sampler got no CPU. Every line of that file is
a row: psql's own words, such as the "Cancel request sent" the run's stop can
make it say, go to `pg-activity-<i>.log`. The directory outlives the
run, red or green. A run that sets it without `DISPATCH_E2E_PG_BIN` is refused.
`e2e/acceptance/inbox-open-press.sh` sets it to `$OUT/postgres` with
`PG_DIAG=1`.
