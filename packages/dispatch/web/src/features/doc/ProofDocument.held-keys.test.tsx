import { afterEach, beforeEach, expect, onTestFinished, spyOn } from "bun:test";
import type { Ask } from "@legion/contracts";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import { holdModal } from "@legion/design/ui";
import type { CursorReturn } from "@legion/proof-editor";
import { showUnsavedInput } from "@legion/proof-editor/editing-session";
import type { RefusalOutcome } from "@legion/proof-editor/transport";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { nextFrame } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { runningPage } from "../../__tests__/running-page";
import { test } from "../../__tests__/unmounting-test";
import { anchoredAsk } from "../margin/margin-fixture";
import { UNSAVED_HOLD_WORDS } from "../shell/save-before-reload";
import { heldKeysNow, holdKeysOfALostText } from "../shell/typing-hold";

answerTextReadsWithTheSeededText();

let stop: () => void;
beforeEach(() => {
  asked = 0;
  liveBuild = "/assets/index-current.js";
  questions = [];
  answerRequests(
    http.get("/api/v2/dashboard-builds", () => {
      asked += 1;
      return Response.json({
        items: [{ entry: liveBuild, serving: true }],
        limit: 50,
        offset: 0,
        total: 1,
      } satisfies PageOfDashboardBuildV2);
    }),
    ...documentSurfaceHandlers({
      asks: () => questions.map((ask) => ({ ...ask, last_reply: null })),
    })
  );
  stop = holdKeysOfALostText();
});
afterEach(() => stop());

const COMING =
  "The text is coming back. Your keys are not going into it yet. Press Control+M, then Tab, to use the page.";
const THERE =
  "Your keys are not going into the document. Click into the text to type on, or press Control+M, then Tab, to use the page.";
const CLOSED =
  "This document takes no text now. Click beside it or press Control+M, then Tab, to use the page.";
const RETIRED =
  "Dispatch was updated. Reload the page to type on, or press Control+M, then Tab, to use the page.";

function press(key: string, init: KeyboardEventInit = {}): void {
  act(() => {
    (document.activeElement ?? document.body).dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...init })
    );
  });
}

let liveBuild: string;
let asked: number;
let questions: Ask[];

function question(block: string, state: "open" | "answered"): Ask {
  return {
    ...anchoredAsk,
    answer:
      state === "open"
        ? null
        : { at: "2026-12-31T04:00:00Z", selected: [], text: "Yes.", user: "bob" },
    block_artifact: { id: artifact.id, primary: artifact.primary, slug: artifact.slug },
    block_id: block,
    id: `ask-${block}`,
    state,
  };
}

async function buildsRead(): Promise<void> {
  await waitFor(() => expect(asked).toBeGreaterThan(0));
  await act(async () => {});
}

async function drawnDocument({
  cursorReturns,
  ...shown
}: Pick<
  NonNullable<Parameters<typeof renderProofDocument>[0]>,
  "anchoredThread" | "queryClient" | "surface"
> & {
  cursorReturns?: CursorReturn;
} = {}) {
  const fake = fakeDocumentRuntime({
    ...(cursorReturns === undefined ? {} : { cursorReturns }),
    editableText: true,
    text: "Some text.",
  });
  const { createEditor } = fake.runtime;
  fake.runtime.createEditor = (root, options) =>
    createEditor(root, { ...options, anchoredBlock: undefined });
  const drawn = renderProofDocument({ fake, ...shown });
  await drawn.sync();
  await waitFor(() => expect(fake.editors[0]?.revealed).toBe(true));
  const root = fake.editors[0]?.root;
  if (root === undefined) throw new Error("the page built no editor");
  return { ...drawn, fake, root };
}

async function documentWithCursor(shown: Parameters<typeof drawnDocument>[0] = {}) {
  const drawn = await drawnDocument(shown);
  act(() => drawn.root.focus());
  press("a");
  return drawn;
}

function answerBox(root: HTMLElement) {
  const block = root.appendChild(document.createElement("section"));
  block.dataset.dispatchAskBlock = "b-1";
  const box = block.appendChild(document.createElement("textarea"));
  box.dataset.askAnswer = "";
  return { block, box };
}

async function hiddenCopy() {
  const copy = await drawnDocument();
  copy.view.container.style.display = "none";
  return copy;
}

