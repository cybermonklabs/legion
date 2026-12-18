import { beforeAll, expect, mock, test } from "bun:test";
import {
  type AnchoredBlockHost,
  AnchoredNodeView,
  type NodeViewConstructor,
  SchemaBlockView,
} from "@legion/proof-editor";
import { mathCreatable } from "@legion/proof-editor/creatable";
import {
  type EditorView,
  type NodeView,
  type ProseMirrorNode,
  Schema,
  Y,
} from "@legion/proof-editor/testing";
import { until } from "@legion/test-fixtures/wait";
import type { BlockSchema } from "../../api/types";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installTypedBlocks } from "./ask-block";
import { createEditor } from "./editor";
import { compiledBlockSchema } from "./schema";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The plain blocks of a document, drawn the way the Proof schema draws them: each stamps its own
 *  `data-block-id`, which is what the node view below has to reproduce. */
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
    text: { group: "inline" },
  },
});

function paragraph(blockId: string, text: string): ProseMirrorNode {
  return schema.node("paragraph", { blockId }, [schema.text(text)]);
}

/** `schema` with a code block and a display formula, the two types whose plugin views the pane
 *  may keep. */
const pluginSchema = new Schema({
  nodes: schema.spec.nodes.append({
    code_block: {
      attrs: { blockId: { default: null }, language: { default: "" } },
      code: true,
      content: "text*",
      group: "block",
      toDOM: (node) => ["pre", { "data-block-id": node.attrs.blockId }, ["code", 0]],
    },
    math_block: {
      attrs: { blockId: { default: null } },
      code: true,
      content: "text*",
      group: "block",
      toDOM: (node) => ["div", { "data-block-id": node.attrs.blockId, "data-math": "block" }, 0],
    },
  }),
});

function formula(blockId: string, source: string): ProseMirrorNode {
  return pluginSchema.node("math_block", { blockId }, [pluginSchema.text(source)]);
}

/** The manifest of a build that creates math, as a staged build makes it (`compiledBlockSchema`). */
const creatingSchema: BlockSchema = {
  ...compiledBlockSchema,
  nodes: compiledBlockSchema.nodes?.map((node) =>
    node.name === "math_inline" || node.name === "math_block"
      ? { ...node, creatable_since: compiledBlockSchema.version }
      : node
  ),
};

/** Installs the typed blocks on a stand-in for the editor's view - the one seam `installTypedBlocks`
 *  needs - and answers the node views it registered and the host slots it published. The view's
 *  schema is `viewSchema`, and the editor's own views are `pluginNodeViews`. */
function install(
  anchoredBlockId: string | undefined,
  pluginNodeViews: Record<string, NodeViewConstructor> = {},
  {
    blockSchema = { types: [], version: 1 },
    viewSchema = schema,
  }: { blockSchema?: BlockSchema; viewSchema?: Schema } = {}
) {
  const dom = document.createElement("div");
  const props: { nodeViews?: Record<string, NodeViewConstructor> } = {};
  const hosts: (AnchoredBlockHost | undefined)[] = [];
  // A stand-in for the editor's view: `installTypedBlocks` reads its DOM, its props and its
  // schema, and writes its props back. Nothing of ProseMirror's own behaviour is under test here.
  const view = {
    dom,
    props,
    someProp: (
      name: "nodeViews",
      read: (views: NonNullable<typeof props.nodeViews>) => unknown
    ) => {
      for (const views of [props[name], pluginNodeViews]) {
        if (views === undefined) continue;
        const result = read(views);
        if (result) return result;
      }
      return undefined;
    },
    setProps: (next: Record<string, unknown>) => Object.assign(props, next),
    state: { schema: viewSchema },
  } as unknown as EditorView;
  installTypedBlocks(
    view,
    blockSchema,
    () => {},
    () => () => {},
    anchoredBlockId === undefined
      ? undefined
      : { blockId: anchoredBlockId, onHostChange: (host) => hosts.push(host) }
  );
  const nodeViews: Record<string, (node: ProseMirrorNode) => NodeView> = {};
  for (const [type, construct] of Object.entries(props.nodeViews ?? {})) {
    nodeViews[type] = (node) => construct(node, view, () => undefined, [], null as never);
  }
  return { hosts, nodeViews };
}

