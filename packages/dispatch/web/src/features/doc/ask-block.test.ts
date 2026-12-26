import { beforeAll, expect, test } from "bun:test";
import { askOpenerAttributes } from "@legion/contracts";
import {
  askBlockEditingPlugin,
  editingAskBlockPos,
  readingsInOpenAsks,
  readingsInOpenAsksPlugin,
} from "@legion/proof-editor";
import {
  DOMSerializer,
  EditorState,
  type EditorView,
  Schema,
  TextSelection,
} from "@legion/proof-editor/testing";

import type { BlockTypeSchema } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  askBlockFacts,
  recordsAnswerState,
  renderedAskOf,
  renderTypedBlock,
} from "./typed-block-drawing";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    bullet_list: { content: "list_item+", group: "block" },
    list_item: { content: "paragraph+" },
    ask: {
      attrs: { blockId: { default: null } },
      content: "paragraph+ bullet_list?",
      group: "block",
    },
  },
});

function ask(blockId: string, question: string, ...options: string[]) {
  return schema.node("ask", { blockId }, [
    schema.node("paragraph", undefined, [schema.text(question)]),
    schema.node(
      "bullet_list",
      undefined,
      options.map((option) =>
        schema.node("list_item", undefined, [
          schema.node("paragraph", undefined, [schema.text(option)]),
        ])
      )
    ),
  ]);
}

const doc = schema.node("doc", undefined, [
  schema.node("paragraph", undefined, [schema.text("Context")]),
  ask("storage", "Which engine?", "Postgres", "SQLite"),
  ask("naming", "Which name?", "legion", "lg"),
]);
const storagePos = 9;
const namingPos = storagePos + doc.child(1).nodeSize;

function fakeView(state: EditorState, shells: Record<number, HTMLElement>) {
  const view = {
    nodeDOM: (pos: number) => shells[pos] ?? null,
    state,
  } as unknown as EditorView & { state: EditorState };
  return view;
}

function caretAt(state: EditorState, pos: number): EditorState {
  return state.apply(state.tr.setSelection(TextSelection.create(state.doc, pos)));
}

test("editingAskBlockPos names the ask node around the caret and nothing outside one", () => {
  const start = EditorState.create({ doc, schema });
  expect(editingAskBlockPos(start)).toBeUndefined();
  expect(editingAskBlockPos(caretAt(start, storagePos + 3))).toBe(storagePos);
  const sqlite = storagePos + doc.child(1).nodeSize - 4;
  expect(editingAskBlockPos(caretAt(start, sqlite))).toBe(storagePos);
  expect(editingAskBlockPos(caretAt(start, namingPos + 2))).toBe(namingPos);
  expect(editingAskBlockPos(caretAt(start, 3))).toBeUndefined();
});

test("the editing plugin marks exactly the block the caret is inside, and clears it when the caret leaves", () => {
  const storage = document.createElement("section");
  const naming = document.createElement("section");
  const shells = { [storagePos]: storage, [namingPos]: naming };
  const initial = EditorState.create({ doc, schema });
  const view = fakeView(initial, shells);
  const pluginView = askBlockEditingPlugin.spec.view?.(view);
  if (pluginView?.update === undefined) throw new Error("the plugin has no view");

  expect(storage.dataset.dispatchAskEditing).toBeUndefined();
  expect(naming.dataset.dispatchAskEditing).toBeUndefined();

  view.state = caretAt(initial, storagePos + 3);
  pluginView.update(view, initial);
  expect(storage.dataset.dispatchAskEditing).toBe("true");
  expect(naming.dataset.dispatchAskEditing).toBeUndefined();

  view.state = caretAt(initial, namingPos + 2);
  pluginView.update(view, initial);
  expect(storage.dataset.dispatchAskEditing).toBeUndefined();
  expect(naming.dataset.dispatchAskEditing).toBe("true");

  view.state = caretAt(initial, 3);
  pluginView.update(view, initial);
  expect(storage.dataset.dispatchAskEditing).toBeUndefined();
  expect(naming.dataset.dispatchAskEditing).toBeUndefined();

  view.state = caretAt(initial, storagePos + 3);
  pluginView.update(view, initial);
  expect(storage.dataset.dispatchAskEditing).toBe("true");
  pluginView.destroy?.();
  expect(storage.dataset.dispatchAskEditing).toBeUndefined();
});

