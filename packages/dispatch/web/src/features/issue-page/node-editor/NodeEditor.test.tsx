import { describe, expect, type Mock, mock, test } from "bun:test";
import { act, type RenderResult, render, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";

import { NodeEditor } from "./NodeEditor";
import {
  applyLocalEdit,
  applyRemoteEdit,
  beginSave,
  canEditNodeInPlace,
  closeEditor,
  completeRead,
  completeSave,
  diffText,
  INITIAL_NODE_EDITOR_STATE,
  NODE_EDITOR_WORDS,
  type NodeEditorState,
  type NodeEditorTransport,
  type NodeReadAnswer,
  type NodeSaveAnswer,
  type NodeText,
  type OwnerMode,
  openEditor,
  sessionOf,
  transformEdit,
  undoLocalEdit,
} from "./node-editor-state";

/**
 * The one-node editor: every editor state of the timed-state table (`node-edit/*`, NE-01 to
 * NE-11) and the read-only rows (RO-01 to RO-05), on an outline of three rows whose middle row
 * draws the editor, over a transport whose every read and save the row answers itself. The node
 * texts are synthetic.
 */

const ABOVE = { id: "TREE-1/spec#b-above", words: "Alder neighbour words." };
const TARGET = {
  id: "TREE-1/spec#b-target",
  drawn: "Birch drawn words",
  read: "Birch canonical words.",
};
const BELOW = { id: "TREE-1/spec#b-below", words: "Cedar neighbour words." };

/** A promise the row settles itself. */
interface Held<T> {
  readonly promise: Promise<T>;
  readonly resolve: (value: T) => void;
  readonly reject: (reason: unknown) => void;
}

interface ReadCall {
  readonly nodeId: string;
  readonly answer: Held<NodeReadAnswer>;
}

interface SaveCall {
  readonly nodeId: string;
  readonly write: NodeText;
  readonly answer: Held<NodeSaveAnswer>;
}

interface RemoteListener {
  readonly nodeId: string;
  readonly onRemote: (change: NodeText) => void;
}

/** A transport whose every call it records, with each read and save out until the row answers
 *  it. */
interface HeldTransport {
  readonly transport: NodeEditorTransport;
  readonly reads: ReadCall[];
  readonly saves: SaveCall[];
  readonly listeners: RemoteListener[];
  /** Another client's change, reaching every subscriber of `nodeId`. */
  remote(nodeId: string, change: NodeText): void;
}

function heldTransport(): HeldTransport {
  const reads: ReadCall[] = [];
  const saves: SaveCall[] = [];
  const listeners: RemoteListener[] = [];
  const transport: NodeEditorTransport = {
    readNode(nodeId) {
      const answer = Promise.withResolvers<NodeReadAnswer>();
      reads.push({ nodeId, answer });
      return answer.promise;
    },
    saveNode(nodeId, write) {
      const answer = Promise.withResolvers<NodeSaveAnswer>();
      saves.push({ nodeId, write, answer });
      return answer.promise;
    },
    subscribeRemote(nodeId, onRemote) {
      const listener = { nodeId, onRemote };
      listeners.push(listener);
      return () => {
        listeners.splice(listeners.indexOf(listener), 1);
      };
    },
  };
  return {
    transport,
    reads,
    saves,
    listeners,
    remote(nodeId, change) {
      act(() => {
        for (const listener of listeners.filter((one) => one.nodeId === nodeId))
          listener.onRemote(change);
      });
    },
  };
}

/** Answers the call that is out, inside `act`, once the editor's own handler has run. */
async function answer<T>(
  call: { readonly answer: Held<T> } | undefined,
  value: NoInfer<T>
): Promise<void> {
  if (call === undefined) throw new Error("no call is out to answer");
  await act(async () => {
    call.answer.resolve(value);
    await call.answer.promise;
  });
}

async function fail<T>(
  call: { readonly answer: Held<T> } | undefined,
  error: Error
): Promise<void> {
  if (call === undefined) throw new Error("no call is out to fail");
  await act(async () => {
    call.answer.reject(error);
    await call.answer.promise.catch(() => undefined);
  });
}

interface EditorFacts {
  readonly ownerMode: OwnerMode;
  readonly transport: NodeEditorTransport | undefined;
  readonly readOnly?: boolean;
  readonly protectedContent?: boolean;
  readonly isClosed?: boolean;
}

/** Three rows of an outline, the middle one drawing the editor as its words. The outline's own
 *  key handler stands for an outer Escape action, and records each key it hears. */
function Outline({
  facts,
  heard,
  returned,
  beside,
}: {
  readonly facts: EditorFacts;
  readonly heard: string[];
  readonly returned: () => void;
  readonly beside?: ReactNode;
}): ReactNode {
  const target = useRef<HTMLDivElement | null>(null);
  return (
    <>
      <div
        aria-label="Outline"
        onKeyDown={(event) => heard.push(event.key)}
        role="tree"
        tabIndex={-1}
      >
        <div data-node-id={ABOVE.id} data-node-row="" role="treeitem" tabIndex={-1}>
          <div data-node-words="">{ABOVE.words}</div>
        </div>
        <div data-node-id={TARGET.id} data-node-row="" ref={target} role="treeitem" tabIndex={0}>
          <div data-node-words="">
            <NodeEditor
              isClosed={facts.isClosed}
              nodeId={TARGET.id}
              onReturnToRow={() => {
                returned();
                target.current?.focus();
              }}
              ownerMode={facts.ownerMode}
              protectedContent={facts.protectedContent}
              readOnly={facts.readOnly}
              transport={facts.transport}
            >
              {TARGET.drawn}
            </NodeEditor>
          </div>
        </div>
        <div data-node-id={BELOW.id} data-node-row="" role="treeitem" tabIndex={-1}>
          <div data-node-words="">{BELOW.words}</div>
        </div>
      </div>
      {beside}
    </>
  );
}

interface DrawnOutline {
  readonly view: RenderResult;
  /** Every key the outline's own key handler heard. */
  readonly heard: string[];
  /** The editor's hand-back of the focus to its row. */
  readonly returned: Mock<() => void>;
  readonly target: HTMLElement;
  /** The two neighbouring rows as drawn. */
  neighbours(): readonly string[];
}

function drawOutline(facts: EditorFacts, beside?: ReactNode): DrawnOutline {
  const heard: string[] = [];
  const returned = mock(() => {});
  const view = render(<Outline beside={beside} facts={facts} heard={heard} returned={returned} />);
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(
      `[data-node-row][data-node-id="${id}"]`
    );
    if (found === null) throw new Error(`the outline draws no row ${id}`);
    return found;
  };
  return {
    view,
    heard,
    returned,
    target: row(TARGET.id),
    neighbours: () => [row(ABOVE.id).outerHTML, row(BELOW.id).outerHTML],
  };
}

