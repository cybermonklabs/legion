/** How the witness waits for a run's rooms to settle (`settle`), and the schema-admission re-check
 *  it has each process run between its two verdicts (`recheckEachProcess`). `run.ts` drives each
 *  run through both, and notes what it does on the run's record with `note`. */

import { setTimeout as sleep } from "node:timers/promises";

import { DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE } from "@legion/contracts";

import { binaryB, type DispatchProcess } from "../harness-processes";
import { liveWindowSeconds } from "../seed";
import { expect } from "../test";
import type { DocWire, WireClose } from "./doc-wire";
import type { WitnessRecord } from "./record";
import type { RoomProbe } from "./room-probe";
import { readStored } from "./shadow";
import {
  admissionOf,
  awaitAdmission,
  type DocumentPage,
  readText,
  recheckSchemaAdmission,
} from "./surfaces";

/** How long the frames must be quiet, the store and every read unchanged, for a room to count as
 *  settled: six times the harness's settlement delay (`e2e/run-server.sh`, 250 ms), which covers a
 *  settlement, its version and the catch-up of the other process. It also outlasts the second a
 *  process waits before it sends a revoked socket's close frame (cmd/dispatch/README.md, "Two
 *  builds at once"), so a close a re-check makes lands inside the quiet the re-check's settle
 *  counts from after the hooks answered. */
const QUIET_MS = 1_500;

/** How long a process of a build without the schema-admission re-check's hook gets to run a pass
 *  of its own: the re-check runs every live window of the registry (`RunSchemaAdmission`,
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

/** Whether `close` is how a schema-admission re-check ends a socket, which the provider answers by
 *  reconnecting (cmd/dispatch/README.md, "Two builds at once"): the server's close with `4412`
 *  (`DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE`), or, where the page was too slow to take that frame
 *  inside the second the server waits, the end the page reads with `1006` or with no code. `settle`
 *  waits for a replacement connection only after such a close. A close the page made, and a close
 *  with any other code of the server's, get no such wait: the quiet window alone covers whatever
 *  follows them, a reconnect included. */
function endedByRecheck(close: WireClose): boolean {
  if (close.by !== "server") return false;
  return (
    close.code === undefined ||
    close.code === 1006 ||
    close.code === DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE
  );
}

/** Waits until nothing moves: no sync, close or navigation for `QUIET_MS` since `since`, and the
 *  store, the live text on each of `targets` (by default each process the run reads), each room
 *  the run still observes and each writer's admission the same on two reads in a row. Where
 *  `connections` names each writer's connection from before a re-check, a writer whose connection
 *  that re-check ended (`endedByRecheck`) must have its replacement answered, admitted or refused,
 *  before the quiet read counts. */
export async function settle(
  driving: Settling,
  what: string,
  {
    connections,
    since = 0,
    targets = driving.processes,
  }: {
    readonly connections?: ReadonlyMap<DocWire, string | undefined>;
    readonly since?: number;
    readonly targets?: readonly DispatchProcess[];
  } = {}
): Promise<void> {
  const wires = [...driving.pages.values()].map((page) => page.wire);
  const probes = [...driving.probes.values()].filter(
    (probe) => !driving.retiredProbes.has(probe.process)
  );
  let last: string | undefined;
  await expect
    .poll(
      async () => {
        if (connections !== undefined) {
          for (const wire of wires) {
            const replaced = connections.get(wire);
            if (
              replaced !== undefined &&
              wire.closes.some((close) => close.connection === replaced && endedByRecheck(close))
            ) {
              await awaitAdmission(wire, remaining(driving, 60_000), replaced);
            }
          }
        }
        const stored = await readStored(driving.artifactId);
        const texts = await Promise.all(
          targets.map((target) => readText(driving.artifactId, target))
        );
        const rooms = probes.map((probe) => Buffer.from(probe.state()).toString("base64"));
        const moved = Math.max(
          since,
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
        intervals: [500, 500, 1_000],
        message: `${what} settled: quiet frames, and the store, live text and rooms unchanged`,
        timeout: remaining(driving, 90_000),
      }
    )
    .toBe(true);
}

/** Whether `target` may serve a build without the schema-admission re-check's hook: Dispatch B
 *  running another binary (`DISPATCH_E2E_BINARY_B`), or every process of a run that lays this
 *  harness over another source (`DISPATCH_E2E_WITNESS_HARNESS_COMMIT` naming another commit than
 *  the source). A server this run built from its own tree has the hook. */
function servesAnotherBuild(driving: Settling, target: DispatchProcess): boolean {
  if (target === "b" && binaryB !== undefined) return true;
  const { harness, source } = driving.record.commits;
  return harness !== null && source !== null && harness !== source;
}

/** Runs each process's re-check hook, or waits a live window for a process of another build that
 *  lacks it, then settles from after the last hook answered. A process of this run's own build that
 *  answers the hook 404 or 405 fails the run: its hook is missing, or its test hooks are off. A zero
 *  count does not mean no socket is closing: the concurrent ticker may have revoked it first. Closed
 *  writers must finish their replacement connection's admission and initial state (or its refusal)
 *  before the second verdict is read. */
export async function recheckEachProcess(driving: Settling): Promise<void> {
  const connections = new Map(
    [...driving.pages.values()].map(({ wire }) => [wire, wire.current()] as const)
  );
  const closed: Partial<Record<DispatchProcess, number>> = {};
  const withoutHook: DispatchProcess[] = [];
  for (const target of driving.processes) {
    const count = await recheckSchemaAdmission(target);
    if (count !== null) closed[target] = count;
    else if (servesAnotherBuild(driving, target)) withoutHook.push(target);
    else {
      throw new Error(
        `${target} serves this run's own build, which has POST /api/v1/artifacts/_test/schema-recheck, ` +
          "and answered it 404 or 405: the hook is missing or the process's test hooks are off. A " +
          "process of another build is named by DISPATCH_E2E_BINARY_B (Dispatch B), or for every " +
          "process by DISPATCH_E2E_WITNESS_HARNESS_COMMIT naming another commit than the source; " +
          "a DISPATCH_E2E_SERVER_BIN of another commit's build needs that harness commit set"
      );
    }
  }
  const answeredAt = Date.now();
  note(driving, "schema-admission re-check hook answers", { closed, withoutHook });
  if (withoutHook.length > 0) {
    // A build without the hook reports its re-check nowhere: give its ticker one whole live window and 2 s.
    await sleep(RECHECK_WINDOW_MS);
    note(driving, "waited a schema-admission re-check window for processes without the hook", {
      processes: withoutHook,
    });
  }
  await settle(driving, "the re-check", { connections, since: answeredAt });
}