function regionsOfThePage(): Element[] {
  return [...document.body.querySelectorAll(":scope > [aria-live]")];
}

function line(): HTMLElement {
  const document = screen.getByRole("region", { name: "Document editor" });
  const found = document.querySelector<HTMLElement>(':scope > [aria-live="polite"]');
  if (found === null) throw new Error("the document has no line for held keys");
  return found;
}

test("the first held key says that the text is coming back, in a live region that stood there before, and the returned cursor takes the line away", async () => {
  const { fake } = await documentWithCursor();
  const status = line();
  expect(status.textContent).toBe("");
  await act(async () => fake.refuse());
  expect(status.textContent).toBe("");
  press("a");
  expect(line()).toBe(status);
  expect(screen.getByRole("status")).toBe(status);
  expect(status.textContent).toBe(COMING);

  await waitFor(() => expect(fake.connections).toHaveLength(2));
  await act(async () => fake.callbacks[1]?.onSynced());
  await waitFor(() => expect(fake.editors[1]?.returnedCursors).toHaveLength(1));
  expect(fake.editors[1]?.returnedCursors).toEqual([
    {
      place: { anchor: 1, anchorBlock: null, head: 1, headBlock: null, type: "text" },
      reveal: true,
    },
  ]);
  expect(document.activeElement).toBe(fake.editors[1]?.root ?? null);
  expect(status.textContent).toBe("");
});

test("the cursor comes back without a scroll to it where the reader had scrolled away from it", async () => {
  const { fake } = await documentWithCursor();
  const root = fake.editors[0]?.root;
  if (root === undefined) throw new Error("the page built no editor");
  spyOn(root, "getBoundingClientRect").mockReturnValue(new DOMRect(0, -500, 100, 20));
  await act(async () => fake.refuse());
  await waitFor(() => expect(fake.connections).toHaveLength(2));
  await act(async () => fake.callbacks[1]?.onSynced());
  await waitFor(() => expect(fake.editors[1]?.returnedCursors).toHaveLength(1));
  expect(fake.editors[1]?.returnedCursors[0]?.reveal).toBe(false);
});

test("where the cursor's place is gone the line asks for a click into the text", async () => {
  const { fake } = await documentWithCursor({ cursorReturns: "gone" });
  await act(async () => fake.refuse());
  await waitFor(() => expect(fake.connections).toHaveLength(2));
  await act(async () => fake.callbacks[1]?.onSynced());
  await waitFor(() => expect(fake.editors[1]?.revealed).toBe(true));
  press("a");
  expect(line().textContent).toBe(THERE);
});

test("a document that is built again since its address changed holds the keys until the cursor is back", async () => {
  const { fake, rerender } = await documentWithCursor();
  await act(async () => rerender({ document: { ...artifact, primary: false, slug: "moved" } }));
  expect(fake.editors[0]?.destroyed).toBe(true);
  press("a");
  expect(line().textContent).toBe(COMING);
  await waitFor(() => expect(fake.connections).toHaveLength(2));
  await act(async () => fake.callbacks[1]?.onSynced());
  await waitFor(() => expect(fake.editors[1]?.returnedCursors).toHaveLength(1));
  expect(line().textContent).toBe("");
});

test("the cursor does not come back to a person who has left by Control+M and Tab meanwhile", async () => {
  const { fake } = await documentWithCursor();
  await act(async () => fake.refuse());
  press("m", { ctrlKey: true });
  press("Tab");
  await waitFor(() => expect(fake.connections).toHaveLength(2));
  await act(async () => fake.callbacks[1]?.onSynced());
  await waitFor(() => expect(fake.editors[1]?.revealed).toBe(true));
  expect(fake.editors[1]?.returnedCursors).toEqual([]);
});

test("in an issue that somebody closes the line says that the document takes no text, and the cursor is back once it is open again", async () => {
  const { fake, rerender } = await documentWithCursor();
  act(() => rerender({ isClosed: true }));
  press("a");
  expect(line().textContent).toBe(CLOSED);
  act(() => rerender({ isClosed: false }));
  expect(fake.editors[0]?.returnedCursors).toHaveLength(1);
  expect(line().textContent).toBe("");
});