function editorRoot(view: RenderResult): HTMLElement {
  const found = view.container.querySelector<HTMLElement>("[data-node-editor]");
  if (found === null) throw new Error("the row draws no node editor");
  return found;
}

function editables(): readonly Element[] {
  return [...document.querySelectorAll('[contenteditable="true"]')];
}

function boxOf(view: RenderResult): HTMLElement {
  const found = view.container.querySelector<HTMLElement>(
    '[data-node-editor] [contenteditable="true"]'
  );
  if (found === null) throw new Error("the row holds no editable box");
  return found;
}

function statusOf(view: RenderResult): string {
  return view.container.querySelector('[data-node-editor] [role="status"]')?.textContent ?? "";
}

/** The row's words as the view drew them, which the editor shows while it is not open. */
function wordsOf(drawn: DrawnOutline): string {
  return drawn.target.querySelector("[data-node-editor-words]")?.textContent ?? "";
}

/** The caret's offset in the box's text, read as the browser rows read it. */
function caretIn(box: HTMLElement): number {
  const selection = document.getSelection();
  if (!selection?.focusNode || !box.contains(selection.focusNode)) {
    throw new Error("the caret is outside the node editor");
  }
  const range = document.createRange();
  range.selectNodeContents(box);
  range.setEnd(selection.focusNode, selection.focusOffset);
  return range.toString().length;
}

