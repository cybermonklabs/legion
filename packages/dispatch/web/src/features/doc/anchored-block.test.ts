import { beforeAll, expect, test } from "bun:test";
import {
  type AnchoredBlockHost,
  AnchoredBlockView,
  type NodeViewConstructor,
} from "@legion/proof-editor";
import {
  type EditorView,
  type NodeView,
  type ProseMirrorNode,
  Schema,
} from "@legion/proof-editor/testing";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installTypedBlocks, type TypedBlockTables } from "./ask-block";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The plain blocks of a document, drawn the way the Proof schema draws them: each stamps its own
 *  `data-block-id`, which is what the node view below has to reproduce. A GFM table is blocks
 *  too: the table, its rows and its cells. */
const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: {
      attrs: { blockId: { default: null } },
      content: "inline*",
      group: "block",
      toDOM: (node) => ["p", { "data-block-id": node.attrs.blockId }, 0],
    },
    heading: {
      attrs: { blockId: { default: null }, level: { default: 1 } },
      content: "inline*",
      group: "block",
      toDOM: (node) => [`h${node.attrs.level}`, { "data-block-id": node.attrs.blockId }, 0],
    },
    table: {
      attrs: { blockId: { default: null } },
      content: "table_header_row table_row*",
      group: "block",
      toDOM: (node) => ["table", { "data-block-id": node.attrs.blockId }, ["tbody", 0]],
    },
    table_header_row: { content: "table_header+", toDOM: () => ["tr", 0] },
    table_row: { content: "table_cell+", toDOM: () => ["tr", 0] },
    table_header: { content: "paragraph", toDOM: () => ["th", 0] },
    table_cell: { content: "paragraph", toDOM: () => ["td", 0] },
    text: { group: "inline" },
  },
});

function paragraph(blockId: string, text: string): ProseMirrorNode {
  return schema.node("paragraph", { blockId }, [schema.text(text)]);
}

function table(blockId: string): ProseMirrorNode {
  return schema.node("table", { blockId }, [
    schema.node("table_header_row", null, [
      schema.node("table_header", null, [paragraph(`${blockId}-h`, "Name")]),
    ]),
    schema.node("table_row", null, [
      schema.node("table_cell", null, [paragraph(`${blockId}-c`, "apple")]),
    ]),
  ]);
}

/** A stand-in for a view of the table frames (`@legion/proof-editor`'s `tableFrameNodeViews`),
 *  which records what is asked of it. */
interface FrameView extends NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement;
  readonly calls: string[];
}

/** Stand-ins for the table frames' views: each draws a frame holding the body its content goes
 *  in, and answers what it is asked by what its frame holds, as the real views do. */
function frameViews() {
  const made: FrameView[] = [];
  const frameView = (): FrameView => {
    const dom = document.createElement("div");
    dom.setAttribute("data-markdown-table-frame", "");
    const contentDOM = document.createElement("tbody");
    dom.append(contentDOM);
    const calls: string[] = [];
    const view: FrameView = {
      calls,
      contentDOM,
      destroy: () => {
        calls.push("destroy");
      },
      dom,
      ignoreMutation: (mutation) => {
        calls.push("ignoreMutation");
        return !contentDOM.contains(mutation.target);
      },
      stopEvent: (event) => {
        calls.push("stopEvent");
        return !(event.target instanceof Node && contentDOM.contains(event.target));
      },
      update: () => {
        calls.push("update");
        return true;
      },
    };
    made.push(view);
    return view;
  };
  const table: NodeViewConstructor = () => frameView();
  const tableHeader: NodeViewConstructor = () => frameView();
  return { made, views: { table, table_header: tableHeader } };
}

/** Installs the typed blocks on a stand-in for the editor's view - the one seam `installTypedBlocks`
 *  needs - and answers the node views it registered and the host slots it published. */
function install(
  anchoredBlockId: string | undefined,
  tables: TypedBlockTables = { views: frameViews().views }
) {
  const dom = document.createElement("div");
  const props: { nodeViews?: Record<string, NodeViewConstructor> } = {};
  const hosts: (AnchoredBlockHost | undefined)[] = [];
  // A stand-in for the editor's view: `installTypedBlocks` reads its DOM, its props and its
  // schema, and writes its props back. Nothing of ProseMirror's own behaviour is under test here.
  const view = {
    dom,
    props,
    setProps: (next: Record<string, unknown>) => Object.assign(props, next),
    state: { schema },
  } as unknown as EditorView;
  installTypedBlocks(
    view,
    { types: [], version: 1 },
    () => {},
    () => () => {},
    anchoredBlockId === undefined
      ? undefined
      : { blockId: anchoredBlockId, onHostChange: (host) => hosts.push(host) },
    undefined,
    undefined,
    tables
  );
  const nodeViews = props.nodeViews ?? {};
  /** The view the map's constructor for `type` draws `node` with, as ProseMirror calls it. */
  const draw = (type: string, node: ProseMirrorNode): NodeView => {
    const construct = nodeViews[type];
    if (construct === undefined) throw new Error(`no ${type} node view was installed`);
    return construct(node, view, () => 0, [], null as never);
  };
  return { draw, hosts, nodeViews, view };
}

