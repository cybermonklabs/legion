# Blob reports and list output for the shard and alone legs' row check

`.github/scripts/dispatch-browser-target.test.sh` hands these files to the shard and alone suites through its stand-in `bunx`: each suite holds its blob report's rows to the count that the list reporter printed (`.github/ci-notes/dispatch-browser.md#why-a-shard-or-alone-leg-counts-the-rows-of-its-blob-report`).
Each zip and the `.txt` of the same name come from one run of real Playwright 1.64.1, and nothing here is written by hand.

Each run is of `tools/bazelci/testdata/capture-playwright-projects/`, whose rows open no page, so no browser runs: two projects, `chromium` and `firefox`, three rows each, one of them skipped.
Its two files were copied into a scratch directory beside a `node_modules` link to `packages/dispatch/node_modules` of a checkout that `bun install` had placed, which holds `@playwright/test` 1.64.1.
Each run had an empty `CAPTURE_MARKER_DIR`, a blob report directory of its own (the blob reporter empties that directory when it starts), `NO_COLOR` unset (Playwright 1.64.1 otherwise prints a Node warning per worker), and its stdout and stderr in the `.txt`:

```sh
CAPTURE_MARKER_DIR=<empty directory> PLAYWRIGHT_BLOB_OUTPUT_DIR=<directory> PLAYWRIGHT_BLOB_OUTPUT_NAME=retried.zip \
  bunx playwright test --reporter=list,blob > retried.txt 2>&1
CAPTURE_MARKER_DIR=<another empty directory> PLAYWRIGHT_BLOB_OUTPUT_DIR=<another directory> PLAYWRIGHT_BLOB_OUTPUT_NAME=failed.zip \
  bunx playwright test --reporter=list,blob --retries=0 > failed.txt 2>&1
```

- `retried.zip` and `retried.txt`, with the configuration's `retries: 1`: 6 rows and 7 results, since the first row fails on its first try in `chromium` and passes on its retry; 3 passed, 1 flaky and 2 skipped. Exit 0.
- `failed.zip` and `failed.txt`, with `--retries=0`: 6 rows and 6 results; that row failed, 3 passed and 2 skipped. Exit 1.

Both list outputs print `Running 6 tests using 1 worker`.