const calloutSchema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    callout: {
      attrs: {
        blockId: { default: null },
        kind: { default: "note" },
        resolved_by: { default: null },
        title: { default: null },
        issue: { default: null },
      },
      content: "paragraph+",
      group: "block",
    },
  },
});

const calloutType: BlockTypeSchema = {
  attributes: {
    kind: { kind: "enum", choices: ["note", "warning"] },
    resolved_by: { kind: "string", server: true },
    title: { kind: "string" },
  },
  content: "paragraph+",
  name: "callout",
  render: "host",
};

function renderedText(spec: unknown): string[] {
  if (typeof spec === "string") return [spec];
  if (!Array.isArray(spec)) return [];
  return spec.flatMap((child, index) =>
    index === 1 && !Array.isArray(child) && typeof child === "object" ? [] : renderedText(child)
  );
}

test("a typed block's header shows the author's attributes and hides the schema's server ones", () => {
  const node = calloutSchema.node(
    "callout",
    { blockId: "callout-1", kind: "warning", resolved_by: "alice", title: "Read this" },
    [calloutSchema.node("paragraph", undefined, [calloutSchema.text("Body text.")])]
  );

  const text = renderedText(renderTypedBlock(node, calloutType));

  expect(text).toContain("callout");
  expect(text).toContain("warning");
  expect(text).toContain("Read this");
  expect(text).not.toContain("callout-1");
  expect(text).not.toContain("blockId");
  expect(text).not.toContain("alice");
  expect(text).not.toContain("resolved_by");
});

test("an issue scalar is drawn as source text, not as a block pointer", () => {
  const type: BlockTypeSchema = {
    ...calloutType,
    attributes: { issue: { kind: "issue" } },
  };
  const node = calloutSchema.node("callout", { blockId: "child", issue: "dispatch://ACME-2" }, [
    calloutSchema.node("paragraph", undefined, [calloutSchema.text("Build.")]),
  ]);
  expect(renderedText(renderTypedBlock(node, type))).toContain("dispatch://ACME-2");
});

const checkSchema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    check: {
      attrs: { blockId: { default: null }, run: { default: null }, serves: { default: null } },
      content: "paragraph+",
      group: "block",
    },
    plan_task: {
      attrs: {
        blockId: { default: null },
        role: { default: null },
        steps: { default: null },
        needs: { default: null },
        attests: { default: null },
      },
      content: "paragraph+",
      group: "block",
    },
  },
});

const checkType: BlockTypeSchema = {
  attributes: {
    run: { kind: "string" },
    serves: { kind: "block[]", targets: ["requirement"] },
  },
  content: "paragraph+",
  name: "check",
  render: "host",
};

function checkBlock(serves: string[]): HTMLElement {
  const node = checkSchema.node("check", { blockId: "c1", run: "bun test web/src", serves }, [
    checkSchema.node("paragraph", undefined, [checkSchema.text("The tab lists every check.")]),
  ]);
  return DOMSerializer.renderSpec(document, renderTypedBlock(node, checkType)).dom as HTMLElement;
}

test("a block[] attribute draws the blocks it points at, each linked to its block", () => {
  const drawn = checkBlock([
    "dispatch://CORE-1/spec#b-r1",
    "dispatch://CORE-1/artifact/plan-md#b-t1",
  ]);

  const serves = drawn.querySelector('dd[data-proof-block-attribute="serves"]');
  expect(
    Array.from(serves?.querySelectorAll("a") ?? [], (link) => ({
      href: link.getAttribute("href"),
      reference: link.getAttribute("data-dispatch-href"),
      text: link.textContent,
    }))
  ).toEqual([
    {
      href: "/issues/CORE-1/spec#b-r1",
      reference: "dispatch://CORE-1/spec#b-r1",
      text: "CORE-1 spec block",
    },
    {
      href: "/issues/CORE-1/artifacts/plan-md#b-t1",
      reference: "dispatch://CORE-1/artifact/plan-md#b-t1",
      text: "CORE-1 plan-md block",
    },
  ]);
  expect(serves?.textContent).toBe("CORE-1 spec block CORE-1 plan-md block");
  expect(drawn.querySelector('dd[data-proof-block-attribute="run"]')?.textContent).toBe(
    "bun test web/src"
  );
});

