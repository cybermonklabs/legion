/** The witness driver: `runWitness` runs one case of `cases.ts` in one topology and one order on
 *  real Dispatch processes, with real browser pages, records every surface, judges what it lost,
 *  and writes and attaches the record before it returns it.
 *
 *  A run seeds the case's fixture as an agent, opens a raw room observer on each process
 *  (`room-probe.ts`) and each writer's page pinned to its process, its document socket on a wire
 *  (`doc-wire.ts`), and waits for each writer's writable admission. Once the seed has settled it
 *  records the stored seed (`shadow.ts`), holds every writer's frames both ways, runs each writer's
 *  step with the producer the row prepared, and requires the writer's own tree to show the step:
 *  a producer that does not make the step is an unexercised case, never a measurement. It then
 *  releases the frames in the order "Two-process orders" gives (`orderHow`), with the document
 *  lock (`store-gate.ts`) or a process's append pause where the order names one, and proves the
 *  order happened from what each room and the store hold, deletion-only steps included: a failed
 *  precondition is an unexercised schedule, never no loss.
 *
 *  Once every hold is released and the room has settled it reads the room's verdict on each
 *  process, has each process run one schema-admission re-check and reads it again, then reads the
 *  stored state, the live Markdown and newest version on each process, each writer page's pending
 *  edits before and after a reload, the reloaded page, and a fresh reader in a fresh context on
 *  each process.
 *  Every read is made here, inside the row, before any quiesce or reset: `resetDatabase`'s
 *  quiesce closes rooms and cancels settlement (`docs/service.go`), so it is cleanup, never an
 *  observation barrier. It judges every surface (`judge.ts`), writes and attaches the record
 *  (`record.ts`), and only then closes what it opened. A run that met any error throws
 *  `WitnessError` after the record is attached, so no error reads as a loss or as no loss.
 *
 *  It runs on `main`'s server and web unchanged: it reads only routes, test hooks and tables `main`
 *  has, and asks a process for nothing its own ticker does not do. The one hook it calls that
 *  earlier builds lack, the schema-admission re-check, runs the pass that build's ticker runs, and
 *  a process of such a build gets a whole live window to run it instead (`recheckEachProcess`). */

import { execFile } from "node:child_process";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import type { Actor } from "../../web/src/api/types";
import { createIssue, createProject, e2eAgentToken } from "../api";
import {
  binaryB,
  type DispatchProcess,
  entryChunkOf,
  harnessProcessCount,
  webDistOf,
} from "../harness-processes";
import { liveWindowSeconds } from "../seed";
import { type Browser, type BrowserContext, expect, type TestInfo } from "../test";
import { placeOf, surfaceBlocks } from "./blocks";
import { ordersOf, type WitnessStep, type Writer } from "./cases";
import { type DocWire, updateOf, type WireClose, type WireFrame } from "./doc-wire";
import { expectationOf, holdsWord, judge, judgeNotProducible, type SurfaceRead } from "./judge";
import {
  emptyRecord,
  type PageRead,
  type ProcessVerdict,
  type VerdictRead,
  type WitnessRecord,
  writeWitnessRecord,
} from "./record";
import { openRoomProbe, type RoomProbe } from "./room-probe";
import { orderHow, type PreparedStep, type WitnessRun, writerLogins } from "./run-plan";
import {
  applyAndRead,
  containsUpdate,
  contentUpdates,
  docOf,
  mergedOf,
  readStored,
  type StoredState,
  sameStored,
  storedForRecord,
  treeOf,
} from "./shadow";
import { holdDocumentLock, type StoreGate } from "./store-gate";
import {
  admissionOf,
  appendParked,
  armAppendPause,
  awaitAdmission,
  cellContentRule,
  type DocumentPage,
  markdownTree,
  newestVersion,
  openDocumentPage,
  pageAccess,
  pageTree,
  pendingRows,
  proxiedSockets,
  readText,
  recheckSchemaAdmission,
  releaseAppendPause,
  roomCounters,
  servingBuild,
} from "./surfaces";

const execFileAsync = promisify(execFile);

/** A run that met an error: an unexercised producer or order, a malformed frame, a surface it
 *  could not read, a timeout. Its record is written and attached; it is no loss and no no-loss. */
export class WitnessError extends Error {
  constructor(readonly record: WitnessRecord) {
    super(
      `witness ${record.case.id} ${record.order.id} met ${record.errors.length} error(s), so it ` +
        `measured nothing: ${record.errors.join("; ")}`
    );
  }
}

/** The session the harness seeds the case as. */
const witnessActor: Actor = { id: "e2e-witness", kind: "session" };

/** How long the frames must be quiet, the store and every read unchanged, for a room to count as
 *  settled: six times the harness's settlement delay (`e2e/run-server.sh`, 250 ms), which covers a
 *  settlement, its version and the catch-up of the other process. */
const QUIET_MS = 1_500;

