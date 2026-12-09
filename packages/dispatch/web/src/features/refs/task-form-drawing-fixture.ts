/**
 * The trees the drawing rows of the task form's comment draw (`task-comments.ts`): each pmdoc's
 * generated reading of one of its Markdown files, as the tree the server sends for it. The
 * corpus's come through `fixture` (`__tests__/pmdoc-fixtures.ts`), each the tree Go's `Parse`
 * reads the file into too (`pmdoc/parse_test.go`); the near set's come from `task-form-near.json`
 * beside it, whose comment-only paragraph Go's document parser refuses. A case no file spells - a
 * hard break beside the comment, a plain item inside a task - is built from those trees' own
 * nodes. Each case says how many comments a drawing of the whole text hides, and the value of
 * every comment it still draws, in document order.
 *
 * `withoutFormComments` is the reference a row draws beside the real tree: a copy with only the
 * comment of each task that opens with it alone taken out, read off the JSON, never by cutting
 * the comment's characters out of Markdown, so a drawing of it is what Dispatch draws, as it
 * always has, of the same task with an empty first paragraph and its blocks.
 */

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { fixture } from "../../__tests__/pmdoc-fixtures";
import type { DisplayTree } from "../../api/types";

/** The comment's characters. */
export const COMMENT = "<!-- -->";

/** The near set's table, beside the corpus's. */
const NEAR_PATH = fileURLToPath(
  new URL(
    "../../../../../envoy/internal/dispatch/pmdoc/testdata/task-form-near.json",
    import.meta.url
  )
);

/** The near set's readings, by name; a file the engine refuses carries no tree. */
const near = new Map(
  (JSON.parse(readFileSync(NEAR_PATH, "utf8")) as { name: string; pm_json?: DisplayTree }[]).map(
    (entry) => [entry.name, entry.pm_json]
  )
);

/** A fresh copy of the tree pmdoc's generator records for the file `name`, of the corpus or of
 *  the near set: each row gets its own, so a drawing that changed one would change no other. */
export function formTree(name: string): DisplayTree {
  const tree = near.has(name) ? near.get(name) : fixture(name).pm_json;
  if (tree === undefined) throw new Error(`pmdoc's generator records no tree for ${name}`);
  return structuredClone(tree) as DisplayTree;
}

/** The children of a tree node, which a case builds a new node from. */
function contentOf(node: DisplayTree): DisplayTree[] {
  return (node.content ?? []) as DisplayTree[];
}

/** The children of the first item of the first list of the file `name`. */
function firstItemOf(name: string): DisplayTree[] {
  return contentOf(contentOf(contentOf(formTree(name))[0])[0]);
}

/** The task of `task-form-checked-heading` holding `content` in place of its own. */
function checkedTaskHolding(content: DisplayTree[]): DisplayTree {
  const doc = formTree("task-form-checked-heading");
  const [list] = contentOf(doc);
  const [task] = contentOf(list);
  return { ...doc, content: [{ ...list, content: [{ ...task, content }] }] };
}

/** One drawing case: its tree, how many comments a whole-text drawing of it hides, and the
 *  values of the comments it draws. */
export interface DrawingCase {
  readonly name: string;
  readonly tree: () => DisplayTree;
  readonly hidden: number;
  readonly shown: readonly string[];
}

/** The forms: each a task, or a task in a task, whose first paragraph holds the comment alone and
 *  is followed by a block, with the task's box ticked as the name says. */
export const FORMS = [
  { checked: true, name: "task-form-checked-heading" },
  { checked: false, name: "task-form-unchecked-heading" },
  { checked: true, name: "task-form-checked-quote" },
  { checked: false, name: "task-form-unchecked-quote" },
] as const;

const STATES = ["checked", "unchecked"] as const;

/** Every case of "Drawing predicate cases", the forms first. */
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

/** Whether `node`, read off its JSON alone, is a task whose first child is a paragraph holding
 *  one node, the comment. */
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

/** The reference tree of `tree`: a copy with the comment of each task that opens with it alone
 *  taken out, the task's state, its emptied first paragraph and the blocks after it kept. */
export function withoutFormComments(tree: DisplayTree): DisplayTree {
  if (tree.content === undefined) return tree;
  const content = contentOf(tree).map(withoutFormComments);
  if (opensWithFormComment(tree)) {
    const [first, ...rest] = content;
    return { ...tree, content: [{ attrs: first.attrs, type: first.type }, ...rest] };
  }
  return { ...tree, content };
}

/** The value of each `html` node `tree` holds, in document order. */
export function htmlValues(tree: DisplayTree): string[] {
  const value = (tree.attrs as { readonly value?: unknown } | undefined)?.value;
  const own = tree.type === "html" && typeof value === "string" ? [value] : [];
  return [...own, ...contentOf(tree).flatMap(htmlValues)];
}