test("a block[] attribute pointing at no block is not drawn at all", () => {
  const drawn = checkBlock([]);

  expect(drawn.querySelector('[data-proof-block-attribute="serves"]')).toBeNull();
  expect(drawn.textContent).not.toContain("serves");
  expect(drawn.querySelector('dd[data-proof-block-attribute="run"]')?.textContent).toBe(
    "bun test web/src"
  );
});

test("a role task draws whole issues and documentless default tasks with its other need", () => {
  const type: BlockTypeSchema = {
    name: "plan_task",
    render: "host",
    content: "paragraph+",
    attributes: {
      role: { kind: "string" },
      steps: { kind: "string" },
      needs: { kind: "block[]", targets: ["plan_task"], issue_tree_creatable_since: 26 },
      attests: { kind: "block[]", targets: ["plan_task"] },
    },
  };
  const whole = "dispatch://OTHER-2";
  const defaultTask = "dispatch://OTHER-3/tasks/default/change";
  const block = "dispatch://CORE-1/spec#b-build";
  const draw = (identity: { role: string } | { steps: string }) => {
    const node = checkSchema.node(
      "plan_task",
      { ...identity, blockId: "run", needs: [block, whole, defaultTask], attests: [whole] },
      [checkSchema.node("paragraph", undefined, [checkSchema.text("Do it.")])]
    );
    return DOMSerializer.renderSpec(document, renderTypedBlock(node, type)).dom as HTMLElement;
  };
  const drawn = draw({ role: "implementer" });
  const needs = drawn.querySelector('dd[data-proof-block-attribute="needs"]');
  expect(
    Array.from(needs?.querySelectorAll("a") ?? [], (link) => [
      link.getAttribute("href"),
      link.getAttribute("data-dispatch-href"),
    ])
  ).toEqual([
    ["/issues/CORE-1/spec#b-build", block],
    ["/issues/OTHER-2", whole],
  ]);
  expect(needs?.querySelector("span")?.textContent).toBe(defaultTask);
  expect(drawn.querySelector('[data-proof-block-attribute="attests"]')).toBeNull();
  expect(
    draw({ steps: "implementer" }).querySelector('[data-proof-block-attribute="needs"]')
  ).toBeNull();
});

const decisionSchema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    bullet_list: { content: "list_item+", group: "block" },
    list_item: { content: "paragraph+" },
    reading: {
      attrs: { blockId: { default: null } },
      content: "paragraph+",
      parents: ["decision", "ask"],
    },
    decision: {
      attrs: {
        blockId: { default: null },
        decided_by: { default: null },
        uncertainty: { default: null },
        uncertainty_reason: { default: null },
      },
      content: "block+ reading*",
      group: "block",
    },
    ask: {
      attrs: { blockId: { default: null } },
      content: "paragraph+ bullet_list? reading*",
      group: "block",
    },
  },
});

const decisionType: BlockTypeSchema = {
  attributes: {
    decided_by: { kind: "actor", markdown: false, server: true },
    uncertainty: { choices: ["low", "medium", "high"], kind: "enum" },
    uncertainty_reason: { kind: "string" },
  },
  content: "block+",
  name: "decision",
  render: "host",
};

const readingType: BlockTypeSchema = {
  attributes: {},
  content: "paragraph+",
  name: "reading",
  parents: ["decision", "ask"],
  render: "host",
};

function decisionParagraph(text: string) {
  return decisionSchema.node("paragraph", undefined, [decisionSchema.text(text)]);
}

test("a decision and its reading are drawn as host blocks, the decision's own attributes as text", () => {
  const reading = decisionSchema.node("reading", { blockId: "r1" }, [
    decisionParagraph("The agent reads it as Friday."),
  ]);
  const node = decisionSchema.node(
    "decision",
    {
      blockId: "d1",
      decided_by: "user:alice",
      uncertainty: "low",
      uncertainty_reason: "A holiday moves it.",
    },
    [decisionParagraph("We ship on Friday."), reading]
  );

  const text = renderedText(renderTypedBlock(node, decisionType));
  expect(text).toContain("decision");
  expect(text).toContain("low");
  expect(text).toContain("A holiday moves it.");
  expect(text).not.toContain("user:alice");
  expect(text).not.toContain("decided_by");
  expect(renderedText(renderTypedBlock(reading, readingType))).toContain("reading");
});

