/**
 * Which `<!-- -->` of a drawn tree is the task form's comment, and so draws as nothing.
 *
 * A task whose first paragraph is empty is written `- [x] <!-- -->`, with its block on the next
 * line, and the server keeps that comment in the tree it sends: an `html` node alone in the task's
 * first paragraph. Every place that draws a tree, a body, a preview or a line of plain words,
 * hides that node and keeps the task's box, its state, its empty paragraph and the blocks after
 * it, while the tree, the stored Markdown and every source keep the comment's bytes.
 *
 * Whether a comment is the form's is a fact of the text the comment was written in, which a tree
 * holds only when it is that text whole. A cut of a text - a search hit's 24 words, a graph
 * excerpt, the start of an ask's answer - can drop the task around a comment, or the words after
 * it, so a cut that looks like a task says nothing. So a drawing is handed a scope with its tree:
 * `WHOLE_TEXT` for a tree that is its text whole, which is judged by the shared predicate
 * (`isTaskFormCommentParagraph`, at each paragraph's own parent and index), and a cut, which hides
 * exactly the comments its producer judged on the whole text, named by their ordinals among the
 * cut's `<!-- -->` nodes in document order, and no other. A cut whose producer named none is
 * `EMPTY_CUT`, and draws every comment as written.
 *
 * A scope is a value of the render that draws it: nothing here marks a node, and a node a cache
 * hands to two drawings is judged in each by its own scope and place.
 */

import type { Fragment, ProseMirrorNode } from "@legion/proof-editor/display";
import {
  isTaskFormCommentParagraph,
  TASK_FORM_COMMENT,
} from "@legion/proof-editor/task-form-comment";

import type { DisplayTree } from "../../api/types";

/** How a drawing tells the task form's comments in its tree (the head of this file). */
export type TaskCommentScope =
  | { readonly kind: "whole" }
  | {
      readonly kind: "cut";
      /** Ordinals among the tree's `<!-- -->` nodes, in document order, of the comments to hide. */
      readonly eligible: readonly number[];
    };

/** The scope of a tree that is its text whole. */
export const WHOLE_TEXT: TaskCommentScope = Object.freeze({ kind: "whole" });

/** The scope of a cut whose producer named no comment to hide. */
export const EMPTY_CUT: TaskCommentScope = Object.freeze({ kind: "cut", eligible: [] });

/** Each list of ordinals `cutScope` was handed, with the scope it answered for it. */
const cutScopes = new WeakMap<readonly number[], TaskCommentScope>();

/** The scope of a cut that hides the comments `eligible` names: `EMPTY_CUT` where it names none,
 *  and otherwise one value for each list, since a drawing redraws on a new scope: a row drawn
 *  again from the same answer, whose list is the same array, keeps its drawing. */
export function cutScope(eligible: readonly number[]): TaskCommentScope {
  if (eligible.length === 0) return EMPTY_CUT;
  let scope = cutScopes.get(eligible);
  if (scope === undefined) {
    scope = { kind: "cut", eligible };
    cutScopes.set(eligible, scope);
  }
  return scope;
}

/** The scope of a reference target's block text: the tree the read sends of it is the whole block
 *  (`api/reference_targets.go` `blockTrees`), and the Markdown a caller draws without one can be
 *  the block's stored excerpt, a cut (`refs/heads.go` `BlockExcerpt`). */
export function blockTextScope(tree: DisplayTree | undefined): TaskCommentScope {
  return tree === undefined ? EMPTY_CUT : WHOLE_TEXT;
}

/** Whether `node` is an `html` node whose value is exactly the comment. */
function isComment(node: ProseMirrorNode): boolean {
  return node.type.name === "html" && node.attrs.value === TASK_FORM_COMMENT;
}

/** A drawing's pass over its tree in document order: its scope, and how many of the tree's
 *  `<!-- -->` nodes it has passed, which a cut's ordinals count. One per drawing. */
interface TaskCommentWalk {
  readonly scope: TaskCommentScope;
  seen: number;
}

/** A pass for one drawing of a tree under `scope`. */
function taskCommentWalk(scope: TaskCommentScope): TaskCommentWalk {
  return { scope, seen: 0 };
}

