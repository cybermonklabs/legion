/** The task form's comment in a ProseMirror JSON tree, read off the JSON alone: where each `html`
 *  node of a tree stands, which of them the shared predicate takes
 *  (`isTaskFormCommentParagraph` in `packages/proof-editor/src/task-form-comment.ts`, restated
 *  here over JSON because that predicate reads ProseMirror nodes and a response's tree is JSON),
 *  the copy of a tree with one identified comment taken out that the reference's page draws
 *  (`./builds.ts`), and the comparisons the rows make between the tree a response carried and the
 *  tree a drawing consumed.
 *
 *  Nothing here reads or writes Markdown: a reference tree is the response's own tree with one
 *  node removed, never a parse of Markdown with the comment's characters cut out of it. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { textOf } from "../witness/step-edits";

/** The comment's characters, exactly. */
export const COMMENT = "<!-- -->";

/** Where one node stands: the index of each node on the way down from the root. */
export type TreePath = readonly number[];

/** One `html` node of a tree, in document order. */
export interface HtmlOccurrence {
  readonly path: TreePath;
  readonly value: string;
  /** The node's place among the tree's `html` nodes whose value is exactly `COMMENT`, which is
   *  what a cut's eligible ordinals count (`snippet_tree_task_comments`); null for another
   *  value. */
  readonly ordinal: number | null;
  /** Whether the shared predicate takes the paragraph it stands in: the node is the one child of
   *  a paragraph that is the first child of a list item whose `checked` is a boolean. Only a tree
   *  that is its text whole can answer this; a cut is judged by its producer's ordinals. */
  readonly qualifies: boolean;
}

function childrenOf(node: DocumentJSON): readonly DocumentJSON[] {
  return node.content ?? [];
}

/** Every `html` node of `tree`, in document order. */
export function htmlOccurrences(tree: DocumentJSON): HtmlOccurrence[] {
  const found: HtmlOccurrence[] = [];
  let ordinal = 0;
  const walk = (node: DocumentJSON, path: TreePath, ancestors: readonly DocumentJSON[]): void => {
    if (node.type === "html") {
      const value = node.attrs?.value;
      const exact = value === COMMENT;
      const paragraph = ancestors.at(-1);
      const item = ancestors.at(-2);
      const qualifies =
        exact &&
        paragraph !== undefined &&
        item !== undefined &&
        paragraph.type === "paragraph" &&
        childrenOf(paragraph).length === 1 &&
        path.at(-2) === 0 &&
        item.type === "list_item" &&
        typeof item.attrs?.checked === "boolean";
      found.push({
        ordinal: exact ? ordinal : null,
        path,
        qualifies,
        value: typeof value === "string" ? value : String(value),
      });
      if (exact) ordinal += 1;
      return;
    }
    childrenOf(node).forEach((child, index) => {
      walk(child, [...path, index], [...ancestors, node]);
    });
  };
  walk(tree, [], []);
  return found;
}

/** The node at `path` of `tree`. */
function nodeAt(tree: DocumentJSON, path: TreePath): DocumentJSON {
  let node = tree;
  for (const index of path) {
    const child = childrenOf(node)[index];
    if (child === undefined) throw new Error(`the tree holds no node at ${path.join(".")}`);
    node = child;
  }
  return node;
}

/** What a task form holds, read off the tree a surface was given: the one comment the predicate
 *  takes, the box of its task and the block after the comment's paragraph. */
export interface FormInput {
  readonly comment: HtmlOccurrence;
  readonly checked: boolean;
  readonly block: { readonly type: string; readonly text: string } | null;
}

/** The task form of `tree`: its one comment the predicate takes, with the task's state and the
 *  block that follows the comment's paragraph in the task. Throws, naming what the tree holds,
 *  where the predicate takes no comment or more than one: a response that dropped the comment,
 *  its task or its state fails here. With `qualifying` false it reads the tree's first `<!-- -->`
 *  in a task instead, whether or not the predicate takes it: the form a cut right after that
 *  comment holds, where words after it in the whole text keep the predicate from taking it. */
export function formInputOf(tree: DocumentJSON, what: string, qualifying = true): FormInput {
  const occurrences = htmlOccurrences(tree);
  const taken = qualifying
    ? occurrences.filter((occurrence) => occurrence.qualifies)
    : occurrences.filter((occurrence) => occurrence.value === COMMENT).slice(0, 1);
  if (taken.length !== 1) {
    throw new Error(
      `${what}: the tree holds ${taken.length} task-form comments where it should hold one; ` +
        `its html nodes are ${JSON.stringify(occurrences)}`
    );
  }
  const [comment] = taken;
  const item = nodeAt(tree, comment.path.slice(0, -2));
  const after = childrenOf(item)[1];
  const checked = item.attrs?.checked;
  if (typeof checked !== "boolean") throw new Error(`${what}: the comment's item holds no state`);
  return {
    block: after === undefined ? null : { text: textOf(after), type: after.type },
    checked,
    comment,
  };
}

