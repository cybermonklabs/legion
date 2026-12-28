import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

export function markedText(doc: ProseMirrorNode, id: string): string {
  let text = "";
  doc.descendants((node) => {
    if (node.isText && node.marks.some((mark) => mark.attrs.id === id)) text += node.text;
    return true;
  });
  return text;
}
