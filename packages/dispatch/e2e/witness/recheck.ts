/** The witness's wait for one schema-admission re-check: each server process runs the re-check on
 *  its own ticker, every live window of its registry (`docs.Service.RunSchemaAdmission`), and counts
 *  each pass and the writable document sockets it closed (`GET /api/v1/artifacts/_test/schema-rechecks`,
 *  `surfaces.ts`). The wait reads each process's count, then polls until every count has passed that
 *  reading, within three live windows; a server whose re-check never runs fails it there. Where the
 *  passes closed sockets, it then waits until every close reached its socket and each writer page
 *  whose socket closed was answered on a connection of its own again, so the verdict read after it
 *  is the one the pages hold once the re-check is done with them. */

import { DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE } from "@legion/contracts";

import type { DispatchProcess } from "../harness-processes";
import { expect } from "../test";
import type { DocWire, WireClose } from "./doc-wire";
import { awaitAdmission, type SchemaRechecks, schemaRechecks } from "./surfaces";

/** What the wait saw: each process's counts at its start and once every pass had run. */
export interface RecheckRun {
  readonly before: Partial<Record<DispatchProcess, SchemaRechecks>>;
  readonly after: Partial<Record<DispatchProcess, SchemaRechecks>>;
}

/** Each live window a process names, three times over: the wait's deadline. */
const WINDOWS = 3;

/** Whether `close` is how a re-check pass ends a socket, which the provider answers by
 *  reconnecting (docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once"):
 *  the server's close with `4412` (`DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE`), or, where the page
 *  was too slow to take that frame inside the second the server waits, the end the page reads
 *  with `1006` or with no code. A close the page made, whatever its code, is none. */
function endedByRecheck(close: WireClose): boolean {
  if (close.by !== "server") return false;
  return (
    close.code === undefined ||
    close.code === 1006 ||
    close.code === DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE
  );
}

function revokedSince(closes: readonly WireClose[], since: number): readonly WireClose[] {
  return closes.filter((close) => close.at >= since && endedByRecheck(close));
}

/** Each writer page's connection when a wait for a re-check began, and when that was (`at`). */
export interface HeldConnections {
  readonly at: number;
  readonly connections: ReadonlyMap<DocWire, string | undefined>;
}

/** Holds each of `writers`' connections now, for `awaitReplacements`. */
export function holdConnections(writers: readonly DocWire[]): HeldConnections {
  return {
    at: Date.now(),
    connections: new Map(writers.map((wire) => [wire, wire.current()] as const)),
  };
}

/** Waits until each writer whose held connection a re-check pass ended since `held.at` has its
 *  replacement connection answered, admitted and sent the initial state, or refused; `remaining`
 *  caps each wait at what is left of the run's deadline. */
export async function awaitReplacements(
  held: HeldConnections,
  remaining: (cap: number) => number
): Promise<void> {
  for (const [wire, connection] of held.connections) {
    if (
      connection !== undefined &&
      revokedSince(wire.closes, held.at).some((close) => close.connection === connection)
    ) {
      await awaitAdmission(wire, remaining(60_000), connection);
    }
  }
}

/** `target`'s re-check counts, which every process `awaitRecheck` is handed serves. */
async function countsOf(target: DispatchProcess): Promise<SchemaRechecks> {
  const counts = await schemaRechecks(target);
  if (counts === null) {
    throw new Error(
      `process ${target} answered its schema re-check counts 404 or 405: it serves none`
    );
  }
  return counts;
}

/** Waits for one re-check pass on each of `processes`, each serving its count, to end after this
 *  call begins. `writers` are the writer pages' wires, `others` every other socket's closes the run
 *  holds (readers, room observers), each a list its socket's closes are pushed onto, and
 *  `remaining` caps a wait at what is left of the run's deadline. */
export async function awaitRecheck({
  processes,
  writers,
  others,
  remaining,
}: {
  readonly processes: readonly DispatchProcess[];
  readonly writers: readonly DocWire[];
  readonly others: readonly (readonly WireClose[])[];
  readonly remaining: (cap: number) => number;
}): Promise<RecheckRun> {
  const held = holdConnections(writers);
  // Each reading lines up with `processes`.
  const before: SchemaRechecks[] = [];
  for (const target of processes) before.push(await countsOf(target));
  const window = Math.max(...before.map((reading) => reading.live_window_ms));
  let after: SchemaRechecks[] = [];
  await expect
    .poll(
      async () => {
        after = [];
        for (const target of processes) after.push(await countsOf(target));
        return after.every((reading, index) => reading.passes > before[index].passes);
      },
      {
        intervals: [100, 250],
        message: `a schema-admission re-check ran on every process within ${WINDOWS} live windows of ${window} ms`,
        timeout: remaining(WINDOWS * window),
      }
    )
    .toBe(true);
  const run: RecheckRun = {
    after: Object.fromEntries(processes.map((target, index) => [target, after[index]])),
    before: Object.fromEntries(processes.map((target, index) => [target, before[index]])),
  };

  const closed = after.reduce(
    (sum, reading, index) => sum + reading.closed - before[index].closed,
    0
  );
  if (closed === 0) return run;
  await expect
    .poll(
      () =>
        [...writers.map((wire) => wire.closes), ...others].reduce(
          (sum, closes) => sum + revokedSince(closes, held.at).length,
          0
        ),
      {
        message: `every one of the ${closed} sockets the re-check closed received its close`,
        timeout: remaining(30_000),
      }
    )
    .toBeGreaterThanOrEqual(closed);
  await awaitReplacements(held, remaining);
  return run;
}