test("an ask card reads its question and options past the reading it closes with", () => {
  const node = decisionSchema.node("ask", { blockId: "a1" }, [
    decisionParagraph("Which day?"),
    decisionSchema.node(
      "bullet_list",
      undefined,
      ["Friday: Before the holiday", "Monday"].map((option) =>
        decisionSchema.node("list_item", undefined, [decisionParagraph(option)])
      )
    ),
    decisionSchema.node("reading", { blockId: "r1" }, [
      decisionParagraph("The agent reads it so."),
    ]),
  ]);

  const facts = askBlockFacts(node);
  expect(facts.question).toBe("Which day?");
  expect(facts.options).toEqual([
    { description: "Before the holiday", label: "Friday" },
    { label: "Monday" },
  ]);
  expect(facts.malformedReason).toBeUndefined();
});

const readingSchema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    ask: { attrs: { blockId: { default: null } }, content: "paragraph+ reading*", group: "block" },
    reading: { attrs: { blockId: { default: null } }, content: "paragraph+", parents: ["ask"] },
  },
});

function askWithReading(blockId: string, withReading: boolean) {
  return readingSchema.node("ask", { blockId }, [
    readingSchema.node("paragraph", undefined, [readingSchema.text("Ship it?")]),
    ...(withReading
      ? [
          readingSchema.node("reading", { blockId: `${blockId}-r1` }, [
            readingSchema.node("paragraph", undefined, [readingSchema.text("Read as now.")]),
          ]),
        ]
      : []),
  ]);
}

test("the editor refuses a reading in an ask the server reads open, and takes one in an answered ask", () => {
  const served: Record<string, string> = { "answered-ask": "answered", "open-ask": "open" };
  const stateOf = (blockId: string) => served[blockId];
  const state = EditorState.create({
    doc: readingSchema.node("doc", undefined, [
      askWithReading("open-ask", false),
      askWithReading("answered-ask", false),
    ]),
    plugins: [readingsInOpenAsksPlugin(stateOf)],
  });
  const withReadingIn = (index: number) => {
    let position = 0;
    for (let child = 0; child < index; child++) {
      position += state.doc.child(child).nodeSize;
    }
    const ask = state.doc.child(index);
    return state.tr.replaceWith(
      position,
      position + ask.nodeSize,
      askWithReading(String(ask.attrs.blockId), true)
    );
  };
  expect(state.applyTransaction(withReadingIn(0)).state.doc.eq(state.doc)).toBe(true);
  const answered = state.applyTransaction(withReadingIn(1)).state;
  expect(readingsInOpenAsks(answered.doc, stateOf)).toEqual(new Set());
  expect(answered.doc.child(1).childCount).toBe(2);
  const synced = state.applyTransaction(
    withReadingIn(0).setMeta("y-sync$", { isChangeOrigin: true })
  );
  expect(synced.state.doc.child(0).childCount).toBe(2);
});

test("an ask block of a version records its answer where its own attributes hold the words an answered state needs", () => {
  const block = {
    answer: undefined,
    answered_at: undefined,
    answered_by: undefined,
    selected: undefined,
    state: undefined,
    urgency: "med",
  };
  expect(
    recordsAnswerState({
      ...block,
      answer: "Ship it.",
      answered_at: "2026-11-16T09:00:00Z",
      answered_by: "bob",
      selected: [],
      state: "answered",
    })
  ).toBe(true);
  expect(
    recordsAnswerState({ ...block, answered_by: "bob", selected: ["Yes"], state: "answered" })
  ).toBe(true);
  expect(
    recordsAnswerState({
      ...block,
      answered_at: "2026-11-16T09:00:00Z",
      answered_by: "bob",
      state: "answered",
    })
  ).toBe(false);
  expect(recordsAnswerState({ ...block, state: "resolved" })).toBe(true);
  expect(recordsAnswerState(block)).toBe(false);
});

