/** A prepared witness run: its producers, writer placement, order and page identities. */
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { type DispatchProcess, harnessProcessCount } from "../harness-processes";
import type { Page } from "../test";
import type { OrderId, WitnessCase, WitnessStep, Writer } from "./cases";
import type { ProducerTrial } from "./record";
/** How each order makes its sequence, as "Two-process orders" says it. */
export const orderHow: Readonly<Record<OrderId, string>> = {
  "a-first": "release A's held frames, wait for A's process's append, then release B's",
  alone: "release the one writer's held frames and wait for its append, or make the API write",
  "api-while-held":
    "the page's frames held both ways, the API write applied on its process, then the page's frames released",
  "b-first": "release B's held frames, wait for B's process's append, then release A's",
  "b-offline":
    "B steps with its frames held both ways; sever B's connections, which leaves its held frames never sent, and wait for B to reconnect, still held; release A's frames and wait for A's process's append, or make the API write; then release B's outgoing frames, wait for the room's SyncStep2 on B's new connection, release B's incoming frames and wait for B's process's append",
  "both-local":
    "take the document's advisory lock on a dedicated database session, release both outgoing frame queues, observe each room's own update and absence of the other's update, assert the stored head is unchanged, then commit the lock-holder transaction and release incoming frames",
  "page-before-api":
    "arm the API process's after-first-append pause, start the API write and await its parked state, release the page's outgoing frames and observe its room update, then release the pause and the incoming frames",
};

/** Where a writer's step runs: the document, the writer's process, and a page step's page. */
export interface StepPlace {
  readonly artifactId: string;
  readonly issueKey: string;
  readonly process: DispatchProcess;
  readonly page?: Page;
}

/** One writer's step as a row prepared it: the producer `gestures.ts` chose for the case's step,
 *  whether it is a fallback and whether it is programmatic, the candidates it tried, and how to
 *  run it. */
export interface PreparedStep {
  readonly step: WitnessStep;
  readonly producer: string;
  readonly programmatic: boolean;
  readonly fallback: boolean;
  /** Each producer candidate tried for the step, which the record keeps with its producer. */
  readonly trials?: readonly ProducerTrial[];
  /** Makes the step: on the writer's page for a page's step, through the API for the API's. An
   *  API step that Dispatch refuses throws, which makes the case unexercised. */
  run(place: StepPlace): Promise<void>;
  /** Why `tree`, the writer's own tree once the step is made, does not show the step, or
   *  undefined where it does. Without it the step's deletions and additions are read; a step
   *  that deletes and adds no word (an Enter, a Tab) must say how its tree shows it. */
  shows?(tree: DocumentJSON): string | undefined;
}

/** The prepared steps of one row: the held steps, one per writer, and the steps made before them
 *  and after the run, in order (`WitnessCase.before`, `WitnessCase.after`). */
export interface PreparedRun {
  readonly before: readonly PreparedStep[];
  readonly steps: readonly PreparedStep[];
  readonly after: readonly PreparedStep[];
}

/** Each writer's process: one process holds them all, two put page A on a, page B on b and the
 *  API on a. */
export interface Topology {
  readonly processes: 1 | 2;
  readonly writers: Partial<Record<Writer, DispatchProcess>>;
}

/** The topology `witnessCase` runs in on `processes` processes, the run's own by default: each
 *  writer of a held step, or of a step before or after them. */
export function topologyOf(
  witnessCase: WitnessCase,
  processes: 1 | 2 = harnessProcessCount
): Topology {
  const placed: Record<Writer, DispatchProcess> =
    processes === 1 ? { A: "a", B: "a", api: "a" } : { A: "a", B: "b", api: "a" };
  const writers: Partial<Record<Writer, DispatchProcess>> = {};
  const steps = [...(witnessCase.before ?? []), ...witnessCase.steps, ...(witnessCase.after ?? [])];
  for (const step of steps) writers[step.writer] = placed[step.writer];
  return { processes, writers };
}

/** One run: a case, its topology, one of its orders, and each of its steps prepared. */
export interface WitnessRun extends PreparedRun {
  readonly case: WitnessCase;
  readonly topology: Topology;
  readonly order: OrderId;
}

/** The login each page writer signs in as. */
export const writerLogins: Readonly<Record<"A" | "B", string>> = { A: "alice", B: "bob" };
