import { beforeAll, expect, test } from "bun:test";
import { type AnchoredBlockHost, AnchoredBlockView } from "@legion/proof-editor";
import {
  type EditorView,
  type NodeView,
  type ProseMirrorNode,
  Schema,
} from "@legion/proof-editor/testing";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installTypedBlocks } from "./ask-block";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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

function install(anchoredBlockId: string | undefined) {
  const dom = document.createElement("div");
  const props: { nodeViews?: Record<string, (node: ProseMirrorNode) => NodeView> } = {};
  const hosts: (AnchoredBlockHost | undefined)[] = [];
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
  expect(Object.keys(nodeViews).sort()).toEqual(["ask", "heading", "image", "paragraph"]);
  const construct = nodeViews.paragraph;
  if (construct === undefined) throw new Error("no paragraph node view was installed");

  const other = construct(paragraph("b-1", "Before"));
  expect(other.dom.nodeName).toBe("P");
  expect((other.dom as HTMLElement).getAttribute("data-block-id")).toBe("b-1");
  expect(hosts).toEqual([]);

  const anchored = construct(paragraph("b-2", "The anchored words"));
  const frame = anchored.dom as HTMLElement;
  expect(frame.dataset.dispatchThreadAnchor).toBe("b-2");
  const block = frame.firstElementChild;
  expect(block?.nodeName).toBe("P");
  expect(block?.getAttribute("data-block-id")).toBe("b-2");
  expect(anchored.contentDOM).toBe(block as HTMLElement);
  const slot = frame.lastElementChild as HTMLElement;
  expect(slot.dataset.dispatchThreadSlot).toBe("b-2");
  expect(slot.getAttribute("contenteditable")).toBe("false");
  expect(hosts).toEqual([{ blockId: "b-2", key: expect.any(Number), slot }]);

  const inSlot = document.createElement("textarea");
  slot.append(inSlot);
  expect(anchored.ignoreMutation?.({ target: inSlot, type: "childList" } as never)).toBe(true);
  expect(anchored.ignoreMutation?.({ target: block as Node, type: "childList" } as never)).toBe(
    false
  );
  expect(anchored.stopEvent?.({ target: inSlot } as never)).toBe(true);
  expect(anchored.stopEvent?.({ target: block as Node } as never)).toBe(false);

  expect(
    anchored.update?.(paragraph("b-2", "The anchored words, reworded"), [], null as never)
  ).toBe(true);
  expect(anchored.update?.(paragraph("b-3", "Elsewhere"), [], null as never)).toBe(false);

  anchored.destroy?.();
  expect(hosts.at(-1)).toBeUndefined();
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
