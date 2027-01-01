import { beforeAll, expect, test } from "bun:test";
import { type AnchoredBlockHost, AnchoredBlockView } from "@legion/proof-editor";
import {
  EditorState,
  EditorView,
  type NodeView,
  Plugin,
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
    someProp: () => undefined,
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
  expect(hosts).toEqual([{ blockId: "b-2", slot }]);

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

const codeSchema = new Schema({
  nodes: {
    doc: { content: "block+" },
    code_block: {
      attrs: { blockId: { default: null } },
      code: true,
      content: "text*",
      group: "block",
      toDOM: (node) => ["pre", { "data-block-id": node.attrs.blockId }, ["code", 0]],
    },
    text: { group: "inline" },
  },
});

function editorWithOwnCodeView(codes: Readonly<Record<string, string>>, anchored: string) {
  const destroyed: string[] = [];
  const ownView = (node: ProseMirrorNode): NodeView => {
    const dom = document.createElement("div");
    const button = document.createElement("button");
    const contentDOM = document.createElement("code");
    dom.append(button, contentDOM);
    const draw = (drawn: ProseMirrorNode) => {
      dom.dataset.blockId = drawn.attrs.blockId;
      dom.dataset.length = String(drawn.textContent.length);
      return true;
    };
    draw(node);
    return {
      contentDOM,
      destroy: () => destroyed.push(dom.dataset.blockId ?? ""),
      dom,
      ignoreMutation: (mutation) => button.contains(mutation.target),
      stopEvent: (event) => event.target === button,
      update: draw,
    };
  };
  const view = new EditorView(document.createElement("div"), {
    state: EditorState.create({
      doc: codeSchema.node(
        "doc",
        null,
        Object.entries(codes).map(([blockId, text]) =>
          codeSchema.node("code_block", { blockId }, [codeSchema.text(text)])
        )
      ),
      plugins: [new Plugin({ props: { nodeViews: { code_block: ownView } } })],
    }),
  });
  const hosts: (AnchoredBlockHost | undefined)[] = [];
  installTypedBlocks(
    view,
    { types: [], version: 1 },
    () => {},
    () => () => {},
    { blockId: anchored, onHostChange: (host) => hosts.push(host) }
  );
  destroyed.length = 0;
  const at = (blockId: string): number => {
    let found: number | undefined;
    view.state.doc.forEach((node, pos) => {
      if (node.attrs.blockId === blockId) found = pos;
    });
    if (found === undefined) throw new Error(`no code block holds ${blockId}`);
    return found;
  };
  const drawn = (blockId: string) => view.nodeDOM(at(blockId)) as HTMLElement;
  return { at, destroyed, drawn, hosts, view };
}

test("a block that a plugin draws with a view of its own keeps that view, and has the slot after it where the thread is anchored", () => {
  const { at, destroyed, drawn, hosts, view } = editorWithOwnCodeView(
    { "b-1": "graph", "b-2": "const" },
    "b-2"
  );

  const other = drawn("b-1");
  expect(other.dataset).toMatchObject({ blockId: "b-1", length: "5" });
  const frame = drawn("b-2");
  expect(frame.dataset.dispatchThreadAnchor).toBe("b-2");
  const [own, slot] = [...frame.children] as HTMLElement[];
  expect(frame.children).toHaveLength(2);
  expect(own?.dataset).toMatchObject({ blockId: "b-2", length: "5" });
  expect(slot?.dataset.dispatchThreadSlot).toBe("b-2");
  expect(hosts).toEqual([{ blockId: "b-2", slot: slot as HTMLElement }]);

  for (const blockId of ["b-1", "b-2"]) {
    view.dispatch(view.state.tr.insertText("!!", at(blockId) + 1));
  }
  expect(drawn("b-1")).toBe(other);
  expect(other.dataset.length).toBe("7");
  expect(drawn("b-2")).toBe(frame);
  expect([...frame.children]).toEqual([own, slot] as HTMLElement[]);
  expect(own?.dataset.length).toBe("7");
  expect(hosts).toHaveLength(1);

  view.destroy();
  expect(destroyed.sort()).toEqual(["b-1", "b-2"]);
  expect(hosts.at(-1)).toBeUndefined();
});

test("the slot goes with the anchored id when a block drawn by its own view takes or loses that id", () => {
  const { at, drawn, hosts, view } = editorWithOwnCodeView(
    { "b-1": "graph", "b-2": "const" },
    "b-2"
  );

  view.dispatch(view.state.tr.setNodeAttribute(at("b-2"), "blockId", "b-3"));
  expect(view.dom.querySelector("[data-dispatch-thread-slot]")).toBeNull();
  expect(drawn("b-3").dataset.length).toBe("5");
  expect(hosts.at(-1)).toBeUndefined();

  view.dispatch(view.state.tr.setNodeAttribute(at("b-1"), "blockId", "b-2"));
  const frame = drawn("b-2");
  expect(frame.dataset.dispatchThreadAnchor).toBe("b-2");
  expect(hosts.at(-1)).toEqual({ blockId: "b-2", slot: frame.lastElementChild as HTMLElement });
  view.destroy();
});

test("the editor leaves the slot and the own view's controls alone, and reads the code", () => {
  const { drawn, view } = editorWithOwnCodeView({ "b-2": "const" }, "b-2");
  const frame = drawn("b-2");
  const slot = frame.lastElementChild as HTMLElement;
  const button = frame.querySelector("button") as HTMLElement;
  const code = frame.querySelector("code") as HTMLElement;
  const { spec } = (frame as unknown as { pmViewDesc: { spec: NodeView } }).pmViewDesc;
  const changed = (target: Node) => spec.ignoreMutation?.({ target, type: "childList" } as never);
  const stopped = (target: Node) => spec.stopEvent?.({ target } as never);

  expect([slot, button, code].map(changed)).toEqual([true, true, false]);
  expect([slot, button, code].map(stopped)).toEqual([true, true, false]);
  view.destroy();
});
