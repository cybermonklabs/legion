import { beforeAll, expect, test } from "bun:test";
import type { BlockTypeSchema } from "@legion/contracts";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import {
  DOMSerializer,
  type EditorView,
  type NodeView,
  type ProseMirrorNode,
  Schema,
} from "@legion/proof-editor/testing";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installTypedBlocks, type RequirementBlockHost } from "./ask-block";
import { compiledBlockSchema } from "./schema";
import { renderTypedBlock } from "./typed-block-drawing";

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
    text: { group: "inline" },
    ...Object.fromEntries(
      compiledBlockSchema.types.map((type) => [
        type.name,
        {
          attrs: {
            blockId: { default: null },
            ...Object.fromEntries(
              Object.keys(type.attributes).map((name) => [name, { default: null }])
            ),
          },
          content: "paragraph+",
          group: "block",
        },
      ])
    ),
  },
});

function blockType(name: string): BlockTypeSchema {
  const type = compiledBlockSchema.types.find((candidate) => candidate.name === name);
  if (type === undefined) throw new Error(`the manifest has no ${name} block`);
  return type;
}

function block(name: string, blockId: string, words: string): ProseMirrorNode {
  const paragraph = schema.node("paragraph", name === "paragraph" ? { blockId } : null, [
    schema.text(words),
  ]);
  return name === "paragraph" ? paragraph : schema.node(name, { blockId }, [paragraph]);
}

function install(withSlots: boolean) {
  const dom = document.createElement("div");
  const props: { nodeViews?: Record<string, (node: ProseMirrorNode) => NodeView> } = {};
  const published: (readonly RequirementBlockHost[])[] = [];
  const view = {
    dom,
    props,
    setProps: (next: Record<string, unknown>) => Object.assign(props, next),
    state: { schema },
  } as unknown as EditorView;
  installTypedBlocks(
    view,
    compiledBlockSchema,
    () => {},
    () => () => {},
    undefined,
    undefined,
    withSlots ? { onHostsChange: (hosts) => published.push(hosts) } : undefined
  );
  const nodeViews = props.nodeViews ?? {};
  return {
    construct(node: ProseMirrorNode): NodeView {
      const construct = nodeViews[node.type.name];
      if (construct === undefined) throw new Error(`no ${node.type.name} node view was installed`);
      return construct(node);
    },
    nodeViews,
    published,
  };
}

function drawn(
  nodeViews: Record<string, (node: ProseMirrorNode) => NodeView>,
  node: ProseMirrorNode
) {
  const construct = nodeViews[node.type.name];
  if (construct !== undefined) return construct(node).dom as HTMLElement;
  const toDOM = node.type.spec.toDOM;
  if (toDOM === undefined) throw new Error(`the ${node.type.name} block draws nothing`);
  return DOMSerializer.renderSpec(document, toDOM(node)).dom as HTMLElement;
}

function typedBlockDrawing(node: ProseMirrorNode): HTMLElement {
  const dom = DOMSerializer.renderSpec(document, renderTypedBlock(node, blockType(node.type.name)))
    .dom as HTMLElement;
  dom.dataset.blockId = String(node.attrs.blockId);
  return dom;
}

function nextTurn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  queueMicrotask(resolve);
  return promise;
}

test("only a requirement draws slots, and only with the slots asked for; without them it draws as the typed block's own view does", () => {
  const names = [...compiledBlockSchema.types.map((type) => type.name), "paragraph"];
  expect(names).toContain("requirement");
  const withSlots = install(true);
  const withoutSlots = install(false);
  const slotsDrawn = (nodeViews: Record<string, (node: ProseMirrorNode) => NodeView>) =>
    Object.fromEntries(
      names.map((name) => [
        name,
        drawn(nodeViews, block(name, `b-${name}`, "Words.")).querySelectorAll(
          "[data-requirement-slot]"
        ).length,
      ])
    );

  expect(slotsDrawn(withSlots.nodeViews)).toEqual(
    Object.fromEntries(names.map((name) => [name, name === "requirement" ? 2 : 0]))
  );
  expect(slotsDrawn(withoutSlots.nodeViews)).toEqual(
    Object.fromEntries(names.map((name) => [name, 0]))
  );
  const requirement = block("requirement", "r1", "Every requirement is drawn once.");
  expect(withoutSlots.construct(requirement).dom.outerHTML).toBe(
    typedBlockDrawing(requirement).outerHTML
  );
});

test("a requirement draws its words in the content hole, its marks slot last in its header and its references slot after the hole, and publishes one host", async () => {
  const { construct, published } = install(true);
  const node = block("requirement", "r1", "Every requirement is drawn once.");
  const view = construct(node);
  const dom = view.dom as HTMLElement;
  const words = document.createElement("p");
  words.textContent = "Every requirement is drawn once.";
  view.contentDOM?.append(words);

  const header = dom.querySelector(":scope > [data-proof-block-summary]");
  const content = dom.querySelector(":scope > [data-proof-block-content]");
  expect(view.contentDOM).toBe(content as HTMLElement);
  expect(content?.textContent).toBe("Every requirement is drawn once.");
  const marks = header?.lastElementChild as HTMLElement;
  expect(marks.dataset.requirementSlot).toBe("marks");
  const references = content?.nextElementSibling as HTMLElement;
  expect(references.dataset.requirementSlot).toBe("references");
  expect(references.nextElementSibling).toBeNull();
  for (const slot of [marks, references]) {
    expect(slot.tagName).toBe("DIV");
    expect(slot.className).toBe("not-prose");
    expect(slot.getAttribute("contenteditable")).toBe("false");
    expect(slot.textContent).toBe("");
  }
  const drawing = dom.cloneNode(true) as HTMLElement;
  for (const slot of drawing.querySelectorAll("[data-requirement-slot]")) slot.remove();
  drawing.querySelector("[data-proof-block-content]")?.replaceChildren();
  expect(drawing.outerHTML).toBe(typedBlockDrawing(node).outerHTML);

  await nextTurn();
  expect(published).toEqual([[{ blockId: "r1", key: expect.any(Number), marks, references }]]);
});

