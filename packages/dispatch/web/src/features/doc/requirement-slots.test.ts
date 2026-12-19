import { beforeAll, expect, test } from "bun:test";
import {
  DOMSerializer,
  type EditorView,
  type NodeView,
  type ProseMirrorNode,
  Schema,
} from "@legion/proof-editor/testing";

import type { BlockTypeSchema } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installTypedBlocks, nameTypedBlocks, type RequirementBlockHost } from "./ask-block";
import { compiledBlockSchema } from "./schema";
import { nameTypedBlock, renderTypedBlock, type TypedBlockNames } from "./typed-block-drawing";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every typed block of the manifest the page is built with (`pmdoc/schema/blocks.json`), each
 *  holding paragraphs, beside the plain paragraph, which stamps its own `data-block-id` as the
 *  Proof schema's does and which no typed block's node view draws. */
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

/** The manifest's entry for the type `name`. */
function blockType(name: string): BlockTypeSchema {
  const type = compiledBlockSchema.types.find((candidate) => candidate.name === name);
  if (type === undefined) throw new Error(`the manifest has no ${name} block`);
  return type;
}

/** A block of the type `name` under the id `blockId`: a paragraph of `words`, or a typed block
 *  holding one. */
function block(name: string, blockId: string, words: string): ProseMirrorNode {
  const paragraph = schema.node("paragraph", name === "paragraph" ? { blockId } : null, [
    schema.text(words),
  ]);
  return name === "paragraph" ? paragraph : schema.node(name, { blockId }, [paragraph]);
}

/** Installs the typed blocks on a stand-in for the editor's view - the one seam
 *  `installTypedBlocks` needs - with the requirement blocks' slots or without them, and answers
 *  the node views it registered and each list of hosts the slots published. */
function install(withSlots: boolean, names?: TypedBlockNames) {
  const dom = document.createElement("div");
  const props: { nodeViews?: Record<string, (node: ProseMirrorNode) => NodeView> } = {};
  const published: (readonly RequirementBlockHost[])[] = [];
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
    compiledBlockSchema,
    () => {},
    () => () => {},
    undefined,
    withSlots ? { onHostsChange: (hosts) => published.push(hosts) } : undefined
  );
  if (names !== undefined) nameTypedBlocks(view, compiledBlockSchema, names);
  const nodeViews = props.nodeViews ?? {};
  return {
    /** The node view of `node`'s type, which must have one. */
    construct(node: ProseMirrorNode): NodeView {
      const construct = nodeViews[node.type.name];
      if (construct === undefined) throw new Error(`no ${node.type.name} node view was installed`);
      return construct(node);
    },
    nodeViews,
    published,
  };
}

/** `nameTypedBlocks` alone on a stand-in for the editor's view that holds no node view, so each
 *  typed block takes the view `nameTypedBlocks` gives a type with none, and answers that view of
 *  `node`. */
function nameAlone(names: TypedBlockNames): (node: ProseMirrorNode) => NodeView {
  const props: { nodeViews?: Record<string, (node: ProseMirrorNode) => NodeView> } = {};
  // `nameTypedBlocks` reads the stand-in's DOM and its props, and writes its props back.
  const view = {
    dom: document.createElement("div"),
    props,
    setProps: (next: Record<string, unknown>) => Object.assign(props, next),
  } as unknown as EditorView;
  nameTypedBlocks(view, compiledBlockSchema, names);
  return (node) => {
    const construct = props.nodeViews?.[node.type.name];
    if (construct === undefined) throw new Error(`no ${node.type.name} node view was named`);
    return construct(node);
  };
}

/** What `node` draws: its node view's DOM where one is installed, and else its schema's own
 *  spec, as ProseMirror's default view draws it. */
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

/** The requirement as `typedBlockView` draws it: `renderTypedBlock`'s drawing, stamped with its
 *  block's id. */
function typedBlockDrawing(node: ProseMirrorNode): HTMLElement {
  const dom = DOMSerializer.renderSpec(document, renderTypedBlock(node, blockType(node.type.name)))
    .dom as HTMLElement;
  dom.dataset.blockId = String(node.attrs.blockId);
  return dom;
}

/** The turn after the one a view mounted or went in: a view's slots go into the document only
 *  once ProseMirror has put its DOM there, after the view is made, so the hosts are told then. */
function nextTurn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  queueMicrotask(resolve);
  return promise;
}