test("a document that the server admits read-only to a page of the build that runs says that it takes no text now", async () => {
  const entry = runningPage("/assets/index-current.js");
  onTestFinished(() => entry.remove());
  const { fake } = await documentWithCursor();
  await act(async () => fake.status("connected"));
  await act(async () => fake.admit(true));
  press("a");
  expect(line().textContent).toBe(CLOSED);
  await buildsRead();
  expect(line().textContent).toBe(CLOSED);
  expect(within(line()).queryByRole("button")).toBeNull();
});

test("a hold whose document leaves the page whole keeps its line, at the head of the page, until the hold ends", async () => {
  for (const shownBefore of [false, true]) {
    const { rerender, view } = await documentWithCursor();
    if (shownBefore) {
      act(() => rerender({ isClosed: true }));
      press("a");
      expect(line().textContent).toBe(CLOSED);
    }
    view.unmount();
    press("a");
    const lost = screen.getByRole("status");
    expect(lost.textContent).toBe(CLOSED);
    expect(lost.getAttribute("aria-live")).toBe("polite");
    press("m", { ctrlKey: true });
    press("Tab");
    expect(screen.queryByRole("status")).toBeNull();
    expect(regionsOfThePage(), "the region goes with the hold").toEqual([]);
  }
});

test("a hidden copy of a document that leaves the page whole does not take its line", async () => {
  await hiddenCopy();
  const { view } = await documentWithCursor();
  view.unmount();
  press("a");
  expect(screen.getByRole("status").textContent).toBe(CLOSED);
});

test("the line stands where the cursor was in the copy that had it, also where a hidden copy of the document goes first", async () => {
  const hidden = await hiddenCopy();
  const { fake, root } = await documentWithCursor();
  spyOn(root, "getBoundingClientRect").mockReturnValue(new DOMRect(40, 60, 100, 20));
  const document = root.closest("section");
  if (document === null) throw new Error("the editor stands in no document");
  spyOn(document, "getBoundingClientRect").mockReturnValue(new DOMRect(10, 20, 200, 400));
  await act(async () => hidden.fake.refuse());
  await act(async () => fake.refuse());
  press("a");
  expect(heldKeysNow()?.at).toEqual({ left: 30, top: 60 });
});

test("in a reading pane, whose text takes no keys, the line says so once somebody else's answer took the answer box away", async () => {
  const { root } = await drawnDocument({ surface: "pane" });
  const box = root.appendChild(document.createElement("textarea"));
  act(() => box.focus());
  press("a");
  box.remove();
  press("a");
  expect(line().textContent).toBe(CLOSED);
});

for (const { name, state, words } of [
  { name: "is still open, waits for a click", state: "open", words: THERE },
  {
    name: "somebody else has answered while another is open, takes no text",
    state: "answered",
    words: CLOSED,
  },
] as const) {
  test(`a reading pane that is built again with the question that the person was answering, which ${name}`, async () => {
    questions = [question("b-1", "open"), question("b-2", "open")];
    const queryClient = createQueryClient();
    const { fake, rerender, root } = await drawnDocument({ queryClient, surface: "pane" });
    const { block, box } = answerBox(root);
    act(() => box.focus());
    press("a");
    await act(async () => fake.refuse());
    act(() => block.remove());
    press("a");
    expect(line().textContent).toBe(COMING);

    questions = [question("b-1", state), question("b-2", "open")];
    await act(async () => queryClient.invalidateQueries({ queryKey: ["asks"] }));
    await waitFor(() => expect(fake.connections).toHaveLength(2));
    await act(async () => fake.callbacks[1]?.onSynced());
    await waitFor(() => expect(fake.editors[1]?.revealed).toBe(true));
    expect(line().textContent).toBe(words);
    if (state === "answered") return;
    const back = answerBox(fake.editors[1]?.root ?? root).box;
    act(() => rerender({}));
    expect(document.activeElement, "the box that is back has the cursor").toBe(back);
    expect(line().textContent).toBe("");
  });
}

test("a comment's thread in a reading pane that is built again waits for a click into its reply box", async () => {
  const { fake, root } = await drawnDocument({
    anchoredThread: { blockId: "b-1", children: null, markId: null },
    surface: "pane",
  });
  const box = root.appendChild(document.createElement("textarea"));
  act(() => box.focus());
  press("a");
  await act(async () => fake.refuse());
  act(() => box.remove());
  press("a");
  expect(line().textContent).toBe(COMING);
  await waitFor(() => expect(fake.connections).toHaveLength(2));
  await act(async () => fake.callbacks[1]?.onSynced());
  await waitFor(() => expect(fake.editors[1]?.revealed).toBe(true));
  expect(line().textContent).toBe(THERE);
});

