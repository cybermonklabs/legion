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
 *  process, waits until one schema-admission re-check has run on each process (`recheck.ts`) and
 *  reads it again, then reads the stored state, the live Markdown and newest version on each
 *  process, each writer page's pending edits before and after a reload, the reloaded page, and a
 *  fresh reader in a fresh context on each process.
 *  Every read is made here, inside the row, before any quiesce or reset: `resetDatabase`'s
 *  quiesce closes rooms and cancels settlement (`docs/service.go`), so it is cleanup, never an
 *  observation barrier. It judges every surface (`judge.ts`), writes and attaches the record
 *  (`record.ts`), and only then closes what it opened. A run that met any error throws
 *  `WitnessError` after the record is attached, so no error reads as a loss or as no loss.
 *
 *  A rollback run (`rollBack`) stops b before it seeds, so the case runs on a alone, and once a
 *  has been read stops a and starts b, the previous release, on the same database, and reads
 *  what this release stored through b's API, a room observer on b and b's log, with no page or
 *  reader on b. The run's end starts the stack's processes again as it was given them.
 *
 *  It runs on the server and web of the build under test, reading routes, test hooks and tables
 *  of that build; the re-check's count is the one hook it reads that the server serves for it. A
 *  process of another build that serves no count gets a whole live window for its re-check
 *  instead (`recheckEachProcess`, `recheck.ts`). */

import { execFile } from "node:child_process";
import { open, stat } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import type { Actor } from "../../web/src/api/types";
import {
  createIssue,
  createProject,
  e2eAgentToken,
  getArtifactBlockPath,
  getArtifactBlocks,
} from "../api";
import { stackValue } from "../harness-ports";
import {
  type DispatchProcess,
  entryChunkOf,
  harnessProcessCount,
  webDistOf,
} from "../harness-processes";
import { restoreProcesses, startProcess, stopProcess } from "../process-control";
import { type Browser, type BrowserContext, expect, type TestInfo } from "../test";
import { placeOf, surfaceBlocks } from "./blocks";
import { ordersOf, type WitnessStep, type Writer } from "./cases";
import { answerTaking, type DocWire, summariseUpdate, updateOf, type WireFrame } from "./doc-wire";
import { answerTakingFault, mergeBaseMode, noMarkerLimited } from "./expectations";
import {
  expectationOf,
  holdsWord,
  judge,
  judgeNotProducible,
  netChange,
  type SurfaceRead,
} from "./judge";
import { RECHECK_WINDOW_MS, recheckEachProcess } from "./recheck";
import {
  emptyRecord,
  type PageRead,
  type ProcessVerdict,
  type VerdictRead,
  type WitnessRecord,
  writeWitnessRecord,
} from "./record";
import {
  type BlocksRead,
  type ItemPathRead,
  listItemBlocks,
  reportedLines,
  rollbackFindings,
} from "./rollback";
import { openRoomProbe, type RoomProbe } from "./room-probe";
import {
  orderHow,
  type PreparedStep,
  pageProcessOf,
  type WitnessRun,
  writerLogins,
} from "./run-plan";
import { note, remaining, type Settling, settle } from "./settle";
import {
  applyAndRead,
  containsUpdate,
  contentUpdates,
  docOf,
  exactStateOf,
  mergedOf,
  overlapOf,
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

function describe(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** The commit the checkout this run builds from is at: `DISPATCH_E2E_WITNESS_SOURCE_COMMIT` where a
 *  Job names it, otherwise `git rev-parse HEAD` of the repository. It is this run's checkout, not
 *  the run that later reads the record: a result Bazel serves from its cache brings this record
 *  back unchanged, from a commit that declared the same inputs. */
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

/** What a run holds while it drives: what settling reads (`Settling`), and the rest. */
interface Driving extends Settling {
  readonly browser: Browser;
  readonly run: WitnessRun;
  /** Whether the run stopped a process of the stack, which its end starts again. */
  stopped: boolean;
  /** The value of each cookie of a context the run closed before its end, which the record must
   *  not hold either and which a closed context no longer answers. */
  readonly credentials: string[];
  readonly contexts: BrowserContext[];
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
    case "b-offline":
      await offlineTypist(driving);
      return;
    case "b-away":
      await awayTypist(driving);
      return;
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
      if (driving.run.steps.length === 0) return;
      const writer = driving.run.steps.find(({ step }) => step.writer !== "api")?.step.writer;
      if (writer === undefined || writer === "api") {
        await apiStep(driving);
        return;
      }
      await releaseAndAppend(driving, writer);
      release(driving, writer, "in");
      return;
    }
  }
}

