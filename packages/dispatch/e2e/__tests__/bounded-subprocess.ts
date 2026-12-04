/** The bounds and waits of this directory's rows and hooks. `runBounded` gives the shared
 *  `@legion/test-fixtures/bounded-run` runner a bound from this table and the base directory of
 *  the child label, so the cost line names the calling file relative to `packages/dispatch`.
 *  `rowLimit` gives a row time to read the child's failure before the row's own guard fires;
 *  `whether` and `eventually` wait for a state another process reaches, under the short bound.
 *
 * A process a row or hook drives rather than waits for starts outside it by design, since a bound
 * would kill a process its row is still using: the probe the nine driven rows of
 * `delivery-live-probe.test.ts` read line by line and stop, the proxies the hooks of
 * `round-robin-proxy.test.ts` and `plain-http-proxy.test.ts` start, the fake Envoy of
 * `fake-envoy.test.ts`, the hosts of the
 * fake Dispatches and of the stand-in edges that `fakeHost` of `outside-path-reach-fixtures.ts`
 * starts, one for each fake a row of the four `outside-path-reach*` test files or of the three
 * `outside-edge-refusals*` ones asks for, the processes `local-instance-support.test.ts` starts
 * through its `Supervisor`, the stand-in Dispatches `prepareStandIn` of
 * `outside-agent-tailnet-stand-ins.ts` starts, and the squatters `squat` of
 * `outside-agent-acceptance.test.ts` leaves running until its row ends. Three subprocesses a row
 * can wait for run outside it, as stated edges. One is the psql of `e2e/psql.ts` (the rows and
 * hooks of `psql-session.test.ts`, and the scratch databases of `replace-blocks-guard.test.ts`),
 * whose `sqlAt` `e2e/harness-postgres.ts` and `e2e/local-instance.ts` call too, so bounding that
 * psql would reach past `e2e/__tests__/`. Another is the shared runner's `ps` on a machine with
 * no `/proc`, which runs with no bound. Linux lists its processes under `/proc` and never runs
 * that `ps`. The third is the shell of two synchronous waits for a port, each ended by its own
 * clock within 11 s: the one `squat` of `outside-agent-acceptance.test.ts` waits for while it
 * takes a port over, synchronous because the listener stop it follows is and the port must be
 * taken before that stop returns, and the stand-in Dispatch's readiness wait in
 * `outside-agent-tailnet-stand-ins.ts`.
 *
 * `bun test` collects only a file whose name carries a `test` or `spec` token, `*.test.ts` and
 * its kin (`collectedTestFile` of `e2e/row-limits.ts` holds the measured set), so a plain `.ts`
 * module under `__tests__/` runs nowhere by itself, and `e2e/tools/row-map.ts` can import it, as
 * it already imports `e2e/__tests__/playwright-listing.ts`.
 *
 * What a bound is. A bound stops a child that is stuck. It is no budget for a slow one. The
 * end-line and late-open rows of `delivery-live-probe.test.ts` read the probe's own `open` and
 * `end` lines. One of its rows reads a probe's time against its flag: the hold of a connection
 * never answered. It holds that time to at least half the flag's 1 s and under a limit of at least
 * three times the largest correct reading under load, rounded up, by the rule below, beside its
 * exit code and stderr; a slow probe fails there only when it is more than three times slower
 * than any correct one measured. A bound exists so that a child which will never end fails with a
 * name, before its job is killed from outside.
 *
 * The rule for each value: each bound is at least three times the largest reading of its kind.
 * The readings behind `short`, `listing` and `generation` are the largest cost lines of the
 * five-run whole-lane checks recorded on the issue that set these bounds, at heads 32078f86 through
 * a691dbe5, each run `bun test --parallel --timeout 60000 e2e/__tests__` under nine busy loops,
 * three per CPU, on a pod of 3 CPUs, from 2026-11-15 to 2026-11-16. Three readings are older, and
 * each names the run it came from: the driver's 3.59 s and the listing's 76.20 s and 78.4 s. A
 * later run may read more: a bound holds while it stays at least three times the largest reading
 * of its kind, and that is what a reader of a new run checks. The reading behind `twoStackBuild`
 * was taken from cold, on a pod with four cores.
 *
 * - `short`, against 11.95 s: what the one `playwright test --help` of `playwright-argv.test.ts`
 *   cost. The other short commands, the two compare-recordings runs, the two `bun --eval`
 *   probes, and the harness and import children, read 7.39 s or less; so do the driver of
 *   `replace-blocks-guard.test.ts` and its psql and tail, at most 3.59 s (in the check at
 *   dc68da15 on 2026-11-15), 0.803 s and 0.19 s.
 * - `listing`, against 113.61 s, one of four listings started at once, in a whole-lane run under
 *   nine busy loops, three per CPU, on a pod of 3 CPUs, on 2026-11-16; against 76.20 s, the
 *   largest of the 22 listings of two such runs on 2026-11-15; and against 78.4 s, the spec's
 *   reading of the first listing in a fresh checkout of main at c0c49979, on a pod of 2 CPUs
 *   under six busy loops, on 2026-11-11, whose next two listings read 6.9 s and 7.0 s.
 * - `generation`, 30 s above the listings inside it. The `row-map` generation starts two listings
 *   of its own, so the inner bound fires first and the inner message is what the reader sees. The
 *   30 s is the tool's own start and the work it does outside its two listings. The generation
 *   that `row-map.test.ts` waits for cost 45.23 s at most.
 * - `twoStackBuild`, against about nine minutes, measured from cold on that four-core pod. That
 *   child builds two stacks, and each stack is a Go build and an initdb.
 * - `edgeRun`, against 175.0 s: the slowest of 30 runs, one after another, of
 *   `e2e/acceptance/outside-edge-refusals.sh` against one stand-in edge of its tests, with their
 *   lists and probe bounds, on a dev box of 288 CPUs at a 1-minute load of 1,024 to 1,892 on
 *   2026-11-21. Their median was 3.6 s, and 9 of the 30 took 55 s to 175 s, each a run whose every
 *   probe answered and whose verdict was right, slowed throughout by the starting and ending of
 *   its processes, never by a probe's timeout. A tester's 80 runs of the script against a TLS
 *   edge at a load of about 1,000 to 1,500 the day before read a median of 2.7 s and at most 86.3
 *   s, and under the `short` bound rows of these runs were killed at 60 s in four whole-file runs.
 *   Three times 175.0 s, rounded up to the minute, is 540 s. A run that stops before any probe, at
 *   an input it refuses, stays under `short`.
 * - `codexRun`, against 55.52 s: the slowest of 29 runs of `e2e/acceptance/outside-agent-codex.sh`
 *   against the stand-ins of `outside-agent-codex.test.ts`, its rows started one, two, three and
 *   five at once, on a dev box of 288 CPUs at a 1-minute load of about 1,100 on 2026-11-21. Under
 *   `short` those runs read 1.94 s to 55.52 s, slowed by the start of the 20 or so Bun processes
 *   each run starts and by the leg's polls. Three times 55.52 s, rounded up to the minute, is
 *   180 s. A run that stops before any Codex starts, at an input it refuses, stays under `short`.
 * - `stoppedLeg`, against 28.24 s: the slowest of 35 drivers of the stop rows of
 *   `unit-repeat.test.ts`, each a copy of the repeat tool over a package of one or two files with
 *   its Bun, the stop, the kill or the cancel the row sends, its names runs and its count of what
 *   was left: the seven rows that run such a driver, 5 runs each, on 3 CPUs (`taskset`) with 9
 *   busy loops on them, on a dev box of 288 CPUs at a 1-minute load of 1,233 to 1,466 on
 *   2026-11-21. The others took 6.15 s to 15.92 s. Three times 28.24 s, rounded up to the next
 *   half minute, is 90 s. That driver counted what was left with one `find` over every process's
 *   `/proc/<pid>/cwd`, which took 1.3 to 11.5 s alone on that box; the driver since walks its own
 *   tree instead, and its 35 runs on 8 CPUs (`taskset`, under a CPU quota of 8) with 16 busy loops
 *   on them, on that box at a load of about 400 the same day, took 0.28 s to 2.81 s.
 * - `publicRun`, against 67.59 s: the slowest of 1,008 runs of `e2e/acceptance/outside-agent-public.sh`
 *   against the stand-ins of `outside-agent-public.test.ts`, each of which ended by itself, in two
 *   build pods of 10 CPUs under gVisor on 2026-11-26. In each pod the file's two rows, six runs a
 *   pass, ran one pass after another beside the whole lane looping, for 30 minutes, then 25 more
 *   with ten fork-exec loops beside them too. At #5655's head, 990aaf97f9e8, which still ran these
 *   rows under `short` (run 20261126T101920Z-990aaf97f9e8-4fdc), 540 runs read medians, by row and
 *   stretch, of 20.9 s to 21.6 s and at most 67.59 s. At a tree of this bound with open #5697's
 *   change, which ends the stand-in's relay socket at the leg's first trade after its refusal (run
 *   20261126T123513Z-f04c01c78a5f-3aba), 468 runs read medians of 25.6 s to 26.9 s and at most
 *   65.78 s. A complete run starts the stand-in probe, a Bun process, 26 times and sleeps 10 s
 *   between two trades. Under `short` one such run was killed at 60.08 s in a whole-suite run at
 *   62602165bd9e the same day, while five others of the same file took 23.4 s to 33.2 s. Three
 *   times 67.59 s, rounded up to the minute, is 240 s: 3.55 times the larger maximum.
 * - `publicT5Diagnostic`, against 9.905 s: the largest of 150 starts from the public leg's child
 *   spawn to its T5 relay hold, in 30 runs on a three-CPU gVisor build pod beside eight busy loops
 *   on 2026-11-26. Each run used the file's parallel P6 row and its browser row; the starts read
 *   6.018 s minimum, 9.1415 s median and 9.905 s maximum. Three times the maximum is 29.715 s,
 *   rounded up to 30 s.
 *
 * Where a stuck child fails. A stuck child fails at its own bound, counted from its start, on a
 * laptop as in CI: a `short` child after 60 s, a public T5 diagnostic child after 30 s, a stop
 * row's driver (`stoppedLeg`) after 90 s, a listing after 6 minutes, the generation after 6.5
 * minutes, a run of the Codex leg after 3 minutes, a run of the public leg after 4 minutes, a run
 * of the edge check after 9 minutes, and
 * the two-stack build after 30 minutes.
 * A row's limit is what `rowLimit` reads from the bounds of what the row waits for, plus 30 s for
 * its own work, so the child's bound fires before the row's limit and the failure names the child.
 * The lane runs in the `dispatch-ui-harness` job of `.github/workflows/ci-job-dispatch-ui.yaml`,
 * whose limit is 15 minutes. That job ran green in 224, 256, 230 and 251 s (jobs 140633429753,
 * 140641118486, 140655511529 and 140663760909) on 2026-11-27, and the lane started 84 to 102 s
 * in. A stuck listing therefore fails about 8 minutes into the job, and a stuck run of the edge
 * check about 11: longer than any green run of the job, and inside its limit, so the job reports
 * the failure rather than losing it to a kill from outside. The largest row limit below the
 * two-stack row's is 1 110 000 ms, on the edge check's host-name row, which runs the check twice;
 * a hung run of it fails at its own 540 s bound, and the row's limit fires only when the row itself
 * stalls outside its children. Each row that runs the edge check once states 570 000 ms, and the
 * two rows that start seven `short` children one after another state 450 000 ms (the first rows of
 * `harness-signin.test.ts` and of the `DISPATCH_E2E_PROCESSES` block of
 * `round-robin-proxy.test.ts`, each read from its lists through a spread the guard does not
 * total): a hung child of either fails at its own 60 s bound. The two-stack row's 1 830 000 ms is
 * longer than the job and never fires there: that row skips unless `DISPATCH_E2E_PG_BIN` or
 * `DISPATCH_E2E_PG_IMAGE` names a Postgres, and no job of `ci.yaml` names either.
 */

