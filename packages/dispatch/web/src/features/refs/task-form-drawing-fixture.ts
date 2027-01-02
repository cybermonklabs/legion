import type { DisplayTree } from "@legion/contracts";
import { fixture, taskFormNearFixtures } from "../../__tests__/pmdoc-fixtures";

export const COMMENT = "<!-- -->";

const near = new Map(taskFormNearFixtures().map((entry) => [entry.name, entry.pm_json]));

export function formTree(name: string): DisplayTree {
  const tree = near.has(name) ? near.get(name) : fixture(name).pm_json;
  if (tree === undefined) throw new Error(`pmdoc's generator records no tree for ${name}`);
  return structuredClone(tree) as DisplayTree;
}

function contentOf(node: DisplayTree): DisplayTree[] {
  return (node.content ?? []) as DisplayTree[];
}

function firstItemOf(name: string): DisplayTree[] {
  return contentOf(contentOf(contentOf(formTree(name))[0])[0]);
}

function checkedTaskHolding(content: DisplayTree[]): DisplayTree {
  const doc = formTree("task-form-checked-heading");
  const [list] = contentOf(doc);
  const [task] = contentOf(list);
  return { ...doc, content: [{ ...list, content: [{ ...task, content }] }] };
}

export interface DrawingCase {
  readonly name: string;
  readonly tree: () => DisplayTree;
  readonly hidden: number;
  readonly shown: readonly string[];
}

export const FORMS = [
  { checked: true, name: "task-form-checked-heading" },
  { checked: false, name: "task-form-unchecked-heading" },
  { checked: true, name: "task-form-checked-quote" },
  { checked: false, name: "task-form-unchecked-quote" },
] as const;

const STATES = ["checked", "unchecked"] as const;

export const DRAWING_CASES: readonly DrawingCase[] = [
  ...FORMS.map(({ name }) => ({ hidden: 1, name, shown: [], tree: () => formTree(name) })),
  ...STATES.map((state) => ({
    hidden: 2,
    name: `task-form-nested-task-${state}`,
    shown: [],
    tree: () => formTree(`task-form-nested-task-${state}`),
  })),
  ...STATES.flatMap((state) => [
    {
      hidden: 0,
      name: `inline-drawing-other-${state}`,
      shown: ["<!-- c -->"],
      tree: () => formTree(`inline-drawing-other-${state}`),
    },
    ...["before", "after", "later"].map((place) => ({
      hidden: 0,
      name: `inline-drawing-${place}-${state}`,
      shown: [COMMENT],
      tree: () => formTree(`inline-drawing-${place}-${state}`),
    })),
  ]),
  {
    hidden: 0,
    name: "inline-two-spaces",
    shown: [COMMENT],
    tree: () => formTree("inline-two-spaces"),
  },
  {
    hidden: 0,
    name: "hard break beside the comment",
    shown: [COMMENT],
    tree: () => {
      const [paragraph, heading] = firstItemOf("task-form-checked-heading");
      const [breaking] = contentOf(formTree("hard-break-before-inline-html-then-a-paragraph"));
      const hardbreak = contentOf(breaking).find((node) => node.type === "hardbreak");
      if (hardbreak === undefined) throw new Error("the fixture holds no hard break");
      return checkedTaskHolding([
        { ...paragraph, content: [...contentOf(paragraph), hardbreak] },
        heading,
      ]);
    },
  },
  {
    hidden: 0,
    name: "inline-drawing-plain-item",
    shown: [COMMENT],
    tree: () => formTree("inline-drawing-plain-item"),
  },
  {
    hidden: 0,
    name: "inline-drawing-plain-paragraph",
    shown: [COMMENT],
    tree: () => formTree("inline-drawing-plain-paragraph"),
  },
  {
    hidden: 0,
    name: "plain item inside a task",
    shown: [COMMENT],
    tree: () => {
      const [words] = firstItemOf("inline-drawing-later-checked");
      const [plainList] = contentOf(formTree("inline-drawing-plain-item"));
      return checkedTaskHolding([words, plainList]);
    },
  },
];

function opensWithFormComment(node: DisplayTree): boolean {
  const attrs = node.attrs as { readonly checked?: unknown } | undefined;
  const [first] = contentOf(node);
  const inline = first === undefined ? [] : contentOf(first);
  const value = (inline[0]?.attrs as { readonly value?: unknown } | undefined)?.value;
  return (
    node.type === "list_item" &&
    typeof attrs?.checked === "boolean" &&
    first?.type === "paragraph" &&
    inline.length === 1 &&
    inline[0]?.type === "html" &&
    value === COMMENT
  );
}

export function withoutFormComments(tree: DisplayTree): DisplayTree {
  if (tree.content === undefined) return tree;
  const content = contentOf(tree).map(withoutFormComments);
  if (opensWithFormComment(tree)) {
    const [first, ...rest] = content;
    return { ...tree, content: [{ attrs: first.attrs, type: first.type }, ...rest] };
  }
  return { ...tree, content };
}

export function htmlValues(tree: DisplayTree): string[] {
  const value = (tree.attrs as { readonly value?: unknown } | undefined)?.value;
  const own = tree.type === "html" && typeof value === "string" ? [value] : [];
  return [...own, ...contentOf(tree).flatMap(htmlValues)];
}
