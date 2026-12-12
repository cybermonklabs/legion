/** The rows of "Drawing transitions" against pinned main: the same fixture's tree and block ids
 *  seeded in each build's own database and read back through that build's own document read
 *  (`./fleets.ts`), opened live on that build, and the steps a row takes on both pages, the head's
 *  first, each followed by `compareStep` (`./keys.ts`).
 *
 *  A step is a real key of the browser's keyboard, or a step of an input method, which Chromium's
 *  DevTools protocol drives on each page as a platform's input method drives the page: it sets the
 *  composition's text (`Input.imeSetComposition`), each set replacing the last, and then commits
 *  it (`Input.insertText`). The protocol answers a step before the page has necessarily taken it,
 *  so each page is read after it until its editor holds the step - composing, with the step's
 *  text in its document, or composing no more, with the committed text there - and the
 *  comparison then reads the step on both pages, never the state before it. The composed words
 *  are full-width and kana characters, which no fixture holds, so a document holds a step's text
 *  only once the step is in it.
 *
 *  The selection rows (`SELECTIONS`) put the head's selection over the comment: ArrowRight from
 *  the caret before the comment and ArrowLeft from the caret after it put a node selection over
 *  it, and Shift+ArrowRight from before it a text selection, each as pinned main does, and a
 *  further arrow key then moves the caret past it. The comparison after each step holds the
 *  comment's box to drawing its mark (`DrawnMark`, `./surfaces.ts`) and the page's selection to
 *  covering it while that selection stands, and to neither at the start nor once the caret is
 *  past the comment (`expectMarksFollowSelection`); the box paints no glyph of the comment in
 *  any of them (`expectHtmlFollowsPredicate`). */