// The inventory of the node views a document's blocks take. Only a requirement takes the
// slots, and only where its editor asks for them; every other editor draws a requirement as it
// draws it today.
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
  // ProseMirror draws the block's words into the view's content hole.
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
  // Without its two slots the block is the typed block's own drawing, its id and all.
  const drawing = dom.cloneNode(true) as HTMLElement;
  for (const slot of drawing.querySelectorAll("[data-requirement-slot]")) slot.remove();
  drawing.querySelector("[data-proof-block-content]")?.replaceChildren();
  expect(drawing.outerHTML).toBe(typedBlockDrawing(node).outerHTML);

  await nextTurn();
  expect(published).toEqual([[{ blockId: "r1", key: expect.any(Number), marks, references }]]);
});

test("naming a typed block writes its own header's words and none of a typed block in its content", () => {
  const names: TypedBlockNames = {
    attribute: (name) => `Label ${name}`,
    type: (name) => `Block ${name}`,
  };
  const decision = schema.node("decision", { blockId: "d1", uncertainty: "low" }, [
    block("paragraph", "p1", "Decision words."),
  ]);
  const check = schema.node("check", { blockId: "c1", run: "bun test" }, [
    block("paragraph", "p2", "Check words."),
  ]);
  const outer = typedBlockDrawing(decision);
  const inner = typedBlockDrawing(check);
  const tokens = inner.outerHTML;
  outer.querySelector(":scope > [data-proof-block-content]")?.append(inner);

  nameTypedBlock(outer, "decision", names);
  const uncertainty = outer.querySelector('[data-proof-block-attribute="uncertainty"]');
  expect(outer.querySelector("[data-proof-block-name]")).toHaveTextContent("Block decision");
  expect(uncertainty?.previousElementSibling).toHaveTextContent("Label uncertainty");
  expect(uncertainty).toHaveTextContent("low");
  expect(inner.outerHTML).toBe(tokens);

  nameTypedBlock(inner, "check", names);
  expect(inner.querySelector("[data-proof-block-name]")).toHaveTextContent("Block check");
  expect(inner.querySelector("dt")).toHaveTextContent("Label run");
  expect(inner.querySelector('[data-proof-block-attribute="run"]')).toHaveTextContent("bun test");

  // The editor's library draws a typed block its host draws nothing for with no header, its
  // content in its root, so a block in it is a child of that root.
  const bare = document.createElement("section");
  bare.setAttribute("data-proof-block-type", "decision");
  const held = typedBlockDrawing(check);
  bare.append(held);
  nameTypedBlock(bare, "decision", names);
  expect(held.outerHTML).toBe(tokens);
});