test("no anchored block leaves every plain block without a node view of its own", () => {
  const { nodeViews } = install(undefined);
  expect(Object.keys(nodeViews).sort()).toEqual(["ask", "image"]);
});

test("the anchored block's node view draws the block and a slot a thread portals into", () => {
  const { hosts, nodeViews } = install("b-2");
  // Every plain block type of the schema takes the view; `doc` and `text` are no blocks of a
  // document.
  expect(Object.keys(nodeViews).sort()).toEqual(["ask", "heading", "image", "paragraph"]);
  const construct = nodeViews.paragraph;
  if (construct === undefined) throw new Error("no paragraph node view was installed");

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

test("an anchored plugin node view keeps its DOM, hooks and published thread slot", () => {
  const dom = document.createElement("section");
  const contentDOM = document.createElement("p");
  dom.append(contentDOM);
  const update = mock<NonNullable<NodeView["update"]>>(() => true);
  const selectNode = mock(() => {});
  const deselectNode = mock(() => {});
  const setSelection = mock<NonNullable<NodeView["setSelection"]>>(() => {});
  const stopEvent = mock(() => false);
  const ignoreMutation = mock(() => false);
  const destroy = mock(() => {
    // The inner view is torn down before the host is removed from the registry.
    expect(hosts.at(-1)).toBeDefined();
  });
  const inner: NodeView = {
    contentDOM,
    deselectNode,
    destroy,
    dom,
    ignoreMutation,
    selectNode,
    setSelection,
    stopEvent,
    update,
  };
  const { hosts, nodeViews } = install(
    "b-2",
    { math_block: () => inner },
    { viewSchema: pluginSchema }
  );
  const anchored = nodeViews.math_block?.(formula("b-2", "x^2"));
  if (anchored === undefined) throw new Error("no math_block node view was installed");
  const frame = anchored.dom as HTMLElement;
  expect(frame.dataset.dispatchThreadAnchor).toBe("b-2");
  expect(frame.firstElementChild).toBe(dom);
  expect(anchored.contentDOM).toBe(contentDOM);
  const slot = frame.lastElementChild as HTMLElement;
  expect(slot.dataset.dispatchThreadSlot).toBe("b-2");
  expect(slot.getAttribute("contenteditable")).toBe("false");
  expect(hosts).toEqual([{ blockId: "b-2", key: expect.any(Number), slot }]);

  const next = formula("b-2", "x^3");
  const decorations: Parameters<NonNullable<NodeView["update"]>>[1] = [];
  const innerDecorations = null as never;
  expect(anchored.update?.(next, decorations, innerDecorations)).toBe(true);
  expect(update).toHaveBeenLastCalledWith(next, decorations, innerDecorations);
  update.mockReturnValueOnce(false);
  expect(anchored.update?.(next, decorations, innerDecorations)).toBe(false);
  expect(anchored.update?.(formula("b-3", "y"), [], innerDecorations)).toBe(false);
  expect(update).toHaveBeenCalledTimes(2);

  anchored.selectNode?.();
  anchored.deselectNode?.();
  anchored.setSelection?.(1, 2, document);
  expect(selectNode).toHaveBeenCalledTimes(1);
  expect(deselectNode).toHaveBeenCalledTimes(1);
  expect(setSelection).toHaveBeenCalledWith(1, 2, document);
  expect(selectNode.mock.contexts[0]).toBe(inner);
  expect(deselectNode.mock.contexts[0]).toBe(inner);
  expect(setSelection.mock.contexts[0]).toBe(inner);

  const inSlot = document.createElement("textarea");
  slot.append(inSlot);
  expect(anchored.stopEvent?.({ target: inSlot } as never)).toBe(true);
  expect(anchored.ignoreMutation?.({ target: inSlot, type: "childList" } as never)).toBe(true);
  expect(stopEvent).not.toHaveBeenCalled();
  expect(ignoreMutation).not.toHaveBeenCalled();
  const event = { target: dom } as never;
  const mutation = { target: dom, type: "attributes" } as never;
  expect(anchored.stopEvent?.(event)).toBe(false);
  expect(anchored.ignoreMutation?.(mutation)).toBe(false);
  expect(stopEvent).toHaveBeenCalledWith(event);
  expect(ignoreMutation).toHaveBeenCalledWith(mutation);
  stopEvent.mockReturnValueOnce(true);
  ignoreMutation.mockReturnValueOnce(true);
  expect(anchored.stopEvent?.(event)).toBe(true);
  expect(anchored.ignoreMutation?.(mutation)).toBe(true);

  anchored.destroy?.();
  expect(destroy).toHaveBeenCalledTimes(1);
  expect(hosts.at(-1)).toBeUndefined();
});

test("an anchored plugin node view without hooks keeps ProseMirror's defaults", () => {
  // A view with no content hole leaves the property out or answers it as `null`, and ProseMirror
  // reads both as no hole.
  for (const contentDOM of [undefined, null]) {
    const dom = document.createElement("section");
    const inner: NodeView = contentDOM === undefined ? { dom } : { contentDOM, dom };
    const { nodeViews } = install("b-2", { math_block: () => inner }, { viewSchema: pluginSchema });
    const anchored = nodeViews.math_block?.(formula("b-2", "x^2"));
    expect(anchored?.selectNode).toBeUndefined();
    expect(anchored?.deselectNode).toBeUndefined();
    expect(anchored?.setSelection).toBeUndefined();
    expect(anchored?.stopEvent?.({ target: dom } as never)).toBe(false);
    expect(anchored?.ignoreMutation?.({ target: dom, type: "attributes" } as never)).toBe(true);
    expect(anchored?.ignoreMutation?.({ target: dom, type: "selection" } as never)).toBe(false);
    expect(anchored?.update?.(formula("b-2", "x^3"), [], null as never)).toBe(false);
    anchored?.destroy?.();
  }
});

test("the pane keeps the editor's view of a display formula on every schema, and of a code block only on one that creates math, and draws every other block by its spec", () => {
  expect(mathCreatable(compiledBlockSchema)).toBe(false);
  expect(mathCreatable(creatingSchema)).toBe(true);
  const pluginView = (name: string) => () => {
    const dom = document.createElement("figure");
    dom.dataset.plugin = name;
    return { dom };
  };
  const plugins = {
    code_block: pluginView("code_block"),
    math_block: pluginView("math_block"),
    paragraph: pluginView("paragraph"),
  };
  for (const [blockSchema, codeDrawing] of [
    [compiledBlockSchema, "PRE"],
    [creatingSchema, "FIGURE"],
  ] as const) {
    const { nodeViews } = install("b-anchor", plugins, { blockSchema, viewSchema: pluginSchema });
    const code = nodeViews.code_block?.(
      pluginSchema.node("code_block", { blockId: "b-1", language: "mermaid" }, [
        pluginSchema.text("graph TD"),
      ])
    );
    expect(code?.dom.nodeName).toBe(codeDrawing);
    expect(nodeViews.math_block?.(formula("b-2", "x^2")).dom.nodeName).toBe("FIGURE");
    const words = nodeViews.paragraph?.(paragraph("b-3", "Words"));
    expect(words?.dom.nodeName).toBe("P");
    expect((words?.dom as HTMLElement | undefined)?.getAttribute("data-block-id")).toBe("b-3");

    // The anchored code block takes the same view inside the thread's frame.
    const anchored = nodeViews.code_block?.(
      pluginSchema.node("code_block", { blockId: "b-anchor" }, [pluginSchema.text("let x = 1;")])
    );
    const frame = anchored?.dom as HTMLElement;
    expect(frame.dataset.dispatchThreadAnchor).toBe("b-anchor");
    expect(frame.firstElementChild?.nodeName).toBe(codeDrawing);
    anchored?.destroy?.();
  }
});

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
  const node = nestedSchema.node("paragraph", { blockId: "b-2" }, [nestedSchema.text("Words.")]);
  const view = new AnchoredNodeView(
    node,
    new SchemaBlockView(node, document),
    document,
    "b-2",
    new Map<number, AnchoredBlockHost>(),
    () => {},
    []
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

// The rows below run Dispatch's own editor (`createEditor`), the editor's plugins and node views
// with ProseMirror's, and the views `installTypedBlocks` installs over them.

/** Dispatch's editor of `blockSchema` anchored at `blockId`, over an empty document, and each host
 *  slot it published, in order. */
async function anchoredEditor(blockId: string, blockSchema: BlockSchema = compiledBlockSchema) {
  const hosts: (AnchoredBlockHost | undefined)[] = [];
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    anchoredBlock: { blockId, onHostChange: (host) => hosts.push(host) },
    awareness: null,
    blockSchema,
    // These rows read no decision block and draw no picture.
    onAskBlockHosts: () => {},
    user: { color: "#f59e0b", name: "alice" },
    watchPicture: () => () => {},
    ydoc: new Y.Doc(),
  });
  return { handle, hosts, root };
}

/** The position of the first top-level block of `type` in `view`'s document. */
function topLevelAt(view: EditorView, type: string): number {
  let at = -1;
  view.state.doc.forEach((node, offset) => {
    if (at < 0 && node.type.name === type) at = offset;
  });
  if (at < 0) throw new Error(`the document holds no ${type}`);
  return at;
}

test("on a schema that creates math, a block the editor's code-block view draws moves into a thread frame, drawn by that view, once an update gives it the anchored id", async () => {
  const { handle, hosts, root } = await anchoredEditor("b-anchor", creatingSchema);
  try {
    const { view } = handle;
    handle.setMarkdown("Intro\n\n```\nlet x = 1;\n```\n");
    const code = view.dom.querySelector<HTMLElement>("div.proof-code-block");
    if (code === null) throw new Error("the editor's code-block view drew no block");
    const firstId = view.state.doc.nodeAt(topLevelAt(view, "code_block"))?.attrs.blockId;
    expect(code.getAttribute("data-block-id")).toBe(firstId);
    expect(view.dom.querySelector("[data-dispatch-thread-anchor]")).toBeNull();

    // An edit of its text, and an id other than the anchored one, keep the block's view, which
    // shows the new id.
    const end = topLevelAt(view, "code_block") + 1 + "let x = 1;".length;
    view.dispatch(view.state.tr.insertText(" // later", end));
    view.dispatch(
      view.state.tr.setNodeAttribute(topLevelAt(view, "code_block"), "blockId", "b-other")
    );
    expect(view.dom.querySelector("div.proof-code-block")).toBe(code);
    expect(code.textContent).toBe("let x = 1; // later");
    expect(code.getAttribute("data-block-id")).toBe("b-other");
    expect(handle.focusBlock("b-other")).toBe(true);
    expect(hosts).toEqual([]);

    // The anchored id: the code-block view draws the block again inside the thread's frame,
    // beside the slot the frame publishes.
    view.dispatch(
      view.state.tr.setNodeAttribute(topLevelAt(view, "code_block"), "blockId", "b-anchor")
    );
    const frame = view.dom.querySelector<HTMLElement>('[data-dispatch-thread-anchor="b-anchor"]');
    const drawn = frame?.firstElementChild;
    expect(drawn?.matches("div.proof-code-block")).toBe(true);
    expect(drawn).not.toBe(code);
    expect(drawn?.getAttribute("data-block-id")).toBe("b-anchor");
    expect(drawn?.textContent).toBe("let x = 1; // later");
    const host = hosts.at(-1);
    if (host === undefined || frame === null) throw new Error("the anchor published no host");
    expect(host.blockId).toBe("b-anchor");
    expect(host.slot.parentElement).toBe(frame);
    expect(handle.focusBlock("b-anchor")).toBe(true);

    // Another id again: the frame goes, and its slot is withdrawn.
    view.dispatch(
      view.state.tr.setNodeAttribute(topLevelAt(view, "code_block"), "blockId", "b-later")
    );
    expect(view.dom.querySelector("[data-dispatch-thread-anchor]")).toBeNull();
    const later = view.dom.querySelector("div.proof-code-block");
    expect(later?.getAttribute("data-block-id")).toBe("b-later");
    expect(hosts.at(-1)).toBeUndefined();
  } finally {
    await handle.destroy();
    root.remove();
  }
});

test("on a schema that creates no math, a code block, a Mermaid one too, draws by its schema spec in the pane, inside a thread frame and out of one", async () => {
  expect(mathCreatable(compiledBlockSchema)).toBe(false);
  const { handle, hosts, root } = await anchoredEditor("b-anchor");
  try {
    const { view } = handle;
    handle.setMarkdown("Intro\n\n```\nlet x = 1;\n```\n\n```mermaid\ngraph TD\n```\n");
    expect(view.dom.querySelector(".proof-code-block")).toBeNull();
    expect(
      [...view.dom.querySelectorAll("pre")].map((pre) => [
        pre.getAttribute("data-language"),
        pre.textContent,
      ])
    ).toEqual([
      [null, "let x = 1;"],
      ["mermaid", "graph TD"],
    ]);

    // The anchored id: the Mermaid block's spec draws it again inside the thread's frame.
    let mermaidAt = -1;
    view.state.doc.forEach((node, offset) => {
      if (node.attrs.language === "mermaid") mermaidAt = offset;
    });
    view.dispatch(view.state.tr.setNodeAttribute(mermaidAt, "blockId", "b-anchor"));
    const frame = view.dom.querySelector<HTMLElement>('[data-dispatch-thread-anchor="b-anchor"]');
    const drawn = frame?.firstElementChild;
    expect(drawn?.matches('pre[data-language="mermaid"]')).toBe(true);
    expect(drawn?.getAttribute("data-block-id")).toBe("b-anchor");
    expect(drawn?.textContent).toBe("graph TD");
    expect(view.dom.querySelector(".proof-code-block")).toBeNull();
    expect(hosts.at(-1)?.slot.parentElement).toBe(frame);
  } finally {
    await handle.destroy();
    root.remove();
  }
});

test("an anchored table that runs past its box takes its scroll name on the table itself, never on the thread's frame or slot, and loses it once it fits", async () => {
  const { handle, hosts, root } = await anchoredEditor("b-table");
  // The rule that makes a table its own scroll box (`styles.css`, which happy-dom does not load).
  const style = document.head.appendChild(document.createElement("style"));
  style.textContent = "table { overflow-x: auto; }";
  const restoreOverflow = overflowing("table");
  try {
    const { view } = handle;
    handle.setMarkdown("| a | b |\n| --- | --- |\n| c | d |\n");
    view.dispatch(view.state.tr.setNodeAttribute(topLevelAt(view, "table"), "blockId", "b-table"));
    const table = await until("the anchored table takes its scroll name", () => {
      const named = view.dom.querySelector<HTMLTableElement>("[data-dispatch-thread-anchor] table");
      return named?.getAttribute("aria-label") === SCROLLER_LABELS.table && named;
    });
    const frame = table.closest<HTMLElement>("[data-dispatch-thread-anchor]");
    const slot = hosts.at(-1)?.slot;
    if (frame === null || slot === undefined) throw new Error("the table published no host");
    expect(slot.parentElement).toBe(frame);
    expect(frame.getAttribute("aria-label")).toBeNull();
    expect(slot.getAttribute("aria-label")).toBeNull();
    expect(table.getAttribute("role")).toBeNull();
    expect(table.getAttribute("tabindex")).toBeNull();

    // A redraw of the editor's node views makes the frame again, which draws the name the
    // table's decoration still hands it on the new table at once.
    const drawTable = view.props.nodeViews?.table;
    if (drawTable === undefined) throw new Error("no node view draws a table");
    view.setProps({
      nodeViews: { ...view.props.nodeViews, table: (...args) => drawTable(...args) },
    });
    const redrawn = view.dom.querySelector<HTMLTableElement>("[data-dispatch-thread-anchor] table");
    expect(redrawn).not.toBe(table);
    expect(redrawn?.getAttribute("aria-label")).toBe(SCROLLER_LABELS.table);
    const redrawnFrame = redrawn?.closest("[data-dispatch-thread-anchor]");
    expect(redrawnFrame?.getAttribute("aria-label")).toBeNull();

    // The table fits: the measure after the next edit drops its name, and the table keeps its
    // view.
    restoreOverflow();
    view.dispatch(view.state.tr.insertText("x", topLevelAt(view, "table") + 4));
    await until(
      "the table that fits loses its scroll name",
      () => redrawn?.getAttribute("aria-label") === null
    );
    expect(view.dom.querySelector("table")).toBe(redrawn);
  } finally {
    await handle.destroy();
    root.remove();
    restoreOverflow();
    style.remove();
  }
});