test("a hidden copy that is built again first leaves the cursor to the copy that had it", async () => {
  const hidden = await hiddenCopy();
  const { fake } = await documentWithCursor();
  await act(async () => hidden.fake.refuse());
  await act(async () => fake.refuse());
  press("a");
  for (const copy of [hidden.fake, fake]) {
    await waitFor(() => expect(copy.connections).toHaveLength(2));
    await act(async () => copy.callbacks[1]?.onSynced());
    await waitFor(() => expect(copy.editors[1]?.revealed).toBe(true));
  }
  await waitFor(() => expect(fake.editors[1]?.returnedCursors).toHaveLength(1));
  expect(hidden.fake.editors[1]?.returnedCursors).toEqual([]);
  expect(line().textContent).toBe("");
});

test("while the server's answer to a refused edit is out the line says that the text is coming back", async () => {
  const { fake } = await documentWithCursor();
  const outcome = Promise.withResolvers<RefusalOutcome>();
  await act(async () => fake.refuseUpdate(outcome.promise));
  expect(fake.editors[0]?.destroyed).toBe(false);
  press("a");
  expect(line().textContent).toBe(COMING);

  expect(fake.editors[0]?.returnedCursors, "a cursor in a text that takes none").toEqual([]);
  await act(async () => outcome.resolve({ changed: true, dropped: 0, kept: 0, keptInTab: 0 }));
  await waitFor(() => expect(fake.connections).toHaveLength(2));
  await act(async () => fake.callbacks[1]?.onSynced());
  await waitFor(() => expect(fake.editors[1]?.returnedCursors).toHaveLength(1));
  expect(line().textContent).toBe("");
});

test("the region at the head of the page stands while a document does or a hold goes on, and leaves nothing behind", async () => {
  const read = await drawnDocument();
  expect(regionsOfThePage()).toHaveLength(1);
  read.view.unmount();
  expect(regionsOfThePage(), "after a document in which nobody typed").toEqual([]);

  const typed = await documentWithCursor();
  typed.view.unmount();
  expect(regionsOfThePage(), "before the first held key").toHaveLength(1);
  act(() => {
    document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
  });
  expect(regionsOfThePage(), "after a hold in which no key was held").toEqual([]);
});

type DrawnDocument = Awaited<ReturnType<typeof documentWithCursor>>;

async function draws({ fake }: DrawnDocument, nth: number, cursor: CursorReturn) {
  await waitFor(() => expect(fake.connections).toHaveLength(nth + 1));
  await act(async () => fake.callbacks[nth]?.onSynced());
  await waitFor(() => expect(fake.editors).toHaveLength(nth + 1));
  const editor = fake.editors[nth];
  if (editor === undefined) throw new Error("the page built no editor");
  editor.cursorReturns = cursor;
  const batch = () => act(async () => editor.options.onBatch?.([])?.());
  return { batch, editor };
}

test("the cursor comes back with the batch that draws its block, and no later batch takes the focus again", async () => {
  const drawn = await documentWithCursor();
  const drawAll = drawn.fake.holdBuilds();
  await act(async () => drawn.fake.refuse());
  const { batch, editor } = await draws(drawn, 1, "later");
  press("a");
  await batch();
  expect(line().textContent).toBe(COMING);
  editor.cursorReturns = "back";
  await batch();
  expect(document.activeElement).toBe(editor.root);
  expect(line().textContent).toBe("");
  expect(editor.revealed, "the text is still being drawn").toBe(false);
  const returned = [...editor.returnedCursors];

  const other = document.body.appendChild(document.createElement("input"));
  onTestFinished(() => other.remove());
  act(() => other.focus());
  await batch();
  await act(async () => drawAll());
  await waitFor(() => expect(editor.revealed).toBe(true));
  expect(document.activeElement).toBe(other);
  expect(editor.returnedCursors).toEqual(returned);
});

