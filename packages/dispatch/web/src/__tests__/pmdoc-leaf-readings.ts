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

export function picture(src: string): Leaf {
  return { identity: src, kind: "img", marks: [] };
}

export function footnote(label: string): Leaf {
  return { identity: label, kind: "sup", marks: [] };
}

export function row(text: string, ...leaves: Leaf[]): LeafRow {
  return { leaves, text };
}

export const leafMarksInOneDocumentReading: LeafRow[] = [
  row(
    "An inline leaf carries no mark, a declaration is raw HTML, and an autolink in a link label leaves the label's own link on the text around it: one block for each."
  ),
  row("a<b>c", html("<b>")),
  row("d", footnote("d")),
  row("note"),
  row("", picture("i.png")),
  row("p <!a> q", html("<!a>")),
  row("https://u.test"),
  row("a https://u.test b"),
];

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
