# A Dispatch unit test runs in random order

`packages/dispatch/bunfig.toml` sets `[test] randomize = true`.
Bun reads that file only from the directory it starts in, and `bun run <script>` starts in the package's directory, so the file reaches `bun run test`, `test:web`, `test:web:cold` and `test:harness` from any directory, and with them CI's dispatch-ui lanes and the weekly repeated run.
It also reaches a `bun test <file>` started in `packages/dispatch`, but not one started from the repository root or from a subdirectory.
Each `web/src/` and `e2e/` path below is under `packages/dispatch`, and each command runs there.

- To reproduce a failing row of a repeat leg, run the command from its step summary, with the file, the leg's `--seed=<n>` and `--rerun-each=<k>`, and the cold preload if the leg used it.
  For a regular run, use its printed seed with `bun run test:web web/src/<file> --seed=<n>`, `bun run test:web:cold web/src/<file> --seed=<n>` or `bun run test:harness e2e/__tests__/<file> --seed=<n>`.
  The order of the tests in a file depends only on the seed and on that file.
  A row that failed from the lane's load, such as one that times a real process, or from another file that ran beside it, can pass alone:
  run it with the files that ran beside it, or under the same load.

- No flag of `bun test` turns random order off: `--randomize=false` is refused, and `--no-randomize` still shuffles.
  `bun --config=<file> test …` reads that file in place of `bunfig.toml`, so with a file that does not set `randomize` it runs in file order:
  use that to read a failure, never to make a row pass.
  A row is never pinned to an order or skipped to make it pass.
  It is fixed at its cause.

- Read the order a run used from its junit file (`--reporter=junit --reporter-outfile=<f>`), not
  from its console: Bun prints no `(pass)` lines where `CLAUDECODE` or `AGENT` is set.

- `.github/workflows/dispatch-unit-repeat.yaml` runs the web, web-cold and harness lanes each week, under three seeds per lane.
  Each leg uses the shared CI wrapper to run `bun run <script> [--preload <file>] --randomize --seed <n> --rerun-each <k> <target>` with Bun's JUnit reporter.
  The step summary lists failed rows, their files, the leg's seed, and commands to rerun them.
  When Bun ends before reporting every result, the summary says what is missing and distinguishes files Bun was still running at an interruption from worker crashes.
  The leg script passes the runner's cancellation signals to GNU `timeout`, which also enforces the leg's deadline.
  Bun runs every run of a file one after another in one worker, so the leg script also projects each file's last run from the runs that ended (`.github/scripts/dispatch-unit-repeat-progress.ts`, a preload, writes each run's start and end): its latest run's end, then each run to come as fast as its fastest.
  Once a projection passes the deadline, the script stops the leg then, and the summary names that file with its runs ended, its fastest run and the projection; a file whose projection stays inside the deadline stops nothing.
  The artifact keeps the wrapper's record, the deadline status and Bun's stderr.

- `bun run test:harness` is one `bun test` whose preload fills the Playwright listing cache
  before each file's rows start.
  Under `--parallel`, Bun loads the preload for each file with that file in `process.argv`.
  It warms only that file's listings, or the whole table when argv names no file in the package.
  A file with no listing reader starts none.
  Within each preload, the first listing runs alone, then at most two run at once, each under its own subprocess bound.
  A failed or over-bound listing rejects the preload with the listing's error and fails that file; other files still run.
  All test arguments go directly to Bun, including the repeat lane's seed and reruns.

- The harness shares successful JSON listings across files, processes and reruns in `packages/dispatch/node_modules/.cache/dispatch-listings`.
  The key includes the config path, arguments, extra reporters, child environment, Bun and Playwright versions, and the paths and contents of the listing's suite, source and manifest inputs.
  Any changed input misses.
  A wait for another process's key ends with an error if the owner fails to publish the entry; it does not start another listing.
  A process that makes a listing first takes one of two run slots, lock directories in the cache directory that every process using it shares, so at most two listing children run at once across the eight workers.
  The first listing of a run takes a slot alone, and its success writes a marker for the run, named by the PID and start time of the `bun test` process, that opens the second slot.
  A later run, even one whose `bun test` has a reused PID, starts alone again, and each made listing removes the markers of runs that have ended.
  A slot whose holder died is retired at the next look.
  The wait for a slot has no bound of its own: each holder keeps its slot for one listing, under that listing's own bound.
  Set `DISPATCH_E2E_NO_LISTING_CACHE=1` to skip warming and have the rows run Playwright without reading or writing the listing cache or taking a run slot.

