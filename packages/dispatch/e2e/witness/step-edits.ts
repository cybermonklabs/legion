import type { DocumentJSON } from "@legion/proof-editor/document-json";

export function textOf(node: DocumentJSON | undefined): string {
  if (node === undefined) return "";
  return node.text ?? (node.content ?? []).map(textOf).join("");
}
