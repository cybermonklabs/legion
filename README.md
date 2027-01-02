# Looks at the Issues list, view Done

Browser scripts that measure a build of Dispatch's web app, or the running one, in Chromium and WebKit.
This branch holds scripts alone. It is not for a merge.
The scripts hold no answers of a server and no pictures; each run reads what it needs again through `dispatch proxy`, read only.

## Where the files go

- `$TMPDIR/t2/`: `nexthead.sh` and `checks-next.sh`.
- `$TMPDIR/t2/prod/`: every other file. `draw.sh` and `run.sh` expect them there.
- `$TMPDIR/base`: a clone of this repository, which `build.sh` and `checks-next.sh` check out at the commit they are given.
- `$TMPDIR/t2/prod/clock`: one RFC 3339 time. Most looks fix the page's clock to it. Write the time at which the answers were first read.

## Browsers

`PLAYWRIGHT_BROWSERS_PATH=<dir> bunx playwright install webkit` in `$TMPDIR/base/packages/dispatch`, and the same for `chromium`.
`nexthead.sh` and `live.sh` name the two directories in their `CR` and `WK`, or in the line that runs the look.

## A build

1. `bash build.sh <full commit> $TMPDIR/t2/prod/dist-<label>`
2. `SCRIPT=l12.mjs ENGINE=webkit PLAYWRIGHT_BROWSERS_PATH=<dir> bash draw.sh <label> $TMPDIR/t2/prod/dist-<label> 250`

`rig2.mjs` serves the build, answers each read from `data/`, and reads an answer that is missing there once from the running server.
`l12.mjs` and `l20.mjs` also open one recorded answer by its name, `0d68e8d51e80e63fa20f`: the done issues of the project, `/api/v1/issues?project=INFRA&status=done`. Any look that opens Done by Title records it, if the build still reads that address.
`live.mjs` plays the live connection, with a heartbeat each 10 s. Without the heartbeat the page connects again and closes its menus.

- `bash nexthead.sh <label> final`: the taps around a parent's key (`l20.mjs`), then the titles of the rows (`l12.mjs`), at 390 px.
- `bash checks-next.sh $TMPDIR/t2/prod/dist-<label>`: the two checks with the control of the first.

| Script | What it looks at |
| --- | --- |
| `l1.mjs`, `l21.mjs` | the facts when a read fails; where the focus goes when the Retry lines leave |
| `l12.mjs` | a title that goes on says so; hidden counts; nothing drawn over anything; rows' heights; `CLAIMS=10/12` adds a count of claim steps to each row |
| `l13.mjs` | the columns that stay on a sideways scroll |
| `l14.mjs`, `l14b.mjs`, `l17.mjs`, `creators.mjs` | the menus while names are read slowly or not at all |
| `l15.mjs`, `l15p.mjs` | the room under the pager |
| `l16.mjs`, `l18.mjs` | a phone held sideways |
| `l19.mjs`, `l19b.mjs` | the last 7 days; the tabs of another project, `OTHER=<project key>` |
| `l20.mjs`, `l22.mjs` | taps above, on and below a parent's key, and on the title's first line over it |
| `l9n.mjs` | an empty Done whose projects could not be read: an outage, a refusal |
| `l24.mjs`, `l24.sh`, `l24cmp.py` | who takes a press at each point of a title's box, one build against another; run the older build first, and delete `l24-anchors-*.json` before a new pair |
| `edges.mjs` | the four edges of a parent's press area, in half pixels, one build against another |
| `cells.mjs`, `cellsdiff.py`, `engines.sh` | each cell, one engine or build against another |

## The running server

`bash live.sh` prints the commit that serves and which merges it holds, then runs `plook.mjs` in both engines.
`ENGINES=webkit bash live.sh` runs one engine.

Each of these runs with `ENGINE=webkit PLAYWRIGHT_BROWSERS_PATH=<dir> bash run.sh <script> <seconds>`, except where the table says otherwise:

