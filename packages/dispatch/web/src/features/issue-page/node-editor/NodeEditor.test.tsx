import { afterEach, beforeAll, describe, expect, mock, test } from "bun:test";
import type { DocumentJSON, EditorView, ProofEditorConstruction } from "@legion/proof-editor";
import { createHeadlessProof, type HeadlessProofEditor } from "@legion/proof-editor/headless";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";

import { NodeEditor } from "./NodeEditor";
import { nodeEditorSession } from "./node-editor-session";
import {
  canEditNodeInPlace,
  NODE_EDITOR_WORDS,
  type NodeEditorTransport,
  type NodeReadAnswer,
  type NodeSaveAnswer,
  type NodeText,
  type OwnerMode,
  sessionOf,
} from "./node-editor-state";
import { createRichNodeEditor, type RichNodeEditor, type RichSnapshot } from "./rich-node-editor";

const ABOVE = "Alder neighbour words.";
const TARGET = "TREE-1/spec#b-target";
const BELOW = "Cedar neighbour words.";
const DRAWN = "Birch drawn words.";
const TOKEN = 'W/"node:r1/+opaque="';
const FIRST_READ: NodeReadAnswer = {
  kind: "read",
  content: "Birch canonical words.",
  revision: TOKEN,
};

let parser: HeadlessProofEditor;
let rich: DocumentJSON;
beforeAll(async () => {
  parser = await createHeadlessProof({ blockId: () => "b-rich" });
  rich = parser
    .parseMarkdown(
      "Birch **bold** *italic* `code` [reference](dispatch://TREE-1/spec#b-other) " +
        "![atom](https://example.test/picture.png) end."
    )
    .toJSON() as DocumentJSON;
});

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

interface HeldTransport {
  readonly transport: NodeEditorTransport;
  readonly reads: ReadCall[];
  readonly saves: SaveCall[];
  readonly listeners: ReadonlySet<(change: NodeText) => void>;
  remote(change: NodeText): void;
}

const views = new WeakMap<HTMLElement, EditorView>();