import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import {
  createEncoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import type { BlockSchema } from "../../web/src/api/types";
import { schemaCreatable } from "../../web/src/features/doc/schema-creatable";
import { documentEditor } from "../editor";
import { binaryB, type DispatchProcess } from "../harness-processes";
import { type Browser, type BrowserContext, type CDPSession, expect, type Page } from "../test";
import { type DocWire, installDocWire, updateOf, type WireFrame } from "../witness/doc-wire";
import { pendingIn, treeOf } from "../witness/shadow";
import { buildContext, expectPageBuild } from "./builds";
import type { DrawingFixture } from "./fixtures";
import type { KeyedFleets } from "./fleets";
import { compareStep, holdsForm, placeCaretInTask, type StepReading } from "./keys";
import { openLiveDocument } from "./mounts";
import { type RowEvidence, settledEditor } from "./surfaces";
import { blockIdsOf, comparable } from "./trees";

/** Two documents holding one fixture's tree, each open live on its build, writable and settled. */
export interface KeyedPair {
  readonly head: Page;
  readonly pinned: Page;
  /** The fixture's block ids, which `comparable` keeps. */
  readonly ids: ReadonlySet<string>;
  /** The drawing proxy in front of the builds' separate fleets. */
  readonly origin: string;
  /** The issue of each build's document. */
  readonly keys: Record<DispatchProcess, string>;
  close(): Promise<void>;
}

/** Reads the first sync answer of a fresh socket of `build`, with no editor and an empty state
 *  vector. A sync answer is Updates followed by its closing SyncStep2: the last frame alone can
 *  be empty, so all updates through that first SyncStep2 are applied, in order. The caller owns
 *  `context` and closes it on failure; a successful read closes its own script-free health page. */
async function readSeed(
  context: BrowserContext,
  origin: string,
  build: DispatchProcess,
  artifactId: string
): Promise<{ frames: WireFrame[]; tree: DocumentJSON }> {
  const page = await context.newPage();
  const doc = new Y.Doc({ gc: false });
  try {
    const wire = await installDocWire(page, `seed-${build}`);
    await page.goto(new URL("/healthz", origin).href);
    const manifest =
      build === "b" && binaryB !== undefined
        ? join(dirname(binaryB), "pmdoc", "schema", "blocks.json")
        : fileURLToPath(
            new URL("../../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url)
          );
    // These are the build manifests its own page uses, as the witness's raw room reader reads.
    const schema = JSON.parse(readFileSync(manifest, "utf8")) as BlockSchema;
    const query = new URLSearchParams({
      schema_creatable: String(schemaCreatable({ ...schema, types: schema.types ?? [] })),
      schema_version: String(schema.version),
    });
    const token = createEncoder();
    writeVarString(token, artifactId);
    writeVarUint(token, MessageType.Auth);
    writeVarUint(token, 0);
    writeVarString(token, String(schema.version));
    const stepOne = createEncoder();
    writeVarString(stepOne, artifactId);
    writeVarUint(stepOne, MessageType.Sync);
    writeVarUint(stepOne, 0);
    writeVarUint8Array(stepOne, Y.encodeStateVector(doc));
    await page.evaluate(
      ({ address, first }) => {
        const socket = new WebSocket(address);
        socket.binaryType = "arraybuffer";
        socket.addEventListener("open", () => {
          for (const bytes of first) socket.send(new Uint8Array(bytes));
        });
        // Keep the raw socket alive until the reader's page closes.
        Object.assign(window, { taskDrawingSeedSocket: socket });
      },
      {
        address: `${origin.replace(/^http/u, "ws")}/ws/doc/${encodeURIComponent(artifactId)}?${query}`,
        first: [Array.from(toUint8Array(token)), Array.from(toUint8Array(stepOne))],
      }
    );
    await expect
      .poll(
        () => {
          const synced = wire.frames.some((entry) => {
            const decoded = entry.frame;
            return entry.direction === "in" && decoded.kind === "sync" && decoded.step === "step2";
          });
          return wire.closes.length > 0 || (synced && wire.admissions.length > 0);
        },
        { message: `${build}'s fresh seed reader gets its admission and first sync answer` }
      )
      .toBe(true);
    const admission = wire.admissions.at(-1)?.scope;
    if (admission !== "read-write" && admission !== "readonly") {
      throw new Error(
        `${build}'s seed socket was not admitted: ${admission ?? JSON.stringify(wire.closes)}`
      );
    }
    const frames: WireFrame[] = [];
    let synced = false;
    for (const entry of wire.frames) {
      if (entry.direction !== "in") continue;
      frames.push(entry);
      if (entry.frame.kind === "malformed") {
        throw new Error(`${build}'s seed socket sent a malformed frame: ${entry.frame.reason}`);
      }
      const update = updateOf(entry.frame);
      if (update !== undefined) Y.applyUpdate(doc, update);
      if (entry.frame.kind === "sync" && entry.frame.step === "step2") {
        synced = true;
        break;
      }
    }
    if (!synced) throw new Error(`${build}'s seed socket closed before its first sync answer`);
    expect(pendingIn(doc), `${build}'s first sync answer is the document's whole state`).toBe(
      false
    );
    const tree = treeOf(doc);
    await page.close();
    return { frames, tree };
  } finally {
    doc.destroy();
  }
}

/** Two documents holding `fixture`'s own tree and block ids, one in each build's isolated
 *  database, each read back as the fixture's tree, and opened in that build's live editor,
 *  writable and settled. How each was seeded and what each read answered go in `evidence`. */
export async function keyedPair(
  browser: Browser,
  fixture: DrawingFixture,
  fleets: KeyedFleets,
  evidence: RowEvidence
): Promise<KeyedPair> {
  const reset = await fetch(new URL("/_proxy/reset", fleets.origin), { method: "POST" });
  expect(reset.status).toBe(204);
  const seeds = { a: await fleets.seed("a", fixture), b: await fleets.seed("b", fixture) };
  evidence.add({ seed: seeds });
  const headKey = seeds.a.issueKey;
  const pinnedKey = seeds.b.issueKey;
  const headContext = await buildContext(browser, "a", fleets.origin);
  let pinnedContext: BrowserContext | undefined;
  try {
    pinnedContext = await buildContext(browser, "b", fleets.origin);
    const head = await headContext.newPage();
    const pinned = await pinnedContext.newPage();
    const ids = blockIdsOf(fixture.tree);
    for (const [page, key, build] of [
      [head, headKey, "a"],
      [pinned, pinnedKey, "b"],
    ] as const) {
      const readBack = await readSeed(
        page.context(),
        fleets.origin,
        build,
        seeds[build].artifactId
      );
      evidence.add({ seedReadBack: { build, ...readBack } });
      expect(
        comparable(readBack.tree, ids),
        `${fixture.name}: ${build}'s first sync answer is the full fixture tree before any key`
      ).toEqual(comparable(fixture.tree, ids));
      await openLiveDocument(page, key);
      await expectPageBuild(page, build);
      await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    }
    const close = async () => {
      await headContext.close();
      await pinnedContext?.close();
    };
    return {
      close,
      head,
      ids,
      keys: { a: headKey, b: pinnedKey },
      origin: fleets.origin,
      pinned,
    };
  } catch (error) {
    await headContext.close();
    await pinnedContext?.close();
    throw error;
  }
}

/** One step of a transition: a key pressed, an input method's composition set to `compose`, or
 *  the composition committed as `commit`. */
export type Step =
  | { readonly key: string }
  | { readonly compose: string }
  | { readonly commit: string };

/** A row of "Drawing transitions": its name, the caret's offset into the task's first paragraph,
 *  and its steps, the head and pinned main compared after every one. */
export interface Transition {
  readonly name: string;
  readonly offset: 0 | 1;
  readonly steps: readonly Step[];
  /** The steps of the row that continues this one and takes out what it added, after which the
   *  original tree and its hiding return. */
  readonly continuation?: { readonly name: string; readonly steps: readonly Step[] };
}

const presses = (...pressed: string[]): { readonly key: string }[] =>
  pressed.map((key) => ({ key }));

const WORD = presses("W", "O", "R", "D");
const REMOVE_WORD = { name: "remove-added-text", steps: presses(...WORD.map(() => "Backspace")) };

/** The keyboard rows: a word typed, Enter and Backspace, with the caret before and after the
 *  comment. */
export const TRANSITIONS: readonly Transition[] = [
  { continuation: REMOVE_WORD, name: "typing-before", offset: 0, steps: WORD },
  { continuation: REMOVE_WORD, name: "typing-after", offset: 1, steps: WORD },
  { name: "enter-before", offset: 0, steps: presses("Enter") },
  { name: "enter-after", offset: 1, steps: presses("Enter") },
  { name: "backspace-before", offset: 0, steps: presses("Backspace") },
  { name: "backspace-after", offset: 1, steps: presses("Backspace") },
];

/** The word a composition commits, in its converted form. */
const COMMITTED = "ワード";

/** A word composed as a kana input method composes one, each set replacing the last, and
 *  committed in its converted form. */
const COMPOSED: readonly Step[] = [
  { compose: "ｗ" },
  { compose: "わ" },
  { compose: "わー" },
  { compose: "わーど" },
  { commit: COMMITTED },
];
const REMOVE_COMPOSED = {
  name: "remove-composed-text",
  steps: presses(...Array.from(COMMITTED, () => "Backspace")),
};

/** The input method rows: a word composed and committed, then Enter, or then Backspace until the
 *  word is gone, with the caret before and after the comment. */
export const COMPOSITIONS: readonly Transition[] = [
  { name: "compose-before", offset: 0, steps: COMPOSED },
  { name: "compose-after", offset: 1, steps: COMPOSED },
  { name: "compose-enter-before", offset: 0, steps: [...COMPOSED, ...presses("Enter")] },
  { name: "compose-enter-after", offset: 1, steps: [...COMPOSED, ...presses("Enter")] },
  { continuation: REMOVE_COMPOSED, name: "compose-backspace-before", offset: 0, steps: COMPOSED },
  { continuation: REMOVE_COMPOSED, name: "compose-backspace-after", offset: 1, steps: COMPOSED },
];

/** A selection row: from the caret at `offset`, `key` puts a selection of `kind` over the
 *  comment, ProseMirror's node selection of it or a text selection across it, and `onward` then
 *  moves the caret past it, on the side the selection reached. */
export interface Selecting {
  readonly name: string;
  readonly offset: 0 | 1;
  readonly key: string;
  readonly kind: "node" | "text";
  readonly onward: string;
}

/** The selection rows: ArrowRight from before the comment and ArrowLeft from after it, each of
 *  which selects it as a node, and Shift+ArrowRight from before it, which selects it as text. */
export const SELECTIONS: readonly Selecting[] = [
  { key: "ArrowRight", kind: "node", name: "arrow-right-before", offset: 0, onward: "ArrowRight" },
  {
    key: "Shift+ArrowRight",
    kind: "text",
    name: "shift-arrow-right-before",
    offset: 0,
    onward: "ArrowRight",
  },
  { key: "ArrowLeft", kind: "node", name: "arrow-left-after", offset: 1, onward: "ArrowLeft" },
];

/** What a transition's row title says it compares after: every key, every input method step,
 *  or both. */
export function comparedAfter(transition: Transition): string {
  const steps = [...transition.steps, ...(transition.continuation?.steps ?? [])];
  const pressed = steps.some((step) => "key" in step);
  const composed = steps.some((step) => !("key" in step));
  if (!composed) return "every key";
  return pressed ? "every input method step and key" : "every input method step";
}

/** The step's name in a row's record: its run, its place in the run and what it does. */
function stepName(run: string, index: number, step: Step): string {
  if ("key" in step) return `${run}: key ${index + 1} ${step.key}`;
  if ("compose" in step) return `${run}: compose ${index + 1} ${JSON.stringify(step.compose)}`;
  return `${run}: commit ${index + 1} ${JSON.stringify(step.commit)}`;
}

/** Each page's DevTools session, opened the first time a step of an input method needs it. */
const inputMethods = new WeakMap<Page, CDPSession>();

/** Whether the editor of `page` composes, and whether its document holds `text`. */
function composing(page: Page, text: string): Promise<{ composing: boolean; holds: boolean }> {
  return page.evaluate((words) => {
    const view = window.__unreadCaretView as unknown as
      | { composing: boolean; state: { doc: { textContent: string } } }
      | undefined;
    if (view === undefined) throw new Error("no document view is kept on the page");
    return { composing: view.composing, holds: view.state.doc.textContent.includes(words) };
  }, text);
}

/** Takes `step` on `page`, and for an input method's step waits until the page's editor holds it. */
async function take(page: Page, step: Step, name: string): Promise<void> {
  if ("key" in step) {
    await page.keyboard.press(step.key);
    return;
  }
  let session = inputMethods.get(page);
  if (session === undefined) {
    session = await page.context().newCDPSession(page);
    inputMethods.set(page, session);
  }
  const text = "compose" in step ? step.compose : step.commit;
  if ("compose" in step) {
    await session.send("Input.imeSetComposition", {
      selectionEnd: text.length,
      selectionStart: text.length,
      text,
    });
  } else {
    await session.send("Input.insertText", { text });
  }
  await expect
    .poll(() => composing(page, text), { message: `${name}: the editor holds the step` })
    .toEqual({ composing: "compose" in step, holds: true });
}

/** Takes `step` on both pages, the head's first, and compares them. */
export async function takeBoth(pair: KeyedPair, step: Step, name: string): Promise<StepReading> {
  await take(pair.head, step, `${name} on the head`);
  await take(pair.pinned, step, `${name} on pinned main`);
  return compareStep(name, pair.head, pair.pinned, pair.ids);
}

/** Records a compared step, with what `beside` answers after the reading, including both complete
 *  readings if taking or comparing it fails. */
async function recordedStep(
  pair: KeyedPair,
  evidence: RowEvidence,
  name: string,
  step?: Step,
  beside?: () => Record<string, unknown>
): Promise<StepReading> {
  try {
    const reading =
      step === undefined
        ? await compareStep(name, pair.head, pair.pinned, pair.ids)
        : await takeBoth(pair, step, name);
    evidence.add({ step: reading, ...beside?.() });
    return reading;
  } catch (error) {
    // A read that fails here, as on a page that is gone, is recorded rather than thrown, so the
    // step's own error is the one the row fails with.
    const read = (page: Page) =>
      settledEditor(page, "document").catch((failure) => ({ unreadable: String(failure) }));
    evidence.add({
      failed: true,
      step: { head: await read(pair.head), pinned: await read(pair.pinned), step: name },
      ...beside?.(),
    });
    throw error;
  }
}

/** Places both carets at `offset` into the task's first paragraph, compares the start of the run
 *  `name` and records it in `evidence` with the caret's position, and answers both. */
async function startAt(
  pair: KeyedPair,
  offset: 0 | 1,
  name: string,
  evidence: RowEvidence
): Promise<{ position: number; start: StepReading }> {
  const position = await placeCaretInTask(pair.head, offset);
  const pinned = await placeCaretInTask(pair.pinned, offset);
  expect(position, "both carets start at one position").toBe(pinned);
  const start = await recordedStep(pair, evidence, `${name}: start`);
  expect(holdsForm(start.head.doc), "the row starts from the task form").toBe(true);
  evidence.add({ caret: { offset, position } });
  return { position, start };
}

/** Runs `transition` on `pair`: places both carets at its offset, compares the start and every
 *  step, and records each reading in `evidence`. A row with a continuation ends on the tree it
 *  started from, with the comment hidden again. */
export async function runTransition(
  pair: KeyedPair,
  transition: Transition,
  evidence: RowEvidence
): Promise<void> {
  const { start } = await startAt(pair, transition.offset, transition.name, evidence);
  for (const [index, step] of transition.steps.entries()) {
    await recordedStep(pair, evidence, stepName(transition.name, index, step), step);
  }
  if (transition.continuation === undefined) return;
  const { name, steps } = transition.continuation;
  let last: StepReading | undefined;
  for (const [index, step] of steps.entries()) {
    last = await recordedStep(pair, evidence, stepName(name, index, step), step);
  }
  if (last === undefined) throw new Error(`${name} took no step`);
  expect(comparable(last.head.doc, pair.ids), `${name}: the original sole atom remains`).toEqual(
    comparable(start.head.doc, pair.ids)
  );
  expect(holdsForm(last.head.doc), `${name}: the hiding returns`).toBe(true);
}

/** Runs `row` on `pair`: from the caret at the row's offset, compares and records the start, the
 *  row's key and its onward key, and asserts the head's selection after each key: the key's
 *  selection over the comment, and then the caret past it. Each comparison holds the comment's
 *  mark to that selection (`expectMarksFollowSelection`). */
export async function runSelection(
  pair: KeyedPair,
  row: Selecting,
  evidence: RowEvidence
): Promise<void> {
  const { position } = await startAt(pair, row.offset, row.name, evidence);
  // The comment is a leaf of size one: right after the caret at offset 0, right before it at 1.
  const comment = row.offset === 0 ? position : position - 1;
  const past = row.offset === 0 ? comment + 1 : comment;
  const selecting = { key: row.key };
  const selected = await recordedStep(pair, evidence, stepName(row.name, 0, selecting), selecting);
  expect(
    selected.head.selection,
    `${row.name}: ${row.key} puts a ${row.kind} selection over the comment`
  ).toEqual(
    row.kind === "node"
      ? { anchor: comment, type: "node" }
      : { anchor: position, head: past, type: "text" }
  );
  const onward = { key: row.onward };
  const moved = await recordedStep(pair, evidence, stepName(row.name, 1, onward), onward);
  expect(
    moved.head.selection,
    `${row.name}: ${row.onward} moves the caret past the comment`
  ).toEqual({ anchor: past, head: past, type: "text" });
}

/** One build's peer page of the `remote-text` row, with the socket record of what it sent. */
interface RemotePeer {
  readonly build: DispatchProcess;
  readonly context: BrowserContext;
  readonly page: Page;
  readonly wire: DocWire;
}

/** Each Yjs update `wire`'s page sent from frame `from` on: when, the update itself, and the text
 *  its structs insert, which names what the peer typed whatever client id its build gave it. */
function sentUpdates(wire: DocWire, from: number): Record<string, unknown>[] {
  return wire.frames.slice(from).flatMap((entry) => {
    const update = entry.direction === "out" ? updateOf(entry.frame) : undefined;
    if (update === undefined || entry.frame.kind !== "sync") return [];
    const inserted = Y.decodeUpdate(update).structs.flatMap((struct) =>
      struct instanceof Y.Item && struct.content instanceof Y.ContentString
        ? [struct.content.str]
        : []
    );
    return [{ at: entry.at, inserted, step: entry.frame.step, update: entry.frame.payload }];
  });
}

/** Runs the `remote-text` row on `pair`: a peer page of each build, on that build's server,
 *  types the word after the comment and takes it out again. Each fleet admits only its own
 *  build's editor, and both documents take the same keys. Both observers are compared at the
 *  start and after every key of the peers', and the head ends on its original tree with the
 *  comment hidden again. Each comparison is recorded with the updates each peer sent since its
 *  key, read off the peer's document socket (`installDocWire`), which records a frame before it
 *  forwards it, so a reading that shows a peer's edit is recorded with the update that made it. */
export async function runRemoteText(
  browser: Browser,
  pair: KeyedPair,
  evidence: RowEvidence
): Promise<void> {
  const peers: RemotePeer[] = [];
  try {
    for (const build of ["a", "b"] as const) {
      const context = await buildContext(browser, build, pair.origin, "bob");
      const page = await context.newPage();
      const wire = await installDocWire(page, `peer-${build}`);
      peers.push({ build, context, page, wire });
      await openLiveDocument(page, pair.keys[build]);
    }
    for (const peer of peers) await placeCaretInTask(peer.page, 1);
    const start = await recordedStep(pair, evidence, "remote-text: start", undefined, () => ({
      peers: Object.fromEntries(peers.map((peer) => [peer.build, sentUpdates(peer.wire, 0)])),
    }));
    for (const step of [...WORD, ...REMOVE_WORD.steps]) {
      const marks = peers.map((peer) => peer.wire.frames.length);
      for (const peer of peers) await peer.page.keyboard.press(step.key);
      await recordedStep(pair, evidence, `remote-text: peer key ${step.key}`, undefined, () => ({
        peers: Object.fromEntries(
          peers.map((peer, index) => [peer.build, sentUpdates(peer.wire, marks[index])])
        ),
      }));
    }
    const end = await settledEditor(pair.head, "document");
    expect(comparable(end.doc, pair.ids), "remote-text: the tree is the original again").toEqual(
      comparable(start.head.doc, pair.ids)
    );
    expect(holdsForm(end.doc), "remote-text: the hiding returns").toBe(true);
  } finally {
    for (const peer of peers) await peer.context.close();
  }
}
