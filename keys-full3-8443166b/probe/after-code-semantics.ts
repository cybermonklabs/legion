export interface ReadNode {
  readonly type: string;
  readonly text?: string;
  readonly value?: string;
  readonly ordered?: boolean;
  readonly start?: number | null;
  readonly depth?: number;
  readonly checked?: boolean | null;
  readonly attrs?: Readonly<Record<string, unknown>>;
  readonly content?: readonly ReadNode[];
  readonly children?: readonly ReadNode[];
}

export type Semantic = readonly unknown[];
const words = (value: string) => value.replace(/\s+/g, " ").trim();
const children = (node: ReadNode) => node.content ?? node.children ?? [];
const text = (node: ReadNode): string =>
  node.type === "softbreak" || node.type === "hardbreak" || node.type === "break"
    ? " "
    : node.text ?? node.value ?? children(node).map(text).join("");

export function semantics(node: ReadNode): Semantic {
  const content = node.type === "paragraph" || node.type === "heading" || node.type === "code" || node.type === "code_block"
    ? [] : children(node).map(semantics);
  switch (node.type) {
    case "root":
    case "doc": return ["doc", content];
    case "blockquote": return ["quote", content];
    case "bullet_list": return ["bullet", content];
    case "ordered_list": return ["ordered", Number(node.attrs?.order ?? 1), content];
    case "list": return node.ordered
      ? ["ordered", node.start ?? 1, content] : ["bullet", content];
    case "list_item":
    case "listItem": {
      if (content[0]?.[0] !== "p") content.unshift(["p", ""]);
      const checked = node.checked ?? node.attrs?.checked ?? null;
      return ["item", typeof checked === "boolean" ? checked : null, content];
    }
    case "paragraph": return ["p", words(text(node))];
    case "heading": return ["heading", Number(node.depth ?? node.attrs?.level ?? 1), words(text(node))];
    case "code":
    case "code_block": return ["code", text(node).replace(/\n$/, "")];
    case "thematicBreak":
    case "hr": return ["break"];
    default: throw new Error(`The frozen after-code inputs unexpectedly contain ${node.type}`);
  }
}

export function codeOwners(tree: Semantic, path: readonly string[] = []): unknown[] {
  const [kind] = tree;
  if (kind === "code") return [[path, tree[1]]];
  const content = tree.at(-1);
  if (!Array.isArray(content)) return [];
  return content.flatMap((child: Semantic, index: number) => {
    const next = kind === "doc" ? path : [...path, `${String(kind)}:${index}`];
    return codeOwners(child, next);
  });
}
