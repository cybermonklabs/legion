/** The witness's wait for one schema-admission re-check between a run's two verdicts
 *  (`recheckEachProcess`): each server process runs the re-check on its own ticker, every live
 *  window of its registry (`docs.Service.RunSchemaAdmission`), and counts each pass and the writable
 *  document sockets it closed (`GET /api/v1/artifacts/_test/schema-rechecks`, `surfaces.ts`). The
 *  wait reads each process's count, then polls until every count has passed that reading, within
 *  three live windows; a server whose re-check never runs fails it there (`awaitRecheck`). Where the
 *  passes closed sockets, it then waits until every close reached its socket and each writer page
 *  whose socket closed was answered on a connection of its own again, so the verdict read after it
 *  is the one the pages hold once the re-check is done with them. A process of another build that
 *  serves no count gets a whole live window instead. */

import { setTimeout as sleep } from "node:timers/promises";

import { DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE } from "@legion/contracts";

import { binaryB, type DispatchProcess } from "../harness-processes";
import { liveWindowSeconds } from "../seed";
import { expect } from "../test";
import type { DocWire, WireClose } from "./doc-wire";
import { note, remaining, type Settling, settle } from "./settle";
import { admissionAnswered, awaitAdmission, type SchemaRechecks, schemaRechecks } from "./surfaces";

/** How long a process that serves no schema-admission re-check count gets to run a pass of its
 *  own: the re-check runs every live window of the registry (`RunSchemaAdmission`,
 *  `processes.LiveWindow`), and 2 s more lets that pass end. */
export const RECHECK_WINDOW_MS = (liveWindowSeconds + 2) * 1_000;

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
interface HeldConnections {
  readonly at: number;
  readonly connections: ReadonlyMap<DocWire, string | undefined>;
}

/** Holds each of `writers`' connections now, for `awaitReplacements` and `replacementUnanswered`. */
function holdConnections(writers: readonly DocWire[]): HeldConnections {
  return {
    at: Date.now(),
    connections: new Map(writers.map((wire) => [wire, wire.current()] as const)),
  };
}

/** Whether a re-check pass ended `wire`'s `connection` since `at`. */
function endedSince(wire: DocWire, at: number, connection: string | undefined): boolean {
  return (
    connection !== undefined &&
    revokedSince(wire.closes, at).some((close) => close.connection === connection)
  );
}

/** Each writer, with its held connection, whose held connection a re-check pass ended since
 *  `held.at`: the page opens a replacement for it. */
function revokedHeld(held: HeldConnections): [DocWire, string][] {
  return [...held.connections].flatMap(([wire, connection]) =>
    connection !== undefined && endedSince(wire, held.at, connection)
      ? [[wire, connection] as [DocWire, string]]
      : []
  );
}

/** Waits until each writer whose held connection a re-check pass ended since `held.at` has its
 *  replacement connection answered, admitted and sent the initial state, or refused; `remaining`
 *  caps each wait at what is left of the run's deadline. */
async function awaitReplacements(
  held: HeldConnections,
  remaining: (cap: number) => number
): Promise<void> {
  for (const [wire, connection] of revokedHeld(held)) {
    await awaitAdmission(wire, remaining(60_000), connection);
  }
}

/** Whether a writer whose held connection a re-check pass ended since `held.at` still waits for
 *  a replacement's answer, read at one moment, without waiting. `awaitReplacements` counts a
 *  server's close of the replacement as its answer, so a replacement a later pass ended ends that
 *  wait; this reads the writer's connection now and counts one a re-check ended as unanswered,
 *  since the page then opens the next. */
function replacementUnanswered(held: HeldConnections): boolean {
  return revokedHeld(held).some(
    ([wire]) => endedSince(wire, held.at, wire.current()) || !admissionAnswered(wire)
  );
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

/** Whether `target` may serve another build than this run's, one that may serve no re-check
 *  count: Dispatch B running another binary (`DISPATCH_E2E_BINARY_B`), or every process of a run
 *  that lays this harness over another source (`DISPATCH_E2E_WITNESS_HARNESS_COMMIT` naming
 *  another commit than the source). A server this run built from its own tree serves the count. */
function servesAnotherBuild(driving: Settling, target: DispatchProcess): boolean {
  if (target === "b" && binaryB !== undefined) return true;
  const { harness, source } = driving.record.commits;
  return harness !== null && source !== null && harness !== source;
}

/** Waits for one schema-admission re-check on each process the run reads. It asks each process
 *  for its re-check count, and `awaitRecheck` waits on the count of each that serves one. A process
 *  of another build that serves none, as a previous release does, gets one whole live window and
 *  2 s instead, and the run then settles, never while a writer whose connection from before the
 *  wait a re-check ended still waits for its replacement's answer, a close the settle sees
 *  included; a process of this run's own build that serves none fails the run. `others` are the
 *  closes of every socket the run holds but the writers' (`awaitRecheck`). */
export async function recheckEachProcess(
  driving: Settling,
  others: readonly (readonly WireClose[])[]
): Promise<void> {
  const writers = [...driving.pages.values()].map((page) => page.wire);
  const held = holdConnections(writers);
  const counted: DispatchProcess[] = [];
  const uncounted: DispatchProcess[] = [];
  for (const target of driving.processes) {
    if ((await schemaRechecks(target)) !== null) counted.push(target);
    else if (servesAnotherBuild(driving, target)) uncounted.push(target);
    else {
      throw new Error(
        `${target} serves this run's own build, which serves GET /api/v1/artifacts/_test/schema-rechecks, ` +
          "and answered it 404 or 405: the route is missing or the process's test hooks are off. A " +
          "process of another build is named by DISPATCH_E2E_BINARY_B (Dispatch B), or for every " +
          "process by DISPATCH_E2E_WITNESS_HARNESS_COMMIT naming another commit than the source; " +
          "a DISPATCH_E2E_SERVER_BIN of another commit's build needs that harness commit set"
      );
    }
  }
  // Each process runs the re-check on its own ticker, so the window runs while the counts are awaited.
  const window = uncounted.length > 0 ? sleep(RECHECK_WINDOW_MS) : undefined;
  if (counted.length > 0) {
    const recheck = await awaitRecheck({
      others,
      processes: counted,
      remaining: (cap) => remaining(driving, cap),
      writers,
    });
    note(
      driving,
      "a schema-admission re-check ran on every process that serves its count",
      recheck
    );
  }
  if (window === undefined) return;
  await window;
  note(
    driving,
    "waited a schema-admission re-check window for processes of another build that serve no count",
    { processes: uncounted }
  );
  await settle(driving, "the re-check window", { pending: () => replacementUnanswered(held) });
}