test("no anchored block leaves every plain block without a node view of its own", () => {
  const { nodeViews } = install(undefined);
  // The table frames' views join the map, so nothing that follows in it takes their place.
  expect(Object.keys(nodeViews).sort()).toEqual(["ask", "image", "table", "table_header"]);
});

test("the anchored block's node view draws the block and a slot a thread portals into", () => {
  const { draw, hosts, nodeViews } = install("b-2");
  // Every plain block type of the schema takes the view; `doc` and `text` are no blocks of a
  // document, and a table's own types keep the frame's views or ProseMirror's.
  expect(Object.keys(nodeViews).sort()).toEqual([
    "ask",
    "heading",
    "image",
    "paragraph",
    "table",
    "table_header",
  ]);
  const construct = (node: ProseMirrorNode) => draw("paragraph", node);

  // A block that is not the anchored one is drawn by its own spec and nothing else.
  const other = construct(paragraph("b-1", "Before"));
  expect(other.dom.nodeName).toBe("P");
  expect((other.dom as HTMLElement).getAttribute("data-block-id")).toBe("b-1");
  expect(hosts).toEqual([]);

  const anchored = construct(paragraph("b-2", "The anchored words"));
  const frame = anchored.dom as HTMLElement;
  expect(frame.dataset.dispatchThreadAnchor).toBe("b-2");
  // The block itself is still drawn by its own spec, with its id, and the slot follows it.
  const block = frame.firstElementChild;
  expect(block?.nodeName).toBe("P");
  expect(block?.getAttribute("data-block-id")).toBe("b-2");
  expect(anchored.contentDOM).toBe(block as HTMLElement);
  const slot = frame.lastElementChild as HTMLElement;
  expect(slot.dataset.dispatchThreadSlot).toBe("b-2");
  expect(slot.getAttribute("contenteditable")).toBe("false");
  expect(hosts).toEqual([{ blockId: "b-2", key: expect.any(Number), slot }]);

  // ProseMirror never reads the slot back as an edit, and the composer's keystrokes stay in it.
  const inSlot = document.createElement("textarea");
  slot.append(inSlot);
  expect(anchored.ignoreMutation?.({ target: inSlot, type: "childList" } as never)).toBe(true);
  expect(anchored.ignoreMutation?.({ target: block as Node, type: "childList" } as never)).toBe(
    false
  );
  expect(anchored.stopEvent?.({ target: inSlot } as never)).toBe(true);
  expect(anchored.stopEvent?.({ target: block as Node } as never)).toBe(false);

  // The block's own text changing keeps the slot, and the portal in it, mounted.
  expect(
    anchored.update?.(paragraph("b-2", "The anchored words, reworded"), [], null as never)
  ).toBe(true);
  // A changed id is another block, which ProseMirror redraws.
  expect(anchored.update?.(paragraph("b-3", "Elsewhere"), [], null as never)).toBe(false);

  anchored.destroy?.();
  expect(hosts.at(-1)).toBeUndefined();
});

test("with an anchored block, a table and its header cells keep the views of its frame", () => {
  const { made, views } = frameViews();
  const { draw, hosts, nodeViews } = install("b-2", { views });
  expect(nodeViews.table_header).toBe(views.table_header);
  // A table the thread is not anchored to is the frame's view and nothing else.
  const other = draw("table", table("t-1"));
  expect(other).toBe(made.at(-1) as NodeView);
  expect(hosts).toEqual([]);
  // A table's rows and cells keep ProseMirror's own views, and a paragraph in a cell is a plain
  // block, which takes the anchored block's view.
  for (const type of ["table_header_row", "table_row", "table_cell"]) {
    expect(nodeViews[type], type).toBeUndefined();
  }
  const inCell = draw("paragraph", paragraph("b-2", "apple"));
  expect((inCell.dom as HTMLElement).dataset.dispatchThreadAnchor).toBe("b-2");
});

