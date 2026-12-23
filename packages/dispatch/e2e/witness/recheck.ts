import { DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE } from "@legion/contracts";

import type { DispatchProcess } from "../harness-processes";
import { expect } from "../test";
import type { DocWire, WireClose } from "./doc-wire";
import { awaitAdmission, type SchemaRechecks, schemaRechecks } from "./surfaces";

export interface RecheckRun {
  readonly before: Partial<Record<DispatchProcess, SchemaRechecks>>;
  readonly after: Partial<Record<DispatchProcess, SchemaRechecks>>;
}

const WINDOWS = 3;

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
  const startedAt = Date.now();
  const held = new Map(writers.map((wire) => [wire, wire.current()] as const));
  const before: SchemaRechecks[] = [];
  for (const target of processes) before.push(await schemaRechecks(target));
  const window = Math.max(...before.map((reading) => reading.live_window_ms));
  let after: SchemaRechecks[] = [];
  await expect
    .poll(
      async () => {
        after = [];
        for (const target of processes) after.push(await schemaRechecks(target));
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
    const connection = held.get(wire);
    if (
      connection !== undefined &&
      revokedSince(wire.closes, startedAt).some((close) => close.connection === connection)
    ) {
      await awaitAdmission(wire, remaining(60_000), connection);
    }
  }
  return run;
}
