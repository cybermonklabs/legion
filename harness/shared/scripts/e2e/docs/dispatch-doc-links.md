# dispatch-doc-links.sh

- `dispatch-doc-links.sh`

  the driver of the after-merge check `c-doc-links-production`: every step of the browser check `c-doc-links`, through its driver `packages/dispatch/e2e/doc-links.e2e.ts`, on a Dispatch stack built at the commit `--commit` names, with the `doc-links*.ts` files of the checkout the script is in;
  and the production check's own assertion of each first load of step (1): no single comment, ask or message read is sent for a link written with a whole id or for an open-ask card.
  The base run, at the commit of `main` the change started from, is the negative control and writes the ledger the head run is held to.

```bash
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bash scripts/e2e/dispatch-doc-links.sh --commit <B> --mode base --out "$TMPDIR/doc-links/base"
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bash scripts/e2e/dispatch-doc-links.sh --commit <P> --mode head \
  --base-ledger "$TMPDIR/doc-links/base/doc-links-base.json" --out "$TMPDIR/doc-links/head"
# → "dispatch doc links head: PASS in <n>s", exit 0
```

`<P>` is the commit production's `/healthz` names, and `<B>` the commit of `main` the change started from.
For the check, the checkout the script runs from is at `<P>` too, so the driver is the one read at `<P>`, and both runs take its bytes.
Head runs require native link destinations.
The driver accepts the legacy form when complete Git history places the built head before native links and neither run draws native destinations.
Generate the base ledger with the same driver version as the head.
The script reaches no deployed server: the stack, its fixtures and every write the steps make are the run's own.

## What a run does

Each item names a step of the run, then what it does.

- The commit

  `--commit` is resolved in the repository of the script's checkout, and its tree is taken with `git archive` into a work directory under `TMPDIR`, so the checkout is never touched.
  The tree's own `packages/dispatch/e2e/doc-links*.ts` files are removed, and every `doc-links*.ts` file of the checkout is copied in their place, whatever their number: the spec and each module it imports.
  The run refuses a checkout that holds no `doc-links.e2e.ts`.

- The run

  `bun install --frozen-lockfile` in the tree, then, from the tree's `packages/dispatch`, `bun run build:contracts`, `bun --bun run build:web` and `bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output=<out>/playwright e2e/doc-links.e2e.ts`, with `DOC_LINKS_MODE`, `DOC_LINKS_OUT`, `DOC_LINKS_COMMIT` (the resolved commit) and, in head mode, `DOC_LINKS_BASE`.
  The script sets `DOC_LINKS_LEGACY_HEAD` for the driver from the built head's Git history.
  The explicit `--bun` builds even an older tree's dashboard on Bun, while Playwright keeps its Node runtime.
  That builds the contracts, the SPA and the Dispatch server of the tree, and starts one stack with a Postgres of its own from `DISPATCH_E2E_PG_BIN`.
  Before it, the script drops every other `DISPATCH_E2E_*`, `PLAYWRIGHT_BASE_URL`, `DATABASE_URL` and `DOC_LINKS_*` the shell exports, and prints each name it drops: each would point the suite at a server, a database or a harness the run did not start.

- The first loads

  The initial load of each page of step (1), which the driver calls its first load, is the browser context `load-first` or `load-second`, from its start through the last request the ledger's record of that load (`steps.s1.first` or `steps.s1.second`) lists.
  A single read is a GET of the network ledger whose `multi` is null.
  It counts where it reads a comment, an ask or a message, except the read of the whole record behind the link written with a shortened id, which the assertion does not name and which `summary.json` lists apart.
  In head mode a count above zero fails the run, and so does a ledger with no record of a first load.
  In base mode the counts are reported and not asserted: the driver's own negative control of (1) already fails a base whose first load sends no single read of each linked comment and two of each block's ask.

## Prerequisites

The host needs `go`, `bun`, `git`, `tar`, `jq`, `psql`, `python3`, `sha256sum` and `nproc` on `PATH`, and network access for `bun install` and Go's modules.

`DISPATCH_E2E_PG_BIN` is required: a directory holding `initdb` and `pg_ctl`, such as `/usr/lib/postgresql/18/bin`, of an installation that has the `vector` extension.

Playwright's Chromium must be downloaded for the Playwright the tree at `--commit` pins.
The suite's hook refuses a run without it, naming `bun run e2e:install`.

The checkout's repository must hold `--commit`.
A clone made with `--depth 1` lacks the base commit; `git fetch --depth=1 origin <B>` adds it, and a clone made with `--filter=blob:none` holds every commit.

`--out` is an absolute directory that is empty or does not exist yet, so no earlier run's ledger reads as this run's.

## Where it runs

Run it in a Linux build Job that requests at least 4 CPU, never in an issue pod.
Step (4) bounds each title at 5 s after the held reads are released, and on 1 CPU that bound measures the machine more than the build.
Run both modes in the same Job, the base first.
The script records the CPU the run had (`nproc` and the cgroup's `cpu.max`), not the Job's request: record the Job and its CPU request beside `summary.json`.

## Outputs

Everything goes in `--out`.

- `doc-links-<mode>.json` and `doc-links-<mode>-network.jsonl`

  the driver's ledger and every request of every browser context, as the suite's document describes them.

- `playwright/`

  the row's output directory: the steps' screenshots and the trace.

- `run.stdout` and `run.stderr`

  the e2e run's output; `run.stderr` holds the stack's server log, with each request's access-log line.
  The summary reads that line by its members' names in either form the built tree's server writes it: the JSON object whose `message` is `dispatch: request`, or, for a tree older than that form, slog's text line whose `msg` is.

- `install.log`

  what `bun install` printed.

- `summary.json`

  the mode;
  the commit asked for, the commit built and its tree;
  the driver: this script's path, the checkout's `HEAD`, each copied file with its sha256, whether its bytes are the file at that `HEAD`, and whether the built commit held it already, the same bytes or others;
  in head mode the base ledger's path, sha256 and commit;
  the e2e run's exit status;
  each step's verdict from the ledger, and in base mode its negative controls;
  the single reads of each first load, each with its request, its answer and the seed's token for the record it reads;
  the entry chunk the tree's SPA build names and each `web_build` the access log names, which is the client bundle the pages loaded;
  the access-log line of each read of several records of the first loads, whose `user_agent` is `doc-links/<mode>/<context>/multi-<n>`, with its `status`, `elapsed_ms`, `bytes`, `db_ms` and `db_wait_ms`;
  a member whose single read answered a server fault writes a line of its own under the same `user_agent`, with `member_of`, and that line is not listed here;
  and the CPU the run had.

The run prints one verdict line before its last: the steps as the ledger judged them, base's negative controls, and the single reads of each first load.
It fails when the e2e run fails or `tee` could not write all of the run's stdout to `run.stdout`, and in head mode also when the first-load assertion fails.
The work directory, which holds the commit's tree with its `node_modules` and builds, is removed when the run passes and kept, with its path printed, when it fails.
