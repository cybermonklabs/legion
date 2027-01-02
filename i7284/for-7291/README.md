# "Referenced by": newest sources first, and the count as a set

**State: a draft that was timed, not tested.** No test has run on this code, neither its own nor the existing ones, and I did not compare its rows with today's list. The timing was by hand in the pod, as the owner of the tables. So nothing here shows the plans under row rules, as the role of requests.

## 1. The statements

`D` = `/legion/scratch/tmp/i7284-b-QjxmkX/sf.for7291/`. `open` is a reader while every project is public; `limited` is one who sees the issue's own project and no other private one.

| File in `D` | What it is |
|---|---|
| `NEAR-9001.open.page.sql`, `NEAR-9001.limited.page.sql` | The candidates of a first page, values filled in |
| `NEAR-9001.open.count.sql`, `NEAR-9001.limited.count.sql` | The count, values filled in |
| `check.open.parameters.sql`, `check.limited.parameters.sql` | The check of a page's candidates, with parameters. It needs one kept plan, so time it with `prepare` |
| `by-hand.newest-sources.sql`, `by-hand.count.sql` | The bare idea of both, without readers' rules |

The Go code is commit `147d1f16994f7ee07cdd7703265e80e82f0b832e` on `scratch/i7284-referenced-by-wip`, on top of `f1a0d1e05d`. It joins `57428f398276` and the short form (`64700df605c4`) without a textual conflict; the joined trees were not built.
- `refs/referenced_by.go`: `newestSources`, `newestCandidatesStatement`, `readNewestCandidates`, `countedRows.mentions`, `countedRows.textTest`.
- `refs/graph.go`, `readEdgeRows`: the branch for `query.list.checked`, which planned each check for its values, is gone. That is the whole change for the kept plan.
- `refs/referenced_by_newest_test.go`: a test of the rows, their order and the count for each reader. Compiled, never run.

**How a page works**
1. Group the issue's links by the text that holds them, newest first. Keep the texts that the reader may read, up to `need + 32`, inside the one statement. So hidden texts are passed without another round trip.
2. Always add the texts with a `shaped` link, every ask, and the attached documents. Their rows can belong to a source that is placed elsewhere.
3. Read the links of those texts alone, then check and place them as today.
4. Place a source only while it is newer than the last text taken. If that gives too few rows, take 8 times as many texts, up to 4,000, and then the whole list.

**The count** takes the mentions as one row for each text and holds each text to the rules once. The links set on purpose go through today's statement.

The statements name the kinds `mentions` and `shaped` of `text_links` as literals. Renamed kinds must be changed there too.

## 2. What was measured

Data: a made-up issue with 25,653 links in from 20,065 texts, among 335,007 rows of `text_links`. PostgreSQL 18.7, jit off, `text_links` vacuumed. All by hand in the pod, on one connection, one reader at a time. The pod is shared, and the same statement varied up to twofold between rounds. Production was about 3.3 times as fast for the short form's reads; I did not measure that for these.

**First page, 20 rows, in ms**

| Code | open | limited |
|---|---|---|
| `f1a0d1e05d` | 604 to 975 | 705 to 1,394 |
| Newest sources first, check planned for its values | 150 to 388 | 366 to 958 |
| Newest sources first, check with one kept plan | 63 to 211 | 75 to 158 |
| The same, first call on a connection | 294 and 518 | 549 and 730 |

**The check alone, 23 candidates, in ms**

| Plan | open | limited |
|---|---|---|
| For its values, each call | 268 to 306 | 437 to 455 |
| One kept plan, each later call | 2 | 7 to 9 |
| One kept plan, made once for a connection | 221 | 640 |

**Further pages, kept plan against a plan for values, in ms**

| Row | open | limited |
|---|---|---|
| 200 | 114 to 229 against 265 to 548 | 277 to 315 against 489 to 788 |
| 900 | 445 to 817 against 502 to 635 | 416 to 587 against 748 to 950 |

At row 900 I see no gain for an open reader; the noise is as large as the difference.

**Count, in ms**

| Code | open | limited |
|---|---|---|
| `f1a0d1e05d` | 681 to 1,128 | 852 to 1,239 |
| As a set, first round | 228 to 414 | 454 to 893 |
| As a set, a later round on the same seed | 633 to 810 | 403 to 780 |

The later round for an open reader was slower, and I don't know why. By hand, without the readers' rules, the count as a set took 122 to 161 ms and read 76,136 buffers against 170,708. **So the count is the part most likely to miss 200 ms.**

Not measured: an ordinary issue, a reader who sees few of the links, and anything on production.

## 3. Does the short form change `readEdgeRows`?

**No, not its code.** At `64700df605c4` only its doc comment has two more lines (`refs/graph.go`, 292 and 293).

It does change the statement that `readEdgeRows` sends, in `edgeRowsStatement` (`refs/edge_statement.go`, near lines 273, 299, 321, 326, 368 and 379 to 382). The arm over the node itself goes through `nodeEdges` (`refs/node_edges.go`), and three lookups use `store.RowByKey`. That is #22528's form.

## 4. What did not work

- **Planning the check for its values:** planning alone took 155 to 400 ms for each call, and the plan that came out was also the slower one.
- **Making today's walk cheaper** (#21371's form on `text_links`): it still goes through every link of the issue.
- **Judging the check by a statement with its values filled in:** PostgreSQL then plans for the values, which is the slow case.
- **Always trying a wider reach before the whole list:** for a reader who saw none of the links, the short form then took 5,300 ms against 3,400 for the whole read alone. This draft still widens in that case.
- **A lookup whose compared value comes from an outer row:** under row rules, 18.7 uses no index for it. Compute the value first (`store.RowByKey`).
