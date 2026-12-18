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

function revokedSince(closes: readonly WireClose[], since: number): readonly WireClose[] {
  return closes.filter(
    (close) => close.at >= since && close.code === DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE
  );
}

/** Waits for one re-check pass on each of `processes` to end after this call begins. `writers` are
 *  the writer pages' wires, `others` every other socket's closes the run holds (readers, room
 *  observers), and `remaining` caps a wait at what is left of the run's deadline. */
export async function awaitRecheck({
  processes,
  writers,
  others,
  remaining,
}: {
  readonly processes: readonly DispatchProcess[];
  readonly writers: readonly DocWire[];
  readonly others: () => readonly (readonly WireClose[])[];
  readonly remaining: (cap: number) => number;
}): Promise<RecheckRun> {
  const startedAt = Date.now();
  const before: Partial<Record<DispatchProcess, SchemaRechecks>> = {};
  for (const target of processes) before[target] = await schemaRechecks(target);
  const window = Math.max(...processes.map((target) => before[target]?.live_window_ms ?? 0));
  const after: Partial<Record<DispatchProcess, SchemaRechecks>> = {};
  await expect
    .poll(
      async () => {
        for (const target of processes) after[target] = await schemaRechecks(target);
        return processes.every(
          (target) => (after[target]?.passes ?? 0) > (before[target]?.passes ?? 0)
        );
      },
      {
        intervals: [100, 250],
        message: `a schema-admission re-check ran on every process within ${WINDOWS} live windows of ${window} ms`,
        timeout: remaining(WINDOWS * window),
      }
    )
    .toBe(true);

  const closed = processes.reduce(
    (sum, target) => sum + (after[target]?.closed ?? 0) - (before[target]?.closed ?? 0),
    0
  );
  if (closed === 0) return { after, before };
  await expect
    .poll(
      () =>
        [...writers.map((wire) => wire.closes), ...others()].reduce(
          (sum, closes) => sum + revokedSince(closes, startedAt).length,
          0
        ),
      {
        message: `every one of the ${closed} sockets the re-check closed received its close`,
        timeout: remaining(30_000),
      }
    )
    .toBeGreaterThanOrEqual(closed);
  for (const wire of writers) {
    const revoked = revokedSince(wire.closes, startedAt).at(-1);
    if (revoked !== undefined && revoked.connection === wire.current()) {
      await awaitAdmission(wire, remaining(60_000), revoked.connection);
    }
  }
  return { after, before };
}