test("where the cursor's place is gone the line asks for a click while the text is still being drawn", async () => {
  const drawn = await documentWithCursor();
  const drawAll = drawn.fake.holdBuilds();
  await act(async () => drawn.fake.refuse());
  const { batch, editor } = await draws(drawn, 1, "later");
  press("a");
  expect(line().textContent).toBe(COMING);
  editor.cursorReturns = "gone";
  await batch();
  expect(line().textContent).toBe(THERE);
  await act(async () => drawAll());
});

for (const [how, leave] of [
  [
    "by Control+M and Tab",
    (other: HTMLElement) => {
      press("m", { ctrlKey: true });
      press("Tab");
      other.focus();
    },
  ],
  [
    "by a click",
    (other: HTMLElement) => {
      other.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      other.focus();
    },
  ],
] as const) {
  test(`no batch takes the focus from a person who has gone elsewhere ${how}`, async () => {
    const drawn = await documentWithCursor();
    const drawAll = drawn.fake.holdBuilds();
    await act(async () => drawn.fake.refuse());
    const { batch, editor } = await draws(drawn, 1, "later");
    await batch();
    const other = document.body.appendChild(document.createElement("button"));
    onTestFinished(() => other.remove());
    act(() => leave(other));
    const returned = [...editor.returnedCursors];
    editor.cursorReturns = "back";
    await batch();
    await act(async () => drawAll());
    await waitFor(() => expect(editor.revealed).toBe(true));
    expect(document.activeElement).toBe(other);
    expect(editor.returnedCursors).toEqual(returned);
  });
}

test("a document that goes again while it is still being drawn keeps the cursor's place, the old one or the new", async () => {
  const drawn = await documentWithCursor();
  const drawAll = drawn.fake.holdBuilds();
  await act(async () => drawn.fake.refuse());
  const second = await draws(drawn, 1, "later");
  await second.batch();
  await act(async () => drawn.fake.callbacks[1]?.onOutsideSchema());
  const third = await draws(drawn, 2, "back");
  await third.batch();
  const places = ({ returnedCursors }: typeof third.editor) =>
    returnedCursors.map(({ place }) => place.anchor);
  expect(places(third.editor).at(-1), "the place in the first text").toBe(1);
  expect(document.activeElement).toBe(third.editor.root);
  press("a");
  await act(async () => drawn.fake.callbacks[2]?.onOutsideSchema());
  const fourth = await draws(drawn, 3, "back");
  await fourth.batch();
  expect(places(fourth.editor).at(-1), "the place in the third").toBe(3);
  await act(async () => drawAll());
});

async function thePageRests(): Promise<void> {
  for (let frame = 0; frame < 12; frame += 1) await act(nextFrame);
}

async function comesBackUnderADialog(dialog: HTMLElement) {
  const { fake, placed } = await documentWithCursor();
  await act(async () => fake.refuse());
  const button = document.body.appendChild(dialog).appendChild(document.createElement("button"));
  act(() => button.focus());
  await waitFor(() => expect(fake.connections).toHaveLength(2));
  await act(async () => fake.callbacks[1]?.onSynced());
  await waitFor(() => expect(fake.editors[1]?.revealed).toBe(true));
  await placed();
  await thePageRests();
  expect(fake.editors[1]?.returnedCursors, "while the dialog is open").toEqual([]);
  return fake;
}

test("the cursor comes back as a dialog of the page closes, after the dialog has given the focus back", async () => {
  const layer = document.createElement("div");
  layer.setAttribute("aria-modal", "true");
  const release = holdModal(layer);
  const other = document.body.appendChild(document.createElement("button"));
  onTestFinished(() => other.remove());
  const fake = await comesBackUnderADialog(layer);
  await act(async () => {
    release();
    layer.remove();
    requestAnimationFrame(() => other.focus());
  });
  await waitFor(() => expect(fake.editors[1]?.returnedCursors).toHaveLength(1));
  expect(document.activeElement).toBe(fake.editors[1]?.root ?? null);
});

