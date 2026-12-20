/** How the witness waits for a run's rooms to settle (`settle`). `run.ts` drives each run through
 *  it, and notes what it does on the run's record with `note`. */

import type { DispatchProcess } from "../harness-processes";
import { expect } from "../test";
import type { WitnessRecord } from "./record";
import type { RoomProbe } from "./room-probe";
import { readStored } from "./shadow";
import { admissionOf, type DocumentPage, readText } from "./surfaces";

/** How long the frames must be quiet, the store and every read unchanged, for a room to count as
 *  settled: six times the harness's settlement delay (`e2e/run-server.sh`, 250 ms), which covers a
 *  settlement, its version and the catch-up of the other process. */
const QUIET_MS = 1_500;

/** What settling reads of a run, all of which the run's `Driving` (`run.ts`) holds. */
export interface Settling {
  readonly artifactId: string;
  /** When the run's deadline passes, in epoch milliseconds. */
  readonly deadline: number;
  readonly pages: Map<"A" | "B", DocumentPage>;
  readonly probes: Map<DispatchProcess, RoomProbe>;
  readonly processes: readonly DispatchProcess[];
  readonly record: WitnessRecord;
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
 *  close on any room observer, for `QUIET_MS`, and the store, each process's live text, each room
 *  and each writer's admission the same on two reads in a row. */
export async function settle(driving: Settling, what: string): Promise<void> {
  const wires = [...driving.pages.values()].map((page) => page.wire);
  const probes = [...driving.probes.values()];
  let last: string | undefined;
  await expect
    .poll(
      async () => {
        const stored = await readStored(driving.artifactId);
        const texts = await Promise.all(
          driving.processes.map((target) => readText(driving.artifactId, target))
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
