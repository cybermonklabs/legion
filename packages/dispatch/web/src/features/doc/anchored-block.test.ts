import { beforeAll, expect, mock, test } from "bun:test";
import { type AnchoredBlockHost, AnchoredNodeView, SchemaBlockView } from "@legion/proof-editor";
import {
  type EditorView,
  type NodeView,
  type ProseMirrorNode,
  Schema,
} from "@legion/proof-editor/testing";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installTypedBlocks } from "./ask-block";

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

/** Installs the typed blocks on a stand-in for the editor's view - the one seam `installTypedBlocks`
 *  needs - and answers the node views it registered and the host slots it published. */
function install(
  anchoredBlockId: string | undefined,
  pluginNodeViews: Record<string, (node: ProseMirrorNode) => NodeView> = {}
) {
  const dom = document.createElement("div");
  const props: { nodeViews?: Record<string, (node: ProseMirrorNode) => NodeView> } = {};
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
    state: { schema },
  } as unknown as EditorView;
  installTypedBlocks(
    view,
    { types: [], version: 1 },
    () => {},
    () => () => {},
    anchoredBlockId === undefined
      ? undefined
      : { blockId: anchoredBlockId, onHostChange: (host) => hosts.push(host) }
  );
  return { hosts, nodeViews: props.nodeViews ?? {} };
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

test("a plugin's node view still draws a block that is not anchored", () => {
  const inner: NodeView = { dom: document.createElement("section") };
  const draw = mock(() => inner);
  const { hosts, nodeViews } = install("b-2", { paragraph: draw });
  const node = paragraph("b-1", "Before");
  expect(nodeViews.paragraph?.(node)).toBe(inner);
  expect(draw).toHaveBeenCalledWith(node);
  expect(hosts).toEqual([]);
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
  const { hosts, nodeViews } = install("b-2", { paragraph: () => inner });
  const anchored = nodeViews.paragraph?.(paragraph("b-2", "The anchored words"));
  if (anchored === undefined) throw new Error("no paragraph node view was installed");
  const frame = anchored.dom as HTMLElement;
  expect(frame.dataset.dispatchThreadAnchor).toBe("b-2");
  expect(frame.firstElementChild).toBe(dom);
  expect(anchored.contentDOM).toBe(contentDOM);
  const slot = frame.lastElementChild as HTMLElement;
  expect(slot.dataset.dispatchThreadSlot).toBe("b-2");
  expect(slot.getAttribute("contenteditable")).toBe("false");
  expect(hosts).toEqual([{ blockId: "b-2", key: expect.any(Number), slot }]);

  const next = paragraph("b-2", "Reworded");
  const decorations: Parameters<NonNullable<NodeView["update"]>>[1] = [];
  const innerDecorations = null as never;
  expect(anchored.update?.(next, decorations, innerDecorations)).toBe(true);
  expect(update).toHaveBeenLastCalledWith(next, decorations, innerDecorations);
  update.mockReturnValueOnce(false);
  expect(anchored.update?.(next, decorations, innerDecorations)).toBe(false);
  expect(anchored.update?.(paragraph("b-3", "Elsewhere"), [], innerDecorations)).toBe(false);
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
    const { nodeViews } = install("b-2", { paragraph: () => inner });
    const anchored = nodeViews.paragraph?.(paragraph("b-2", "Words"));
    expect(anchored?.selectNode).toBeUndefined();
    expect(anchored?.deselectNode).toBeUndefined();
    expect(anchored?.setSelection).toBeUndefined();
    expect(anchored?.stopEvent?.({ target: dom } as never)).toBe(false);
    expect(anchored?.ignoreMutation?.({ target: dom, type: "attributes" } as never)).toBe(true);
    expect(anchored?.ignoreMutation?.({ target: dom, type: "selection" } as never)).toBe(false);
    expect(anchored?.update?.(paragraph("b-2", "Reworded"), [], null as never)).toBe(false);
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
