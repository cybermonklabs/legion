/** A bound stops a stuck child, measured from its start, so the runner can report which child
 *  failed before the test or job ends. Each bound is at least three times the largest reading of
 *  its kind. A run that stops at an input it refuses, before any edge probe or Codex start,
 *  stays under `short`.
 *
 *  Where a stuck child fails: 60 s for `short`, 30 s for the public T5 diagnostic, 3 minutes for
 *  the Codex leg, 4 minutes for the public leg, and 9 minutes for the edge check. The host-name
 *  row runs the edge check twice, so its guard is 1 110 000 ms; each edge row that runs it once
 *  has 570 000 ms. A hung child fails at its own 540 s bound; the row's guard only fires if the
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
  /** A short command such as a run that refuses an input. The short-command measurements topped
   *  out at 11.95 s for `playwright test --help`; the other short children took 7.39 s or less,
   *  including a shell driver's refusal at 3.59 s (dc68da15, 2026-11-15). */
  short: 60_000,
  /** Against 175.0 s: the slowest of 30 runs, one after another, of `outside-edge-refusals.sh`
   *  against one stand-in edge of its tests, with their lists and probe bounds, on a dev box of
   *  288 CPUs at a 1-minute load of 1,024 to 1,892 on 2026-11-21. Their median was 3.6 s, and 9
   *  of the 30 took 55 s to 175 s, each a run whose every probe answered and whose verdict was
   *  right, slowed throughout by the starting and ending of its processes, never by a probe's
   *  timeout. A tester's 80 runs against a TLS edge at a load of about 1,000 to 1,500 the day
   *  before read a median of 2.7 s and at most 86.3 s; under `short`, rows of these runs were
   *  killed at 60 s in four whole-file runs. Three times 175.0 s, rounded up to the minute, is
   *  540 s. */
  edgeRun: 540_000,
  /** Against 55.52 s: the slowest of 29 runs of `outside-agent-codex.sh` against the stand-ins of
   *  `outside-agent-codex.test.ts`, its rows started one, two, three and five at once, on a dev
   *  box of 288 CPUs at a 1-minute load of about 1,100 on 2026-11-21. Under `short` those runs read
   *  1.94 s to 55.52 s, slowed by the start of the 20 or so Bun processes each run starts and by
   *  the leg's polls. Three times 55.52 s, rounded up to the minute, is 180 s. */
  codexRun: 180_000,
  /** Against 67.59 s: the slowest of 1,008 runs of `outside-agent-public.sh` against the stand-ins
   *  of `outside-agent-public.test.ts`, each of which ended by itself, in two build pods of 10 CPUs
   *  under gVisor on 2026-11-26. In each pod the file's two rows, six runs a pass, ran one pass
   *  after another beside the whole lane looping, for 30 minutes, then 25 more with ten fork-exec
   *  loops beside them too. At #5655's head, 990aaf97f9e8, which still ran these rows under `short`
   *  (run 20261126T101920Z-990aaf97f9e8-4fdc), 540 runs read medians, by row and stretch, of
   *  20.9 s to 21.6 s and at most 67.59 s. At a tree of this bound with open #5697's change,
   *  which ends the stand-in's relay socket at the leg's first trade after its refusal (run
   *  20261126T123513Z-f04c01c78a5f-3aba), 468 runs read medians of 25.6 s to 26.9 s and at most
   *  65.78 s. A complete run starts the stand-in probe, a Bun process, 26 times and sleeps 10 s
   *  between two trades. Under `short` one such run was killed at 60.08 s in a whole-suite run at
   *  62602165bd9e the same day, while five others of the same file took 23.4 s to 33.2 s. Three
   *  times 67.59 s, rounded up to the minute, is 240 s: 3.55 times the larger maximum. */
  publicRun: 240_000,
  /** Against 9.905 s: the largest of 150 starts from the public leg's child spawn to its T5 relay
   *  hold, in 30 runs on a three-CPU gVisor build pod beside eight busy loops on 2026-11-26. Each
   *  run used the file's parallel P6 row and its browser row; the starts read 6.018 s minimum,
   *  9.1415 s median and 9.905 s maximum. Three times the maximum is 29.715 s, rounded up to 30 s. */
  publicT5Diagnostic: 30_000,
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