function heldTransport(): HeldTransport {
  const reads: ReadCall[] = [];
  const saves: SaveCall[] = [];
  const listeners = new Set<(change: NodeText) => void>();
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
    subscribeRemote(nodeId, listener) {
      expect(nodeId).toBe(TARGET);
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
  // Observe the real mount at the existing session boundary; never replace Proof or its view.
  const store = nodeEditorSession(TARGET, transport);
  const attach = store.attach;
  store.attach = (editor) => {
    views.set(editor.view.dom, editor.view);
    attach(editor);
  };
  return {
    transport,
    reads,
    saves,
    listeners,
    remote(change: NodeText) {
      act(() => {
        for (const listener of listeners) listener(change);
      });
    },
  };
}

async function answer<T>(call: { readonly answer: Held<T> } | undefined, value: NoInfer<T>) {
  if (call === undefined) throw new Error("No native call is waiting for an answer.");
  await act(async () => {
    call.answer.resolve(value);
    await call.answer.promise;
  });
}

interface Facts {
  readonly ownerMode: OwnerMode;
  readonly transport: NodeEditorTransport | undefined;
  readonly readOnly?: boolean;
  readonly protectedContent?: boolean;
  readonly isClosed?: boolean;
}

function Outline({
  facts,
  heard,
  returned,
}: {
  readonly facts: Facts;
  readonly heard: string[];
  readonly returned: () => void;
}): ReactNode {
  const target = useRef<HTMLDivElement | null>(null);
  return (
    <div
      aria-label="Outline"
      onKeyDown={(event) => heard.push(event.key)}
      role="tree"
      tabIndex={-1}
    >
      <div data-neighbour="above" data-node-row="" role="treeitem" tabIndex={-1}>
        {ABOVE}
      </div>
      <div data-node-id={TARGET} data-node-row="" ref={target} role="treeitem" tabIndex={0}>
        <NodeEditor
          {...facts}
          nodeId={TARGET}
          onReturnToRow={() => {
            returned();
            target.current?.focus();
          }}
        >
          {DRAWN}
        </NodeEditor>
      </div>
      <div data-neighbour="below" data-node-row="" role="treeitem" tabIndex={-1}>
        {BELOW}
      </div>
    </div>
  );
}

interface DrawnOutline {
  readonly view: RenderResult;
  readonly row: HTMLElement;
  readonly root: HTMLElement;
  readonly status: HTMLElement;
  readonly heard: string[];
  readonly returned: () => void;
  message(): string;
  neighbours(): readonly string[];
}

function drawOutline(facts: Facts): DrawnOutline {
  const heard: string[] = [];
  const returned = mock(() => {});
  const view = render(<Outline facts={facts} heard={heard} returned={returned} />);
  const row = view.container.querySelector<HTMLElement>(
    `[data-node-row][data-node-id="${TARGET}"]`
  );
  const root = view.container.querySelector<HTMLElement>("[data-node-editor]");
  const status = root?.querySelector<HTMLElement>('[data-node-status][role="status"]');
  if (row === null || root === null || status == null) throw new Error("The node row is missing.");
  return {
    view,
    row,
    root,
    status,
    heard,
    returned,
    message: () => status.querySelector("[data-node-editor-message]")?.textContent ?? "",
    neighbours: () =>
      [...view.container.querySelectorAll("[data-neighbour]")].map((element) => element.outerHTML),
  };
}

/** Same public DOM observation as redesign/node-editor.ts: no fake contenteditable model. */
function documentOf(box: HTMLElement): DocumentJSON {
  const description = (
    box as HTMLElement & {
      pmViewDesc?: { node?: { toJSON(): DocumentJSON } };
    }
  ).pmViewDesc;
  if (description?.node === undefined) throw new Error("The editor has no ProseMirror document.");
  return description.node.toJSON();
}

function caretIn(box: HTMLElement): number {
  const selection = document.getSelection();
  if (!selection?.focusNode || !box.contains(selection.focusNode)) {
    throw new Error("The caret is outside the node editor.");
  }
  const range = document.createRange();
  range.selectNodeContents(box);
  range.setEnd(selection.focusNode, selection.focusOffset);
  return range.toString().length;
}

/** Exercise the view's text-input handlers, as proof-editor's own happy-dom tests do.
 * The DOM does not implement the browser's default editing action for synthetic keypresses. */
function typeIn(box: HTMLElement, text: string): void {
  const view = views.get(box);
  if (view === undefined) throw new Error("No real ProseMirror view was attached.");
  act(() => {
    for (const letter of text) {
      const { from, to } = view.state.selection;
      const fallback = () => view.state.tr.insertText(letter);
      if (!view.someProp("handleTextInput", (handle) => handle(view, from, to, letter, fallback))) {
        view.dispatch(fallback());
      }
    }
  });
}

async function enter(row: HTMLElement) {
  act(() => row.focus());
  await userEvent.setup().keyboard("{Enter}");
}

async function openBox(
  drawn: DrawnOutline,
  held: HeldTransport,
  read: NodeReadAnswer = FIRST_READ
): Promise<HTMLElement> {
  await enter(drawn.row);
  await answer(held.reads.at(-1), read);
  const box = await within(drawn.root).findByRole("textbox", { name: NODE_EDITOR_WORDS.box });
  await waitFor(() => expect(document.activeElement).toBe(box));
  return box;
}

const cleanups: (() => Promise<void>)[] = [];
afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup();
});

async function standalone(content: NodeText["content"] = rich) {
  const root = document.body.appendChild(document.createElement("div"));
  root.dataset.nodeEditor = "";
  const changes: RichSnapshot[] = [];
  const construction = mock((built: ProofEditorConstruction) => {
    expect(built.view.dom.isContentEditable).toBe(false);
  });
  const editor = await createRichNodeEditor(root, {
    content,
    draft: null,
    onBlur: () => {},
    onChange: (snapshot) => changes.push(snapshot),
    onCompositionEnd: () => {},
    onConstructed: construction,
    onKeyDown: () => false,
  });
  editor.setEditable(true);
  editor.focus("end");
  cleanups.push(async () => {
    await editor.destroy();
    expect(editor.view.isDestroyed).toBe(true);
    expect(root.querySelector('[contenteditable="true"]')).toBeNull();
    root.remove();
  });
  expect(construction).toHaveBeenCalledTimes(1);
  return { root, editor, changes, box: editor.view.dom };
}