/** Focuses the editor's row, as the outline's keys leave it, and presses Enter there. */
async function enterByKey(user: UserEvent, drawn: DrawnOutline): Promise<void> {
  act(() => drawn.target.focus());
  await user.keyboard("{Enter}");
}

const FIRST_READ: NodeReadAnswer = { kind: "read", content: TARGET.read, revision: "r1" };

async function openBox(
  user: UserEvent,
  drawn: DrawnOutline,
  held: HeldTransport,
  read: NodeReadAnswer = FIRST_READ
): Promise<HTMLElement> {
  await enterByKey(user, drawn);
  await answer(held.reads.at(-1), read);
  return boxOf(drawn.view);
}

/** Every entry the reader has: Enter on the row, a press on its words, and keys typed there. */
async function tryEveryEntry(user: UserEvent, drawn: DrawnOutline): Promise<void> {
  await enterByKey(user, drawn);
  const words = drawn.view.container.querySelector<HTMLElement>("[data-node-editor-words]");
  if (words === null) throw new Error("the read-only row draws no words");
  await user.pointer({ keys: "[MouseLeft]", target: words, offset: 3 });
  await user.dblClick(words);
  act(() => drawn.target.focus());
  await user.keyboard("xyz{Backspace}");
}

describe("canEditNodeInPlace", () => {
  const transport = heldTransport().transport;

  test("D5: a document-mode owner keeps its body read-only, a transport and every right notwithstanding", () => {
    expect(canEditNodeInPlace({ ownerMode: "document", transport })).toEqual({
      editable: false,
      reason: "document-mode",
    });
  });

  test("no scoped transport keeps the node read-only, and only then the reader's rights decide", () => {
    expect(canEditNodeInPlace({ ownerMode: "node", transport: undefined, readOnly: true })).toEqual(
      {
        editable: false,
        reason: "transport-unavailable",
      }
    );
    expect(canEditNodeInPlace({ ownerMode: "node", transport, readOnly: true })).toEqual({
      editable: false,
      reason: "read-only",
    });
    expect(canEditNodeInPlace({ ownerMode: "node", transport, protectedContent: true })).toEqual({
      editable: false,
      reason: "protected",
    });
    expect(canEditNodeInPlace({ ownerMode: "node", transport, isClosed: true })).toEqual({
      editable: false,
      reason: "closed",
    });
    expect(canEditNodeInPlace({ ownerMode: "node", transport })).toEqual({
      editable: true,
      transport,
    });
  });
});

