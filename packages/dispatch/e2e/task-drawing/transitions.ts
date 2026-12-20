/** The rows of "Drawing transitions": a fixture's own tree and block ids seeded in a document by
 *  the stored-version hook of Dispatch A, read back from a fresh socket of that document, opened
 *  live on A, and the steps a row takes on that page, each followed by `readStep` (below).
 *
 *  A step is a real key of the browser's keyboard, or a step of an input method, which Chromium's
 *  DevTools protocol drives on the page as a platform's input method drives it: it sets the
 *  composition's text (`Input.imeSetComposition`), each set replacing the last, and then commits
 *  it (`Input.insertText`). The protocol answers a step before the page has necessarily taken it,
 *  so the page is read after it until its editor holds the step - composing, with the step's text
 *  in its document, or composing no more, with the committed text there - and the reading then
 *  reads the step, never the state before it. The composed words are full-width and kana
 *  characters, which no fixture holds, so a document holds a step's text only once the step is in
 *  it.
 *
 *  The selection rows (`SELECTIONS`) put the editor's selection over the comment: ArrowRight from
 *  the caret before the comment and ArrowLeft from the caret after it put a node selection over
 *  it, and Shift+ArrowRight from before it a text selection, and a further arrow key then moves
 *  the caret past it. The reading after each step holds the comment's box to drawing its mark
 *  (`DrawnMark`, `./surfaces.ts`) and the page's selection to covering it while that selection
 *  stands, and to neither at the start nor once the caret is past the comment
 *  (`expectMarksFollowSelection`); the box paints no glyph of the comment in any of them
 *  (`expectHtmlFollowsPredicate`). */

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { writeVarString, writeVarUint, writeVarUint8Array } from "lib0/encoding";

import { baseUrl, createProject } from "../api";
import { documentEditor } from "../editor";
import { type Browser, type BrowserContext, type CDPSession, expect, type Page } from "../test";
import { type DocWire, installDocWire, updateOf, type WireFrame } from "../witness/doc-wire";
import { frameOf, manifestOf, schemaQuery } from "../witness/room-probe";
import { pendingIn, treeOf } from "../witness/shadow";
import { headContext } from "./builds";
import type { DrawingFixture } from "./fixtures";
import { holdsForm, placeCaretInTask, type StepReading } from "./keys";
import { openLiveDocument } from "./mounts";
import { PROJECT } from "./rows";
import { seedDocument } from "./seed";
import {
  expectHtmlFollowsPredicate,
  expectMarksFollowSelection,
  type RowEvidence,
  settledEditor,
} from "./surfaces";
import { capturingTransitions, expectationFor, recordStep } from "./transitions-hiding-off";
import { blockIdsOf, comparable, comparableDifferences, htmlOccurrences } from "./trees";

/** A document holding one fixture's tree, open live on Dispatch A, writable and settled. */
export interface SeededEditor {
  readonly head: Page;
  /** The fixture's block ids, which `comparable` keeps. */
  readonly ids: ReadonlySet<string>;
  /** The document's issue. */
  readonly key: string;
  /** The snapshot key of the next step read on this editor: `<form>/<row>/<step index>:<step
   *  name>`, unique per row and step, since step names repeat across rows and within one. */
  nextKey(name: string): string;
  close(): Promise<void>;
}

/** Reads the first sync answer of a fresh socket of the document on Dispatch A, with no editor
 *  and an empty state vector. A sync answer is Updates followed by its closing SyncStep2: the last
 *  frame alone can be empty, so all updates through that first SyncStep2 are applied, in order.
 *  The caller owns `context`; a successful read closes its own script-free health page. */
async function readSeed(
  context: BrowserContext,
  artifactId: string
): Promise<{ frames: WireFrame[]; tree: DocumentJSON }> {
  const page = await context.newPage();
  const doc = new Y.Doc({ gc: false });
  try {
    const wire = await installDocWire(page, "seed-a");
    await page.goto(new URL("/healthz", baseUrl).href);
    const schema = manifestOf("a");
    const query = schemaQuery(schema);
    const token = frameOf(artifactId, MessageType.Auth, (encoder) => {
      writeVarUint(encoder, 0);
      writeVarString(encoder, String(schema.version));
    });
    const stepOne = frameOf(artifactId, MessageType.Sync, (encoder) => {
      writeVarUint(encoder, 0);
      writeVarUint8Array(encoder, Y.encodeStateVector(doc));
    });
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
        address: `${baseUrl.replace(/^http/u, "ws")}/ws/doc/${encodeURIComponent(artifactId)}?${query}`,
        first: [token, stepOne],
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
        { message: "the fresh seed reader gets its admission and first sync answer" }
      )
      .toBe(true);
    const admission = wire.admissions.at(-1)?.scope;
    if (admission !== "read-write" && admission !== "readonly") {
      throw new Error(
        `the seed socket was not admitted: ${admission ?? JSON.stringify(wire.closes)}`
      );
    }
    const frames: WireFrame[] = [];
    let synced = false;
    for (const entry of wire.frames) {
      if (entry.direction !== "in") continue;
      frames.push(entry);
      if (entry.frame.kind === "malformed") {
        throw new Error(`the seed socket sent a malformed frame: ${entry.frame.reason}`);
      }
      const update = updateOf(entry.frame);
      if (update !== undefined) Y.applyUpdate(doc, update);
      if (entry.frame.kind === "sync" && entry.frame.step === "step2") {
        synced = true;
        break;
      }
    }
    if (!synced) throw new Error("the seed socket closed before its first sync answer");
    expect(pendingIn(doc), "the first sync answer is the document's whole state").toBe(false);
    const tree = treeOf(doc);
    await page.close();
    return { frames, tree };
  } finally {
    doc.destroy();
  }
}