test("host labels retain requirement slots, schema attribute names and the ask's own view", async () => {
  const { construct, published } = install(true, {
    attribute: (name) => (name === "run" ? "Command" : name),
    type: (name) => (name === "requirement" ? "Requirement" : "Check"),
  });
  const requirement = construct(block("requirement", "r1", "Words."));
  const dom = requirement.dom as HTMLElement;
  expect(dom.querySelector("[data-proof-block-name]")).toHaveTextContent("Requirement");
  expect(dom).toHaveAttribute("data-proof-block-type", "requirement");
  expect(dom).toHaveAttribute("data-block-id", "r1");
  expect(dom.querySelectorAll("[data-requirement-slot]")).toHaveLength(2);
  await nextTurn();
  const marks = dom.querySelector<HTMLElement>('[data-requirement-slot="marks"]');
  if (marks === null) throw new Error("the named requirement has no marks slot");
  expect(published.at(-1)?.[0]?.marks).toBe(marks);
  const check = schema.node(
    "check",
    { blockId: "c1", run: "bun test", serves: ["dispatch://CORE-1/spec#b-r1"] },
    [block("paragraph", "p1", "Check words.")]
  );
  const checkDom = construct(check).dom as HTMLElement;
  // Each label is the `<dt>` right before the value it names, wherever its attribute falls in
  // the node's own order: the manifest puts `serves` before `run`.
  const run = checkDom.querySelector('[data-proof-block-attribute="run"]');
  const serves = checkDom.querySelector('[data-proof-block-attribute="serves"]');
  if (run === null || serves === null) throw new Error("the check draws no run or serves value");
  expect(run.previousElementSibling?.tagName).toBe("DT");
  expect(run.previousElementSibling).toHaveTextContent("Command");
  expect(serves.previousElementSibling?.tagName).toBe("DT");
  expect(serves.previousElementSibling).toHaveTextContent("serves");
  expect(checkDom.querySelector('[data-proof-block-attribute="run"]')).toHaveTextContent(
    "bun test"
  );
  expect(checkDom.querySelector("a")).toHaveAttribute(
    "data-dispatch-href",
    "dispatch://CORE-1/spec#b-r1"
  );
  const ask = construct(block("ask", "q1", "A question."));
  expect((ask.dom as HTMLElement).querySelector("[data-proof-block-name]")).toBeNull();
  expect(ask.dom as HTMLElement).toHaveAttribute("data-dispatch-ask-block", "q1");
  requirement.destroy?.();
  ask.destroy?.();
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

test("attributes of an element that holds a typed block's content hole, holds the block or sits beside it are not ignored, with or without requirement slots", () => {
  for (const withSlots of [true, false]) {
    const { construct } = install(withSlots);
    const view = construct(block("requirement", "r1", "Words."));
    const other = construct(block("requirement", "r2", "Other words."));
    const dom = view.dom as HTMLElement;
    const header = dom.querySelector(":scope > [data-proof-block-summary]");
    const otherHeader = (other.dom as HTMLElement).querySelector(
      ":scope > [data-proof-block-summary]"
    );
    const content = view.contentDOM;
    if (header === null || otherHeader === null || content === undefined || content === null) {
      throw new Error("a requirement view has no header or content hole");
    }
    // `renderTypedBlock` draws the content hole as a child of the block's root, so the row puts an
    // element between them: one that holds the hole is the document's, as the root is.
    const wrapper = document.createElement("div");
    content.replaceWith(wrapper);
    wrapper.append(content);
    // The element both blocks are drawn in, as the editor's root is.
    const root = document.createElement("div");
    root.append(dom, other.dom);

    expect(
      view.ignoreMutation?.({ target: header, type: "attributes" } as never),
      `withSlots=${withSlots}`
    ).toBe(true);
    for (const target of [wrapper, root, otherHeader]) {
      expect(
        view.ignoreMutation?.({ target, type: "attributes" } as never),
        `withSlots=${withSlots}`
      ).toBe(false);
    }
  }
});

test("named typed blocks leave their header's attributes to the host and every other mutation to ProseMirror, whether nameTypedBlocks wraps an installed view or draws the block alone", () => {
  const names: TypedBlockNames = {
    attribute: (name) => (name === "run" ? "Command" : name),
    type: (name) => (name === "requirement" ? "Requirement" : "Check"),
  };
  const sources = {
    alone: nameAlone(names),
    withSlots: install(true, names).construct,
    withoutSlots: install(false, names).construct,
  };
  const nodes = [
    block("requirement", "r1", "Words."),
    schema.node(
      "check",
      { blockId: "c1", run: "bun test", serves: ["dispatch://CORE-1/spec#b-r1"] },
      [block("paragraph", "p1", "Check words.")]
    ),
  ];
  for (const [source, construct] of Object.entries(sources)) {
    for (const node of nodes) {
      const label = `${source} ${node.type.name}`;
      const view = construct(node);
      const dom = view.dom as HTMLElement;
      const header = dom.querySelector(":scope > [data-proof-block-summary]");
      const name = dom.querySelector("[data-proof-block-summary] > [data-proof-block-name]");
      const content = view.contentDOM;
      if (
        header === null ||
        name === null ||
        name.firstChild === null ||
        content === undefined ||
        content === null
      ) {
        throw new Error(`the ${label} view has no header, named eyebrow or content hole`);
      }
      expect(name.textContent, label).toBe(names.type(node.type.name));
      const paragraph = document.createElement("p");
      content.append(paragraph);

      // The header and each element in it: the eyebrow, and an attribute's label, value and link.
      for (const target of [header, ...header.querySelectorAll("*")]) {
        expect(view.ignoreMutation?.({ target, type: "attributes" } as never), label).toBe(true);
      }
      for (const target of [dom, content, paragraph]) {
        expect(view.ignoreMutation?.({ target, type: "attributes" } as never), label).toBe(false);
      }
      for (const target of [header, name]) {
        expect(view.ignoreMutation?.({ target, type: "childList" } as never), label).toBe(false);
        expect(view.ignoreMutation?.({ target, type: "selection" }), label).toBe(false);
      }
      expect(
        view.ignoreMutation?.({ target: name.firstChild, type: "characterData" } as never),
        label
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

  // The block's own words changing keep the slots, and the portals in them, mounted.
  expect(view.update?.(block("requirement", "r1", "Other words."), [], null as never)).toBe(true);
  await nextTurn();
  expect(published).toHaveLength(1);
  // A changed id is another block, which ProseMirror draws again.
  expect(view.update?.(block("requirement", "r2", "Words."), [], null as never)).toBe(false);
  await nextTurn();
  expect(published).toHaveLength(1);
});

test("two requirements publish their hosts in document order, and the destroy of one withdraws its host and keeps the other", async () => {
  const { construct, published } = install(true);
  // A live edit can put a requirement before one already drawn: the view of `r2` mounts first,
  // and `r1`'s mounts before it in the document.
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