/** Page B, which the offline orders sever. */
function typistPage(driving: Driving): DocumentPage {
  const page = driving.pages.get("B");
  if (page === undefined) throw new Error("the offline order needs page B");
  return page;
}

/** Severs B's connections while its step is held, which leaves its held frames never sent, and
 *  waits for its reconnect, held both ways. `how` names the sever in the run's notes. */
async function severHeld(driving: Driving, page: DocumentPage, how: string): Promise<void> {
  const previous = page.wire.current();
  const severed = await page.wire.sever();
  if (severed === 0) throw new Error("the offline order severed no open connection of B");
  note(driving, how, { previous, severed });
  await expect
    .poll(() => page.wire.current(), {
      message: "B reconnected while its frames stayed held both ways",
      timeout: remaining(driving, 30_000),
    })
    .not.toBe(previous);
  if (!page.wire.holding("out") || !page.wire.holding("in")) {
    throw new Error("B's reconnect was not held both ways");
  }
}

/** Releases B's outgoing frames, so the handshake begins, and waits for the room's SyncStep2 to be
 *  held on B's reconnect. Answers that reconnect. */
async function releaseUntilAnswer(
  driving: Driving,
  page: DocumentPage
): Promise<string | undefined> {
  release(driving, "B", "out");
  await expect
    .poll(
      () =>
        page.wire
          .queued("in")
          .some(
            (entry) =>
              entry.connection === page.wire.current() &&
              entry.frame.kind === "sync" &&
              entry.frame.step === "step2"
          ),
      {
        message: "the room's SyncStep2 was held on B's reconnect after the other writer's append",
        timeout: remaining(driving, 30_000),
      }
    )
    .toBe(true);
  return page.wire.current();
}

/** Releases B's incoming frames, so B takes the room's answer, and records B's append: B answers
 *  the room's SyncStep1 only once its incoming frames are released, so the append is awaited
 *  after that release, not before it. */
async function takeAnswer(driving: Driving, page: DocumentPage): Promise<void> {
  release(driving, "B", "in");
  note(
    driving,
    "B's reconnect append",
    await appended(driving, driving.held.get("B") ?? [], page.wire, "B")
  );
}

/** Requires that B took the room's answer on its reconnect `connection` as its row's class reads
 *  it (`answerTakingFault`), and notes how B took it: each message, each Stateless message, and
 *  where A's copy and the delete of what it replaces came. */
function requireAnswerTaking(
  driving: Driving,
  page: DocumentPage,
  connection: string | undefined
): void {
  const replacement = driving.held.get("A") ?? [];
  const taking = answerTaking(
    page.wire.queued("in"),
    connection ?? "",
    replacement.map(summariseUpdate)
  );
  note(driving, "B's reconnect queued the room's answer", { connection, ...taking });
  const { order, topology } = driving.run;
  const fault = answerTakingFault({ mergeBase: mergeBaseMode, order, topology }, taking);
  if (fault !== undefined) throw new Error(fault);
}

/** `b-offline`: B's held typing is never sent on its first connection. Its reconnect is still held
 *  while the other writer's replacement reaches the room; releasing B out lets the handshake
 *  begin, then the room's SyncStep2 carrying that replacement must be queued on B's new
 *  connection before B takes it. The room can relay the replacement to that connection before its
 *  answer, in one message. A row of the no-marker limit (`noMarkerLimited`) also requires that no
 *  answer-start message came and that the replacement reached B by the answer's SyncStep2
 *  (`answerTakingFault`): the page holds every message until then and reads each with no carry. */
