export interface MarkdownNode {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly MarkdownNode[];
}

export function itemWords(item: MarkdownNode): string {
  const first = item.children?.[0];
  if (first?.type !== "paragraph") return "";
  return (first.children ?? []).map((child) => child.value ?? "").join("");
}
