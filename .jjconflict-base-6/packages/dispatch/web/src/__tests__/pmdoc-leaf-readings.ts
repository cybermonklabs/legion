export interface Leaf {
  readonly identity: string;
  readonly kind: string;
  readonly marks: readonly string[];
}

export interface LeafRow {
  readonly leaves: readonly Leaf[];
  readonly text: string;
}

export function html(value: string): Leaf {
  return { identity: value, kind: "span", marks: [] };
}

export function footnote(label: string): Leaf {
  return { identity: label, kind: "sup", marks: [] };
}

export function row(text: string, ...leaves: Leaf[]): LeafRow {
  return { leaves, text };
}

export const listsSpacedByIndentedCodeReading = {
  code: [
    "code\n\nnote",
    "    x\n  ",
    "   x\n   ",
    "code",
    "  x\n  ",
    "code\nmore\n  \n\n\n    ",
    "code",
  ],
  items: [
    "false",
    "true",
    "false",
    "true",
    "false",
    "true",
    "false",
    "false",
    "false",
    "false",
    "false",
    "true",
    "false",
  ],
  lists: ["false", "false", "false", "false", "false", "false", "false", "false"],
};
