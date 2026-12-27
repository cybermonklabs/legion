# What an edit of a document costs, on any branch

`run.sh` compiles the API's test binary of a checkout once and times whole requests through the server's own handler. It lays `write_costs_test.go` over the checkout with Go's `-overlay`, so it changes no file there. The test needs nothing of INFRA-10021: the same file ran on `main` (3d5945b45f) and on our tree. It has not been tried on another branch.

## Run it

```bash
export LEGION_TEST_PG_DSN=...            # already set in a pod
WRITE_COSTS_VARIANTS=as-built ./run.sh <checkout>/packages/envoy result.jsonl edit-75-blocks-58kb edit-1000-blocks-809kb
grep median_ms result.jsonl
```

To name the statements over 5 ms as well, add `WRITE_COSTS_TEST=$PWD/slow/write_costs_test.go`. They stand in `result.jsonl.<case>.log`, on lines that start with `SLOW`.

`WRITE_COSTS_VARIANTS=as-built,without-row-security,without-mark-source` also times the edit with the row-security triggers off, and with the triggers of `comment_list_mark_source_capture` alone off. On a tree that lacks such triggers it says `not_measured`.

## What it measures

- **The document:** six Markdown documents, each on an issue of one public project, made through `POST /api/v1/issues/{key}/artifacts`. One has 1,000 paragraphs and about 809 kB, or 75 and about 58 kB. The paragraphs cite issues. After that, `analyze`.
- **The edit:** `POST /api/v1/artifacts/{id}/edits` with one `replace`: "Paragraph N cites" becomes "Paragraph N now cites", in the middle paragraph. An edit of the first paragraph runs just before and is not timed, so the document is loaded.
- **The caller:** the full member `alice`. Everything is public, as in production.
- **The number:** the time of the whole request. The first run is not reported. `median_ms` is the median of the next five, each on a document of its own. `statements` counts what the server sent, and `statements_ms` adds up their times.
- **The machine:** set `GOMAXPROCS` as you like; the default is 2. Compare only runs of one machine. Postgres ran with `fsync=off`.

A process can end with 1 after a passed test: that is the index check, which reports after the tests. The JSON lines are good then.

## Our numbers, in a pod, PostgreSQL 18.7

| Case | `main` | INFRA-10021 | INFRA-10021 without the row-security triggers |
|---|---|---|---|
| 75 blocks, 58 kB | 84 ms | 219 ms | 81 ms |
| 1,000 blocks, 809 kB | 611 ms | 7,523 ms | 6,703 ms |
