import type { Mark, NodeType, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { withChildren } from "./leaf-marks";

const maxMarkAttrNesting = 99;

function nestsPast(value: unknown, limit: number): boolean {
  if (typeof value !== "object" || value === null) return false;
  if (limit < 1) return true;
  for (const item of Array.isArray(value) ? value : Object.values(value)) {
    if (nestsPast(item, limit - 1)) return true;
  }
  return false;
}

function nestsTooDeep(mark: Mark): boolean {
  for (const name in mark.attrs) {
    if (nestsPast(mark.attrs[name], maxMarkAttrNesting)) return true;
  }
  return false;
}

function admitted(parent: NodeType, marks: readonly Mark[]): readonly Mark[] {
  const allowed = parent.allowedMarks(marks);
  return allowed.some(nestsTooDeep) ? allowed.filter((mark) => !nestsTooDeep(mark)) : allowed;
}

function withoutRefusedChildMarks(child: ProseMirrorNode, parent: NodeType): ProseMirrorNode {
  const inner = withoutRefusedMarks(child);
  const marks = admitted(parent, child.marks);
  return marks === child.marks ? inner : inner.mark(marks);
}

export function withoutRefusedMarks(doc: ProseMirrorNode): ProseMirrorNode {
  return withChildren(doc, withoutRefusedChildMarks);
}