import { fileURLToPath } from "node:url";
import {
  type AtOnce,
  type BoundedOptions,
  type BoundedRun,
  beforeDeadline,
  pastDeadline,
  rowLimitFor,
  runBounded as runChild,
} from "@legion/test-fixtures/bounded-run";

// Kept while the production looks and the replace-blocks guard still import it from here.
export { masked } from "@legion/test-fixtures/bounded-run";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** The bound each kind of child is stopped at, in milliseconds. The header holds the reading
 *  behind each one. */
export const bounds = Object.freeze({
  /** One command that starts nothing: a help, a refusal, a probe, an import. */
  short: 60_000,
  /** One `playwright test --list` run. */
  listing: 360_000,
  /** `bun e2e/tools/row-map.ts`, which starts two listings of its own. */
  generation: 390_000,
  /** The `bun --eval` of `second-global-setup.test.ts`, which builds two stacks. */
  twoStackBuild: 1_800_000,
  /** One run of `e2e/acceptance/outside-edge-refusals.sh` that probes a stand-in edge. */
  edgeRun: 540_000,
  /** One run of `e2e/acceptance/outside-agent-codex.sh` against the stand-ins of its tests. */
  codexRun: 180_000,
  /** One driver of a stop row of `unit-repeat.test.ts`: a copy of the repeat tool, its Bun, the
   *  stop or kill the row sends, and its names runs. */
  stoppedLeg: 90_000,
  /** The public leg's start through its T5 hold, measured under the row's parallel shape. */
  publicT5Diagnostic: 30_000,
  /** One run of `e2e/acceptance/outside-agent-public.sh` against the stand-ins of its tests. */
  publicRun: 240_000,
});

