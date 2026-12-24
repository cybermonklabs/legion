import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { type DispatchProcess, harnessProcessCount } from "../harness-processes";
import type { Page } from "../test";
import type { OrderId, WitnessCase, WitnessStep, Writer } from "./cases";
import type { ProducerTrial, RepairPromotion } from "./record";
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

export interface StepPlace {
  readonly artifactId: string;
  readonly issueKey: string;
  readonly process: DispatchProcess;
  readonly page?: Page;
}

export interface StepMade {
  readonly promotion?: RepairPromotion;
}

export interface PreparedStep {
  readonly step: WitnessStep;
  readonly producer: string;
  readonly programmatic: boolean;
  readonly fallback: boolean;
  readonly trials?: readonly ProducerTrial[];
  run(place: StepPlace): Promise<StepMade | undefined>;
  shows?(tree: DocumentJSON): string | undefined;
}

export interface Topology {
  readonly processes: 1 | 2;
  readonly writers: Partial<Record<Writer, DispatchProcess>>;
}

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

export interface WitnessRun {
  readonly case: WitnessCase;
  readonly topology: Topology;
  readonly order: OrderId;
  readonly steps: readonly PreparedStep[];
}

export const writerLogins: Readonly<Record<"A" | "B", string>> = { A: "alice", B: "bob" };