function insert(view: EditorView, text: string) {
  act(() => view.dispatch(view.state.tr.insertText(text)));
}

function press(view: EditorView, key: string, modifiers: KeyboardEventInit = {}) {
  act(() =>
    view.dispatchEvent(
      new KeyboardEvent("keydown", {
        bubbles: true,
        cancelable: true,
        key,
        ...modifiers,
      })
    )
  );
}

describe("real single-node rich content", () => {
  test("a construction closed during mounting destroys its real view", async () => {
    const root = document.body.appendChild(document.createElement("div"));
    let construction: ProofEditorConstruction | undefined;
    try {
      await expect(
        createRichNodeEditor(root, {
          content: rich,
          draft: null,
          onBlur: () => {},
          onChange: () => {},
          onCompositionEnd: () => {},
          onConstructed: (built) => {
            construction = built;
            void built.destroy();
          },
          onKeyDown: () => false,
        })
      ).rejects.toThrow("closed");
      expect(construction?.view.isDestroyed).toBe(true);
      expect(root.querySelector('[contenteditable="true"]')).toBeNull();
    } finally {
      await construction?.destroy();
      root.remove();
    }
  });

  test("NE-02: pmViewDesc holds the canonical marks, reference link, and image atom", async () => {
    const { box, editor, changes } = await standalone();
    expect(documentOf(box)).toEqual(rich);
    expect(box.querySelector("strong")?.textContent).toBe("bold");
    expect(box.querySelector("em")?.textContent).toBe("italic");
    expect(box.querySelector("code")?.textContent).toBe("code");
    expect(box.querySelector("a")?.getAttribute("data-dispatch-href")).toBe(
      "dispatch://TREE-1/spec#b-other"
    );
    expect(box.querySelector("a")?.getAttribute("href")).toBe("");
    expect(box.querySelector("img")?.getAttribute("src")).toBe("https://example.test/picture.png");
    expect(changes).toEqual([]);
    insert(editor.view, " own");
    const saved = changes.at(-1)?.document;
    expect(JSON.stringify(saved)).toContain('"marks"');
    expect(JSON.stringify(saved)).toContain('"type":"image"');
    expect(JSON.stringify(saved)).toContain("dispatch://TREE-1/spec#b-other");
    expect(box.textContent).not.toContain(ABOVE);
    expect(box.textContent).not.toContain(BELOW);
  });

  test("Markdown and ordinary text use the same rich schema without flattening", async () => {
    const marked = await standalone("**Bold** and *italic* with `code`.");
    expect(marked.box.querySelector("strong")?.textContent).toBe("Bold");
    insert(marked.editor.view, " own");
    expect(marked.editor.snapshot().content).toContain("**Bold**");
    const plain = await standalone("Ordinary words.");
    expect(plain.box.textContent).toBe("Ordinary words.");
  });

  test("Shift+Enter inserts a hard break, and rich HTML paste keeps marks and atoms", async () => {
    const { editor, box } = await standalone();
    press(editor.view, "Enter", { shiftKey: true, keyCode: 13 });
    expect(box.querySelector("br")).not.toBeNull();
    expect(JSON.stringify(documentOf(box))).toContain('"type":"hardbreak"');
    act(() => {
      editor.view.pasteHTML(
        "<p><strong>Pasted bold</strong> <em>italic</em> <code>code</code> " +
          '<a href="https://example.test/ref">link</a>' +
          '<img src="https://example.test/paste.png" alt="paste atom"></p>'
      );
    });
    expect(box.querySelectorAll("strong").length).toBeGreaterThan(1);
    expect(JSON.stringify(documentOf(box))).toContain("Pasted bold");
    expect(JSON.stringify(documentOf(box))).toContain("https://example.test/paste.png");
    expect(JSON.stringify(documentOf(box))).toContain("https://example.test/ref");
  });

  test("NE-05: local Undo/Redo maps through remote rich edits and cannot touch another node", async () => {
    const own = await standalone();
    const neighbour = await standalone("Other node.");
    const neighbourBefore = documentOf(neighbour.box);
    const base = own.editor.snapshot().document;
    insert(own.editor.view, " Cedar own edit.");
    const remote = own.editor.parse(base);
    const first = remote.firstChild;
    if (first === null) throw new Error("The rich fixture has no paragraph.");
    const prefix = own.editor.view.state.schema.text("Dune remote edit. ");
    const latest = remote.copy(
      remote.content.replaceChild(0, first.copy(first.content.addToStart(prefix)))
    );
    const merged = own.editor.merge(base, latest.toJSON() as DocumentJSON);
    expect(merged).not.toBeNull();
    expect(own.box.textContent).toContain("Dune remote edit.");
    expect(own.box.textContent).toContain("Cedar own edit.");
    press(own.editor.view, "z", { ctrlKey: true, keyCode: 90 });
    expect(own.box.textContent).toContain("Dune remote edit.");
    expect(own.box.textContent).not.toContain("Cedar own edit.");
    expect(own.box.querySelector("strong")?.textContent).toBe("bold");
    expect(own.box.querySelector("img")).not.toBeNull();
    press(own.editor.view, "Z", { ctrlKey: true, keyCode: 90, shiftKey: true });
    expect(own.box.textContent).toContain("Cedar own edit.");
    expect(documentOf(neighbour.box)).toEqual(neighbourBefore);
  });

  test("NE-03: pointer offsets before and after a labelled atom become ProseMirror boundaries", async () => {
    const tree = parser.parseMarkdown("Before <span> after").toJSON() as DocumentJSON;
    const { editor, box } = await standalone(tree);
    const atom = box.querySelector("span[data-type], span");
    if (atom === null) throw new Error("The fixture's inline HTML atom was not drawn.");
    const range = document.createRange();
    range.selectNodeContents(box);
    range.setEndBefore(atom);
    const before = range.toString().length;
    const after = before + (atom.textContent?.length ?? 0);
    editor.focus(before);
    expect(caretIn(box)).toBe(before);
    editor.focus(after);
    expect(caretIn(box)).toBe(after);
  });
});