| Script | What it looks at |
| --- | --- |
| `p4.mjs` | the titles of `PAGES` pages: whole, cut with the sign, cut without it |
| `p6728.mjs` | one issue, `KEY`, found by search, as a picture |
| `names.mjs` | the labels and the names on page `PAGE`, and each raw session id |
| `order.mjs` | Done by Title against the table library's own order, `PAGES` pages |
| `press.mjs` | a press on a plan and on a rating, against the answer; the labels of the issues in `KEYS` |
| `acts.mjs` | the columns against the answer; opening an issue and going back; the filters Closed and Labels; the oldest first; 100 rows; the mark of an ended agent on the done issues in `MARKS`, which their own pages must show |
| `more.mjs` | every plan in the panel of the issues in `PLANS`; Closed and Created by against the answer; `NAMELESS`, issues whose creator has no name; the number on the tab Open; rows whose count gives way, `PAGES` pages |
| `find38.mjs` | the place of the issue `KEY` in a search in Done for its own key, on the pages in `ON` (`1,2,3` if not given), at 1440 px |
| `join.sh <label> <dist>`, then `joindiff.py <label>-wk` | row heights, the title's first line and the press area of a build in WebKit, then row by row against the last stored reading |
| `done-control.sh` | the negative control of c-done at the head that is checked out: each row gets the first issue's facts |
| `labels-of.mjs` | the labels of the issue `KEY` in Done, before and after the press on "+n" |
| `joined.mjs`, then `joined-diff.py <before> <after>` | 20 acts in Done (pages, search, order, 100 a page) on two builds with the same stored answers, and what differs; run each width apart |
| `joined-done.sh <dist>`, `joined-facts.sh` | c-done, and c-facts with its control, at the head that is checked out |
| `plan.mjs` | plan and rating in Done: where the button lies in its cell, who answers a press at each height of the row, whether presses at its top, middle and bottom open the list, and its focus ring |
| `group4.sh <label> <dist> <plan\|rows>` | `plan.mjs` at three widths, or `join.sh` with the taps at the parent's key and the comparison; waits for the build |
| `errs.mjs` | the text of each uncaught page error on repeated loads; WebKit's "due to access control checks" is a read cut off by the next load |
| `cluster.sh <commit> <out dir>` | c-facts and c-done with their controls, and a web build, on the build cluster; the last line says where the build is stored |
| `base7.sh <label> <dist>` | a build in WebKit at 820 px by touch and 1440 px with a mouse: the foot of the lists, heights, titles, press areas; run it on two builds and compare |
| `height.mjs`, `tabs7.sh <label> <dist>` | where a list and its pager end; `tabs7.sh` takes the two lists of Priorities that go down to the foot |
| `labels7.mjs` | each label of Done: place, size, colour, cut or not, its words on hover; `MOST=0` shows only labels too long for the cell |
| `tap1.mjs`, `tap2.mjs` | what lies under each point around a parent's key, and what a tap there opens |
| `fail.mjs`, `drift.mjs` | production, read only: a later read of the projects that fails, and the number on the tabs while a search is read; both break reads inside the browser alone |
| `foot.mjs` | whether only the list scrolls, in Done and Open |
| `asks.mjs` | every read the page makes when Done is ordered by Title |
| `covered.mjs`, `what.mjs` | what lies over the titles of the issues in `KEYS` in Open; what Done offers to press |
| `full.mjs`, `rig.mjs` | Chromium alone: each drawn fact against the answer, two pages, the order by Title, the address of Finished; `EMPTY=<project key>:<why>,...` adds projects with no done issue |
| `facts-both.py` | no browser, `python3 -I facts-both.py <offset>:<count> ...`: the list's facts against the route behind Finished |

`rigp.mjs` passes each GET on and refuses everything else.
Answers of 403 for a person's inbox, pins and agents come from the session's own rights.