/** A copy of `tree` with the node at `path` taken out, which must be an `html` node whose value is
 *  exactly `COMMENT`: the counterfactual reference, the same tree with only that atom removed and
 *  its paragraph, its task's state and every other node kept. `tree` is not changed. */
export function withoutCommentAt(tree: DocumentJSON, path: TreePath): DocumentJSON {
  const removed = nodeAt(tree, path);
  if (removed.type !== "html" || removed.attrs?.value !== COMMENT) {
    throw new Error(
      `the node at ${path.join(".")} is no ${COMMENT} atom: ${JSON.stringify(removed)}`
    );
  }
  const copy = (node: DocumentJSON, depth: number): DocumentJSON => {
    if (depth === path.length - 1) {
      const kept = childrenOf(node).filter((_child, index) => index !== path[depth]);
      if (kept.length > 0) return { ...node, content: kept };
      // An emptied paragraph carries no `content` member, as ProseMirror writes an empty one.
      const { content: _content, ...empty } = node;
      return empty;
    }
    return {
      ...node,
      content: childrenOf(node).map((child, index) =>
        index === path[depth] ? copy(child, depth + 1) : child
      ),
    };
  };
  const reference = structuredClone(copy(tree, 0));
  const before = htmlOccurrences(tree).length;
  const after = htmlOccurrences(reference).length;
  if (after !== before - 1) {
    throw new Error(
      `the reference removed ${before - after} html nodes where it should remove one`
    );
  }
  return reference;
}

/** Where `actual` differs from `expected`, each difference a sentence with its path: a node's
 *  type, its text, its marks' types, the number of its children, and every attribute `expected`
 *  spells. An attribute only `actual` holds is not read, since a decoded node carries each
 *  attribute of its type and a response names only those its writer writes; a null `expected`
 *  attribute is met by a null or absent one. The answer is empty where the trees agree. */
export function treeDifferences(
  expected: DocumentJSON,
  actual: DocumentJSON,
  at = "doc"
): string[] {
  const differences: string[] = [];
  if (expected.type !== actual.type) {
    return [`${at}: a ${actual.type} where the response holds a ${expected.type}`];
  }
  if ((expected.text ?? null) !== (actual.text ?? null)) {
    differences.push(
      `${at}: text ${JSON.stringify(actual.text)}, not ${JSON.stringify(expected.text)}`
    );
  }
  const expectedMarks = (expected.marks ?? []).map((mark) => mark.type).join(",");
  const actualMarks = (actual.marks ?? []).map((mark) => mark.type).join(",");
  if (expectedMarks !== actualMarks) {
    differences.push(`${at}: marks [${actualMarks}], not [${expectedMarks}]`);
  }
  for (const [key, value] of Object.entries(expected.attrs ?? {})) {
    const held = actual.attrs?.[key];
    const same =
      value === null
        ? held === null || held === undefined
        : JSON.stringify(value) === JSON.stringify(held);
    if (!same) {
      differences.push(`${at}: ${key} ${JSON.stringify(held)}, not ${JSON.stringify(value)}`);
    }
  }
  const expectedChildren = childrenOf(expected);
  const actualChildren = childrenOf(actual);
  if (expectedChildren.length !== actualChildren.length) {
    differences.push(
      `${at}: ${actualChildren.length} children, not ${expectedChildren.length} ` +
        `(${actualChildren.map((child) => child.type).join(",")} for ` +
        `${expectedChildren.map((child) => child.type).join(",")})`
    );
    return differences;
  }
  expectedChildren.forEach((child, index) => {
    differences.push(
      ...treeDifferences(child, actualChildren[index], `${at}.${index}:${child.type}`)
    );
  });
  return differences;
}

/** `value` with the keys of every object in it in sorted order, at every depth. */
function sortedKeys(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sortedKeys);
  if (value === null || typeof value !== "object") return value;
  const sorted: Record<string, unknown> = {};
  for (const key of Object.keys(value).sort()) {
    sorted[key] = sortedKeys((value as Record<string, unknown>)[key]);
  }
  return sorted;
}

