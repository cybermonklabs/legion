import type { DispatchProcess } from "../harness-processes";
import { expect } from "../test";
import type { WitnessRecord } from "./record";
import type { RoomProbe } from "./room-probe";
import { readStored } from "./shadow";
import { admissionOf, type DocumentPage, readText } from "./surfaces";

const QUIET_MS = 1_500;

export interface Settling {
  readonly artifactId: string;
  readonly deadline: number;
  readonly pages: Map<"A" | "B", DocumentPage>;
  readonly probes: Map<DispatchProcess, RoomProbe>;
  readonly processes: readonly DispatchProcess[];
  readonly record: WitnessRecord;
}

export function remaining(driving: Settling, cap: number): number {
  return Math.max(1_000, Math.min(cap, driving.deadline - Date.now()));
}

export function note(driving: Settling, what: string, detail?: unknown): void {
  driving.record.order.events.push({
    at: Date.now(),
    what,
    ...(detail === undefined ? {} : { detail }),
  });
}

function lastSyncAt(frames: readonly { readonly at: number; readonly frame: { kind: string } }[]) {
  return frames.filter((entry) => entry.frame.kind === "sync").at(-1)?.at ?? 0;
}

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