describe("the editor's text model", () => {
  test("a change among repeated letters ends where the caret stands", () => {
    expect(diffText("aa", "aaa", 1)).toEqual({ from: 0, to: 0, insert: "a" });
    expect(diffText("aa", "aaa")).toEqual({ from: 2, to: 2, insert: "a" });
    expect(diffText("abc", "axyc", 3)).toEqual({ from: 1, to: 2, insert: "xy" });
    expect(diffText("abc", "abc")).toBeNull();
  });

  test("two insertions at one place keep their order whichever side moves", () => {
    const own = { from: 4, to: 4, insert: "own " };
    const theirs = { from: 4, to: 4, insert: "theirs " };
    expect(transformEdit(theirs, own, "before")).toEqual({ from: 4, to: 4, insert: "theirs " });
    expect(transformEdit(own, theirs, "after")).toEqual({ from: 11, to: 11, insert: "own " });
    // A replacement never takes in text inserted at its edge.
    expect(transformEdit({ from: 4, to: 8, insert: "" }, theirs, "before")).toEqual({
      from: 11,
      to: 15,
      insert: "",
    });
  });

  test("node-edit/two-client-and-undo: undo reverts the reader's own run of typing and keeps the other client's words", () => {
    let state: NodeEditorState = openEditor(INITIAL_NODE_EDITOR_STATE, { read: 1, caret: "end" });
    state = completeRead(state, 1, { kind: "read", content: "Base.", revision: "r1" });
    for (const [at, letter] of [..." own"].entries()) {
      state = applyLocalEdit(state, { from: 5 + at, to: 5 + at, insert: letter });
    }
    state = applyRemoteEdit(state, { content: "Theirs. Base.", revision: "r2" });
    expect(sessionOf(state)?.text).toBe("Theirs. Base. own");
    state = undoLocalEdit(state);
    expect(sessionOf(state)?.text).toBe("Theirs. Base.");
    expect(sessionOf(state)?.undo).toEqual([]);
  });

  test("another client's change lands under the reader's unsaved words, and a revision already held changes nothing", () => {
    let state: NodeEditorState = openEditor(INITIAL_NODE_EDITOR_STATE, { read: 1, caret: "end" });
    state = completeRead(state, 1, { kind: "read", content: "Base.", revision: "r1" });
    state = applyLocalEdit(state, { from: 5, to: 5, insert: " Mine." });
    const begun = beginSave(state);
    if (begun === null) throw new Error("an edit asked for no save");
    expect(begun.write).toEqual({ content: "Base. Mine.", revision: "r1" });
    state = applyRemoteEdit(begun.state, { content: "Theirs. Base.", revision: "r2" });
    expect(sessionOf(state)).toMatchObject({ text: "Theirs. Base. Mine.", phase: "saving" });
    expect(applyRemoteEdit(state, { content: "Other.", revision: "r2" })).toBe(state);
    // The save that was out lands; the merged words differ from what it stored, so the next
    // save carries them against the revision it named.
    state = completeSave(state, begun.write, { kind: "saved", revision: "r3" });
    expect(sessionOf(state)).toMatchObject({ phase: "local-dirty", persisted: { revision: "r3" } });
    expect(beginSave(state)?.write).toEqual({ content: "Theirs. Base. Mine.", revision: "r3" });
  });

  test("closing keeps a session whose words are not stored, and lets a stored one go", () => {
    let state: NodeEditorState = openEditor(INITIAL_NODE_EDITOR_STATE, { read: 1, caret: "end" });
    state = completeRead(state, 1, { kind: "read", content: "Base.", revision: "r1" });
    expect(closeEditor(state)).toEqual(INITIAL_NODE_EDITOR_STATE);
    state = applyLocalEdit(state, { from: 5, to: 5, insert: "!" });
    expect(sessionOf(closeEditor(state))?.text).toBe("Base.!");
  });
});

