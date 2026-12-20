/** How the witness waits for a run's rooms to settle (`settle`), and for the schema-admission
 *  re-check between its two verdicts (`recheckEachProcess`). `run.ts` drives each run through
 *  both, and notes what it does on the run's record with `note`. */

import { setTimeout as sleep } from "node:timers/promises";

import { binaryB, type DispatchProcess } from "../harness-processes";
import { liveWindowSeconds } from "../seed";
import { expect } from "../test";
import type { WireClose } from "./doc-wire";
import { awaitRecheck, awaitReplacements, type HeldConnections, holdConnections } from "./recheck";
import type { WitnessRecord } from "./record";
import type { RoomProbe } from "./room-probe";
import { readStored } from "./shadow";
import { admissionOf, type DocumentPage, readText, schemaRechecks } from "./surfaces";

/** How long the frames must be quiet, the store and every read unchanged, for a room to count as
 *  settled: six times the harness's settlement delay (`e2e/run-server.sh`, 250 ms), which covers a
 *  settlement, its version and the catch-up of the other process. */
const QUIET_MS = 1_500;

/** How long a process that serves no schema-admission re-check count gets to run a pass of its
 *  own: the re-check runs every live window of the registry (`RunSchemaAdmission`,
 *  `processes.LiveWindow`), and 2 s more lets that pass end. */
export const RECHECK_WINDOW_MS = (liveWindowSeconds + 2) * 1_000;

/** What settling and the re-check read of a run, all of which the run's `Driving` (`run.ts`)
 *  holds. */
export interface Settling {
  readonly artifactId: string;
  /** When the run's deadline passes, in epoch milliseconds. */
  readonly deadline: number;
  readonly pages: Map<"A" | "B", DocumentPage>;
  readonly probes: Map<DispatchProcess, RoomProbe>;
  /** The processes the run observes and reads: a alone in a rollback run, which stops b first. */
  readonly processes: readonly DispatchProcess[];
  readonly record: WitnessRecord;
  /** Probes explicitly closed before stopping their process: keep their earlier evidence, not
   *  their intentional shutdown as an observer failure, and settling reads no room of theirs. */
  readonly retiredProbes: Set<DispatchProcess>;
}

/** What is left of the run's deadline, at most `cap` and at least one second. */
export function remaining(driving: Settling, cap: number): number {
  return Math.max(1_000, Math.min(cap, driving.deadline - Date.now()));
}

/** Notes `what` on the run's order of events, now, with its detail where it has one. */
export function note(driving: Settling, what: string, detail?: unknown): void {
  driving.record.order.events.push({
    at: Date.now(),
    what,
    ...(detail === undefined ? {} : { detail }),
  });
}

/** When the last sync frame of `frames` arrived, or 0 where none did. */
function lastSyncAt(frames: readonly { readonly at: number; readonly frame: { kind: string } }[]) {
  return frames.filter((entry) => entry.frame.kind === "sync").at(-1)?.at ?? 0;
}

/** Waits until nothing moves: no sync, close or navigation on any writer's wire, and no sync or
 *  close on any room observer the run still observes, for `QUIET_MS`, and the store, the live text
 *  on each of `targets` (by default each process the run reads), each such room and each writer's
 *  admission the same on two reads in a row. Where `connections` holds each writer's connection
 *  from before a re-check, it first waits, once, for the replacement of each writer whose held
 *  connection the re-check ended (`awaitReplacements`): a caller settles after the re-check's
 *  closes have reached their pages, and a close after that moves the quiet window as any close
 *  does. */
export async function settle(
  driving: Settling,
  what: string,
  {
    connections,
    targets = driving.processes,
  }: {
    readonly connections?: HeldConnections;
    readonly targets?: readonly DispatchProcess[];
  } = {}
): Promise<void> {
  if (connections !== undefined) {
    await awaitReplacements(connections, (cap) => remaining(driving, cap));
  }
  const wires = [...driving.pages.values()].map((page) => page.wire);
  const probes = [...driving.probes.values()].filter(
    (probe) => !driving.retiredProbes.has(probe.process)
  );
  let last: string | undefined;
  await expect
    .poll(
      async () => {
        const stored = await readStored(driving.artifactId);
        const texts = await Promise.all(
          targets.map((target) => readText(driving.artifactId, target))
        );
        const rooms = probes.map((probe) => Buffer.from(probe.state()).toString("base64"));
        const moved = Math.max(
          0,
          ...wires.map((wire) =>
            Math.max(
              lastSyncAt(wire.frames),
              wire.closes.at(-1)?.at ?? 0,
              wire.navigations.at(-1)?.at ?? 0
            )
          ),
          ...probes.map((probe) => Math.max(lastSyncAt(probe.frames), probe.closes.at(-1)?.at ?? 0))
        );
        const admissions = wires.map(admissionOf);
        const fingerprint = JSON.stringify([stored.head, stored.state, texts, rooms, admissions]);
        const same = fingerprint === last;
        last = fingerprint;
        stored.doc.destroy();
        return same && Date.now() - moved >= QUIET_MS;
      },
      {
        intervals: [100, 250],
        message: `${what} settled: quiet frames, and the store, live text, rooms and admissions unchanged`,
        timeout: remaining(driving, 90_000),
      }
    )
    .toBe(true);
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
 *  2 s instead, and the run then settles, each writer whose connection from before the wait a
 *  re-check ended having its replacement answered first; a process of this run's own build that
 *  serves none fails the run. `others` are the closes of every socket the run holds but the
 *  writers' (`awaitRecheck`). */
export async function recheckEachProcess(
  driving: Settling,
  others: readonly (readonly WireClose[])[]
): Promise<void> {
  const writers = [...driving.pages.values()].map((page) => page.wire);
  const connections = holdConnections(writers);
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
  await settle(driving, "the re-check window", { connections });
}
