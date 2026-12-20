/** A prepared witness run: its producers, writer placement, order and page identities. */
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { type DispatchProcess, harnessProcessCount } from "../harness-processes";
import type { Page } from "../test";
import type { OrderId, WitnessCase, WitnessStep, Writer } from "./cases";
import type { ProducerTrial, RepairPromotion } from "./record";
/** How each order makes its sequence, as "Two-process orders" says it. */
export const orderHow: Readonly<Record<OrderId, string>> = {
  "a-first": "release A's held frames, wait for A's process's append, then release B's",
  alone: "release the one writer's held frames and wait for its append, or make the API write",
  "api-while-held":
    "the page's frames held both ways, the API write applied on its process, then the page's frames released",
  "b-first": "release B's held frames, wait for B's process's append, then release A's",
  "both-local":
    "take the document's advisory lock on a dedicated database session, release both outgoing frame queues, observe each process's room append waiting on the lock and no observer receiving either writer's update, assert the stored head is unchanged, then commit the lock-holder transaction, wait for both appends and release incoming frames",
  "page-before-api":
    "arm the API process's after-first-append pause, start the API write and await its parked state, release the page's outgoing frames, observe its room's append waiting on the write's lock and no observer receiving the page's updates, then release the pause, wait for the page's append and release the incoming frames",
};

/** Where a writer's step runs: the document, the writer's process, and a page step's page. */
export interface StepPlace {
  readonly artifactId: string;
  readonly issueKey: string;
  readonly process: DispatchProcess;
  readonly page?: Page;
}

/** What a producer observed of its step beyond the writer's tree: the table repair's promotion,
 *  where the step left a table with no header row. */
export interface StepMade {
  readonly promotion?: RepairPromotion;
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
   *  API step that Dispatch refuses throws, which makes the case unexercised. Answers what its
   *  producer observed of the step, where it observed anything. */
  run(place: StepPlace): Promise<StepMade | undefined>;
  /** Why `tree`, the writer's own tree once the step is made, does not show the step, or
   *  undefined where it does. Without it the step's deletions and additions are read; a step
   *  that deletes and adds no word (an Enter, a Tab) must say how its tree shows it. */
  shows?(tree: DocumentJSON): string | undefined;
}

/** Each writer's process: one process holds them all, two put page A on a, page B on b and the
 *  API on a. */
export interface Topology {
  readonly processes: 1 | 2;
  readonly writers: Partial<Record<Writer, DispatchProcess>>;
}

/** The topology `witnessCase` runs in on `processes` processes, the run's own by default. */
export function topologyOf(
  witnessCase: WitnessCase,
  processes: 1 | 2 = harnessProcessCount
): Topology {
  const placed: Record<Writer, DispatchProcess> =
    processes === 1 ? { A: "a", B: "a", api: "a" } : { A: "a", B: "b", api: "a" };
  const writers: Partial<Record<Writer, DispatchProcess>> = {};
  for (const step of witnessCase.steps) writers[step.writer] = placed[step.writer];
  return { processes, writers };
}

/** One run: a case, its topology, one of its orders, and each of its steps prepared. */
export interface WitnessRun {
  readonly case: WitnessCase;
  readonly topology: Topology;
  readonly order: OrderId;
  readonly steps: readonly PreparedStep[];
}

/** The login each page writer signs in as. */
export const writerLogins: Readonly<Record<"A" | "B", string>> = { A: "alice", B: "bob" };
