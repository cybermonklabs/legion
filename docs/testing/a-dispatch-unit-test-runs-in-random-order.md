# A Dispatch unit test runs in random order

`packages/dispatch/bunfig.toml` sets `[test] randomize = true`.
Bun reads that file only from the directory it starts in, and `bun run <script>` starts in the package's directory, so the file reaches `bun run test`, `test:web`, `test:web:cold`, `test:harness` and `test:repeat` from any directory, and with them CI's `//packages/dispatch:bun_test` and `//packages/dispatch:bun_test_harness_cached` targets and the weekly repeated run.
It also reaches a `bun test <file>` started in `packages/dispatch`, but not one started from the repository root or from a subdirectory.
Each `web/src/` and `e2e/` path below is under `packages/dispatch`, and each command runs there.

- To reproduce a failing row, run its file alone with the seed its lane printed in its summary (` --seed=<n>`):
  `bun run test:web web/src/<file> --seed=<n>`, `bun run test:web:cold web/src/<file> --seed=<n>` for a row of the web-cold lane, or `bun run test:harness e2e/__tests__/<file> --seed=<n>`.
  Add `--rerun-each=<k>` for a row that first failed on run k, which the report of `bun run test:repeat` names.
  The order of the tests in a file depends only on the seed and on that file, so this repeats the order the row failed in.
  A row that failed from the lane's load, such as one that times a real process, or from another file that ran beside it, can pass alone:
  run it with the files that ran beside it, or under the same load.

- No flag of `bun test` turns random order off: `--randomize=false` is refused, and `--no-randomize` still shuffles.
  `bun --config=<file> test …` reads that file in place of `bunfig.toml`, so with a file that does not set `randomize` it runs in file order:
  use that to read a failure, never to make a row pass.
  A row is never pinned to an order or skipped to make it pass.
  It is fixed at its cause.

- Read the order a run used from its junit file (`--reporter=junit --reporter-outfile=<f>`), not
  from its console: Bun prints no `(pass)` lines where `CLAUDECODE` or `AGENT` is set.

- `bun run test:repeat --lane <web|web-cold|harness> [--reruns <k>] [--seed <n>] [--deadline <s>] --out <dir>` runs one lane with every test run k times (`--rerun-each`), 20 when `--reruns` is left out, and writes a report of every row that failed, with how many of its runs failed, its seed and the command that runs it again, and of every failure that belongs to no row.
  A SIGTERM or a SIGINT stops it: it stops Bun and reports each test file a worker was in, with the run and the row it was in, by the row's place and name.
  One that comes after Bun has ended, while it writes its report, is named in the report beside Bun's results.
  A worker, or Bun's test process, killed from outside, as the out-of-memory killer kills one, is named the same way:
  each file it was in, with the run and the row.
  `.github/workflows/dispatch-unit-repeat.yaml` runs it weekly, each lane under three seeds, under a deadline that sends it that SIGTERM;
  the step `exec`s `timeout`, so the SIGINT that GitHub's runner sends a cancelled step, or one at its budget, reaches it too.
  The step also gives it that deadline as `--deadline`:
  Bun runs every run of a file one after another in one worker, so once a file's ended runs project its runs past the deadline (its latest ended run's end, then each run to come as fast as its fastest), the tool stops the leg then and names that file, its runs ended, its fastest run and the projection, rather than run on to the deadline.
  A file whose projection stays inside the deadline does not trigger a stop of the leg.
  A nonempty `DISPATCH_UNIT_REPEAT_PROJECTION_MS` that is not a whole number of milliseconds of at least 1 is refused with exit 2 before Bun starts, even without `--deadline`.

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
  The weekly workflow runs it as the `web-cold` lane with `--reruns 1`: a rerun of a file keeps the modules its first run loaded, so only the first run is cold.

