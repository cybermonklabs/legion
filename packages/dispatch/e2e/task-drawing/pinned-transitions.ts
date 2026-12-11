/** The rows of "Drawing transitions" against pinned main: two documents holding one fixture's own
 *  tree and block ids, one opened live on each build, and the steps a row takes on both pages,
 *  the head's first, each followed by the comparison of `compareStep` (`./keys.ts`).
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
 *  The selection rows (`SELECTIONS`) also read the head's comment drawing its mark (`DrawnMark`,
 *  `./surfaces.ts`): ArrowRight from the caret before the comment and ArrowLeft from the caret
 *  after it put a node selection over it, and Shift+ArrowRight from before it a text selection,
 *  each as pinned main does. The page's selection then covers the comment, and its box draws its
 *  mark and still paints no glyph of it; it draws none at the start, nor once a further arrow key
 *  has moved the caret past the comment. */

import { baseUrl, createProject } from "../api";
import { documentEditor } from "../editor";
import { apiPinCookie, type DispatchProcess, pagePinCookie } from "../harness-processes";
import { type Browser, type BrowserContext, type CDPSession, expect, type Page } from "../test";
import { signIn } from "../users";
import { buildContext, expectPageBuild } from "./builds";
import type { DrawingFixture } from "./fixtures";
import { compareStep, holdsForm, placeCaretInTask, type StepReading } from "./keys";
import { openLiveDocument } from "./mounts";
import { PROJECT } from "./rows";
import { seedDocument } from "./seed";
import { markExtent, type RowEvidence, settledEditor } from "./surfaces";
import { blockIdsOf, comparable } from "./trees";

/** Two documents holding one fixture's tree, each open live on its build, writable and settled. */
export interface KeyedPair {
  readonly head: Page;
  readonly pinned: Page;
  /** The fixture's block ids, which `comparable` keeps. */
  readonly ids: ReadonlySet<string>;
  /** The issue of each build's document. */
  readonly keys: Record<DispatchProcess, string>;
  close(): Promise<void>;
}

/** Two documents holding `fixture`'s own tree and block ids, one for each build's page, opened in
 *  the live editor of each, writable and settled. */
export async function keyedPair(browser: Browser, fixture: DrawingFixture): Promise<KeyedPair> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const headDoc = await seedDocument(fixture, PROJECT, "hook");
  const pinnedDoc = await seedDocument(fixture, PROJECT, "hook");
  const headContext = await buildContext(browser, "a");
  const pinnedContext = await buildContext(browser, "b");
  const head = await headContext.newPage();
  const pinned = await pinnedContext.newPage();
  for (const [page, seeded, build] of [
    [head, headDoc, "a"],
    [pinned, pinnedDoc, "b"],
  ] as const) {
    await openLiveDocument(page, seeded.issueKey);
    await expectPageBuild(page, build);
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  }
  return {
    close: async () => {
      await headContext.close();
      await pinnedContext.close();
    },
    head,
    ids: blockIdsOf(fixture.tree),
    keys: { a: headDoc.issueKey, b: pinnedDoc.issueKey },
    pinned,
  };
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

/** Records a compared step, including both complete readings if taking or comparing it fails. */
async function recordedStep(
  pair: KeyedPair,
  evidence: RowEvidence,
  name: string,
  step?: Step
): Promise<StepReading> {
  try {
    const reading =
      step === undefined
        ? await compareStep(name, pair.head, pair.pinned, pair.ids)
        : await takeBoth(pair, step, name);
    evidence.add({ step: reading });
    return reading;
  } catch (error) {
    // A read that fails here, as on a page that is gone, is recorded rather than thrown, so the
    // step's own error is the one the row fails with.
    const read = (page: Page) =>
      settledEditor(page, "document").catch((failure) => ({ unreadable: String(failure) }));
    evidence.add({
      failed: true,
      step: { head: await read(pair.head), pinned: await read(pair.pinned), step: name },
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

/** Asserts the head draws its one comment as `marked` says: the page's selection covering it and
 *  its box drawing a mark no wider than a caret (`markExtent`), or neither. It paints no glyph of
 *  the comment either way. */
function expectMark(reading: StepReading, marked: boolean): void {
  expect(
    reading.head.html.map((node) => ({
      mark: markExtent(node),
      selected: node.selected,
      shown: node.shown,
    })),
    `${reading.step}: the selection ${marked ? "covers" : "leaves"} the comment, whose box ${
      marked ? "draws its mark, the width of a caret," : "draws no mark"
    } and no glyph`
  ).toEqual([{ mark: marked ? "caret-wide" : "none", selected: marked, shown: false }]);
}

/** Runs `row` on `pair`: from the caret at the row's offset, compares and records the start, the
 *  row's key and its onward key, and asserts the head's selection after each key and its
 *  comment's mark at each reading: none at the start, the mark while the key's selection covers
 *  the comment, and none once the caret stands past it. */
export async function runSelection(
  pair: KeyedPair,
  row: Selecting,
  evidence: RowEvidence
): Promise<void> {
  const { position, start } = await startAt(pair, row.offset, row.name, evidence);
  // The comment is a leaf of size one: right after the caret at offset 0, right before it at 1.
  const comment = row.offset === 0 ? position : position - 1;
  const past = row.offset === 0 ? comment + 1 : comment;
  expectMark(start, false);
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
  expectMark(selected, true);
  const onward = { key: row.onward };
  const moved = await recordedStep(pair, evidence, stepName(row.name, 1, onward), onward);
  expect(
    moved.head.selection,
    `${row.name}: ${row.onward} moves the caret past the comment`
  ).toEqual({ anchor: past, head: past, type: "text" });
  expectMark(moved, false);
}

/** Runs the `remote-text` row on `pair`: a peer page of this tree, on the server of each build's
 *  document, types the word after the comment and takes it out again, so both documents take the
 *  very same edit and only the observers' builds differ. Both observers are compared at the start
 *  and after every key of the peers', and the head ends on its original tree with the comment
 *  hidden again. */
export async function runRemoteText(
  browser: Browser,
  pair: KeyedPair,
  evidence: RowEvidence
): Promise<void> {
  const peers: { context: BrowserContext; page: Page }[] = [];
  try {
    for (const server of ["a", "b"] as const) {
      const context = await browser.newContext();
      await context.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "a" },
        { name: apiPinCookie, url: baseUrl, value: server },
      ]);
      await signIn(context, "bob");
      const page = await context.newPage();
      await openLiveDocument(page, pair.keys[server]);
      peers.push({ context, page });
    }
    for (const peer of peers) await placeCaretInTask(peer.page, 1);
    const start = await recordedStep(pair, evidence, "remote-text: start");
    for (const step of [...WORD, ...REMOVE_WORD.steps]) {
      for (const peer of peers) await peer.page.keyboard.press(step.key);
      await recordedStep(pair, evidence, `remote-text: peer key ${step.key}`);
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