/** How long a process of a build without the schema-admission re-check's hook gets to run a pass
 *  of its own: the re-check runs every live window of the registry (`RunSchemaAdmission`,
 *  `processes.LiveWindow`), and 2 s more lets that pass end. */
const RECHECK_WINDOW_MS = (liveWindowSeconds + 2) * 1_000;

function describe(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** The commit the checkout this run builds from is at: `DISPATCH_E2E_WITNESS_SOURCE_COMMIT` where a
 *  Job names it, otherwise `git rev-parse HEAD` of the repository. */
async function sourceCommit(): Promise<string | null> {
  const named = process.env.DISPATCH_E2E_WITNESS_SOURCE_COMMIT;
  if (named) return named;
  try {
    const repository = fileURLToPath(new URL("../../../../", import.meta.url));
    const { stdout } = await execFileAsync("git", ["rev-parse", "HEAD"], { cwd: repository });
    return stdout.trim() || null;
  } catch {
    return null;
  }
}

/** What a run holds while it drives. */
interface Driving {
  readonly browser: Browser;
  readonly run: WitnessRun;
  readonly record: WitnessRecord;
  readonly deadline: number;
  readonly processes: readonly DispatchProcess[];
  readonly contexts: BrowserContext[];
  readonly probes: Map<DispatchProcess, RoomProbe>;
  readonly pages: Map<"A" | "B", DocumentPage>;
  readonly readers: DocumentPage[];
  /** Each page writer's intended content updates, as its hold queued them. */
  readonly held: Map<"A" | "B", Uint8Array[]>;
  artifactId: string;
  issueKey: string;
  gate: StoreGate | undefined;
  seed: (StoredState & { doc: Y.Doc }) | undefined;
  /** When the seed was stored, in epoch milliseconds. */
  seededAt: number;
}

/** What is left of the run's deadline, at most `cap` and at least one second. */
function remaining(driving: Driving, cap: number): number {
  return Math.max(1_000, Math.min(cap, driving.deadline - Date.now()));
}

function note(driving: Driving, what: string, detail?: unknown): void {
  driving.record.order.events.push({
    at: Date.now(),
    what,
    ...(detail === undefined ? {} : { detail }),
  });
}

/** Why `tree` does not show `step`, read from its words: a word it deletes still there, a word it
 *  adds not there. A step that deletes and adds no word cannot be read so, and says so. */
function wordsShow(step: WitnessStep, tree: DocumentJSON): string | undefined {
  const { words } = expectationOf(tree);
  if (step.deletes.words.length === 0 && step.adds.length === 0) {
    return "the step deletes and adds no word, and its producer says not how its tree shows it";
  }
  const kept = step.deletes.words.filter((word) => holdsWord(words, word));
  if (kept.length > 0) return `the writer's tree still holds ${kept.join(", ")}`;
  const missing = step.adds.filter((word) => !holdsWord(words, word));
  if (missing.length > 0) return `the writer's tree holds no ${missing.join(", ")}`;
  return undefined;
}

/** Waits until the store holds every one of `updates`, or until the server closed `wire`'s
 *  current connection, and answers which, with the stored head, for the order's events. */
async function appended(
  driving: Driving,
  updates: readonly Uint8Array[],
  wire: DocWire | undefined,
  who: string
): Promise<{ readonly stored: boolean; readonly head: number; readonly closed?: unknown }> {
  let head = 0;
  let stored = false;
  await expect
    .poll(
      async () => {
        const read = await readStored(driving.artifactId);
        head = read.head;
        stored = updates.every((update) => containsUpdate(read.doc, update));
        return stored || (wire !== undefined && admissionOf(wire).closed !== undefined);
      },
      {
        intervals: [100, 250, 500],
        message: `the store took ${who}'s held updates, or ${who}'s process refused them`,
        timeout: remaining(driving, 60_000),
      }
    )
    .toBe(true);
  const closed = wire === undefined ? undefined : admissionOf(wire).closed;
  return { head, stored, ...(closed === undefined ? {} : { closed }) };
}

/** Releases `direction` of page writer `writer`'s wire, noting how many frames it sent. */
function release(driving: Driving, writer: "A" | "B", direction: "out" | "in"): void {
  const page = driving.pages.get(writer);
  if (page === undefined) throw new Error(`no page stands for ${writer}`);
  const sent = page.wire.release(direction);
  const which = direction === "out" ? "outgoing" : "incoming";
  note(driving, `released ${writer}'s ${which} frames`, { sent });
}

function stepOf(driving: Driving, writer: Writer): PreparedStep {
  const prepared = driving.run.steps.find((candidate) => candidate.step.writer === writer);
  if (prepared === undefined) throw new Error(`the run prepared no step for ${writer}`);
  return prepared;
}

function processOf(driving: Driving, writer: Writer): DispatchProcess {
  const placed = driving.run.topology.writers[writer];
  if (placed === undefined) throw new Error(`the topology places no ${writer}`);
  return placed;
}

function probeOf(driving: Driving, writer: Writer): RoomProbe {
  const probe = driving.probes.get(processOf(driving, writer));
  if (probe === undefined) throw new Error(`no room observer stands on ${writer}'s process`);
  return probe;
}

/** Releases a page writer's outgoing frames, waits for its process's append, and notes it. */
async function releaseAndAppend(driving: Driving, writer: "A" | "B"): Promise<void> {
  release(driving, writer, "out");
  const updates = driving.held.get(writer) ?? [];
  const wire = driving.pages.get(writer)?.wire;
  note(driving, `${writer}'s append`, await appended(driving, updates, wire, writer));
}

/** Runs the API's step on its process and notes its answer. */
async function apiStep(driving: Driving): Promise<void> {
  const at = processOf(driving, "api");
  await stepOf(driving, "api").run({
    artifactId: driving.artifactId,
    issueKey: driving.issueKey,
    process: at,
  });
  note(driving, "the API write answered", { process: at });
}

/** Whether `probe`'s room holds every one of `updates`. */
function holdsAll(probe: RoomProbe, updates: readonly Uint8Array[]): boolean {
  return updates.every((update) => probe.holds(update));
}

/** Releases the frames in the run's order. */
async function releaseInOrder(driving: Driving): Promise<void> {
  const { order } = driving.run;
  switch (order) {
    case "a-first":
    case "b-first": {
      const [first, second] = order === "a-first" ? (["A", "B"] as const) : (["B", "A"] as const);
      await releaseAndAppend(driving, first);
      await releaseAndAppend(driving, second);
      release(driving, first, "in");
      release(driving, second, "in");
      return;
    }
    case "both-local":
      await bothLocal(driving);
      return;
    case "api-while-held":
      await apiStep(driving);
      await releaseAndAppend(driving, "B");
      release(driving, "B", "in");
      return;
    case "page-before-api":
      await pageBeforeApi(driving);
      return;
    case "alone": {
      const [writer] = [...driving.pages.keys()];
      if (writer === undefined) {
        await apiStep(driving);
        return;
      }
      await releaseAndAppend(driving, writer);
      release(driving, writer, "in");
      return;
    }
  }
}

/** `both-local`: under the document's lock, both outgoing queues released, each room must hold
 *  its own writer's updates and not all of the other's while storage stays at the seed. */
async function bothLocal(driving: Driving): Promise<void> {
  const seed = driving.seed;
  if (seed === undefined) throw new Error("no seed was stored before the lock");
  const a = driving.held.get("A") ?? [];
  const b = driving.held.get("B") ?? [];
  const baseline = Y.encodeStateAsUpdate(seed.doc);
  const alike = (own: readonly Uint8Array[], other: readonly Uint8Array[]) =>
    other.every((update) => containsUpdate(docOf([baseline, ...own]), update));
  if (alike(a, b) || alike(b, a)) {
    throw new Error(
      "the both-local schedule cannot be proven: one writer's held updates contain the other's"
    );
  }
  const gate = await holdDocumentLock(driving.artifactId, driving.deadline);
  driving.gate = gate;
  note(driving, "took the document's advisory lock", { gate: gate.events });
  release(driving, "A", "out");
  release(driving, "B", "out");
  const roomA = probeOf(driving, "A");
  const roomB = probeOf(driving, "B");
  await expect
    .poll(() => holdsAll(roomA, a) && holdsAll(roomB, b), {
      intervals: [50, 100, 250, 500],
      message: "each room held its own writer's updates while the lock held storage",
      timeout: remaining(driving, 30_000),
    })
    .toBe(true);
  const observed = {
    aHoldsB: holdsAll(roomA, b),
    aHoldsOwn: holdsAll(roomA, a),
    bHoldsA: holdsAll(roomB, a),
    bHoldsOwn: holdsAll(roomB, b),
  };
  const locked = await readStored(driving.artifactId);
  const storedAtSeed = sameStored(seed, locked);
  note(driving, "observed both rooms under the lock", {
    ...observed,
    lockedHead: locked.head,
    lockedRows: locked.rows.length,
    seedHead: seed.head,
    seedRows: seed.rows.length,
    storedAtSeed,
  });
  if (observed.aHoldsB || observed.bHoldsA || !storedAtSeed) {
    const why = JSON.stringify({ ...observed, storedAtSeed });
    throw new Error(`the both-local schedule was not exercised: ${why}`);
  }
  await gate.commit();
  note(driving, "committed the lock holder's transaction", { gate: gate.events });
  note(driving, "both appends", {
    A: await appended(driving, a, driving.pages.get("A")?.wire, "A"),
    B: await appended(driving, b, driving.pages.get("B")?.wire, "B"),
  });
  release(driving, "A", "in");
  release(driving, "B", "in");
}

/** What the page's room shows of the API's step while its write is parked: `present` where a word
 *  the step deletes is gone or a word it adds is there, `absent` where neither, and `no word`
 *  for a step of no word, whose parked write alone holds it back. */
function apiEffect(step: WitnessStep, tree: DocumentJSON): "present" | "absent" | "no word" {
  if (step.deletes.words.length === 0 && step.adds.length === 0) return "no word";
  const { words } = expectationOf(tree);
  const shown =
    step.deletes.words.some((word) => !holdsWord(words, word)) ||
    step.adds.some((word) => holdsWord(words, word));
  return shown ? "present" : "absent";
}

/** `page-before-api`: with the API's write parked after its first append on its process, the
 *  page's outgoing frames must reach its room, which must not show the API's step yet. */
async function pageBeforeApi(driving: Driving): Promise<void> {
  const api = processOf(driving, "api");
  const prepared = stepOf(driving, "api");
  await armAppendPause(driving.artifactId, api);
  note(driving, "armed the API process's after-first-append pause", { process: api });
  const write = prepared
    .run({ artifactId: driving.artifactId, issueKey: driving.issueKey, process: api })
    .then(
      () => undefined,
      (error: unknown) => error
    );
  const parked = await appendParked(driving.artifactId, api, "30s");
  note(driving, "the API write parked", { parked });
  if (!parked) {
    await releaseAppendPause(driving.artifactId, api);
    const why = `no API write parked on ${api}`;
    throw new Error(`the page-before-api schedule was not exercised: ${why}`);
  }
  release(driving, "B", "out");
  const room = probeOf(driving, "B");
  const updates = driving.held.get("B") ?? [];
  await expect
    .poll(() => holdsAll(room, updates), {
      intervals: [50, 100, 250, 500],
      message: "the page's room held its updates while the API write was parked",
      timeout: remaining(driving, 30_000),
    })
    .toBe(true);
  const effect = apiEffect(prepared.step, room.tree());
  note(driving, "observed the page's room before the API write", { apiStep: effect });
  note(driving, "released the API process's pause", {
    parked: await releaseAppendPause(driving.artifactId, api),
  });
  const failed = await write;
  if (failed !== undefined) throw failed;
  note(driving, "the API write answered", { process: api });
  if (effect === "present") {
    throw new Error(
      "the page-before-api schedule was not exercised: the page's room showed the API's step " +
        "while its write was parked"
    );
  }
  release(driving, "B", "in");
}

/** When the last sync frame of `frames` arrived, or 0 where none did. */
function lastSyncAt(frames: readonly { readonly at: number; readonly frame: { kind: string } }[]) {
  return frames.filter((entry) => entry.frame.kind === "sync").at(-1)?.at ?? 0;
}

/** Whether `close` is how a schema-admission re-check ends a socket: the server's close with the
 *  admission-revoked code, or its abnormal end (1006, or no code) where the page was too slow to
 *  take that frame (cmd/dispatch/README.md, "Two builds at once"). The provider reconnects after
 *  either; after a refusal it does not reconnect on (4401, 4403, 1009, or its fifth 4422), no
 *  replacement comes, so `settle` waits for none. */
function endedByRecheck(close: WireClose): boolean {
  if (close.by !== "server") return false;
  return (
    close.code === undefined ||
    close.code === 1006 ||
    close.code === DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE
  );
}

/** Waits until nothing moves: no sync, close or navigation for `QUIET_MS` since `since`, and the
 *  store, each process's live text and each room the same on two reads in a row. A writer whose
 *  captured connection a re-check ended (`endedByRecheck`) must have its replacement answered
 *  before the quiet read counts. */
async function settle(
  driving: Driving,
  what: string,
  since = 0,
  connections?: ReadonlyMap<DocWire, string | undefined>
): Promise<void> {
  const wires = [...driving.pages.values()].map((page) => page.wire);
  const probes = [...driving.probes.values()];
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
          driving.processes.map((target) => readText(driving.artifactId, target))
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

/** A page's admission on its current connection, its access and its tree, where it has one.
 *  After a reload, `replaced` is the connection the page held before it, which is never read as
 *  the reloaded page's (`awaitAdmission`). */
async function readPage(
  driving: Driving,
  page: DocumentPage,
  replaced?: string
): Promise<PageRead> {
  const admission = await awaitAdmission(page.wire, remaining(driving, 60_000), replaced);
  const access = await pageAccess(page.page);
  const readable = admission.closed === undefined && admission.synced;
  try {
    const tree = readable ? await pageTree(page.page) : null;
    return { access, admission, process: page.process, tree };
  } catch (error) {
    return { access, admission, error: describe(error), process: page.process, tree: null };
  }
}

/** Opens a fresh reader of the document on `target`, in a context of its own, which holds no
 *  IndexedDB, and answers its admission, access and tree. */
async function freshReader(driving: Driving, target: DispatchProcess): Promise<PageRead> {
  const reader = await openDocumentPage(driving.browser, {
    issueKey: driving.issueKey,
    label: `reader-${target}-${driving.readers.length + 1}`,
    login: "alice",
    process: target,
  });
  driving.readers.push(reader);
  driving.contexts.push(reader.context);
  return readPage(driving, reader);
}

/** The room's verdict on each process now, with each writer page's access. */
async function verdictNow(driving: Driving): Promise<VerdictRead> {
  const processes: Partial<Record<DispatchProcess, ProcessVerdict>> = {};
  for (const target of driving.processes) {
    const text = await readText(driving.artifactId, target);
    const counters = await roomCounters(driving.artifactId, target);
    const reader = await freshReader(driving, target);
    processes[target] = { counters, reader: reader.admission, readerAccess: reader.access, text };
  }
  const pages: VerdictRead["pages"] = {};
  for (const [writer, page] of driving.pages) pages[writer] = await pageAccess(page.page);
  return { at: Date.now(), pages, processes };
}

/** A surface the judge reads from a page read: its tree, or why it has none. */
function pageSurface(name: string, read: PageRead): SurfaceRead {
  if (read.tree !== null) return { name, process: read.process, tree: read.tree };
  const closed = read.admission?.closed;
  const refused =
    closed === undefined
      ? (read.error ?? `admitted ${read.admission?.scope ?? "with no scope"} and sent no state`)
      : `the socket closed ${closed.code ?? ""} ${closed.means ?? closed.reason ?? ""}`.trim();
  return { name, process: read.process, refused };
}

/** A surface the judge reads from Markdown a process served, parsed as a page parses it, or the
 *  refusal it answered instead. */
async function markdownSurface(
  driving: Driving,
  name: string,
  target: DispatchProcess,
  markdown: string | undefined,
  refusal: string
): Promise<SurfaceRead> {
  if (markdown === undefined) return { name, process: target, refused: refusal };
  return { name, process: target, tree: await markdownTree(markdown, remaining(driving, 60_000)) };
}

/** Checks the run names a case, topology, order and steps that fit, and records them. */
async function prepare(driving: Driving): Promise<void> {
  const { record, run } = driving;
  if (run.topology.processes !== harnessProcessCount) {
    const named = run.topology.processes;
    throw new Error(
      `the run names ${named} process(es) and the harness runs ${harnessProcessCount}`
    );
  }
  if (!ordersOf(run.case, run.topology.processes).includes(run.order)) {
    throw new Error(`${run.case.id} runs in no order ${run.order} on ${run.topology.processes}`);
  }
  for (const step of run.case.steps) {
    const prepared = run.steps.filter((candidate) => candidate.step.writer === step.writer);
    if (prepared.length !== 1) {
      throw new Error(`the run prepared ${prepared.length} step(s) for ${step.writer}, not one`);
    }
  }
  const builds: WitnessRecord["topology"]["builds"] = {};
  for (const target of driving.processes) {
    const webDist = webDistOf(target);
    let entry: string | null;
    try {
      entry = entryChunkOf(webDist);
    } catch {
      entry = null;
    }
    builds[target] = { entry, webDist };
  }
  record.topology = { builds, processes: run.topology.processes, writers: run.topology.writers };
  for (const prepared of run.steps) {
    record.producer[prepared.step.writer] = {
      does: prepared.step.does,
      fallback: prepared.fallback,
      producer: prepared.producer,
      programmatic: prepared.programmatic,
      ...(prepared.trials === undefined ? {} : { trials: prepared.trials }),
    };
  }
  const source = await sourceCommit();
  const serving: WitnessRecord["commits"]["processes"] = {};
  for (const target of driving.processes) serving[target] = await servingBuild(target);
  record.commits = {
    harness: process.env.DISPATCH_E2E_WITNESS_HARNESS_COMMIT || source,
    processes: serving,
    source,
  };
  if (source === null) {
    record.errors.push(
      "no source commit: set DISPATCH_E2E_WITNESS_SOURCE_COMMIT or run from a git checkout"
    );
  }
}

/** Seeds the case's fixture as an agent, opens an observer on each process and each writer's
 *  page, waits for every observer's state and every writer's writable admission, and stores the
 *  settled seed. */
async function seedAndOpen(driving: Driving): Promise<void> {
  const { browser, record, run } = driving;
  await createProject({ key: "WIT", name: "Witness" });
  const issue = await createIssue(
    {
      force: true,
      project: "WIT",
      spec: record.fixture.markdown,
      title: `Witness ${run.case.id}`,
    },
    { actor: witnessActor, as: "agent", process: "a" }
  );
  driving.artifactId = issue.primary_artifact_id;
  driving.issueKey = issue.key;
  note(driving, "seeded the fixture as an agent", { issue: issue.key, seed: run.case.seed });

  for (const target of driving.processes) {
    driving.probes.set(target, await openRoomProbe(browser, target, driving.artifactId, "alice"));
  }
  const probes = [...driving.probes.values()];
  const answered = (probe: RoomProbe) =>
    probe.synced() || probe.failure() !== undefined || probe.closes.length > 0;
  await expect
    .poll(() => probes.every(answered), {
      message: "every room observer authenticated and took the room's state",
      timeout: remaining(driving, 30_000),
    })
    .toBe(true);
  for (const probe of probes) {
    const failed = probe.failure() ?? (probe.synced() ? undefined : "its socket closed unsynced");
    if (failed !== undefined) throw new Error(`the observer on ${probe.process} failed: ${failed}`);
  }

  for (const { step } of run.steps) {
    if (step.writer === "api") continue;
    const page = await openDocumentPage(browser, {
      issueKey: driving.issueKey,
      label: step.writer,
      login: writerLogins[step.writer],
      process: processOf(driving, step.writer),
    });
    driving.pages.set(step.writer, page);
    driving.contexts.push(page.context);
  }
  for (const [writer, page] of driving.pages) {
    const admission = await awaitAdmission(page.wire, remaining(driving, 60_000));
    if (admission.scope !== "read-write" || admission.closed !== undefined) {
      const answered = JSON.stringify(admission);
      throw new Error(`writer ${writer} was not admitted writable, so cannot step: ${answered}`);
    }
    record.admitted[writer] = {
      connections: page.wire.admissions,
      held: null,
      opened: await pageTree(page.page),
      process: page.process,
    };
  }

  await settle(driving, "the seed");
  const seed = await readStored(driving.artifactId);
  driving.seed = seed;
  driving.seededAt = Date.now();
  record.stored.seed = storedForRecord(seed);
  note(driving, "stored the seed", { head: seed.head, rows: seed.rows.length });
}

/** Holds every writer page's frames both ways and makes each page writer's step, which its own
 *  tree must show and its hold must have queued as content. */
async function makeSteps(driving: Driving, baseline: Uint8Array): Promise<void> {
  const { record, run } = driving;
  for (const page of driving.pages.values()) {
    page.wire.hold("out");
    page.wire.hold("in");
  }
  note(driving, "held every writer's frames both ways");
  for (const prepared of run.steps) {
    const { writer } = prepared.step;
    if (writer === "api") continue;
    const page = driving.pages.get(writer);
    if (page === undefined) throw new Error(`no page stands for ${writer}`);
    const observed = await prepared.run({
      artifactId: driving.artifactId,
      issueKey: driving.issueKey,
      page: page.page,
      process: page.process,
    });
    const producer = record.producer[writer];
    if (observed?.promotion !== undefined && producer !== undefined) {
      record.producer[writer] = { ...producer, promotion: observed.promotion };
    }
    await expect
      .poll(() => contentUpdates(baseline, page.wire.queued("out")).length > 0, {
        message: `${writer}'s step queued a content update on its held socket`,
        timeout: remaining(driving, 15_000),
      })
      .toBe(true);
    const tree = await pageTree(page.page);
    const admitted = record.admitted[writer];
    if (admitted !== undefined) record.admitted[writer] = { ...admitted, held: tree };
    const why =
      prepared.shows === undefined ? wordsShow(prepared.step, tree) : prepared.shows(tree);
    if (why !== undefined) {
      throw new Error(`${writer}'s producer ${prepared.producer} did not make its step: ${why}`);
    }
    const content = contentUpdates(baseline, page.wire.queued("out"));
    if (content.length === 0) {
      throw new Error(`${writer}'s producer ${prepared.producer} queued no content update`);
    }
    driving.held.set(writer, content);
    const made = { producer: prepared.producer, updates: content.length };
    note(driving, `${writer} made its step`, made);
  }
}

/** Records the held frames, the merged tree before any cleanup, and each frame each page sent
 *  after the release with what it inserted and deleted. A run with no page merges the updates
 *  the rooms took after the seed: the API's alone. */
function recordMerge(driving: Driving, baseline: Uint8Array): void {
  const { record } = driving;
  const wires = [...driving.pages.values()].map((page) => page.wire);
  const held = wires.flatMap((wire) => wire.frames.filter((entry) => entry.phase === "held"));
  record.held = held;
  const taken: WireFrame[] = [...driving.probes.values()].flatMap((probe) =>
    probe.frames
      .filter((entry) => entry.at >= driving.seededAt)
      .map((entry) => ({
        at: entry.at,
        bytes: entry.bytes,
        connection: `probe-${probe.process}`,
        direction: "in" as const,
        frame: entry.frame,
        page: `probe-${probe.process}`,
        phase: "after-merge" as const,
      }))
  );
  const intended = contentUpdates(baseline, driving.pages.size === 0 ? taken : held);
  const merged = mergedOf(baseline, intended);
  record.merged = { tree: treeOf(merged), updates: intended.length };
  const cleanup = docOf([Y.encodeStateAsUpdate(merged)]);
  record.afterMerge = wires.flatMap((wire) =>
    wire.frames
      .filter((entry) => entry.direction === "out" && entry.phase === "after-merge")
      .map((entry) => {
        const update = updateOf(entry.frame);
        return update === undefined
          ? { deleted: [], frame: entry, inserted: [] }
          : { frame: entry, ...applyAndRead(cleanup, update) };
      })
  );
}

/** Whether `target` may serve a build without the schema-admission re-check's hook: Dispatch B
 *  running another binary (`DISPATCH_E2E_BINARY_B`), or every process of a run that lays this
 *  harness over another source (`DISPATCH_E2E_WITNESS_HARNESS_COMMIT` naming another commit than
 *  the source). A server this run built from its own tree has the hook. */
function servesAnotherBuild(driving: Driving, target: DispatchProcess): boolean {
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
export async function recheckEachProcess(driving: Driving): Promise<void> {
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
  await settle(driving, "the re-check", answeredAt, connections);
}

/** Reads every surface after the run, before any quiesce or reset: the verdict once settled and
 *  after a re-check, the stored state, each process's Markdown, each page reloaded and a fresh
 *  reader on each process; and judges them. */
async function observe(driving: Driving): Promise<void> {
  const { record, run } = driving;
  record.verdict.settled = await verdictNow(driving);
  // The claim is a span: the room's verdict once one schema-admission re-check has run on each
  // process.
  await recheckEachProcess(driving);
  record.verdict.rechecked = await verdictNow(driving);

  const final = await readStored(driving.artifactId);
  record.stored.final = storedForRecord(final);
  for (const { step } of run.steps) {
    const producer = record.producer[step.writer];
    if (step.edit.kind !== "paragraph-inserted" || producer === undefined) continue;
    const landed = step.adds.map((word) => placeOf(final.tree, word));
    record.producer[step.writer] = { ...producer, landed };
  }
  for (const target of driving.processes) {
    record.markdown[target] = {
      live: await readText(driving.artifactId, target),
      newest: await newestVersion(driving.artifactId, target),
    };
  }

  for (const [writer, page] of driving.pages) {
    const pendingBefore = await pendingRows(page.page, driving.artifactId);
    const replaced = page.wire.current();
    page.wire.markReload();
    page.wire.expectNavigation();
    await page.page.reload();
    const read = await readPage(driving, page, replaced);
    const pendingAfter = await pendingRows(page.page, driving.artifactId);
    record.reloaded.pages[writer] = { ...read, pendingAfter, pendingBefore };
  }
  for (const target of driving.processes) {
    record.reloaded.readers[target] = await freshReader(driving, target);
  }

  const surfaces: SurfaceRead[] = [];
  for (const [target, probe] of driving.probes) {
    const failed = probe.failure();
    if (failed !== undefined) throw new Error(`the observer on ${target} failed: ${failed}`);
    const closed = probe.closes.at(-1);
    const how = `${closed?.code ?? ""} ${closed?.means ?? closed?.reason ?? ""}`.trim();
    const name = `room:${target}`;
    surfaces.push(
      closed === undefined
        ? { name, process: target, tree: probe.tree() }
        : { name, process: target, refused: `the room closed its observer: ${how}` }
    );
  }
  surfaces.push({ name: "stored", tree: final.tree });
  const fromMarkdown = new Set<string>();
  for (const target of driving.processes) {
    const live = record.markdown[target]?.live;
    const newest = record.markdown[target]?.newest;
    const liveRefusal = `${live?.status ?? "no read"} ${live?.code ?? ""}`.trim();
    const versionRefusal = `${newest?.status ?? "no read"} and no stored version`;
    surfaces.push(
      await markdownSurface(driving, `live:${target}`, target, live?.markdown, liveRefusal),
      await markdownSurface(driving, `version:${target}`, target, newest?.markdown, versionRefusal)
    );
    fromMarkdown.add(`live:${target}`).add(`version:${target}`);
  }
  for (const [writer, read] of Object.entries(record.reloaded.pages)) {
    if (read !== undefined) surfaces.push(pageSurface(`reloaded:${writer}`, read));
  }
  for (const [target, read] of Object.entries(record.reloaded.readers)) {
    if (read !== undefined) surfaces.push(pageSurface(`reader:${target}`, read));
  }
  record.judgement = judge({
    added: run.steps.flatMap((prepared) => prepared.step.adds),
    deleted: run.steps.map((prepared) => prepared.step.deletes),
    fixture: run.case.fixture,
    surfaces,
  });

  // A tree surface is held to the fixture as Dispatch stored its seed, and a surface parsed from
  // Markdown to the fixture's Markdown parsed by the same engine, so a reader's own reading of a
  // block is never taken for a block gone.
  const seeded = driving.seed?.tree;
  if (seeded === undefined) throw new Error("no seed was stored");
  const parsed = await markdownTree(record.fixture.markdown, remaining(driving, 60_000));
  const deleted = run.steps.flatMap((prepared) => prepared.step.deletes.words);
  const merged: SurfaceRead =
    record.merged.tree === null
      ? { name: "merged", refused: "no merged tree was made" }
      : { name: "merged", tree: record.merged.tree };
  record.blocks = [merged, ...surfaces].map((surface) =>
    surfaceBlocks(surface, fromMarkdown.has(surface.name) ? parsed : seeded, deleted)
  );
}

/** Drives the run, filling `driving.record` as it observes. */
async function drive(driving: Driving): Promise<void> {
  await prepare(driving);
  await seedAndOpen(driving);
  if (driving.run.case.expected === "not producible") {
    const source = driving.record.commits.source;
    if (source === null) throw new Error("a not-producible result needs its source commit");
    const rules = await Promise.all(
      [...driving.pages].map(async ([writer, page]) => ({
        process: page.process,
        rule: await cellContentRule(page.page),
        writer,
      }))
    );
    driving.record.judgement = judgeNotProducible(
      source,
      rules.map(({ rule }) => rule)
    );
    note(driving, "read the cell schema without attempting any producer step", { rules });
    return;
  }
  if (driving.seed === undefined) throw new Error("no seed was stored");
  const baseline = Y.encodeStateAsUpdate(driving.seed.doc);
  await makeSteps(driving, baseline);
  await releaseInOrder(driving);
  for (const [writer, page] of driving.pages) {
    for (const direction of ["out", "in"] as const) {
      if (page.wire.holding(direction)) release(driving, writer, direction);
    }
  }
  await settle(driving, "the run");
  recordMerge(driving, baseline);
  await observe(driving);
}

/** Everything the run's wires, readers and observers logged, into the record, with each malformed
 *  frame, each failed observer and each failed read as an error of the run. */
async function collectLogs(driving: Driving): Promise<void> {
  const { record } = driving;
  const wires = [...driving.pages.values(), ...driving.readers].map((page) => page.wire);
  const probes = [...driving.probes.values()];
  const frames = wires.flatMap((wire) => wire.frames);
  const sockets = await proxiedSockets().catch((error: unknown) => [describe(error)]);
  record.logs = {
    frames,
    gate: driving.gate?.events ?? [],
    navigations: wires.flatMap((wire) => wire.navigations),
    sockets,
  };
  record.refusals = {
    closes: [...wires.flatMap((wire) => wire.closes), ...probes.flatMap((probe) => probe.closes)],
    reloads: wires.flatMap((wire) => wire.navigations.filter((visit) => visit.by === "page")),
  };
  for (const probe of probes) {
    const failed = probe.failure();
    record.observers[probe.process] = {
      closes: probe.closes,
      failure: failed ?? null,
      frames: probe.frames,
      handshakes: probe.handshakes,
      scope: probe.scope() ?? null,
      sent: probe.sent,
    };
    if (failed !== undefined) {
      record.errors.push(`the observer on ${probe.process} failed: ${failed}`);
    }
  }
  for (const entry of [...frames, ...probes.flatMap((probe) => probe.frames)]) {
    if (entry.frame.kind === "malformed") {
      record.errors.push(`a malformed frame at ${entry.at}: ${entry.frame.reason}`);
    }
  }
  const reads = [
    ...Object.entries(record.reloaded.pages),
    ...Object.entries(record.reloaded.readers),
  ];
  for (const [name, read] of reads) {
    if (read?.error !== undefined) record.errors.push(`the read of ${name} failed: ${read.error}`);
  }
}

/** Runs `run` in `testInfo`'s row and answers its record, written and attached; throws
 *  `WitnessError`, after the record is attached, where the run met an error. `rowStartedAt` lets a
 *  row that first tries its producers keep the record's deadline inside its own. */
export async function runWitness(
  {
    browser,
    testInfo,
    rowStartedAt,
  }: {
    readonly browser: Browser;
    readonly testInfo: TestInfo;
    readonly rowStartedAt?: number;
  },
  run: WitnessRun
): Promise<WitnessRecord> {
  const startedAt = Date.now();
  const budget = testInfo.timeout > 0 ? testInfo.timeout : 600_000;
  const markdown = fixture(run.case.seed).markdown;
  const record = emptyRecord(run.case, run.order, orderHow[run.order], markdown);
  const driving: Driving = {
    artifactId: "",
    browser,
    contexts: [],
    // The record is written and attached in the time the row keeps after this deadline.
    deadline: (rowStartedAt ?? startedAt) + budget - 20_000,
    gate: undefined,
    held: new Map(),
    issueKey: "",
    pages: new Map(),
    probes: new Map(),
    processes: run.topology.processes === 2 ? ["a", "b"] : ["a"],
    readers: [],
    record,
    run,
    seed: undefined,
    seededAt: startedAt,
  };
  try {
    try {
      await drive(driving);
    } catch (error) {
      record.errors.push(describe(error));
    } finally {
      await driving.gate?.close();
    }
    await collectLogs(driving);
    const credentials = [e2eAgentToken];
    const probeContexts = [...driving.probes.values()].map((probe) => probe.context);
    const signedIn = [...driving.contexts, ...probeContexts];
    for (const context of signedIn) {
      const cookies = await context.cookies().catch(() => []);
      credentials.push(...cookies.map((cookie) => cookie.value));
    }
    const written = await writeWitnessRecord(testInfo, record, credentials);
    if (written.record.errors.length > 0) throw new WitnessError(written.record);
    return written.record;
  } finally {
    // Every page, reader and probe the run opened, whether or not its record was written.
    await Promise.allSettled([
      ...driving.contexts.map((context) => context.close()),
      ...[...driving.probes.values()].map((probe) => probe.close()),
    ]);
  }
}