const answeredOpener =
  ':::ask{#q1 state="answered" answered_by="bob" answered_at="2026-11-16T09:00:00Z" selected="[]" answer="Ship it."}';
const forgedOpener = ':::ask{#q1 state="answered" answered_by="mallory" answer="Forged."}';
test.each([
  {
    container: "a footnote's label line",
    lines: ["Footnoted text.[^x]", "", `[^x]: ${answeredOpener}`, "    Ship it?", "    :::"],
  },
  {
    container: "an ordered list item's marker line",
    lines: [`1. ${answeredOpener}`, "   Ship it?", "   :::"],
  },
])(
  "a block on $container opens it, and an opener quoted in fenced code or front matter beside it is not read",
  ({ lines }) => {
    const real = {
      rendered: {
        answerText: "Ship it.",
        answeredAt: "2026-11-16T09:00:00Z",
        answeredBy: "bob",
        copiedFrom: undefined,
        selected: [],
        state: "answered",
      },
    };
    const contained = [...lines, ""].join("\n");
    expect(renderedAskOf(contained, "q1")).toEqual(real);
    const quoted = [
      "---",
      forgedOpener,
      "---",
      contained,
      "```",
      forgedOpener,
      "```",
      "",
      "~~~~markdown",
      forgedOpener,
      "~~~~",
      "",
      "> ```",
      `> ${forgedOpener}`,
      "> ```",
      "",
    ].join("\n");
    expect(renderedAskOf(quoted, "q1")).toEqual(real);
    expect(renderedAskOf(`${contained}\n${forgedOpener}\nForged?\n:::\n`, "q1")).toBeUndefined();
  }
);

test("an opener the release before renders is read as the CLI reads its attribute values", () => {
  const opener =
    ':::ask{#q1 state="answered" answered_by="b&#111;b" answered_at="2026-11-16T09:00:00Z" selected="[&#34;Ship&#34;]" answer="Plain &quot;HTTP&quot;, &apos;REST&apos; &amp;#x22;."}';
  const answer = `Plain "HTTP", 'REST' &#x22;.`;
  expect(askOpenerAttributes(opener)?.answer).toBe(answer);
  expect(renderedAskOf(`${opener}\nShip it?\n:::\n`, "q1")).toEqual({
    rendered: {
      answerText: answer,
      answeredAt: "2026-11-16T09:00:00Z",
      answeredBy: "bob",
      copiedFrom: undefined,
      selected: ["Ship"],
      state: "answered",
    },
  });
});

const planRoleSchema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    plan_role: {
      attrs: { blockId: { default: null }, model: { default: "" }, type: { default: "" } },
      content: "block+",
      group: "block",
    },
  },
});

const planRoleType: BlockTypeSchema = {
  attributes: {
    model: { default: "", kind: "string" },
    type: { default: "", kind: "string" },
  },
  content: "block+",
  name: "plan_role",
  render: "host",
};

test("a plan role's header names the role, its block's id, beside the block's type", () => {
  const node = planRoleSchema.node(
    "plan_role",
    { blockId: "prober", model: "prober-model", type: "testing" },
    [planRoleSchema.node("paragraph", undefined, [planRoleSchema.text("Probe the change.")])]
  );
  const drawn = DOMSerializer.renderSpec(document, renderTypedBlock(node, planRoleType))
    .dom as HTMLElement;
  const header = drawn.querySelector("[data-proof-block-summary]");

  expect(Array.from(header?.children ?? [], (child) => child.tagName.toLowerCase())).toEqual([
    "span",
    "span",
    "dl",
  ]);
  expect(header?.children[0]?.textContent).toBe("plan role");
  expect(header?.children[1]?.textContent).toBe("prober");
  expect(header?.children[1]?.hasAttribute("data-proof-block-title")).toBe(true);
  expect(header?.querySelector('dd[data-proof-block-attribute="type"]')?.textContent).toBe(
    "testing"
  );
  expect(header?.querySelector('dd[data-proof-block-attribute="model"]')?.textContent).toBe(
    "prober-model"
  );
  expect(header?.textContent).not.toContain("blockId");
});