/** A document holding `fixture`'s own tree and block ids, seeded by Dispatch A's stored-version
 *  hook, read back from a fresh socket as the fixture's tree, and opened in A's live editor,
 *  writable and settled. How it was seeded and what the socket answered go in `evidence`. */
export async function seededEditor(
  browser: Browser,
  fixture: DrawingFixture,
  evidence: RowEvidence,
  row: string
): Promise<SeededEditor> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const seeded = await seedDocument(fixture, PROJECT, "hook");
  evidence.add({ seed: seeded });
  const context = await headContext(browser);
  try {
    const head = await context.newPage();
    const ids = blockIdsOf(fixture.tree);
    const readBack = await readSeed(context, seeded.artifactId);
    evidence.add({ seedReadBack: readBack });
    expect(
      comparable(readBack.tree, ids),
      `${fixture.name}: the first sync answer is the full fixture tree before any key`
    ).toEqual(comparable(fixture.tree, ids));
    await openLiveDocument(head, seeded.issueKey);
    await expect(documentEditor(head)).toHaveAttribute("contenteditable", "true");
    let steps = 0;
    return {
      close: () => context.close(),
      head,
      ids,
      key: seeded.issueKey,
      nextKey: (name) => {
        steps += 1;
        return `${fixture.name}/${row}/${steps}:${name}`;
      },
    };
  } catch (error) {
    await context.close();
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
 *  and its steps, the head's editor read after every one. */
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

/** What a transition's row title says it reads after: every key, every input method step, or
 *  both. */
export function readAfter(transition: Transition): string {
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

/** Reads the head's editor after the step `step` names, under the next snapshot key
 *  (`editor.nextKey`). In the capture (`capturingTransitions`, run with hiding switched off) it
 *  asserts that every html node is drawn shown and records the step's comparable document,
 *  selection and drawn nodes. Otherwise it holds each `html` node's drawing to the predicate read
 *  off the editor's own tree and each hidden comment's mark to the selection, and holds the
 *  document and the selection to the recorded entry (`transitions-hiding-off.json`), so a key that
 *  edits differently while the comment is hidden fails here, naming its step. */
export async function readStep(editor: SeededEditor, step: string): Promise<StepReading> {
  const key = editor.nextKey(step);
  const state = await settledEditor(editor.head, "document");
  const tree = comparable(state.doc, editor.ids);
  const shown = state.html.map((node) => node.shown);
  if (capturingTransitions) {
    expect(shown, `${step}: with hiding off, every html node is drawn shown`).toEqual(
      shown.map(() => true)
    );
    recordStep(key, { selection: state.selection, shown, tree });
    return { head: state, step };
  }
  const occurrences = htmlOccurrences(state.doc);
  expectHtmlFollowsPredicate(state, occurrences, `${step} on the head`);
  expectMarksFollowSelection(state, occurrences, `${step} on the head`);
  const expected = expectationFor(key);
  expect(tree, `${step}: the document after the step`).toEqual(expected.tree);
  expect(state.selection, `${step}: the selection after the step`).toEqual(expected.selection);
  return { head: state, step };
}

/** Takes `step` on the head's page and reads it. */
export async function takeStep(
  editor: SeededEditor,
  step: Step,
  name: string
): Promise<StepReading> {
  await take(editor.head, step, `${name} on the head`);
  return readStep(editor, name);
}

/** Records a read step, with what `beside` answers after the reading, including the complete
 *  reading if taking or reading it fails. */
async function recordedStep(
  editor: SeededEditor,
  evidence: RowEvidence,
  name: string,
  step?: Step,
  beside?: () => Record<string, unknown>
): Promise<StepReading> {
  try {
    const reading =
      step === undefined ? await readStep(editor, name) : await takeStep(editor, step, name);
    evidence.add({ step: reading, ...beside?.() });
    return reading;
  } catch (error) {
    // A read that fails here, as on a page that is gone, is recorded rather than thrown, so the
    // step's own error is the one the row fails with.
    const head = await settledEditor(editor.head, "document").catch((failure) => ({
      unreadable: String(failure),
    }));
    evidence.add({ failed: true, step: { head, step: name }, ...beside?.() });
    throw error;
  }
}

/** Places the caret at `offset` into the task's first paragraph, reads the start of the run
 *  `name` and records it in `evidence` with the caret's position, and answers both. */
async function startAt(
  editor: SeededEditor,
  offset: 0 | 1,
  name: string,
  evidence: RowEvidence
): Promise<{ position: number; start: StepReading }> {
  const position = await placeCaretInTask(editor.head, offset);
  const start = await recordedStep(editor, evidence, `${name}: start`);
  expect(holdsForm(start.head.doc), "the row starts from the task form").toBe(true);
  evidence.add({ caret: { offset, position } });
  return { position, start };
}

/** Runs `transition` on `editor`: places the caret at its offset, reads the start and every
 *  step, and records each reading in `evidence`. A row with a continuation ends on the tree it
 *  started from, with the comment hidden again. */
export async function runTransition(
  editor: SeededEditor,
  transition: Transition,
  evidence: RowEvidence
): Promise<void> {
  const { start } = await startAt(editor, transition.offset, transition.name, evidence);
  for (const [index, step] of transition.steps.entries()) {
    await recordedStep(editor, evidence, stepName(transition.name, index, step), step);
  }
  if (transition.continuation === undefined) return;
  const { name, steps } = transition.continuation;
  let last: StepReading | undefined;
  for (const [index, step] of steps.entries()) {
    last = await recordedStep(editor, evidence, stepName(name, index, step), step);
  }
  if (last === undefined) throw new Error(`${name} took no step`);
  expect(comparable(last.head.doc, editor.ids), `${name}: the original sole atom remains`).toEqual(
    comparable(start.head.doc, editor.ids)
  );
  expect(holdsForm(last.head.doc), `${name}: the hiding returns`).toBe(true);
}

/** Runs `row` on `editor`: from the caret at the row's offset, reads and records the start, the
 *  row's key and its onward key, and asserts the editor's selection after each key: the key's
 *  selection over the comment, and then the caret past it. Each reading holds the comment's mark
 *  to that selection (`expectMarksFollowSelection`). */
export async function runSelection(
  editor: SeededEditor,
  row: Selecting,
  evidence: RowEvidence
): Promise<void> {
  const { position } = await startAt(editor, row.offset, row.name, evidence);
  // The comment is a leaf of size one: right after the caret at offset 0, right before it at 1.
  const comment = row.offset === 0 ? position : position - 1;
  const past = row.offset === 0 ? comment + 1 : comment;
  const selecting = { key: row.key };
  const selected = await recordedStep(
    editor,
    evidence,
    stepName(row.name, 0, selecting),
    selecting
  );
  expect(
    selected.head.selection,
    `${row.name}: ${row.key} puts a ${row.kind} selection over the comment`
  ).toEqual(
    row.kind === "node"
      ? { anchor: comment, type: "node" }
      : { anchor: position, head: past, type: "text" }
  );
  const onward = { key: row.onward };
  const moved = await recordedStep(editor, evidence, stepName(row.name, 1, onward), onward);
  expect(
    moved.head.selection,
    `${row.name}: ${row.onward} moves the caret past the comment`
  ).toEqual({ anchor: past, head: past, type: "text" });
}

/** Each Yjs update `wire`'s page sent from frame `from` on: when, the update itself, and the text
 *  its structs insert, which names what the peer typed whatever client id it was given. */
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

/** Runs the `remote-text` row on `editor`: a peer page, bob's on the same server, types the word
 *  after the comment and takes it out again. After each of the peer's keys the head's editor is
 *  read once its tree is the peer's, and it is read at the start; the head ends on its original
 *  tree with the comment hidden again. Each reading is recorded with the updates the peer sent
 *  since its key, read off the peer's document socket (`installDocWire`), which records a frame
 *  before it forwards it, so a reading that shows the peer's edit is recorded with the update that
 *  made it. */
export async function runRemoteText(
  browser: Browser,
  editor: SeededEditor,
  evidence: RowEvidence
): Promise<void> {
  const context = await headContext(browser, "bob");
  try {
    const peer = await context.newPage();
    const wire = await installDocWire(peer, "peer-a");
    await openLiveDocument(peer, editor.key);
    await placeCaretInTask(peer, 1);
    const start = await recordedStep(editor, evidence, "remote-text: start", undefined, () => ({
      peer: sentUpdates(wire, 0),
    }));
    for (const step of [...WORD, ...REMOVE_WORD.steps]) {
      const mark = wire.frames.length;
      await peer.keyboard.press(step.key);
      const typed = (await settledEditor(peer, "document")).doc;
      await expect
        .poll(
          async () =>
            comparableDifferences(
              typed,
              (await settledEditor(editor.head, "document")).doc,
              editor.ids
            ),
          { message: `remote-text: the head's tree takes the peer's key ${step.key}` }
        )
        .toEqual([]);
      await recordedStep(editor, evidence, `remote-text: peer key ${step.key}`, undefined, () => ({
        peer: sentUpdates(wire, mark),
      }));
    }
    const end = await settledEditor(editor.head, "document");
    expect(comparable(end.doc, editor.ids), "remote-text: the tree is the original again").toEqual(
      comparable(start.head.doc, editor.ids)
    );
    expect(holdsForm(end.doc), "remote-text: the hiding returns").toBe(true);
  } finally {
    await context.close();
  }
}