async function offlineTypist(driving: Driving): Promise<void> {
  const page = typistPage(driving);
  await severHeld(driving, page, "severed B's connections while its step was held");
  if (driving.run.steps.some(({ step }) => step.writer === "api")) await apiStep(driving);
  else {
    await releaseAndAppend(driving, "A");
    release(driving, "A", "in");
  }
  const connection = await releaseUntilAnswer(driving, page);
  note(driving, "B's reconnect queued the room's SyncStep2", {
    connection,
    capture: "packages/proof-editor/tests/fixtures/structural-carry/K-tab-b-offline-1-process.json",
  });
  const { order, topology } = driving.run;
  if (noMarkerLimited({ mergeBase: mergeBaseMode, order, topology })) {
    requireAnswerTaking(driving, page, connection);
  }
  await takeAnswer(driving, page);
}

/** `b-away`: as `b-offline`, but B's reconnect stays off the server until B's process's room holds
 *  A's replacement, so the room relays B none of it and B takes it only in the answer to its
 *  SyncStep1. ygo writes that answer as Updates and a closing SyncStep2, and the delete of what
 *  A's copy replaces names clocks of a client whose every struct B holds, so it rides in the
 *  SyncStep2: B must take A's copy in one message and that delete in a later one. Where the
 *  answer-start message heads that answer is the row's own condition (`answerTakingFault`). */
async function awayTypist(driving: Driving): Promise<void> {
  const page = typistPage(driving);
  if (driving.run.steps.some(({ step }) => step.writer === "api")) {
    throw new Error("the away order needs page A's held step, not the API's");
  }
  page.wire.keepOffServer();
  await severHeld(
    driving,
    page,
    "severed B's connections while its step was held, keeping its reconnect off the server"
  );
  await releaseAndAppend(driving, "A");
  release(driving, "A", "in");
  const replacement = driving.held.get("A") ?? [];
  if (replacement.length === 0) throw new Error("A's hold queued no update for B's room to hold");
  const room = probeOf(driving, "B");
  await expect
    .poll(() => holdsAll(room, replacement), {
      message: "B's process's room held A's replacement before B's reconnect reached it",
      timeout: remaining(driving, 30_000),
    })
    .toBe(true);
  note(driving, "B's process's room held A's replacement, so B's reconnect reached the server", {
    dialled: page.wire.reachServer(),
    process: room.process,
  });
  const connection = await releaseUntilAnswer(driving, page);
  requireAnswerTaking(driving, page, connection);
  await takeAnswer(driving, page);
}

/** The updates `frames` carry, in order: every one a release sends, a derived-only one that the
 *  content barrier (`contentUpdates`) leaves out of `Driving.held` included. */
function updatesOf(frames: readonly WireFrame[]): Uint8Array[] {
  return frames.flatMap((entry) => updateOf(entry.frame) ?? []);
}

/** `both-local`: under the document's lock, both outgoing queues released, each room must hold
 *  exactly the seed and its own writer's held updates while storage stays at the seed. Before the
 *  lock holder's transaction commits, each room's state vector and its delete set are compared
 *  with those of the seed and the updates its own writer's release sent, and both comparisons are
 *  recorded: the other writer's structs in a room, or a deletion of the other writer's that the
 *  room's own updates do not make, fails the row. Yjs merges delete sets by union, so where the
 *  other writer's updates insert nothing and delete only what the room's own updates delete, they
 *  change nothing in the room whether they reached it or not: that deletion-only overlap is
 *  recorded (`overlapOf`) and lets the order through. Other updates no room's state could show
 *  cannot be proven absent, and fail the order before the lock. */