for (const { dialog, name } of [
  { dialog: false, name: "once the cursor is back" },
  { dialog: true, name: "while the cursor waits for a dialog to close" },
]) {
  test(`a document that was opened by the link of a block does not go to that block again ${name}`, async () => {
    const linked = "0b6f3c1e-5a0d-4c57-9a56-3f8a5e1f7c11";
    window.history.replaceState(null, "", `/#b-${linked}`);
    onTestFinished(() => window.history.replaceState(null, "", "/"));
    const drawn = await documentWithCursor();
    expect(drawn.fake.editors[0]?.focusedBlocks).toContain(linked);
    const drawAll = drawn.fake.holdBuilds();
    await act(async () => drawn.fake.refuse());
    const picture = document.createElement("dialog");
    onTestFinished(() => picture.remove());
    if (dialog) document.body.appendChild(picture).setAttribute("open", "");
    const { batch, editor } = await draws(drawn, 1, "back");
    await batch();
    await act(async () => drawAll());
    await waitFor(() => expect(editor.revealed).toBe(true));
    await thePageRests();
    expect(editor.returnedCursors.length > 0).toBe(!dialog);
    expect(editor.focusedBlocks).toEqual([]);
  });
}

test("a link that the person follows after the cursor is back and before the text is drawn to its end leads to its block", async () => {
  const opened = "0b6f3c1e-5a0d-4c57-9a56-3f8a5e1f7c11";
  const followed = "7d2a9c44-1f3b-4e08-8c6d-52b0e9a4d713";
  window.history.replaceState(null, "", `/#b-${opened}`);
  onTestFinished(() => window.history.replaceState(null, "", "/"));
  const drawn = await documentWithCursor();
  const drawAll = drawn.fake.holdBuilds();
  await act(async () => drawn.fake.refuse());
  const { batch, editor } = await draws(drawn, 1, "back");
  await batch();
  expect(document.activeElement).toBe(editor.root);
  const changed = new Promise((resolve) =>
    window.addEventListener("hashchange", resolve, { once: true })
  );
  window.location.hash = `#b-${followed}`;
  await act(() => changed);
  await thePageRests();
  expect(editor.focusedBlocks, "the text is still being drawn").toEqual([]);
  await act(async () => drawAll());
  await waitFor(() => expect(editor.revealed).toBe(true));
  await thePageRests();
  expect(new Set(editor.focusedBlocks)).toEqual(new Set([followed]));
});

test("the cursor comes back as a dialog of the browser closes, and not while another dialog is open", async () => {
  const picture = document.createElement("dialog");
  picture.setAttribute("open", "");
  const fake = await comesBackUnderADialog(picture);
  const layer = document.body.appendChild(document.createElement("div"));
  const release = holdModal(layer);
  const closes = async (dialog: HTMLElement) => {
    await act(async () => {
      dialog.removeAttribute("open");
      dialog.dispatchEvent(new Event("close"));
      dialog.remove();
    });
    await thePageRests();
  };
  await closes(picture);
  expect(fake.editors[1]?.returnedCursors, "while the other is open").toEqual([]);
  release();
  layer.remove();
  await waitFor(() => expect(fake.editors[1]?.returnedCursors).toHaveLength(1));
});

test("a document that stands again takes the line back from the head of the page", async () => {
  const { view } = await documentWithCursor();
  view.unmount();
  press("a");
  expect(screen.getByRole("status").closest("section")).toBeNull();
  await drawnDocument({ cursorReturns: "gone" });
  expect(screen.getAllByRole("status")).toEqual([line()]);
  expect(line().textContent).toBe(THERE);
});

test("a page that is too old to write offers the reload in place of its line, keeps a page whose edits are not saved, and speaks of neither once the issue is closed", async () => {
  liveBuild = "/assets/index-next.js";
  const entry = runningPage("/assets/index-current.js");
  onTestFinished(() => entry.remove());
  const { fake, rerender } = await documentWithCursor();
  await act(async () => fake.status("connected"));
  await act(async () => fake.admit(true));
  expect(screen.getByText("Reload to edit.")).toBeTruthy();
  await buildsRead();
  press("a");
  expect(within(line()).getByText(RETIRED)).toBeTruthy();
  expect(within(line()).getByRole("button", { name: "Reload" })).toBeTruthy();
  expect(screen.queryByText("Reload to edit.")).toBeNull();

  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  try {
    act(() => showUnsavedInput("artifact-1", [{ from: 1, text: "Unsaved.", to: 1 }]));
    await userEvent.setup().click(within(line()).getByRole("button", { name: "Reload" }));
    expect(await within(line()).findByText(UNSAVED_HOLD_WORDS)).toBeTruthy();
    expect(reload).not.toHaveBeenCalled();
    act(() => rerender({ isClosed: true }));
    expect(line().textContent).toBe(CLOSED);
  } finally {
    reload.mockRestore();
  }
});
