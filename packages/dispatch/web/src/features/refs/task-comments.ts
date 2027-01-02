import type { DisplayTree } from "@legion/contracts";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import {
  isTaskFormCommentParagraph,
  TASK_FORM_COMMENT,
} from "@legion/proof-editor/task-form-comment";

export type TaskCommentScope =
  | { readonly kind: "whole" }
  | {
      readonly kind: "cut";
      readonly eligible: readonly number[];
    };

declare global {
  const __DISPATCH_TEST_HOOKS__: boolean | undefined;

  interface Window {
    __taskDrawingProbe?: (
      name:
        | "paintInlineMarkdown"
        | "paintBlock"
        | "replaceBlockInSlices"
        | "buildBlockInSlices"
        | "plainLines",
      doc: ProseMirrorNode,
      scope: TaskCommentScope
    ) => void;
  }
}

export const WHOLE_TEXT: TaskCommentScope = Object.freeze({ kind: "whole" });

export const EMPTY_CUT: TaskCommentScope = Object.freeze({ kind: "cut", eligible: [] });

const cutScopes = new WeakMap<readonly number[], TaskCommentScope>();

export function cutScope(eligible: readonly number[]): TaskCommentScope {
  if (eligible.length === 0) return EMPTY_CUT;
  let scope = cutScopes.get(eligible);
  if (scope === undefined) {
    scope = { kind: "cut", eligible };
    cutScopes.set(eligible, scope);
  }
  return scope;
}

export function blockTextScope(tree: DisplayTree | undefined): TaskCommentScope {
  return tree === undefined ? EMPTY_CUT : WHOLE_TEXT;
}

function isComment(node: ProseMirrorNode): boolean {
  return node.type.name === "html" && node.attrs.value === TASK_FORM_COMMENT;
}

export function drawnTree(doc: ProseMirrorNode, scope: TaskCommentScope): ProseMirrorNode {
  if (scope.kind === "cut" && scope.eligible.length === 0) return doc;
  let seen = 0;
  const drawn = (
    node: ProseMirrorNode,
    parent: ProseMirrorNode | null,
    index: number
  ): ProseMirrorNode => {
    let content = node.content;
    if (!node.isTextblock) {
      node.forEach((child, _offset, at) => {
        const shown = drawn(child, node, at);
        if (shown !== child) content = content.replaceChild(at, shown);
      });
    } else if (scope.kind === "whole") {
      if (isTaskFormCommentParagraph(node, parent, index)) content = content.cut(0, 0);
    } else {
      let removed = 0;
      node.forEach((child, offset) => {
        if (!isComment(child)) return;
        const hidden = scope.eligible.includes(seen);
        seen += 1;
        if (!hidden) return;
        const at = offset - removed;
        content = content.cut(0, at).append(content.cut(at + child.nodeSize));
        removed += child.nodeSize;
      });
    }
    return content === node.content ? node : node.copy(content);
  };
  return drawn(doc, null, 0);
}

function titleOf(node: ProseMirrorNode): string {
  const title: unknown = node.attrs.title;
  return node.isLeaf || node.isTextblock || typeof title !== "string" ? "" : title.trim();
}

export function withTitles(doc: ProseMirrorNode): ProseMirrorNode {
  const { schema } = doc.type;
  const titled = (node: ProseMirrorNode): ProseMirrorNode => {
    if (node.isLeaf || node.isTextblock) return node;
    let content = node.content;
    node.forEach((child, _offset, at) => {
      const shown = titled(child);
      if (shown !== child) content = content.replaceChild(at, shown);
    });
    const title = titleOf(node);
    if (title !== "")
      content = content.addToStart(schema.node("paragraph", null, schema.text(title)));
    return content === node.content ? node : node.copy(content);
  };
  return titled(doc);
}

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