async function bothLocal(driving: Driving): Promise<void> {
  const seed = driving.seed;
  if (seed === undefined) throw new Error("no seed was stored before the lock");
  const a = driving.held.get("A") ?? [];
  const b = driving.held.get("B") ?? [];
  const baseline = Y.encodeStateAsUpdate(seed.doc);
  const queued = {
    A: driving.pages.get("A")?.wire.queued("out") ?? [],
    B: driving.pages.get("B")?.wire.queued("out") ?? [],
  };
  const held = { A: updatesOf(queued.A), B: updatesOf(queued.B) };
  const overlap = {
    A: overlapOf(baseline, held.A, held.B),
    B: overlapOf(baseline, held.B, held.A),
  };
  if (overlap.A === "indistinguishable" || overlap.B === "indistinguishable") {
    throw new Error(
      "the both-local schedule cannot be proven: a room's exact state would not show the other " +
        `writer's held updates, which are no deletion-only overlap: ${JSON.stringify(overlap)}`
    );
  }
  const gate = await holdDocumentLock(driving.artifactId, driving.deadline);
  driving.gate = gate;
  note(driving, "took the document's advisory lock", { gate: gate.events });
  release(driving, "A", "out");
  release(driving, "B", "out");
  const sent = {
    A: updatesOf(queued.A.filter((entry) => entry.fate === "released")),
    B: updatesOf(queued.B.filter((entry) => entry.fate === "released")),
  };
  const roomA = probeOf(driving, "A");
  const roomB = probeOf(driving, "B");
  await expect
    .poll(() => holdsAll(roomA, sent.A) && holdsAll(roomB, sent.B), {
      intervals: [50, 100, 250, 500],
      message: "each room held its own writer's updates while the lock held storage",
      timeout: remaining(driving, 30_000),
    })
    .toBe(true);
  const rooms = {
    A: { overlap: overlap.A, ...exactStateOf(roomA.state(), [baseline, ...sent.A]) },
    B: { overlap: overlap.B, ...exactStateOf(roomB.state(), [baseline, ...sent.B]) },
  };
  const locked = await readStored(driving.artifactId);
  const storedAtSeed = sameStored(seed, locked);
  note(driving, "observed both rooms under the lock", {
    lockedHead: locked.head,
    lockedRows: locked.rows.length,
    rooms,
    seedHead: seed.head,
    seedRows: seed.rows.length,
    storedAtSeed,
  });
  const inexact = (["A", "B"] as const).filter(
    (writer) => !rooms[writer].stateVector.equal || !rooms[writer].deleteSet.equal
  );
  if (inexact.length > 0 || !storedAtSeed) {
    const why = JSON.stringify({ inexact, storedAtSeed });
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

/** What the page's room shows of the API's step while its write is parked: read only from words
 *  the page's own step does not also delete or add. Two header deletes both remove H1 and H2:
 *  the page's deletion of them says nothing about whether it saw the API's. */
function apiEffect(
  step: WitnessStep,
  page: WitnessStep,
  tree: DocumentJSON
): "present" | "absent" | "no word" {
  const deleted = step.deletes.words.filter((word) => !page.deletes.words.includes(word));
  const added = step.adds.filter((word) => !page.adds.includes(word));
  if (deleted.length === 0 && added.length === 0) return "no word";
  const { words } = expectationOf(tree);
  const shown =
    deleted.some((word) => !holdsWord(words, word)) || added.some((word) => holdsWord(words, word));
  return shown ? "present" : "absent";
}

/** `page-before-api`: with the API's write parked after its first append on its process, the
 *  page's outgoing frames must reach its room, which must not show the API's step yet. The page's
 *  incoming frames, and with them any carry of its typing, are released only once the API's write
 *  has answered for every replace it makes, so no replace is computed from a room that holds it. */
async function pageBeforeApi(driving: Driving): Promise<void> {
  const api = processOf(driving, "api");
  const prepared = stepOf(driving, "api");
  await armAppendPause(driving.artifactId, api);
  note(driving, "armed the API process's after-first-append pause", { process: api });
  let answered = false;
  const write = prepared
    .run({ artifactId: driving.artifactId, issueKey: driving.issueKey, process: api })
    .then(
      () => undefined,
      (error: unknown) => error
    )
    .finally(() => {
      answered = true;
    });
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
  const effect = apiEffect(prepared.step, stepOf(driving, "B").step, room.tree());
  note(driving, "observed the page's room before the API write", { apiStep: effect });
  note(driving, "released the API process's pause", {
    parked: await releaseAppendPause(driving.artifactId, api),
  });
  // The write answers only once every replace it makes is appended: `preparedStep.run` awaits
  // its gesture, and `api-markdown-replace` awaits each `createIssueArtifact` in turn, each with
  // the document base read just before it (`api-markdown-markers` reads and writes each type in
  // turn too), so both of K-markdown-replace's replaces are appended before the page's incoming
  // frames are released.
  await expect
    .poll(() => answered, {
      message: "the API write answered for every replace before the page's incoming frames",
      timeout: remaining(driving, 60_000),
    })
    .toBe(true);
  const failed = await write;
  // A row with no assertion records what main does, and main's server can refuse the API's write
  // because the page's change, applied while the write was parked, removed what it wrote. A case
  // whose API result is main's (`asAtMain`) requires that refusal.
  const rowClass = driving.run.expectation?.class;
  const refusedAtMain =
    driving.run.case.asAtMain?.[driving.run.order]?.refused === true ||
    driving.run.expectation?.refused === true;
  const refused =
    failed !== undefined &&
    (rowClass === "recorded only" || refusedAtMain) &&
    / failed: 409 \{"code":"EDIT_LOST_TO_CONCURRENT_CHANGE"/u.test(String(failed));
  if (failed !== undefined && !refused) throw failed;
  if (refusedAtMain && !refused) {
    throw new Error("the server answered an API write that main's server refuses in this order");
  }
  if (refused) note(driving, "the server refused the API write", { refusal: String(failed) });
  else note(driving, "the API write answered", { process: api });
  if (effect === "present") {
    throw new Error(
      "the page-before-api schedule was not exercised: the page's room showed the API's step " +
        "while its write was parked"
    );
  }
  const edit = prepared.step.edit;
  let replaces = 0;
  if (edit.kind === "document-replaced") replaces = edit.with.length;
  if (edit.kind === "list-retyped-in-turn") replaces = edit.types.length;
  note(driving, "the API appended every replace before the page's incoming frames", {
    process: api,
    replaces,
  });
  release(driving, "B", "in");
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

/** Opens a fresh reader of the document with its socket on `target` and its page from a, in a
 *  context of its own, which holds no IndexedDB, and answers its admission, access and tree. */
async function freshReader(driving: Driving, target: DispatchProcess): Promise<PageRead> {
  const reader = await openDocumentPage(driving.browser, {
    issueKey: driving.issueKey,
    label: `reader-${target}-${driving.readers.length + 1}`,
    login: "alice",
    pageFrom: "a",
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

/** Checks the run names a case, topology, order and steps that fit, and records them with what
 *  each process of the topology serves: a rollback run reads b's before it stops b. */
async function prepare(driving: Driving): Promise<void> {
  const { record, run } = driving;
  const served: readonly DispatchProcess[] = run.topology.processes === 2 ? ["a", "b"] : ["a"];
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
  for (const phase of ["before", "after"] as const) {
    const steps = run.case[phase] ?? [];
    if (
      steps.length !== run[phase].length ||
      steps.some((step, index) => run[phase][index]?.step !== step)
    ) {
      throw new Error(`the run prepared different ${phase} steps than its case names`);
    }
  }
  const builds: WitnessRecord["topology"]["builds"] = {};
  for (const target of served) {
    const webDist = webDistOf(target);
    let entry: string | null;
    try {
      entry = entryChunkOf(webDist);
    } catch {
      entry = null;
    }
    builds[target] = { entry, webDist };
  }
  record.topology = {
    builds,
    name: run.rollback ? "rollback" : run.topology.name,
    pages: run.topology.pages,
    ...(run.rollback ? { placement: run.topology.name } : {}),
    processes: run.topology.processes,
    writers: run.topology.writers,
  };
  if (run.expectation !== undefined) record.expectation = run.expectation;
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
  for (const target of served) serving[target] = await servingBuild(target);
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
  await createProject({ key: "WIT", name: "Witness" }, { process: "a" });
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

  for (const writer of ["A", "B"] as const) {
    if (run.topology.writers[writer] === undefined) continue;
    const page = await openDocumentPage(browser, {
      issueKey: driving.issueKey,
      label: writer,
      login: writerLogins[writer],
      process: processOf(driving, writer),
      pageFrom: pageProcessOf(run.topology, writer),
    });
    driving.pages.set(writer, page);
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
  await sequenceSteps(driving, "before");
  const seed = await readStored(driving.artifactId);
  driving.seed = seed;
  driving.seededAt = Date.now();
  record.stored.seed = storedForRecord(seed);
  note(driving, "stored the seed", { head: seed.head, rows: seed.rows.length });
}

/** Makes a sequence's steps with no frames held, each checked on its writer's own tree and then
 *  settled before the next. These steps can use the writer's history (Undo, Redo), and their
 *  reads and selected producers are kept in the record separately from the held step. */
async function sequenceSteps(driving: Driving, phase: "before" | "after"): Promise<void> {
  for (const prepared of driving.run[phase]) {
    const { step } = prepared;
    const page = step.writer === "api" ? undefined : driving.pages.get(step.writer);
    if (step.writer !== "api" && page === undefined) {
      throw new Error(`no page stands for ${step.writer}'s ${phase} step`);
    }
    await prepared.run({
      artifactId: driving.artifactId,
      issueKey: driving.issueKey,
      ...(page === undefined ? {} : { page: page.page }),
      process: processOf(driving, step.writer),
    });
    const tree = page === undefined ? undefined : await pageTree(page.page);
    const why =
      tree === undefined
        ? undefined
        : prepared.shows === undefined
          ? wordsShow(step, tree)
          : prepared.shows(tree);
    // A row that holds main's result, a merge-base limit row among them, can leave an after step
    // nothing to act on, such as an Undo of a carry that never ran: the step is recorded with why,
    // and the run is judged without it.
    const rowClass = driving.run.expectation?.class;
    const carryMayBeAbsent =
      phase === "after" &&
      (rowClass === "recorded only" ||
        rowClass === "typed-word loss asserted; rest recorded" ||
        rowClass === "lost as at main" ||
        rowClass === "lost to a limit");
    if (why !== undefined && !carryMayBeAbsent) {
      throw new Error(`${step.writer}'s ${phase} producer did not make its step: ${why}`);
    }
    driving.record.sequence.push({
      at: Date.now(),
      does: step.does,
      edit: step.edit,
      phase,
      producer: prepared.producer,
      tree: tree ?? null,
      writer: step.writer,
      ...(why === undefined ? {} : { notMade: why }),
    });
    note(
      driving,
      why === undefined
        ? `${step.writer} made a ${phase} step`
        : `${step.writer}'s ${phase} step was not made: ${why}`,
      { producer: prepared.producer }
    );
    await settle(driving, `${step.writer}'s ${phase} step`);
    if (why !== undefined) return;
  }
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

/** Reads every surface after the run, before any quiesce or reset: the verdict once settled and
 *  after a re-check, the stored state, each process's Markdown, each page reloaded and a fresh
 *  reader on each process; and judges them. */
async function observe(driving: Driving): Promise<void> {
  const { record, run } = driving;
  record.verdict.settled = await verdictNow(driving);
  // The claim is a span: the room's verdict once one schema-admission re-check has run on each
  // process, which the server makes on its own ticker, every live window of the registry.
  await recheckEachProcess(driving, [
    ...driving.readers.map((reader) => reader.wire.closes),
    ...[...driving.probes.values()].map((probe) => probe.closes),
  ]);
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

  for (const [writer, page] of driving.pages)
    record.live.pages[writer] = await readPage(driving, page);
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
  for (const [writer, read] of Object.entries(record.live.pages)) {
    if (read !== undefined) surfaces.push(pageSurface(`page:${writer}`, read));
  }
  for (const [writer, read] of Object.entries(record.reloaded.pages)) {
    if (read !== undefined) surfaces.push(pageSurface(`reloaded:${writer}`, read));
  }
  for (const [target, read] of Object.entries(record.reloaded.readers)) {
    if (read !== undefined) surfaces.push(pageSurface(`reader:${target}`, read));
  }
  const made = record.sequence.filter(
    (entry) => entry.phase === "after" && entry.notMade === undefined
  ).length;
  record.judgement = judge({
    ...netChange(
      [...run.before, ...run.steps, ...run.after.slice(0, made)].map(({ step }) => step)
    ),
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

/** The log file run-server.sh copies `target`'s output into, `dispatch-<target>.log` under the
 *  stack's `DISPATCH_E2E_SERVER_LOG_DIR`, which harness-pool.ts names in witness mode. */
function serverLogOf(target: DispatchProcess): string {
  const directory = stackValue(process.env, "DISPATCH_E2E_SERVER_LOG_DIR");
  if (!directory) {
    throw new Error(
      `a rollback reads ${target}'s log, and the stack names no DISPATCH_E2E_SERVER_LOG_DIR ` +
        "(e2e/harness-pool.ts names one in witness mode)"
    );
  }
  return join(directory, `dispatch-${target}.log`);
}

/** How many bytes the file at `path` holds: none where its process has not written it yet. */
async function byteLength(path: string): Promise<number> {
  try {
    return (await stat(path)).size;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return 0;
    throw error;
  }
}

/** Each line of the file at `path` past its first `offset` bytes. */
async function linesSince(path: string, offset: number): Promise<string[]> {
  const file = await open(path);
  try {
    const { size } = await file.stat();
    if (size < offset) {
      throw new Error(`${path} holds ${size} bytes, fewer than the ${offset} it held before`);
    }
    const bytes = Buffer.alloc(size - offset);
    await file.read(bytes, 0, bytes.length, offset);
    return bytes
      .toString("utf8")
      .split("\n")
      .filter((line) => line !== "");
  } finally {
    await file.close();
  }
}

/** The document's blocks as `target` answers them, pinned to it as `readText` pins its read, or
 *  the refusal it answered. */
async function readBlocks(artifactId: string, target: DispatchProcess): Promise<BlocksRead> {
  try {
    return { blocks: await getArtifactBlocks(artifactId, { as: "agent", process: target }) };
  } catch (error) {
    return { refused: describe(error) };
  }
}

/** `target`'s path of the first block of each list item of `tree` (`listItemBlocks`), pinned to it
 *  as `readText` pins its read, or the refusal it answered. */
async function readItemPaths(
  artifactId: string,
  target: DispatchProcess,
  tree: DocumentJSON
): Promise<ItemPathRead[]> {
  const reads: ItemPathRead[] = [];
  for (const { block, item } of listItemBlocks(tree)) {
    if (block === undefined) continue;
    try {
      const path = await getArtifactBlockPath(artifactId, block, { as: "agent", process: target });
      reads.push({ block, item, path });
    } catch (error) {
      reads.push({ block, item, refused: describe(error) });
    }
  }
  return reads;
}

/** Closes `contexts`, keeping first the value of each cookie each holds (`Driving.credentials`). */
async function closeContexts(driving: Driving, contexts: readonly BrowserContext[]): Promise<void> {
  for (const context of contexts) {
    const cookies = await context.cookies().catch(() => []);
    driving.credentials.push(...cookies.map((cookie) => cookie.value));
    await context.close();
  }
}

/** Reads what this release stored with only the previous release's server serving it, and no
 *  page or reader on that server: closes a's observer, every reader and every writer page, stops
 *  a and reads the stored state, then starts b on the same database, attaches a room observer to
 *  it, waits one schema-admission re-check of b's own, and reads b's live Markdown, newest version
 *  and blocks, its path of each stored list item's first block, the stored state again, and each
 *  line b wrote to `log` since it started. A page left open would reconnect to b once b serves,
 *  since the proxy routes a pin around a stopped process. */
async function rollBack(driving: Driving, log: string): Promise<void> {
  const probe = driving.probes.get("a");
  if (probe === undefined) throw new Error("rollback has no observer on a");
  const failed = probe.failure();
  if (failed !== undefined) throw new Error(`the observer on a failed: ${failed}`);
  driving.retiredProbes.add("a");
  await closeContexts(driving, [
    probe.context,
    ...driving.readers.map((reader) => reader.context),
    ...[...driving.pages.values()].map((page) => page.context),
  ]);
  await stopProcess("a");
  note(driving, "closed every page, reader and observer and stopped a");
  const before = await readStored(driving.artifactId);
  const fixture = expectationOf(before.tree);
  before.doc.destroy();
  // Authorship is provenance, not formatting; Markdown deliberately does not carry it.
  const wanted = {
    ...fixture,
    marks: fixture.marks.filter(({ mark }) => mark !== "proofAuthored"),
  };
  const offset = await byteLength(log);
  await startProcess("b");
  note(driving, "started b, the previous release, alone", { log, offset });
  const room = await openRoomProbe(driving.browser, "b", driving.artifactId, "alice");
  driving.probes.set("b", room);
  await expect
    .poll(() => room.synced() || room.failure() !== undefined || room.closes.length > 0, {
      message: "the room observer on b authenticated and took the room's state",
      timeout: remaining(driving, 30_000),
    })
    .toBe(true);
  const unsynced = room.failure() ?? (room.synced() ? undefined : "its socket closed unsynced");
  if (unsynced !== undefined) throw new Error(`the observer on b failed: ${unsynced}`);
  // The stored document must also survive the previous server's periodic schema-admission
  // re-check, and a previous release may count no pass of it, so its ticker gets a window.
  await sleep(RECHECK_WINDOW_MS);
  await settle(driving, "the rollback", { targets: ["b"] });
  const markdown = {
    live: await readText(driving.artifactId, "b"),
    newest: await newestVersion(driving.artifactId, "b"),
  };
  const blocks = await readBlocks(driving.artifactId, "b");
  const paths = await readItemPaths(driving.artifactId, "b", before.tree);
  const after = await readStored(driving.artifactId);
  after.doc.destroy();
  const lines = await linesSince(log, offset);
  const closes = [...room.closes];
  const surfaces: SurfaceRead[] = [
    { name: "rollback:room:b", process: "b", tree: room.tree() },
    { name: "rollback:stored", tree: after.tree },
    await markdownSurface(
      driving,
      "rollback:live",
      "b",
      markdown.live.markdown,
      `status ${markdown.live.status}`
    ),
    await markdownSurface(
      driving,
      "rollback:version",
      "b",
      markdown.newest.markdown,
      `status ${markdown.newest.status}`
    ),
  ];
  driving.record.rollback = {
    after: after.state,
    before: before.state,
    blocks,
    closes,
    findings: rollbackFindings({
      after: after.state,
      before: before.state,
      blocks,
      closes,
      log: lines,
      markdown: markdown.live.markdown,
      paths,
      tree: before.tree,
    }),
    judgement: judge({ added: [], deleted: [], fixture: wanted, surfaces }),
    log: { lines: reportedLines(lines), offset },
    markdown,
    paths,
    stored: storedForRecord(after),
  };
  note(driving, "read the stored document, b's room, Markdown, blocks, paths and log with b alone");
}

/** Drives the run, filling `driving.record` as it observes. */
async function drive(driving: Driving): Promise<void> {
  await prepare(driving);
  const log = driving.run.rollback ? serverLogOf("b") : undefined;
  if (log !== undefined) {
    if (driving.run.topology.processes !== 2) throw new Error("rollback needs two processes");
    driving.stopped = true;
    await stopProcess("b");
    note(driving, "stopped b, so the case runs on a alone");
  }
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
  await sequenceSteps(driving, "after");
  await observe(driving);
  if (log !== undefined) await rollBack(driving, log);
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
    severed: wires.flatMap((wire) => wire.closes.filter((close) => close.by === "harness")),
    sockets,
  };
  record.refusals = {
    closes: [
      ...wires.flatMap((wire) => wire.closes.filter((close) => close.by !== "harness")),
      ...probes.flatMap((probe) => probe.closes),
    ],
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
    if (failed !== undefined && !driving.retiredProbes.has(probe.process)) {
      record.errors.push(`the observer on ${probe.process} failed: ${failed}`);
    }
  }
  for (const entry of [...frames, ...probes.flatMap((probe) => probe.frames)]) {
    if (entry.frame.kind === "malformed") {
      record.errors.push(`a malformed frame at ${entry.at}: ${entry.frame.reason}`);
    }
  }
  const reads = [
    ...Object.entries(record.live.pages).map(([writer, read]) => [`page:${writer}`, read] as const),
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
    credentials: [],
    // The record is written and attached in the time the row keeps after this deadline.
    deadline: (rowStartedAt ?? startedAt) + budget - 20_000,
    gate: undefined,
    held: new Map(),
    issueKey: "",
    pages: new Map(),
    probes: new Map(),
    processes: run.topology.processes === 2 && !run.rollback ? ["a", "b"] : ["a"],
    readers: [],
    record,
    retiredProbes: new Set(),
    run,
    seed: undefined,
    seededAt: startedAt,
    stopped: false,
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
    const credentials = [e2eAgentToken, ...driving.credentials];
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
    if (driving.stopped) await restoreProcesses();
  }
}