/**
 * The inline content `textblock` draws on `walk`'s pass: its own content, unless the scope hides a
 * comment of it, and then that content without the comment - an empty fragment for the task
 * form's paragraph. `parent` and `index` are where the textblock stands (`null` for a node with no
 * parent). A drawing hands every textblock of its tree here once, in document order, so that a
 * cut's ordinals count its `<!-- -->` nodes as its producer counted them. The tree is not
 * changed: the content without the comment is a fragment of the drawing's own.
 */
function drawnInline(
  walk: TaskCommentWalk,
  textblock: ProseMirrorNode,
  parent: ProseMirrorNode | null,
  index: number
): Fragment {
  const content = textblock.content;
  if (walk.scope.kind === "whole") {
    return isTaskFormCommentParagraph(textblock, parent, index) ? content.cut(0, 0) : content;
  }
  let drawn = content;
  // Offsets into `drawn`, which loses each comment it drops before the next one is reached.
  let removed = 0;
  content.forEach((child, offset) => {
    if (!cutHidesComment(walk, child)) return;
    const at = offset - removed;
    drawn = drawn.cut(0, at).append(drawn.cut(at + child.nodeSize));
    removed += child.nodeSize;
  });
  return drawn;
}

/** Whether this inline child is hidden by the cut, counting exact comment atoms in document
 *  order. Whole-text classification belongs to the paragraph predicate in `drawnInline`. */
function cutHidesComment(walk: TaskCommentWalk, node: ProseMirrorNode): boolean {
  const { scope } = walk;
  if (scope.kind === "whole" || !isComment(node)) return false;
  const hidden = scope.eligible.includes(walk.seen);
  walk.seen += 1;
  return hidden;
}

/**
 * The tree a block drawing serializes for `doc` under `scope`: `doc` itself where the scope hides
 * none of its comments, which `EMPTY_CUT` answers with no pass over the tree; otherwise a copy for
 * this drawing alone, in which each hidden comment is gone from its textblock (`drawnInline`, at
 * the place the textblock stands in `doc`) and every node holding no hidden comment is `doc`'s own
 * node. A serializer drawing the copy whole, or a node of it on its own, so draws the task form's
 * paragraph empty however much of its item it has lost sight of. `doc` is not changed.
 */
export function drawnTree(doc: ProseMirrorNode, scope: TaskCommentScope): ProseMirrorNode {
  if (scope.kind === "cut" && scope.eligible.length === 0) return doc;
  const walk = taskCommentWalk(scope);
  const drawn = (
    node: ProseMirrorNode,
    parent: ProseMirrorNode | null,
    index: number
  ): ProseMirrorNode => {
    if (node.isTextblock) {
      const content = drawnInline(walk, node, parent, index);
      return content === node.content ? node : node.copy(content);
    }
    let content = node.content;
    node.forEach((child, _offset, at) => {
      const shown = drawn(child, node, at);
      if (shown !== child) content = content.replaceChild(at, shown);
    });
    return content === node.content ? node : node.copy(content);
  };
  return drawn(doc, null, 0);
}

/**
 * The ordinals, among the `<!-- -->` nodes of `whole` in document order, of those that are the
 * task form's comment: what a cut of `whole` that keeps those nodes in the same order hides. A
 * caller that cuts a prefix of a whole tree it holds names the cut's scope from these.
 */
export function taskFormOrdinals(whole: ProseMirrorNode): number[] {
  const ordinals: number[] = [];
  let seen = 0;
  whole.descendants((node, _position, parent, index) => {
    if (!node.isTextblock) return true;
    const form = isTaskFormCommentParagraph(node, parent, index);
    node.forEach((child) => {
      if (isComment(child)) {
        if (form) ordinals.push(seen);
        seen += 1;
      }
    });
    return false;
  });
  return ordinals;
}

/** How many `<!-- -->` nodes `doc` holds. */
export function commentCount(doc: ProseMirrorNode): number {
  let count = 0;
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    node.forEach((child) => {
      if (isComment(child)) count += 1;
    });
    return false;
  });
  return count;
}