test("an anchored table draws its thread's slot after its frame, and the frame's view answers the rest", () => {
  const { made, views } = frameViews();
  const { draw, hosts } = install("t-2", { views });
  const anchored = draw("table", table("t-2"));
  const framed = made.at(-1);
  if (framed === undefined) throw new Error("the table's frame view was not drawn");
  const anchor = anchored.dom as HTMLElement;
  expect(anchor.dataset.dispatchThreadAnchor).toBe("t-2");
  expect(anchor.firstElementChild).toBe(framed.dom);
  const slot = anchor.lastElementChild as HTMLElement;
  expect(slot.dataset.dispatchThreadSlot).toBe("t-2");
  expect(slot.getAttribute("contenteditable")).toBe("false");
  expect(anchored.contentDOM).toBe(framed.contentDOM);
  expect(hosts).toEqual([{ blockId: "t-2", key: expect.any(Number), slot }]);

  // The slot is the thread's: ProseMirror reads nothing of it, and its keys stay in it.
  const inSlot = document.createElement("textarea");
  slot.append(inSlot);
  expect(anchored.ignoreMutation?.({ target: inSlot, type: "childList" } as never)).toBe(true);
  expect(anchored.stopEvent?.({ target: inSlot } as never)).toBe(true);
  expect(framed.calls).toEqual([]);

  // Everything else is the frame view's: a mutation of its rows is read, a press in its bar kept.
  const row = document.createElement("tr");
  framed.contentDOM.append(row);
  expect(anchored.ignoreMutation?.({ target: row, type: "childList" } as never)).toBe(false);
  const bar = document.createElement("div");
  framed.dom.prepend(bar);
  expect(anchored.stopEvent?.({ target: bar } as never)).toBe(true);
  expect(anchored.update?.(table("t-2"), [], null as never)).toBe(true);
  // A table under another id is another block, which ProseMirror redraws.
  expect(anchored.update?.(table("t-3"), [], null as never)).toBe(false);
  expect(framed.calls).toEqual(["ignoreMutation", "stopEvent", "update"]);

  anchored.destroy?.();
  expect(framed.calls.at(-1)).toBe("destroy");
  expect(hosts.at(-1)).toBeUndefined();
});

/** The two anchored views, which publish their hosts to one registry: a plain block's
 *  (`AnchoredBlockView`) and a table's (`AnchoredTableView`). */
type AnchoredKind = "paragraph" | "table";

/** The anchored view of a block of `kind` under `blockId`, drawn as ProseMirror draws it. */
function drawAnchored(
  draw: (type: string, node: ProseMirrorNode) => NodeView,
  kind: AnchoredKind,
  blockId: string
): NodeView {
  return kind === "table"
    ? draw("table", table(blockId))
    : draw("paragraph", paragraph(blockId, "The anchored words"));
}

/** Draws one anchored view of `kind` in an editor of its own and destroys it, answering the key
 *  its host was published under. */
function spendKey(kind: AnchoredKind): number {
  const { draw, hosts } = install("b-2");
  const view = drawAnchored(draw, kind, "b-2");
  const key = hosts.at(-1)?.key;
  view.destroy?.();
  if (key === undefined) throw new Error(`the anchored ${kind} published no host`);
  return key;
}

/**
 * Independent key counters can start at different values after earlier tests run.
 * Draw and destroy views until their next keys would collide under independent allocation.
 * With that collision, destroying the old view removes the replacement's host.
 * Shared allocation gives the replacement a different key.
 * The rows assert the published slot, never a numerical key.
 */
function alignKeyCounts(older: AnchoredKind, newer: AnchoredKind): void {
  const olderKey = spendKey(older);
  const newerKey = spendKey(newer);
  for (let key = olderKey; key < newerKey; key++) spendKey(older);
  for (let key = newerKey; key < olderKey; key++) spendKey(newer);
}

for (const [older, newer] of [
  ["paragraph", "table"],
  ["table", "paragraph"],
] as const) {
  test(`an anchored ${newer} mounted before the anchored ${older} it replaces is destroyed keeps the thread's slot`, () => {
    alignKeyCounts(older, newer);
    const { draw, hosts } = install("b-2");
    const old = drawAnchored(draw, older, "b-2");
    // A redraw mounts the block's next view before it destroys the last (`publishAnchored`).
    const replacement = drawAnchored(draw, newer, "b-2");
    const slot = (replacement.dom as HTMLElement).lastElementChild as HTMLElement;
    expect(slot.dataset.dispatchThreadSlot).toBe("b-2");
    expect(hosts.at(-1)?.slot).toBe(slot);

    // The older view's destroy leaves the thread in the newer view's slot.
    old.destroy?.();
    expect(hosts.at(-1)?.slot).toBe(slot);
    expect(hosts.at(-1)?.blockId).toBe("b-2");

    // Once the last view goes, no slot is left.
    replacement.destroy?.();
    expect(hosts.at(-1)).toBeUndefined();
  });
}

test("attributes on a wrapper strictly between an anchored block's root and content hole are not ignored", () => {
  const nestedSchema = new Schema({
    nodes: {
      doc: { content: "block+" },
      paragraph: {
        attrs: { blockId: { default: null } },
        content: "inline*",
        group: "block",
        toDOM: (node) => ["div", { "data-block-id": node.attrs.blockId }, ["p", 0]],
      },
      text: { group: "inline" },
    },
  });
  const view = new AnchoredBlockView(
    nestedSchema.node("paragraph", { blockId: "b-2" }, [nestedSchema.text("Words.")]),
    document,
    "b-2",
    new Map<number, AnchoredBlockHost>(),
    () => {}
  );
  const wrapper = view.dom.firstElementChild;
  const content = view.contentDOM;
  if (wrapper === null || content === undefined) {
    throw new Error("the anchored view has no wrapper or content hole");
  }
  expect(wrapper).not.toBe(view.dom);
  expect(wrapper).not.toBe(content);
  expect(view.dom.contains(wrapper)).toBe(true);
  expect(wrapper.contains(content)).toBe(true);
  expect(view.ignoreMutation({ target: wrapper, type: "attributes" } as never)).toBe(false);
  view.destroy();
});