/** `tree` as two editors' trees, or a stored tree and an editor's, are compared: every attribute
 *  whose value is null left out, as Yjs stores none, and each `blockId` the fixture did not hold
 *  renamed by the order it first appears in, since a block a key creates is given a fresh id by
 *  each page. The fixture's own ids stay as they are. These are the only fields left out of the
 *  comparison. The keys of each attribute set and mark are put in sorted order, which says
 *  nothing about the tree: a Yjs element keeps its attributes in the order they were first set,
 *  which for a tree the server wrote is by name (`Attrs.entries`, `pmdoc/attrs.go`), while
 *  ProseMirror's `toJSON` writes them in its schema's order. */
export function comparable(tree: DocumentJSON, fixtureIds: ReadonlySet<string>): DocumentJSON {
  const renamed = new Map<string, string>();
  const walk = (node: DocumentJSON): DocumentJSON => {
    const attrs: Record<string, unknown> = {};
    for (const key of Object.keys(node.attrs ?? {}).sort()) {
      const value = node.attrs?.[key];
      if (value === null || value === undefined) continue;
      if (key === "blockId" && typeof value === "string" && !fixtureIds.has(value)) {
        const name = renamed.get(value) ?? `new-block-${renamed.size + 1}`;
        renamed.set(value, name);
        attrs[key] = name;
        continue;
      }
      attrs[key] = sortedKeys(value);
    }
    const content = childrenOf(node).map(walk);
    const marks = node.marks ?? [];
    return {
      type: node.type,
      ...(Object.keys(attrs).length === 0 ? {} : { attrs }),
      ...(content.length === 0 ? {} : { content }),
      ...(node.text === undefined ? {} : { text: node.text }),
      ...(marks.length === 0 ? {} : { marks: sortedKeys(marks) as DocumentJSON["marks"] }),
    };
  };
  return walk(tree);
}

/** Where `actual` differs from `expected`, both read as `comparable` reads them under
 *  `fixtureIds`, each difference a sentence with its path that names `actual`'s value, then
 *  `expected`'s: a node's type, its text, its marks, every attribute either tree holds, and its
 *  children. Unlike `treeDifferences`, an attribute only `actual` holds is a difference too, so
 *  the answer is empty exactly where the two comparable trees are equal. */
export function comparableDifferences(
  expected: DocumentJSON,
  actual: DocumentJSON,
  fixtureIds: ReadonlySet<string>
): string[] {
  const differences: string[] = [];
  // Both the comparison and the sentence read a value this way, so an absent one is named.
  const spelled = (value: unknown): string =>
    value === undefined ? "absent" : JSON.stringify(value);
  const walk = (wanted: DocumentJSON, held: DocumentJSON, at: string): void => {
    if (wanted.type !== held.type) {
      differences.push(`${at}: a ${held.type}, not a ${wanted.type}`);
      return;
    }
    const keys = new Set([...Object.keys(wanted.attrs ?? {}), ...Object.keys(held.attrs ?? {})]);
    const fields: [string, unknown, unknown][] = [
      ["text", wanted.text, held.text],
      ["marks", wanted.marks, held.marks],
    ];
    for (const key of [...keys].sort()) {
      fields.push([`attrs.${key}`, wanted.attrs?.[key], held.attrs?.[key]]);
    }
    for (const [field, want, have] of fields) {
      if (spelled(want) !== spelled(have)) {
        differences.push(`${at}: ${field} ${spelled(have)}, not ${spelled(want)}`);
      }
    }
    const wantedChildren = childrenOf(wanted);
    const heldChildren = childrenOf(held);
    if (wantedChildren.length !== heldChildren.length) {
      differences.push(
        `${at}: ${heldChildren.length} children, not ${wantedChildren.length} ` +
          `(${heldChildren.map((child) => child.type).join(",")} for ` +
          `${wantedChildren.map((child) => child.type).join(",")})`
      );
      return;
    }
    wantedChildren.forEach((child, index) => {
      walk(child, heldChildren[index], `${at}.${index}:${child.type}`);
    });
  };
  walk(comparable(expected, fixtureIds), comparable(actual, fixtureIds), "doc");
  return differences;
}

/** Every `blockId` `tree` holds. */
export function blockIdsOf(tree: DocumentJSON): Set<string> {
  const ids = new Set<string>();
  const walk = (node: DocumentJSON): void => {
    const id = node.attrs?.blockId;
    if (typeof id === "string") ids.add(id);
    childrenOf(node).forEach(walk);
  };
  walk(tree);
  return ids;
}
