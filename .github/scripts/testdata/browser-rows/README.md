# Blob reports and list output for the shard and alone legs' row check

`.github/scripts/dispatch-browser-target.test.sh` hands these files to the shard and alone suites through its stand-in Playwright, and each suite's own check, the real `.github/scripts/dispatch-browser-own-check.sh`, holds the rows of its blob report to the count that the list reporter printed (`.github/ci-notes/dispatch-browser.md#why-a-shard-or-alone-leg-counts-the-rows-of-its-blob-report`).
Each zip and the `.txt` of the same name come from one run of real Playwright 1.64.1. Each zip is as that run wrote it; each `.txt` is derived from that run's stdout and stderr, as below.

Each run is of `tools/bazelci/testdata/capture-playwright-projects/`, whose rows open no page, so no browser runs: two projects, `chromium` and `firefox`, three rows each, one of them skipped.
Its two files were copied into a scratch directory beside a `node_modules` link to `packages/dispatch/node_modules` of a checkout that `bun install` had placed, which holds `@playwright/test` 1.64.1.
Each run had an empty `CAPTURE_MARKER_DIR`, a blob report directory of its own (the blob reporter empties that directory when it starts), `NO_COLOR` unset (Playwright 1.64.1 otherwise prints a Node warning per worker), and its stdout and stderr in the `.txt`:

```sh
CAPTURE_MARKER_DIR=<empty directory> PLAYWRIGHT_BLOB_OUTPUT_DIR=<directory> PLAYWRIGHT_BLOB_OUTPUT_NAME=retried.zip \
  bunx playwright test --reporter=list,blob > retried.txt 2>&1
CAPTURE_MARKER_DIR=<another empty directory> PLAYWRIGHT_BLOB_OUTPUT_DIR=<another directory> PLAYWRIGHT_BLOB_OUTPUT_NAME=failed.zip \
  bunx playwright test --reporter=list,blob --retries=0 > failed.txt 2>&1
```

Each `.txt` is that output with one edit, and no other: the line and column after the spec's name in each row's place, which the list reporter prints as the spec's name, a colon, the line, a colon and the column, are taken out, by

```sh
sed -E -i 's/ › ([a-z]+\.e2e\.ts):[0-9]+:[0-9]+ › / › \1 › /g' retried.txt failed.txt
```

The spec is a tracked file, and the repository's citation check (`.github/scripts/ci_citations.py`) reads a tracked file's name followed by a line number, anywhere under `.github/`, as a citation by line. No check of these files reads a row's place: the suites read the `Running N tests` line alone. The output as Playwright printed it is at `6689adbb` in these two files.

- `retried.zip` and `retried.txt`, with the configuration's `retries: 1`: 6 rows and 7 results, since the first row fails on its first try in `chromium` and passes on its retry; 3 passed, 1 flaky and 2 skipped. Exit 0.
- `failed.zip` and `failed.txt`, with `--retries=0`: 6 rows and 6 results; that row failed, 3 passed and 2 skipped. Exit 1.

Both list outputs print `Running 6 tests using 1 worker`.