/** The name of a bound, which is what a row and a run name rather than a number. */
export type BoundName = keyof typeof bounds;

/** The limit a row states for itself, in milliseconds. Each name is a bound of this harness:
 *  for a child, or for a wait such as `eventually` that ends at the short bound. */
export function rowLimit(...waits: readonly (BoundName | AtOnce<BoundName>)[]): number {
  return rowLimitFor(bounds, ...waits);
}

/** Reads `holds` until it answers true, and answers true; answers false once `ended` answers true
 *  first, or once the short bound has passed. A state another process reaches - a write to a
 *  file, a process leaving the table, a log line - raises no event a row can await, so the row
 *  reads it until it is there. The short bound only ends a wait that would not end by itself: a
 *  state that never comes, or a read of `holds` that never settles. Each read races the time
 *  left, so a read still pending at the bound answers false there. A row that waits here, or in
 *  `eventually` below, names `"short"` in its `rowLimit` for each such wait, so the row's clock
 *  fires after this one. The reads are 25 ms apart, a gap no verdict reads: it is only how soon
 *  after its coming a state is seen. */
export async function whether(
  holds: () => boolean | Promise<boolean>,
  ended: () => boolean = () => false
): Promise<boolean> {
  const deadline = performance.now() + bounds.short;
  for (;;) {
    const answer = await beforeDeadline(holds(), deadline);
    if (answer === pastDeadline) return false;
    if (answer) return true;
    if (ended() || performance.now() > deadline) return false;
    await Bun.sleep(25);
  }
}

/** Waits as `whether` does, with no `ended`, and throws naming `what`, the state the row waited
 *  for, where the short bound passed before it came. */
export async function eventually(
  what: string,
  holds: () => boolean | Promise<boolean>
): Promise<void> {
  if (!(await whether(holds))) {
    throw new Error(`waited the short bound of ${bounds.short} ms for ${what}, and it never came`);
  }
}

/** Answers whether `waiting` has settled yet, without awaiting it. `silence-read.test.ts` keeps
 *  a copy of its own, since importing this module adds its exit and signal listeners. */
export function watch(waiting: Promise<unknown>): () => boolean {
  let settled = false;
  const done = () => {
    settled = true;
  };
  waiting.then(done, done);
  return () => settled;
}

/** Runs a child under a bound from this harness and labels it relative to the Dispatch package. */
export function runBounded({
  bound,
  ...options
}: Omit<BoundedOptions, "base" | "bound"> & {
  readonly bound: BoundName;
}): Promise<BoundedRun> {
  return runChild({ ...options, bound: { name: bound, ms: bounds[bound] }, base: dispatchPackage });
}