describe("NE: node sessions and reserved row layout", () => {
  test("a remote snapshot cannot replace a refused write's Retry precondition", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const box = await openBox(drawn, held, { kind: "read", content: rich, revision: TOKEN });
    typeIn(box, " own");
    const first = rich.content?.[0];
    if (first === undefined) throw new Error("The rich fixture has no paragraph.");
    held.remote({
      content: {
        ...rich,
        content: [
          {
            ...first,
            content: [{ type: "text", text: "Remote. " }, ...(first.content ?? [])],
          },
        ],
      },
      revision: "remote-r2",
    });
    await answer(held.saves[0], { kind: "conflict", reason: "The original write was refused." });
    expect(drawn.root.dataset.persistedRevision).toBe("remote-r2");
    await userEvent.setup().click(
      within(drawn.status).getByRole("button", { name: NODE_EDITOR_WORDS.retry })
    );
    expect(held.saves[1]?.write.revision).toBe(TOKEN);
    expect(held.reads).toHaveLength(1);
    expect(box.textContent).toContain("Remote.");
    expect(box.textContent).toContain("own");
  });

  test("NE-03: selecting words opens nothing; a pointer caret enters at that offset", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const user = userEvent.setup();
    const words = drawn.root.querySelector<HTMLElement>("[data-node-editor-words]");
    if (words === null) throw new Error("The row has no drawn words.");
    await user.pointer([
      { keys: "[MouseLeft>]", target: words, offset: 0 },
      { target: words, offset: 5 },
      { keys: "[/MouseLeft]", target: words, offset: 5 },
    ]);
    expect(held.reads).toHaveLength(0);
    await user.pointer({ keys: "[MouseLeft]", target: words, offset: 5 });
    await answer(held.reads[0], FIRST_READ);
    const box = await within(drawn.root).findByRole("textbox", { name: NODE_EDITOR_WORDS.box });
    await waitFor(() => expect(document.activeElement).toBe(box));
    expect(caretIn(box)).toBe(5);
  });

  test("NE-05: the subscribed remote snapshot maps local Undo onto its acknowledged revision", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const box = await openBox(drawn, held, { kind: "read", content: rich, revision: TOKEN });
    typeIn(box, " Cedar own edit.");
    await answer(held.saves[0], { kind: "saved", revision: "r2" });
    await answer(held.saves[1], { kind: "saved", revision: "r3" });
    const saved = documentOf(box);
    const first = saved.content?.[0];
    if (first === undefined) throw new Error("The rich fixture has no paragraph.");
    const latest: DocumentJSON = {
      ...saved,
      content: [
        {
          ...first,
          content: [{ type: "text", text: "Dune remote edit. " }, ...(first.content ?? [])],
        },
      ],
    };
    held.remote({ content: latest, revision: "r4" });
    expect(box.textContent).toContain("Dune remote edit.");
    expect(box.textContent).toContain("Cedar own edit.");
    await userEvent.setup().keyboard("{Control>}z{/Control}");
    expect(box.textContent).not.toContain("Cedar own edit.");
    expect(box.textContent).toContain("Dune remote edit.");
    expect(held.saves.at(-1)?.write.revision).toBe("r4");
    expect(JSON.stringify(held.saves.at(-1)?.write.content)).toContain('"type":"image"');
    expect(box.querySelector("strong")?.textContent).toBe("bold");
  });

  test("an explicit merge reads the latest revision, unlike Retry", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const box = await openBox(drawn, held, { kind: "read", content: rich, revision: TOKEN });
    typeIn(box, " Elm");
    await answer(held.saves[0], { kind: "conflict", reason: "Changed by another reader." });
    await userEvent.setup().click(
      within(drawn.status).getByRole("button", { name: NODE_EDITOR_WORDS.merge })
    );
    expect(drawn.message()).toBe(NODE_EDITOR_WORDS.merging);
    const first = rich.content?.[0];
    if (first === undefined) throw new Error("The rich fixture has no paragraph.");
    await answer(held.reads[1], {
      kind: "read",
      content: {
        ...rich,
        content: [
          {
            ...first,
            content: [{ type: "text", text: "Dune remote. " }, ...(first.content ?? [])],
          },
        ],
      },
      revision: "r5",
    });
    expect(box.textContent).toContain("Dune remote.");
    expect(box.textContent).toContain("Elm");
    expect(held.saves.at(-1)?.write.revision).toBe("r5");
    expect(drawn.message()).toBe(NODE_EDITOR_WORDS.saving);
  });

  test("NE-08: leaving a clean view releases its subscription and next entry reads again", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    await openBox(drawn, held);
    await userEvent.setup().keyboard("{Escape}");
    expect(document.activeElement).toBe(drawn.row);
    expect(held.listeners.size).toBe(0);
    expect(sessionOf(nodeEditorSession(TARGET, held.transport).getSnapshot())).toBeNull();
    await openBox(drawn, held);
    expect(held.reads).toHaveLength(2);
  });

  test("NE-10: a rejected canonical read keeps its actual error and sends no write", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    await enter(drawn.row);
    const read = held.reads[0];
    if (read === undefined) throw new Error("No native read was sent.");
    await act(async () => {
      read.answer.reject(new Error("Dispatch could not be reached."));
      await read.answer.promise.catch(() => undefined);
    });
    expect(drawn.message()).toContain("Dispatch could not be reached.");
    expect(drawn.root.querySelector('[contenteditable="true"]')).toBeNull();
    expect(held.saves).toHaveLength(0);
  });

  test("NE-01/02: entry waits for the native read, mounts only that rich node, and keeps D11 boxes", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const before = drawn.neighbours();
    const slot = drawn.status;
    const layout = slot.className;
    expect(slot.classList.contains("h-5")).toBe(true);
    expect(slot.classList.contains("min-h-5")).toBe(true);
    await enter(drawn.row);
    expect(held.reads.map((call) => call.nodeId)).toEqual([TARGET]);
    expect(drawn.message()).toBe(NODE_EDITOR_WORDS.loading);
    expect(drawn.root.querySelector('[contenteditable="true"]')).toBeNull();
    await answer(held.reads[0], { kind: "read", content: rich, revision: TOKEN });
    const box = await within(drawn.root).findByRole("textbox", { name: NODE_EDITOR_WORDS.box });
    await waitFor(() => expect(document.activeElement).toBe(box));
    expect(documentOf(box)).toEqual(rich);
    expect(document.querySelectorAll('[contenteditable="true"]')).toHaveLength(1);
    expect(drawn.root.querySelector("[data-staged-document], [data-document]")).toBeNull();
    expect(
      drawn.root.querySelector("[data-node-editor-host]")?.classList.contains("absolute")
    ).toBe(true);
    expect(
      drawn.root.querySelector("[data-node-editor-words]")?.classList.contains("invisible")
    ).toBe(true);
    expect(drawn.root.querySelector("[data-node-editor-words]")?.textContent).toBe(DRAWN);
    expect(drawn.status).toBe(slot);
    expect(slot.className).toBe(layout);
    expect(drawn.neighbours()).toEqual(before);
    expect(drawn.root.dataset.persistedRevision).toBe(TOKEN);
    typeIn(box, "!");
    expect(held.saves[0]?.nodeId).toBe(TARGET);
    expect(held.saves[0]?.write.revision).toBe(TOKEN);
    expect(JSON.stringify(held.saves[0]?.write.content)).toContain('"type":"image"');
  });

  test("NE-04/11: held writes never say Saved; each acknowledgment supplies the next revision", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const box = await openBox(drawn, held);
    const before = drawn.neighbours();
    typeIn(box, " Elm");
    expect(box.textContent).toContain("Elm");
    expect(held.saves).toHaveLength(1);
    expect(drawn.message()).toBe(NODE_EDITOR_WORDS.saving);
    expect(drawn.status.textContent).not.toContain("Saved");
    await act(async () => {
      await Promise.resolve();
    });
    expect(drawn.message()).toBe(NODE_EDITOR_WORDS.saving);
    await answer(held.saves[0], { kind: "saved", revision: "r2" });
    expect(held.saves).toHaveLength(2);
    expect(held.saves[1]?.write.revision).toBe("r2");
    expect(drawn.message()).toBe(NODE_EDITOR_WORDS.saving);
    await answer(held.saves[1], { kind: "saved", revision: "r3" });
    expect(drawn.message()).toBe(NODE_EDITOR_WORDS.saved);
    expect(drawn.status.textContent).toBe(NODE_EDITOR_WORDS.saved);
    expect(drawn.root.dataset.persistedRevision).toBe("r3");
    expect(drawn.neighbours()).toEqual(before);
    expect(drawn.status.classList.contains("h-5")).toBe(true);
  });

  test("NE-06: refusal and conflict keep rich drafts; Retry preserves the exact precondition", async () => {
    for (const kind of ["refused", "conflict"] as const) {
      const held = heldTransport();
      const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
      const box = await openBox(drawn, held, { kind: "read", content: rich, revision: TOKEN });
      const before = drawn.neighbours();
      typeIn(box, " Elm local words stay.");
      const draft = documentOf(box);
      await answer(held.saves[0], { kind, reason: "This text cannot be stored yet." });
      expect(documentOf(box)).toEqual(draft);
      expect(drawn.message()).toContain("This text cannot be stored yet.");
      expect(drawn.status.textContent).not.toContain("Saved");
      await userEvent
        .setup()
        .click(within(drawn.status).getByRole("button", { name: /^Retry$/ }));
      expect(held.saves).toHaveLength(2);
      expect(held.reads).toHaveLength(1);
      expect(held.saves[1]?.write).toEqual({ content: draft, revision: TOKEN });
      expect(drawn.neighbours()).toEqual(before);
      drawn.view.unmount();
    }
  });

  test("a rejected write exposes the actual reason and retains the draft", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const box = await openBox(drawn, held);
    typeIn(box, "!");
    const call = held.saves[0];
    if (call === undefined) throw new Error("The edit did not send a write.");
    await act(async () => {
      call.answer.reject(new Error("Dispatch could not be reached."));
      await call.answer.promise.catch(() => undefined);
    });
    expect(drawn.message()).toContain("Dispatch could not be reached.");
    expect(box.textContent).toContain("!");
  });

  test("NE-08: Escape closes before outer handlers and resumes a failed draft without another read", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const box = await openBox(drawn, held);
    typeIn(box, " Elm");
    await answer(held.saves[0], { kind: "refused", reason: "Paused." });
    const before = documentOf(box);
    drawn.heard.length = 0;
    await userEvent.setup().keyboard("{Escape}");
    expect(drawn.root.querySelector('[contenteditable="true"]')).toBeNull();
    expect(document.activeElement).toBe(drawn.row);
    expect(drawn.returned).toHaveBeenCalledTimes(1);
    expect(drawn.heard).toEqual([]);
    expect(drawn.message()).toContain("Paused.");
    await enter(drawn.row);
    const resumed = await within(drawn.root).findByRole("textbox", { name: NODE_EDITOR_WORDS.box });
    await waitFor(() => expect(document.activeElement).toBe(resumed));
    expect(documentOf(resumed)).toEqual(before);
    expect(held.reads).toHaveLength(1);
  });

  test("blur, navigation, and a late refusal retain a host/node-scoped draft", async () => {
    const held = heldTransport();
    const facts: Facts = { ownerMode: "node", transport: held.transport };
    const drawn = drawOutline(facts);
    const box = await openBox(drawn, held, { kind: "read", content: rich, revision: TOKEN });
    typeIn(box, " Elm");
    const draft = documentOf(box);
    act(() => drawn.row.focus());
    drawn.view.unmount();
    await answer(held.saves[0], { kind: "refused", reason: "Still paused." });
    const remounted = drawOutline(facts);
    await enter(remounted.row);
    const resumed = await within(remounted.root).findByRole("textbox", {
      name: NODE_EDITOR_WORDS.box,
    });
    await waitFor(() => expect(document.activeElement).toBe(resumed));
    expect(documentOf(resumed)).toEqual(draft);
    expect(remounted.message()).toContain("Still paused.");
    expect(held.reads).toHaveLength(1);
    expect(sessionOf(nodeEditorSession("another-node", held.transport).getSnapshot())).toBeNull();
    expect(
      sessionOf(nodeEditorSession(TARGET, heldTransport().transport).getSnapshot())
    ).toBeNull();
  });

  test("Cmd+Enter keeps a pending draft; Discard is unavailable until that write answers", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const box = await openBox(drawn, held);
    typeIn(box, "!");
    await userEvent.setup().keyboard("{Meta>}{Enter}{/Meta}");
    expect(document.activeElement).toBe(drawn.row);
    const discard = within(drawn.status).getByRole("button", { name: /^Discard$/ });
    expect(discard).toBeDisabled();
    await answer(held.saves[0], { kind: "refused", reason: "Paused." });
    expect(discard).not.toBeDisabled();
    await userEvent.setup().click(discard);
    expect(sessionOf(nodeEditorSession(TARGET, held.transport).getSnapshot())).toBeNull();
    expect(drawn.status.textContent).toBe("");
  });

  test("NE-09: composition updates remain local until composition ends, Enter included", async () => {
    const held = heldTransport();
    const store = nodeEditorSession(TARGET, held.transport);
    store.setEditable(true);
    store.enter("end");
    await answer(held.reads[0], { kind: "read", content: rich, revision: TOKEN });
    let construction: ProofEditorConstruction | undefined;
    const root = document.body.appendChild(document.createElement("div"));
    let editor: RichNodeEditor | undefined;
    try {
      editor = await createRichNodeEditor(root, {
        content: rich,
        draft: null,
        onBlur: () => {},
        onChange: store.change,
        onCompositionEnd: store.save,
        onConstructed: (built) => {
          construction = built;
        },
        onKeyDown: () => false,
      });
      const mounted = editor;
      store.attach(mounted);
      mounted.setEditable(true);
      mounted.focus("end");
      act(() => {
        mounted.view.dom.dispatchEvent(new Event("compositionstart", { bubbles: true }));
      });
      expect(mounted.view.composing).toBe(true);
      insert(mounted.view, "あ");
      press(mounted.view, "Enter", { isComposing: true, keyCode: 229 });
      expect(held.saves).toHaveLength(0);
      act(() => {
        mounted.view.dom.dispatchEvent(new Event("compositionend", { bubbles: true }));
      });
      await waitFor(() => expect(held.saves).toHaveLength(1));
      expect(JSON.stringify(held.saves[0]?.write.content)).toContain("あ");
    } finally {
      if (editor !== undefined) store.detach(editor);
      await (editor?.destroy() ?? construction?.destroy());
      root.remove();
    }
  });

  test("NE-10: a refused or failed canonical read opens no mutable view; later entry reads again", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    await enter(drawn.row);
    await answer(held.reads[0], { kind: "refused", reason: "You may not read this text." });
    expect(drawn.message()).toContain("You may not read this text.");
    expect(drawn.root.querySelector('[contenteditable="true"]')).toBeNull();
    expect(drawn.root.querySelector("[data-node-editor-words]")?.textContent).toBe(DRAWN);
    expect(held.saves).toHaveLength(0);
    await openBox(drawn, held);
    expect(held.reads).toHaveLength(2);
  });
});

