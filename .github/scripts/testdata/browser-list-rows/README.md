# List reporter output and `--list` answers for the embedder, multiprocess and visual legs' row check

`.github/scripts/dispatch-browser-list-rows.test.sh` hands these files to `.github/scripts/dispatch-browser-list-rows.sh`, and `.github/scripts/dispatch-browser-target.test.sh` prints them from its stand-in Playwright for the three legs' suites (`.github/ci-notes/dispatch-browser.md#why-the-embedder-multiprocess-and-visual-legs-count-their-rows-against-their-listing`).
Each `.txt` is the stdout and stderr of one run of real Playwright 1.64.1, or the stdout of one `--list` (its stderr was empty), and nothing in them is written by hand.

The runs are of `playwright.config.ts` and `rows.e2e.ts` beside this file: one project named `chromium`, as a browser target's is, retried once, as CI retries, and three rows that open no page, so no browser runs.
`ROWS_MODE` says how each row ends, so every run of the one selection holds the same three rows; the spec's head says what each mode does.
The two files were copied into a scratch directory beside a `node_modules` link to `packages/dispatch/node_modules` of a checkout that `bun install` had placed, which holds `@playwright/test` 1.64.1, and each command ran there with `NO_COLOR` unset (Playwright 1.64.1 otherwise prints a Node warning per worker) and `CI=true`, as a CI job's environment has it:

```sh
ROWS_MODE=skip bunx playwright test --reporter=list --output <directory> > skip.txt 2>&1      # exit 0
ROWS_MODE=flaky bunx playwright test --reporter=list --output <directory> > flaky.txt 2>&1    # exit 0
ROWS_MODE=none bunx playwright test --reporter=list --output <directory> > none.txt 2>&1      # exit 0
ROWS_MODE=failed bunx playwright test --reporter=list --output <directory> > failed.txt 2>&1  # exit 1
ROWS_MODE=skip bunx playwright test --reporter=list --grep-invert "row 3" --output <directory> > filtered.txt 2>&1  # exit 0
ROWS_MODE=skip FORCE_COLOR=1 bunx playwright test --reporter=list --output <directory> > skip-colour.txt 2>&1  # exit 0
bunx playwright test --list --reporter=list > list.txt                                        # exit 0
bunx playwright test --list --reporter=list --grep-invert "row 3" > list-filtered.txt         # exit 0
```

- `skip.txt`: 2 passed and 1 skipped, the second row having skipped itself while it ran.
- `flaky.txt`: 3 flaky, each row having failed on its first try and passed on its retry, and none passed.
- `none.txt`: 3 skipped, every row having skipped itself, as `visual.e2e.ts`'s rows do where `DISPATCH_E2E_VISUAL_SEED` is unset.
- `failed.txt`: 1 passed, 1 skipped and 1 failed on both tries.
- `filtered.txt`: `skip.txt`'s run with a filter on its command that leaves the third row out: 1 passed and 1 skipped.
- `skip-colour.txt`: `skip.txt`'s run in colour, as a run with `FORCE_COLOR` set prints it.
- `list.txt`: `Total: 3 tests in 1 file`, the selection's count.
- `list-filtered.txt`: `Total: 2 tests in 1 file`, the count of the selection with that filter.