test("a mutation inside either slot is ignored, and one inside the content hole is not", () => {
  const view = install(true).construct(block("requirement", "r1", "Words."));
  const dom = view.dom as HTMLElement;
  for (const name of ["marks", "references"]) {
    const slot = dom.querySelector(`[data-requirement-slot="${name}"]`);
    const inSlot = document.createElement("span");
    slot?.append(inSlot);
    expect(view.ignoreMutation?.({ target: inSlot, type: "childList" } as never), name).toBe(true);
    expect(view.ignoreMutation?.({ target: slot as Node, type: "attributes" } as never), name).toBe(
      true
    );
  }
  const inContent = document.createElement("p");
  view.contentDOM?.append(inContent);
  expect(view.ignoreMutation?.({ target: inContent, type: "childList" } as never)).toBe(false);
  expect(
    view.ignoreMutation?.({ target: view.contentDOM as Node, type: "characterData" } as never)
  ).toBe(false);
});

test("header attributes are ignored with or without requirement slots, but root, content and selection mutations are not", () => {
  for (const withSlots of [true, false]) {
    const view = install(withSlots).construct(block("requirement", "r1", "Words."));
    const dom = view.dom as HTMLElement;
    const header = dom.querySelector(":scope > [data-proof-block-summary]");
    const name = dom.querySelector("[data-proof-block-summary] > [data-proof-block-name]");
    const content = view.contentDOM;
    if (header === null || name === null || content === undefined || content === null) {
      throw new Error("the requirement view has no header, name or content hole");
    }
    expect(name.textContent).toBe(DISPATCH_NAMES.statement);
    const paragraph = document.createElement("p");
    const words = document.createTextNode("Words.");
    paragraph.append(words);
    content.append(paragraph);
    const nameWords = document.createTextNode("requirement");
    name.append(nameWords);

    for (const target of [header, name]) {
      expect(
        view.ignoreMutation?.({ target, type: "attributes" } as never),
        `withSlots=${withSlots}`
      ).toBe(true);
    }
    for (const target of [dom, content, paragraph]) {
      expect(
        view.ignoreMutation?.({ target, type: "attributes" } as never),
        `withSlots=${withSlots}`
      ).toBe(false);
    }
    for (const target of [dom, header, name, content, paragraph, words]) {
      expect(view.ignoreMutation?.({ target, type: "selection" }), `withSlots=${withSlots}`).toBe(
        false
      );
    }
    for (const target of [dom, header, name, content, paragraph]) {
      expect(
        view.ignoreMutation?.({ target, type: "childList" } as never),
        `withSlots=${withSlots}`
      ).toBe(false);
    }
    for (const target of [nameWords, words]) {
      expect(
        view.ignoreMutation?.({ target, type: "characterData" } as never),
        `withSlots=${withSlots}`
      ).toBe(false);
    }
  }
});

test("an event whose target is inside a slot is stopped, and one inside the content hole is not", () => {
  const view = install(true).construct(block("requirement", "r1", "Words."));
  const dom = view.dom as HTMLElement;
  for (const name of ["marks", "references"]) {
    const control = document.createElement("button");
    dom.querySelector(`[data-requirement-slot="${name}"]`)?.append(control);
    expect(view.stopEvent?.({ target: control } as never), name).toBe(true);
  }
  const inContent = document.createElement("p");
  view.contentDOM?.append(inContent);
  expect(view.stopEvent?.({ target: inContent } as never)).toBe(false);
  expect(view.stopEvent?.({ target: view.contentDOM } as never)).toBe(false);
});

test("an update with the same markup keeps the view and publishes nothing, and another block id is refused", async () => {
  const { construct, published } = install(true);
  const view = construct(block("requirement", "r1", "Words."));
  await nextTurn();
  expect(published).toHaveLength(1);

  expect(view.update?.(block("requirement", "r1", "Other words."), [], null as never)).toBe(true);
  await nextTurn();
  expect(published).toHaveLength(1);
  expect(view.update?.(block("requirement", "r2", "Words."), [], null as never)).toBe(false);
  await nextTurn();
  expect(published).toHaveLength(1);
});

test("two requirements publish their hosts in document order, and the destroy of one withdraws its host and keeps the other", async () => {
  const { construct, published } = install(true);
  const second = construct(block("requirement", "r2", "The second."));
  const first = construct(block("requirement", "r1", "The first."));
  const root = document.createElement("div");
  root.append(first.dom, second.dom);
  await nextTurn();
  const hosts = published.at(-1) ?? [];
  expect(hosts.map((host) => host.blockId)).toEqual(["r1", "r2"]);

  first.destroy?.();
  first.dom.remove();
  await nextTurn();
  expect(published.at(-1)).toEqual([hosts[1] as RequirementBlockHost]);
});