describe("RO: a node that stays read-only", () => {
  test("RO-01, RO-02, RO-05 (D5): a document-mode owner's body mounts no editor, sends nothing, and says where its text is edited", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "document", transport: held.transport });
    const user = userEvent.setup();
    const before = drawn.neighbours();
    await tryEveryEntry(user, drawn);
    expect(editables()).toEqual([]);
    expect(
      document.querySelectorAll("[data-staged-document], [data-node-editor] [data-document]")
    ).toHaveLength(0);
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.read_only["document-mode"]);
    expect([held.reads.length, held.saves.length, held.listeners.length]).toEqual([0, 0, 0]);
    expect(wordsOf(drawn)).toBe(TARGET.drawn);
    expect(drawn.neighbours()).toEqual(before);
    expect(editorRoot(drawn.view).getAttribute("data-node-edit-state")).toBe("read-only");
  });

  test("RO-03: Documents' own editor beside a read-only body stays the one editable region and takes the reader's words", async () => {
    const held = heldTransport();
    const drawn = drawOutline(
      { ownerMode: "document", transport: held.transport },
      // biome-ignore lint/a11y/useSemanticElements: the case draws Documents' editor as its editable region, which a textarea is not.
      <div
        contentEditable
        data-documents-editor=""
        role="textbox"
        suppressContentEditableWarning
        tabIndex={0}
      >
        Dune document words.
      </div>
    );
    const user = userEvent.setup();
    await tryEveryEntry(user, drawn);
    const documents = within(drawn.view.container).getByRole("textbox");
    expect(editables()).toEqual([documents]);
    await user.click(documents);
    await user.keyboard(" Elm persisted document words.");
    expect(documents.textContent).toBe("Dune document words. Elm persisted document words.");
    expect([held.reads.length, held.saves.length]).toEqual([0, 0]);
  });

  test("RO-01, RO-04: with no scoped write path the node stays read-only and the row names that limit", async () => {
    const drawn = drawOutline({ ownerMode: "node", transport: undefined });
    const user = userEvent.setup();
    await tryEveryEntry(user, drawn);
    expect(editables()).toEqual([]);
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.read_only["transport-unavailable"]);
    expect(statusOf(drawn.view)).toContain("write path");
    expect(wordsOf(drawn)).toBe(TARGET.drawn);
  });

  test("NE-07: a node the reader may not edit, a protected block and a closed issue's node refuse editing and say so", async () => {
    for (const facts of [{ readOnly: true }, { protectedContent: true }, { isClosed: true }]) {
      const held = heldTransport();
      const drawn = drawOutline({ ownerMode: "node", transport: held.transport, ...facts });
      const user = userEvent.setup();
      const before = drawn.neighbours();
      expect(statusOf(drawn.view)).toBe("");
      await tryEveryEntry(user, drawn);
      expect(editables()).toEqual([]);
      expect(drawn.target.textContent).toMatch(/read.only|protected|cannot edit/i);
      expect([held.reads.length, held.saves.length]).toEqual([0, 0]);
      expect(drawn.neighbours()).toEqual(before);
      drawn.view.unmount();
    }
  });
});