describe("NE-07 and D5 read-only admission", () => {
  test("D5 keeps another real document editor editable beside a read-only body", async () => {
    const document = await standalone("Document words.");
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "document", transport: held.transport });
    await enter(drawn.row);
    expect(drawn.root.querySelector('[contenteditable="true"]')).toBeNull();
    expect(document.box.isContentEditable).toBe(true);
    insert(document.editor.view, " own");
    expect(document.box.textContent).toContain("Document words. own");
    expect(held.saves).toHaveLength(0);
  });

  test("document owners, missing transports, protected nodes, and closed issues never mount Proof", async () => {
    for (const facts of [
      { ownerMode: "document" as const },
      { ownerMode: "node" as const, transport: undefined },
      { ownerMode: "node" as const, readOnly: true },
      { ownerMode: "node" as const, protectedContent: true },
      { ownerMode: "node" as const, isClosed: true },
    ]) {
      const held = heldTransport();
      const input = { transport: held.transport, ...facts };
      const drawn = drawOutline(input);
      const before = drawn.neighbours();
      expect(canEditNodeInPlace(input).editable).toBe(false);
      await enter(drawn.row);
      expect(drawn.root.querySelector('[contenteditable="true"]')).toBeNull();
      expect(drawn.message()).toMatch(/read.only|protected|cannot edit/i);
      expect(held.reads).toHaveLength(0);
      expect(held.saves).toHaveLength(0);
      expect(drawn.neighbours()).toEqual(before);
      drawn.view.unmount();
    }
  });

  test("revoked access closes editing without deleting a refused draft", async () => {
    const held = heldTransport();
    const drawn = drawOutline({ ownerMode: "node", transport: held.transport });
    const box = await openBox(drawn, held);
    typeIn(box, "!");
    await answer(held.saves[0], { kind: "refused", reason: "Paused." });
    act(() => nodeEditorSession(TARGET, held.transport).setEditable(false));
    expect(
      sessionOf(nodeEditorSession(TARGET, held.transport).getSnapshot())?.document
    ).not.toBeNull();
    expect(nodeEditorSession(TARGET, held.transport).getSnapshot().mode).toBe("reading");
    expect(held.saves).toHaveLength(1);
  });
});
