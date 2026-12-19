/** A prepared witness run: its producers, writer placement, order and page identities. */
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { type DispatchProcess, harnessProcessCount } from "../harness-processes";
import type { Page } from "../test";
import type { OrderId, WitnessCase, WitnessStep, Writer } from "./cases";
import type { ProducerTrial, RepairPromotion } from "./record";
import type { RowExpectation } from "./row-expectation";
/** How each order makes its sequence, as "Two-process orders" says it. */
export const orderHow: Readonly<Record<OrderId, string>> = {
  "a-first": "release A's held frames, wait for A's process's append, then release B's",
  alone: "release the one writer's held frames and wait for its append, or make the API write",
  "api-while-held":
    "the page's frames held both ways, the API write applied on its process, then the page's frames released",
  "b-first": "release B's held frames, wait for B's process's append, then release A's",
  "b-offline":
    "B steps with its frames held both ways; sever B's connections, which leaves its held frames never sent, and wait for B to reconnect, still held; release A's frames and wait for A's process's append, or make the API write; then release B's outgoing frames, wait for the room's SyncStep2 on B's new connection, release B's incoming frames and wait for B's process's append",
  "b-away":
    "B steps with its frames held both ways; keep B's new connections off the server and sever its connections, which leaves its held frames never sent; release A's frames, wait for A's process's append and for B's process's room to hold them, then connect B's reconnect to the server, release B's outgoing frames, wait for the room's SyncStep2 on B's new connection, require that its answer brought A's copy in one message and the delete of what the copy replaces in a later one, release B's incoming frames and wait for B's process's append",
  "both-local":
    "take the document's advisory lock on a dedicated database session, release both outgoing frame queues, prove each room's state vector and delete set equal the seed's with every update its own writer's release sent, and record both comparisons and whether the other writer's updates are a deletion-only overlap, assert the stored head is unchanged, then commit the lock-holder transaction and release incoming frames",
  "page-before-api":
    "arm the API process's after-first-append pause, start the API write and await its parked state, release the page's outgoing frames and observe its room update, release the pause, await every API replace, then release the page's incoming frames",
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

/** The prepared steps of one row: the held steps, one per writer, and the steps made before them
 *  and after the run, in order (`WitnessCase.before`, `WitnessCase.after`). */
export interface PreparedRun {
  readonly before: readonly PreparedStep[];
  readonly steps: readonly PreparedStep[];
  readonly after: readonly PreparedStep[];
}

/** The placements a two-process run puts a case's writers in. Each page is this release's: in a
 *  cross-build run, where b serves the previous release's server, a page may only reach b's
 *  server, so only `api-b`, `typist-on-b`, `replacer-on-b` and the rollback rows' `all-on-a` run.
 *
 *  - `default`: page A on a, page B on b, the API on a (one process holds them all);
 *  - `replacer-b`: the page whose held step is the structural edit (the case's first held step: a
 *    delete, a move, a retype or a promotion) on b, every other page on a, the API on a;
 *  - `api-b`: the API on b and every page on a, for a case whose held steps hold an API write;
 *  - `old-page-new-server`: the replacing page's assets from b with its socket and API on a;
 *    the typist's assets from a with its socket and API on b, so the rooms stay separate for
 *    `both-local`;
 *  - `typist-on-b`: every page's assets from a; each typist's socket and API requests on b, the
 *    replacing page's and the API's on a, so b's server applies and relays the carry's frames;
 *  - `replacer-on-b`: every page's assets from a; the replacing page's socket and API requests on
 *    b, every other page's and the API's on a, so b's server applies the structural edit;
 *  - `all-on-a`: every page and the API on a, the placement of a rollback row, which runs the case
 *    on this release alone before the previous release's server reads what it stored
 *    (`run.ts`, `rollBack`). */
export const topologyNames = [
  "default",
  "replacer-b",
  "api-b",
  "old-page-new-server",
  "typist-on-b",
  "replacer-on-b",
  "all-on-a",
] as const;
export type TopologyName = (typeof topologyNames)[number];

/** Each writer's process, and where each page writer's page comes from. */
export interface Topology {
  readonly name: TopologyName;
  readonly processes: 1 | 2;
  /** The process each writer's edits reach: a page's socket and API requests go there
   *  (`apiPinCookie`, or `processPinCookie` where its page comes from the same process), and the
   *  API writes there. */
  readonly writers: Partial<Record<Writer, DispatchProcess>>;
  /** The process each page writer's page assets come from (`pagePinCookie`). */
  readonly pages: Partial<Record<"A" | "B", DispatchProcess>>;
}

/** The writer of `witnessCase`'s structural edit: its first held step's. */
export function replacerOf(witnessCase: WitnessCase): Writer | undefined {
  return witnessCase.steps[0]?.writer;
}

/** The page making the structural edit, including the page promoter beside an API promoter. */
export function replacingPageOf(witnessCase: WitnessCase): "A" | "B" | undefined {
  const first = replacerOf(witnessCase);
  if (first === "A" || first === "B") return first;
  const page = witnessCase.steps.find(
    ({ edit, writer }) => writer !== "api" && edit.kind === "row-removed" && edit.text === "H1"
  )?.writer;
  return page === "A" || page === "B" ? page : undefined;
}

/** The pages that type, delete or toggle beside the structural edit: every page writer of the
 *  case other than the replacer, in the order they first make a step. */
export function typistsOf(witnessCase: WitnessCase): ("A" | "B")[] {
  const replacer = replacerOf(witnessCase);
  const others = new Set<"A" | "B">();
  for (const { writer } of [...(witnessCase.before ?? []), ...witnessCase.steps]) {
    if (writer !== "api" && writer !== replacer) others.add(writer);
  }
  return [...others];
}

/** The page that types, deletes or toggles beside the structural edit: the one page writer of the
 *  case other than the replacer, undefined where there is none or more than one. */
export function typistOf(witnessCase: WitnessCase): "A" | "B" | undefined {
  const [only, ...more] = typistsOf(witnessCase);
  return more.length === 0 ? only : undefined;
}

/** The API writes whose result on a process of the previous release the spec reads from that
 *  release's code rather than from a row: a list-type replace, which mints the new items fresh
 *  block IDs there, and a move, which that process rewrites in place. */
const previousReleaseApiLimits: Readonly<Partial<Record<WitnessStep["edit"]["kind"], true>>> = {
  "document-replaced": true,
  "item-moved": true,
  "list-moved": true,
  "list-retyped-in-turn": true,
  "paragraph-moved": true,
};

/** The topologies `witnessCase` runs in on `processes` processes: `default` always; on two, for a
 *  case that names where its text stands (`placement`, a case of the structural edits or one of
 *  their variants), `replacer-b` and `old-page-new-server` where a page makes the structural edit
 *  and `api-b` where the API writes. Where b serves the previous release (`crossBuild`), such a
 *  case runs only where a page of this release meets b's server: `typist-on-b` where a page types
 *  beside the structural edit, `replacer-on-b` where a page makes it, and `api-b` where the API
 *  writes, unless an API write is one of `previousReleaseApiLimits`. A case that stands for the
 *  limit of a page beside that release (`noMarkerLimit`) runs only there. */
export function topologiesOf(
  witnessCase: WitnessCase,
  processes: 1 | 2,
  crossBuild = false
): TopologyName[] {
  if (witnessCase.noMarkerLimit !== undefined && !crossBuild) return [];
  if (processes === 1 || witnessCase.placement === undefined) {
    return crossBuild ? [] : ["default"];
  }
  const replacer = replacingPageOf(witnessCase);
  const page = replacer === "A" || replacer === "B";
  const apiSteps = witnessCase.steps.filter((step) => step.writer === "api");
  if (crossBuild) {
    // api-b sends every API write of the case to b, those before and after the held steps too.
    const apiWrites = [
      ...(witnessCase.before ?? []),
      ...apiSteps,
      ...(witnessCase.after ?? []),
    ].filter((step) => step.writer === "api");
    const apiOnB =
      apiSteps.length > 0 && !apiWrites.some(({ edit }) => previousReleaseApiLimits[edit.kind]);
    return [
      ...(typistsOf(witnessCase).length > 0 ? (["typist-on-b"] as const) : []),
      ...(page ? (["replacer-on-b"] as const) : []),
      ...(apiOnB ? (["api-b"] as const) : []),
    ];
  }
  return [
    "default",
    ...(page ? (["replacer-b", "old-page-new-server"] as const) : []),
    ...(apiSteps.length > 0 ? (["api-b"] as const) : []),
  ];
}

/** Whether `witnessCase` in `order` has a rollback row in a cross-build run: a case that names
 *  where its text stands, in every order but `both-local`, whose two rooms need pages on two
 *  processes while a rollback row runs every page on a. A case that stands for the limit of a page
 *  beside the previous release (`noMarkerLimit`) has none: its rows read how b answers a page,
 *  and a rollback row puts no page on b. */
export function rollsBack(witnessCase: WitnessCase, order: OrderId): boolean {
  return (
    witnessCase.placement !== undefined &&
    witnessCase.noMarkerLimit === undefined &&
    order !== "both-local"
  );
}

/** Where `name` puts each writer on `processes` processes (`topologyNames`). */
function placedWriters(
  witnessCase: WitnessCase,
  processes: 1 | 2,
  name: TopologyName
): { writers: Record<Writer, DispatchProcess>; pages: Record<"A" | "B", DispatchProcess> } {
  if (processes === 1) {
    if (name !== "default") throw new Error(`the topology ${name} needs two processes`);
    return { pages: { A: "a", B: "a" }, writers: { A: "a", B: "a", api: "a" } };
  }
  const replacer = replacingPageOf(witnessCase);
  if (name === "default") {
    return { pages: { A: "a", B: "b" }, writers: { A: "a", B: "b", api: "a" } };
  }
  if (name === "all-on-a") {
    return { pages: { A: "a", B: "a" }, writers: { A: "a", B: "a", api: "a" } };
  }
  if (name === "typist-on-b") {
    const typists = typistsOf(witnessCase);
    if (typists.length === 0) {
      throw new Error(
        `no page of ${witnessCase.id} types beside its edit, so it runs in no ${name}`
      );
    }
    const on = (page: "A" | "B") => (typists.includes(page) ? "b" : "a");
    return { pages: { A: "a", B: "a" }, writers: { A: on("A"), B: on("B"), api: "a" } };
  }
  if (name === "api-b") {
    if (!witnessCase.steps.some((step) => step.writer === "api")) {
      throw new Error(`${witnessCase.id} makes no API write, so it runs in no api-b`);
    }
    return { pages: { A: "a", B: "a" }, writers: { A: "a", B: "a", api: "b" } };
  }
  if (replacer !== "A" && replacer !== "B") {
    throw new Error(`no page makes ${witnessCase.id}'s structural edit, so it runs in no ${name}`);
  }
  if (name === "replacer-on-b") {
    return {
      pages: { A: "a", B: "a" },
      writers: { A: replacer === "A" ? "b" : "a", B: replacer === "B" ? "b" : "a", api: "a" },
    };
  }
  const pages = { A: replacer === "A" ? "b" : "a", B: replacer === "B" ? "b" : "a" } as const;
  return {
    pages,
    writers:
      name === "replacer-b"
        ? { ...pages, api: "a" }
        : { A: replacer === "A" ? "a" : "b", B: replacer === "B" ? "a" : "b", api: "a" },
  };
}

/** The topology `witnessCase` runs in on `processes` processes, the run's own by default, in the
 *  placement `name` names (`default` unless named): each writer of a held step, or of a step before
 *  or after them, with the process its edits reach and, for a page, where its page comes from. */
export function topologyOf(
  witnessCase: WitnessCase,
  processes: 1 | 2 = harnessProcessCount,
  name: TopologyName = "default"
): Topology {
  const placed = placedWriters(witnessCase, processes, name);
  const writers: Partial<Record<Writer, DispatchProcess>> = {};
  const pages: Partial<Record<"A" | "B", DispatchProcess>> = {};
  const steps = [...(witnessCase.before ?? []), ...witnessCase.steps, ...(witnessCase.after ?? [])];
  for (const { writer } of steps) {
    writers[writer] = placed.writers[writer];
    if (writer !== "api") pages[writer] = placed.pages[writer];
  }
  return { name, pages, processes, writers };
}

/** Where page writer `writer`'s page comes from in `topology`: its own process unless the
 *  topology splits it. */
export function pageProcessOf(topology: Topology, writer: "A" | "B"): DispatchProcess | undefined {
  return topology.pages[writer] ?? topology.writers[writer];
}

/** One run: a case, its topology, one of its orders, and each of its steps prepared; what its row
 *  expects of it, for the record; and whether the previous release's server reads what the run
 *  stored once the run is read (`rollBack`, `run.ts`). */
export interface WitnessRun extends PreparedRun {
  readonly case: WitnessCase;
  readonly topology: Topology;
  readonly order: OrderId;
  readonly expectation?: RowExpectation;
  readonly rollback?: boolean;
}

/** The login each page writer signs in as. */
export const writerLogins: Readonly<Record<"A" | "B", string>> = { A: "alice", B: "bob" };
