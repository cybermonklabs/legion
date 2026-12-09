/** A bound stops a stuck child, measured from its start, so the runner can report which child
 *  failed before the test or job ends. Each bound is at least three times the largest reading of
 *  its kind. A run that stops at an input it refuses, before any edge probe or Codex start,
 *  stays under `short`. A hung child fails at its own bound; the row's guard only fires if the
 *  row itself stalls outside its children.
 */
import {
  type AtOnce,
  type BoundedOptions,
  type BoundedRun,
  rowLimitFor,
  runBounded as runChild,
} from "@legion/test-fixtures/bounded-run";

export const bounds = Object.freeze({
  /** The web harness's `short` bound (60 s). See the readings in the head comment of
   *  `packages/dispatch/e2e/__tests__/bounded-subprocess.ts`. */
  short: 60_000,
  /** Against 175.0 s: the slowest of 30 runs, one after another, of `outside-edge-refusals.sh`
   *  against one stand-in edge of its tests, with their lists and probe bounds, on a dev box of
   *  288 CPUs at a 1-minute load of 1,024 to 1,892. Their median was 3.6 s, and 9 of the 30 took
   *  55 s to 175 s, each a run whose every probe answered and whose verdict was right, slowed
   *  throughout by the starting and ending of its processes, never by a probe's timeout. A tester's
   *  80 runs against a TLS edge at a load of about 1,000 to 1,500 read a median of 2.7 s and at
   *  most 86.3 s; under `short`, rows of these runs were killed at 60 s in four whole-file runs.
   *  Three times 175.0 s, rounded up to the minute, is 540 s. */
  edgeRun: 540_000,
  /** Against 55.52 s: the slowest of 29 runs of `outside-agent-codex.sh` against the stand-ins of
   *  `outside-agent-codex.test.ts`, its rows started one, two, three and five at once, on a dev
   *  box of 288 CPUs at a 1-minute load of about 1,100. Under `short` those runs read 1.94 s to
   *  55.52 s, slowed by the start of the 20 or so Bun processes each run starts and by the leg's
   *  polls. Three times 55.52 s, rounded up to the minute, is 180 s. */
  codexRun: 180_000,
});

export type BoundName = keyof typeof bounds;

/** Sum successive waits, take the largest of each concurrent group, and leave 30 s for the row. */
export function rowGuard(...waits: readonly (BoundName | AtOnce<BoundName>)[]): number {
  return rowLimitFor(bounds, ...waits);
}

/** Runs a child under a bound from this table and labels it relative to this directory. */
export function runBounded({
  bound,
  ...options
}: Omit<BoundedOptions, "base" | "bound"> & {
  readonly bound: BoundName;
}): Promise<BoundedRun> {
  return runChild({ ...options, bound: { name: bound, ms: bounds[bound] }, base: import.meta.dir });
}