- A rerun of a file keeps every module the run before loaded, so a module-level store or cache keeps what that run left in it.
  Where a row needs such state empty, the module exports a reset and the preload (`web/src/__tests__/setup.ts`) runs it after each row (`resetRowReferenceReadings`, for the readings and key-list ids `row-references.ts` keeps, runs before each row too).
  State a module keeps across rows on purpose stays, such as the loaded Markdown engine (`markdown-engine.ts`).
  Without that reset, `row-references.test.ts` fails on a rerun:
  a row that counts readings finds texts read, or ids of lists of keys given, by rows that ran before it, and counts fewer reads than it expects.

  A counter on a shared engine method forwards every argument.
  Dropping `rawHtml` changes whether the parser keeps HTML comments.
  The engine is reused by later files, so restore its original method even if setup or cleanup throws.
  Use `countEngineParses` (`web/src/__tests__/display-trees.ts`) with `try`/`finally`, or the per-row spy cleanup in `web/src/features/refs/stored-text-drawing.test.tsx`.

- `bun run test:web:cold` is `test:web` with `web/src/__tests__/hold-lazy-loads.ts` added last to its preloads.
  That file registers its plugin in its `beforeAll`, where the test file's rows begin.
  From then on it holds back each load of every script module that the sources of `web/src`, tests aside, load with `import("<literal>")`, the `lazy()` pages and the Markdown engine among them, for `DISPATCH_COLD_HOLD_MS` milliseconds of real time, 1000 when unset.
  So every row that runs while such a module is held finds it unloaded, not only the row that random order puts first in its file.
  A load written another way, such as an `import()` of a computed specifier, and a style sheet are not held (the head of `hold-lazy-loads.ts` says how it lists them).
  A module the test file imports itself is loaded before its rows begin, unheld; a lazy load that the file's own `beforeAll` starts is held.
  A row that fails there and passes under `test:web` reads before it waits;
  a row that waits and still fails there ran out its wait behind a chain of holds, one lazy module loading the next, which a smaller `DISPATCH_COLD_HOLD_MS` tells apart.
  The weekly workflow runs it as the `web-cold` lane with `--rerun-each 1`: a rerun of a file keeps the modules its first run loaded, so only the first run is cold.

- A spy or a stub on a DOM method goes on the prototype that owns it, which `Object.hasOwn` tells:
  happy-dom's `Element.prototype`, not `HTMLElement.prototype`, owns `getBoundingClientRect`, `scrollTo` and `scrollIntoView`.
  A restore, Bun's `mockRestore` or an assignment, leaves an own copy on a prototype that only inherited the method, and that copy shadows every later spy on the owner.

- A `localStorage` method is replaced on the storage itself, as `onLocalStorage` in
  `web/src/features/project/IssuesTable.test.tsx` does, never on `Storage.prototype`: happy-dom
  copies the prototype's method onto the storage the first time it is read, and a spy on the
  prototype after that never reaches it.

- A row that reads a Markdown body or a lazily loaded part in the commit that mounts it first waits for it (`warmMarkdownRenderer()` from `web/src/features/refs/markdown-engine.ts`, or a `findBy*` query), because the earlier row that loaded it may run after it.
  A lazily loaded part is anything that renders from a module that `import()` or `lazy()` loads, not the Markdown engine alone.
  A row whose wait can end before such a load does warms the module before it mounts:
  a `waitFor` or `findBy*` on a held clock (`jest.useFakeTimers()`) spends its budget in fake time, and a load can outlast a `timeout` a row sets below the suite's budget (`web/src/__tests__/setup.ts`).
  The web-cold lane holds each lazy load 1 s, and the engine's loads come one after another, 2 to 3 s in all:
  rows of `reference-titles.test.tsx` and `document-references.test.tsx` that waited 2 s, and rows of `SearchPalette.test.tsx` on a held clock, failed there.
  A test file whose rows mount a lazily loaded part that no row reads, such as the shell's margin, imports that module at its top:
  a load that a row starts can arrive between two of that row's `act` scopes or in a later row, where React reports a suspended resource outside `act` (`web/src/app-sign-out.test.tsx`, `web/src/app.test.tsx`, `web/src/__tests__/responsive-shell.test.tsx` and `web/src/features/agents/AgentsPage.test.tsx` do).

- A harness test drops a database it made with `dropDatabase` from `e2e/psql.ts`, never with
  `drop database … with (force)`, which refuses a login that is not a superuser, as CI's is not,
  while an autovacuum worker is attached (the doc of `dropDatabase` says why).