- `bun run test:web:late-reads` is `test:web` with `web/src/__tests__/hold-read-answers.ts` added last to its preloads.
  That file wraps the `queryFn` of every TanStack query, so each read's answer reaches its cache one turn of the real event loop after its request has answered, while what a page draws without a read comes at once.
  A row that waits for what the page draws at once, then reads what a read brings without waiting for it, fails there under every seed, where under `test:web` it fails only on a runner loaded enough to split the two commits:
  a row of `settings.test.tsx` read the sidebar's Settings link after the page's heading, and the sidebar draws its links only once its inbox, pinned issues and projects have answered.
  The wait is the real `setImmediate`, which a fake clock does not hold, and a cache a row seeds, a mutation and a write of the page's store run no `queryFn`, so none of them is held.
  A row that fails there and passes under `test:web` reads before it waits.
  Waiting fixes none of three other kinds of failure, which the head of `hold-read-answers.ts` names:
  a row that times a read's answer (the query client's own rows, a write's 401 path through the sign-in check), a row that ends while a read it never reads is out, whose late answer React reports outside `act`, and a page that never reaches the state its row waits for, which is a finding about the page.
  No workflow runs the lane: it is for a change to a test that reads what a read draws, and for a search of that class.

- On a held clock (`jest.useFakeTimers()`), the work a fake timer's callback starts can run after the clock has moved past the timer's due time.
  Bun 1.4.4 runs the promise reactions that callback queues inside `jest.advanceTimersByTime`, at the timer's due time, until the file's run first resumes after awaiting a real event-loop task: a real `setTimeout`, `setImmediate`, file read or first `import()` of a module, awaited in the row, in a hook, or in any row before it in the file.
  From then to the end of the file, it runs them only after the call returns, when the clock reads the end of the advance.
  So the rows that ran before it in its file, as well as its own awaits, decide which.
  A row that reads the clock in such work moves it in steps that end on each due time, 1 ms for whole-millisecond timers, and lets that work reach its read before the next step.
  To check a row both ways, run it once as it is and once with a preload whose `beforeEach` awaits a real 1 ms `setTimeout`.

- A spy or a stub on a DOM method goes on the prototype that owns it, which `Object.hasOwn` tells:
  happy-dom's `Element.prototype`, not `HTMLElement.prototype`, owns `getBoundingClientRect`, `scrollTo` and `scrollIntoView`.
  A restore, Bun's `mockRestore` or an assignment, leaves an own copy on a prototype that only inherited the method, and that copy shadows every later spy on the owner.

- A `localStorage` method is replaced on the storage itself, as `onLocalStorage` in
  `web/src/features/project/IssuesTable.test.tsx` does, never on `Storage.prototype`: happy-dom
  copies the prototype's method onto the storage the first time it is read, and a spy on the
  prototype after that never reaches it.

- A row that reads a Markdown body or a lazily loaded part in the commit that mounts it first waits for it (`warmMarkdownRenderer()` from `web/src/features/refs/markdown-engine.ts`, or a `findBy*` query), because the earlier row that loaded it may run after it.
  A lazily loaded part is anything that renders from a module that `import()` or `lazy()` loads, not the Markdown engine alone.
  `DocumentView` draws in the commit that mounts it only once the editor's style sheet has loaded as well, so a row that reads its document in that commit also awaits `loadEditorStyles()` from `web/src/features/doc/editor-styles.ts`, as `DocumentView.test.tsx` and `VersionView.test.tsx` do.
  A row whose wait can end before such a load does warms the module before it mounts:
  a `waitFor` or `findBy*` on a held clock (`jest.useFakeTimers()`) spends its budget in fake time, and a load can outlast a `timeout` a row sets below the suite's budget (`web/src/__tests__/setup.ts`).
  The web-cold lane holds each lazy load 1 s, and the engine's loads come one after another, 2 to 3 s in all:
  rows of `reference-titles.test.tsx` and `document-references.test.tsx` that waited 2 s, and rows of `SearchPalette.test.tsx` on a held clock, failed there.
  A test file whose rows mount a lazily loaded part that no row reads, such as the shell's margin, imports that module at its top:
  a load that a row starts can arrive between two of that row's `act` scopes or in a later row, where React reports a suspended resource outside `act` (`web/src/app-sign-out.test.tsx`, `web/src/app.test.tsx`, `web/src/__tests__/responsive-shell.test.tsx` and `web/src/features/agents/AgentsPage.test.tsx` do).

- A harness test drops a database it made with `dropDatabase` from `e2e/psql.ts`, never with
  `drop database … with (force)`, which refuses a login that is not a superuser, as CI's is not,
  while an autovacuum worker is attached (the doc of `dropDatabase` says why).