describe("NE: the one-node editor", () => {
  test("node-edit/keyboard-entry, node-edit/read-completes (NE-01, NE-02): Enter reads the node and opens one box holding its read text alone", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const before = drawn.neighbours();
    await enterByKey(user, drawn);
    expect(held.reads.map((read) => read.nodeId)).toEqual([TARGET.id]);
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.loading);
    expect(editables()).toEqual([]);
    expect(wordsOf(drawn)).toBe(TARGET.drawn);

    await answer(held.reads[0], FIRST_READ);
    const box = boxOf(drawn.view);
    expect(editables()).toEqual([box]);
    expect(drawn.target.contains(box)).toBe(true);
    expect(box.textContent).toBe(TARGET.read);
    expect(box.textContent).not.toContain(ABOVE.words);
    expect(box.textContent).not.toContain(BELOW.words);
    expect(document.activeElement).toBe(box);
    expect(caretIn(box)).toBe(TARGET.read.length);
    expect(statusOf(drawn.view)).toBe("");
    expect(editorRoot(drawn.view).getAttribute("data-node-edit-state")).toBe("ready");
    expect(editorRoot(drawn.view).getAttribute("data-persisted-revision")).toBe("r1");
    expect(drawn.neighbours()).toEqual(before);
    expect(
      document.querySelectorAll("[data-staged-document], [data-node-editor] [data-document]")
    ).toHaveLength(0);
    expect(held.listeners.map((listener) => listener.nodeId)).toEqual([TARGET.id]);

    // The first save is made against the read's revision.
    await user.keyboard("!");
    expect(held.saves.map(({ nodeId, write }) => [nodeId, write])).toEqual([
      [TARGET.id, { content: `${TARGET.read}!`, revision: "r1" }],
    ]);
  });

  test("node-edit/pointer-caret-boundaries (NE-03): a press in the words opens the box with the caret where it landed; a press that selects opens nothing", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const words = drawn.view.container.querySelector<HTMLElement>("[data-node-editor-words]");
    if (words === null) throw new Error("the row draws no words");

    await user.pointer([
      { keys: "[MouseLeft>]", target: words, offset: 0 },
      { target: words, offset: 5 },
      { keys: "[/MouseLeft]", target: words, offset: 5 },
    ]);
    expect(held.reads).toHaveLength(0);

    await user.pointer({ keys: "[MouseLeft]", target: words, offset: 5 });
    expect(held.reads.map((read) => read.nodeId)).toEqual([TARGET.id]);
    await answer(held.reads[0], FIRST_READ);
    const box = boxOf(drawn.view);
    expect(editables()).toEqual([box]);
    expect(drawn.target.querySelectorAll('[contenteditable="true"]')).toHaveLength(1);
    expect(caretIn(box)).toBe(5);
  });

  test("node-edit/local-to-pending (NE-11): typed words show at once, and the editor says Saving, never Saved, while the save is out", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const box = await openBox(user, drawn, held);
    await user.keyboard(" Elm");
    expect(box.textContent).toBe(`${TARGET.read} Elm`);
    expect(held.saves.map((save) => save.write)).toEqual([
      { content: `${TARGET.read} `, revision: "r1" },
    ]);
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.saving);
    expect(statusOf(drawn.view)).not.toMatch(/saved/i);
    expect(editorRoot(drawn.view).getAttribute("data-node-edit-state")).toBe("saving");
    expect(editorRoot(drawn.view).getAttribute("data-persisted-revision")).toBe("r1");
  });

  test("node-edit/acknowledged-save (NE-04): each acknowledgment advances the revision the next save names, and Saved shows once the words are stored", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const before = drawn.neighbours();
    const box = await openBox(user, drawn, held);
    await user.keyboard(" Elm");

    await answer(held.saves[0], { kind: "saved", revision: "r2" });
    expect(held.saves.map((save) => save.write)).toEqual([
      { content: `${TARGET.read} `, revision: "r1" },
      { content: `${TARGET.read} Elm`, revision: "r2" },
    ]);
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.saving);
    expect(editorRoot(drawn.view).getAttribute("data-persisted-revision")).toBe("r2");

    await answer(held.saves[1], { kind: "saved", revision: "r3" });
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.saved);
    expect(editorRoot(drawn.view).getAttribute("data-node-edit-state")).toBe("saved");
    expect(editorRoot(drawn.view).getAttribute("data-persisted-revision")).toBe("r3");
    expect(held.saves).toHaveLength(2);
    expect(held.saves.every((save) => save.nodeId === TARGET.id)).toBe(true);
    expect(box.textContent).toBe(`${TARGET.read} Elm`);
    expect(drawn.neighbours()).toEqual(before);
  });

  test("node-edit/save-refused (NE-06): a refusal keeps the words and shows its reason; the reader's next edit saves again", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const before = drawn.neighbours();
    const box = await openBox(user, drawn, held);
    await user.keyboard(" Elm local words stay.");
    const reason = "Writes to this text are paused.";

    await answer(held.saves[0], { kind: "refused", reason });
    expect(box.textContent).toBe(`${TARGET.read} Elm local words stay.`);
    expect(statusOf(drawn.view)).toBe(`${NODE_EDITOR_WORDS.save_refused} ${reason}`);
    expect(statusOf(drawn.view)).not.toMatch(/saved/i);
    expect(editorRoot(drawn.view).getAttribute("data-node-edit-state")).toBe("save-refused");
    expect(held.saves).toHaveLength(1);
    expect(drawn.neighbours()).toEqual(before);

    await user.keyboard("!");
    expect(held.saves.map((save) => save.write)).toEqual([
      { content: `${TARGET.read} `, revision: "r1" },
      { content: `${TARGET.read} Elm local words stay.!`, revision: "r1" },
    ]);
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.saving);
  });

  test("a save whose promise rejects reads as a refusal with the error's words", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const box = await openBox(user, drawn, held);
    await user.keyboard("!");
    await fail(held.saves[0], new Error("Dispatch could not be reached."));
    expect(box.textContent).toBe(`${TARGET.read}!`);
    expect(statusOf(drawn.view)).toBe(
      `${NODE_EDITOR_WORDS.save_refused} Dispatch could not be reached.`
    );
  });

  test("node-edit/revision-conflict (NE-06): a conflict keeps the words, shows its reason, and the merge saves them over the latest text", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const box = await openBox(user, drawn, held);
    await user.keyboard(" Elm");
    const reason = "The text changed since revision r1.";

    await answer(held.saves[0], { kind: "conflict", reason });
    expect(box.textContent).toBe(`${TARGET.read} Elm`);
    expect(statusOf(drawn.view)).toBe(`${NODE_EDITOR_WORDS.conflict} ${reason}`);
    expect(statusOf(drawn.view)).not.toMatch(/saved/i);
    const merge = within(editorRoot(drawn.view)).getByRole("button", {
      name: NODE_EDITOR_WORDS.merge,
    });
    // Words typed while the conflict stands are kept, and sent with the merge.
    await user.keyboard(" Fir");
    expect(held.saves).toHaveLength(1);

    await user.click(merge);
    expect(held.reads.map((read) => read.nodeId)).toEqual([TARGET.id, TARGET.id]);
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.merging);
    expect(document.activeElement).toBe(box);

    await answer(held.reads[1], {
      kind: "read",
      content: `Dune remote. ${TARGET.read}`,
      revision: "r5",
    });
    expect(box.textContent).toBe(`Dune remote. ${TARGET.read} Elm Fir`);
    expect(held.saves.map((save) => save.write).at(-1)).toEqual({
      content: `Dune remote. ${TARGET.read} Elm Fir`,
      revision: "r5",
    });
    expect(
      within(editorRoot(drawn.view)).queryByRole("button", { name: NODE_EDITOR_WORDS.merge })
    ).toBeNull();
  });

  test("node-edit/two-client-and-undo (NE-05): another client's update shows live, and Ctrl+Z reverts only the reader's own words", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const box = await openBox(user, drawn, held, {
      kind: "read",
      content: "Base words.",
      revision: "r1",
    });
    await user.keyboard(" Cedar own edit.");
    await answer(held.saves[0], { kind: "saved", revision: "r2" });
    await answer(held.saves[1], { kind: "saved", revision: "r3" });
    expect(statusOf(drawn.view)).toBe(NODE_EDITOR_WORDS.saved);

    held.remote(TARGET.id, {
      content: "Dune remote edit. Base words. Cedar own edit.",
      revision: "r4",
    });
    expect(box.textContent).toBe("Dune remote edit. Base words. Cedar own edit.");
    expect(caretIn(box)).toBe(box.textContent?.length);
    expect(held.saves).toHaveLength(2);

    await user.keyboard("{Control>}z{/Control}");
    expect(box.textContent).toBe("Dune remote edit. Base words.");
    expect(held.saves.map((save) => save.write).at(-1)).toEqual({
      content: "Dune remote edit. Base words.",
      revision: "r4",
    });
  });

  test("node-edit/escape-to-row (NE-08): Escape closes the box and puts the focus on the row, and no outer Escape runs in that press", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    await openBox(user, drawn, held);
    // The Enter that opened the editor was the outline's to hear; the Escape is not.
    drawn.heard.length = 0;
    const escapes: KeyboardEvent[] = [];
    const listen = (event: KeyboardEvent) => {
      if (event.key === "Escape") escapes.push(event);
    };
    document.addEventListener("keydown", listen);
    try {
      await user.keyboard("{Escape}");
    } finally {
      document.removeEventListener("keydown", listen);
    }
    expect(editables()).toEqual([]);
    expect(drawn.returned).toHaveBeenCalledTimes(1);
    expect(document.activeElement).toBe(drawn.target);
    expect(escapes).toEqual([]);
    expect(drawn.heard).toEqual([]);
    expect(wordsOf(drawn)).toBe(TARGET.drawn);
    expect(editorRoot(drawn.view).getAttribute("data-node-edit-state")).toBe("reading");
    // A session whose words were all stored is let go: its live changes are no longer heard.
    expect(held.listeners).toHaveLength(0);
  });

  test("Escape keeps words not stored yet: the next entry goes on with them, without a read", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    await openBox(user, drawn, held);
    await user.keyboard(" Elm");
    await answer(held.saves[0], { kind: "refused", reason: "Paused." });
    await user.keyboard("{Escape}");
    expect(editables()).toEqual([]);
    expect(statusOf(drawn.view)).toBe(`${NODE_EDITOR_WORDS.save_refused} Paused.`);

    await enterByKey(user, drawn);
    expect(held.reads).toHaveLength(1);
    expect(boxOf(drawn.view).textContent).toBe(`${TARGET.read} Elm`);
  });

  test("NE-09: an input method's composition sends nothing, Enter included, until it ends", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const box = await openBox(user, drawn, held);
    act(() => {
      box.dispatchEvent(new Event("compositionstart", { bubbles: true }));
      box.append("あ");
      box.dispatchEvent(
        new InputEvent("input", {
          bubbles: true,
          data: "あ",
          inputType: "insertCompositionText",
          isComposing: true,
        })
      );
      box.dispatchEvent(
        new KeyboardEvent("keydown", {
          bubbles: true,
          isComposing: true,
          key: "Enter",
          keyCode: 229,
        })
      );
    });
    expect(boxOf(drawn.view)).toBe(box);
    expect(held.saves).toHaveLength(0);
    expect(editorRoot(drawn.view).getAttribute("data-node-edit-state")).toBe("ready");

    act(() => {
      box.dispatchEvent(new Event("compositionend", { bubbles: true }));
    });
    expect(held.saves.map((save) => save.write)).toEqual([
      { content: `${TARGET.read}あ`, revision: "r1" },
    ]);
    expect(document.activeElement).toBe(box);
  });

  test("node-edit/open-refused (NE-10): a refused read keeps the row's words, says why and opens nothing; a later open reads only that node", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const before = drawn.neighbours();
    await enterByKey(user, drawn);
    await answer(held.reads[0], { kind: "refused", reason: "You may not read this text." });
    expect(editables()).toEqual([]);
    expect(wordsOf(drawn)).toContain(TARGET.drawn);
    expect(statusOf(drawn.view)).toBe(
      `${NODE_EDITOR_WORDS.open_refused} You may not read this text.`
    );
    expect(editorRoot(drawn.view).getAttribute("data-node-edit-state")).toBe("open-refused");
    expect(held.saves).toHaveLength(0);
    expect(drawn.neighbours()).toEqual(before);

    await enterByKey(user, drawn);
    expect(held.reads.map((read) => read.nodeId)).toEqual([TARGET.id, TARGET.id]);
    await answer(held.reads[1], FIRST_READ);
    expect(boxOf(drawn.view).textContent).toBe(TARGET.read);
  });

  test("a read whose promise rejects keeps the row read-only with the error's words", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    await enterByKey(user, drawn);
    await fail(held.reads[0], new Error("Dispatch could not be reached."));
    expect(editables()).toEqual([]);
    expect(statusOf(drawn.view)).toBe(
      `${NODE_EDITOR_WORDS.open_refused} Dispatch could not be reached.`
    );
  });

  test("Enter in the box is a line break in the node's text, saved as the reader's edit", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const box = await openBox(user, drawn, held);
    await user.keyboard("{Enter}");
    expect(box.textContent).toBe(`${TARGET.read}\n`);
    expect(caretIn(box)).toBe(TARGET.read.length + 1);
    await user.keyboard("x");
    expect(box.textContent).toBe(`${TARGET.read}\nx`);
    expect(box.children).toHaveLength(0);
    expect(held.saves.at(0)?.write).toEqual({ content: `${TARGET.read}\n`, revision: "r1" });
  });
});
