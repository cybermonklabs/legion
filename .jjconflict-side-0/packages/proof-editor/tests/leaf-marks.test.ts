import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withMarksEditor } from "./marks-editor";
import { pastePlainText, withHTMLElementGlobal } from "./paste";

const LEAF_IDENTITY: Record<string, string | undefined> = {
  footnote_reference: "label",
  html: "value",
  image: "src",
};

interface InlineReading {
  readonly link?: string;
  readonly marks: readonly string[];
  readonly text: string;
  readonly type: string;
}

function textRun(value: string, ...marks: string[]): InlineReading {
  return { marks, text: value, type: "text" };
}

function leaf(type: string, identity: string): InlineReading {
  return { marks: [], text: identity, type };
}

function link(href: string): string {
  return `link(${href})`;
}

function contentOf(node: ProseMirrorNode): string {
  if (node.isText) return node.text ?? "";
  const identity = LEAF_IDENTITY[node.type.name];
  return identity === undefined ? "" : String(node.attrs[identity]);
}

function inlineReading(doc: ProseMirrorNode): InlineReading[] {
  const reading: InlineReading[] = [];
  doc.descendants((node) => {
    if (!node.isInline) return true;
    reading.push({
      ...(node.type.name === "image" && node.attrs.link ? { link: String(node.attrs.link) } : {}),
      marks: node.marks.map((mark) =>
        mark.type.name === "link" ? link(String(mark.attrs.href)) : mark.type.name
      ),
      text: contentOf(node),
      type: node.type.name,
    });
    return false;
  });
  return reading;
}

interface Row {
  readonly markdown: string;
  readonly name: string;
  readonly reading: readonly InlineReading[];
}

const CHANGED_ROWS: readonly Row[] = [
  {
    markdown: "**a<b>c**",
    name: "an inline html node inside strong",
    reading: [textRun("a", "strong"), leaf("html", "<b>"), textRun("c", "strong")],
  },
  {
    markdown: "**[![x](i.png)](https://u.test)**",
    name: "an image inside a link inside strong",
    reading: [{ ...leaf("image", "i.png"), link: "https://u.test" }],
  },
  {
    markdown: "*[^d]*\n\n[^d]: note",
    name: "a footnote reference inside emphasis",
    reading: [leaf("footnote_reference", "d"), textRun("note")],
  },
  {
    markdown: "**a\\\nb**",
    name: "a hard break inside strong",
    reading: [textRun("a", "strong"), leaf("hardbreak", ""), textRun("b", "strong")],
  },
  {
    markdown: "~~<b>~~",
    name: "an inline html node inside strikethrough",
    reading: [leaf("html", "<b>")],
  },
  {
    markdown: "[<b>](u)",
    name: "an inline html node inside a link",
    reading: [leaf("html", "<b>")],
  },
  {
    markdown: "[a <https://u.test> b](u)",
    name: "an autolink inside a link label",
    reading: [
      textRun("a ", link("u")),
      textRun("https://u.test", link("https://u.test")),
      textRun(" b", link("u")),
    ],
  },
  {
    markdown: "[<mailto:a@b.test>](u)",
    name: "an autolink alone in a link label",
    reading: [textRun("mailto:a@b.test", link("mailto:a@b.test"))],
  },
  {
    markdown: "**[a <https://u.test> b](u)**",
    name: "an autolink inside a link label inside strong",
    reading: [
      textRun("a ", link("u"), "strong"),
      textRun("https://u.test", link("https://u.test"), "strong"),
      textRun(" b", link("u"), "strong"),
    ],
  },
];

const CONTROL_ROWS: readonly Row[] = [
  {
    markdown: "**a `b` c**",
    name: "a code span inside strong",
    reading: [
      textRun("a ", "strong"),
      textRun("b", "strong", "inlineCode"),
      textRun(" c", "strong"),
    ],
  },
  {
    markdown: "[plain](u)",
    name: "a link over plain text",
    reading: [textRun("plain", link("u"))],
  },
];

async function readHeadless(markdown: string): Promise<InlineReading[]> {
  const { parseMarkdown } = await createHeadlessProof();
  return inlineReading(parseMarkdown(markdown));
}

async function readPastedPlainText(markdown: string): Promise<InlineReading[]> {
  let reading: InlineReading[] = [];
  await withMarksEditor("", ({ view }) => {
    withHTMLElementGlobal(() => pastePlainText(view, markdown));
    reading = inlineReading(view.state.doc);
  });
  return reading;
}

async function readSetMarkdown(markdown: string): Promise<InlineReading[]> {
  let reading: InlineReading[] = [];
  await withMarksEditor("", ({ handle, view }) => {
    handle.setMarkdown(markdown);
    reading = inlineReading(view.state.doc);
  });
  return reading;
}

async function expectRows(
  rows: readonly Row[],
  read: (markdown: string) => Promise<readonly InlineReading[]>
): Promise<void> {
  for (const row of rows) {
    expect(await read(row.markdown), row.name).toEqual(row.reading);
  }
}

test("seam 1 (headless parseMarkdown): no inline leaf carries a mark, and a label's link survives an autolink", async () => {
  await expectRows(CHANGED_ROWS, readHeadless);
});

test("seam 1 (headless parseMarkdown) control: a code span inside strong and a plain link read unchanged", async () => {
  await expectRows(CONTROL_ROWS, readHeadless);
});

test("seam 2 (shared parserCtx, text/plain paste): no inline leaf carries a mark, and a label's link survives an autolink", async () => {
  await expectRows(CHANGED_ROWS, readPastedPlainText);
});

test("seam 2 (shared parserCtx, text/plain paste) control: a code span inside strong and a plain link read unchanged", async () => {
  await expectRows(CONTROL_ROWS, readPastedPlainText);
});

test("seam 3 (ProofEditorHandle.setMarkdown): no inline leaf carries a mark, and a label's link survives an autolink", async () => {
  await expectRows(CHANGED_ROWS, readSetMarkdown);
});

test("seam 3 (ProofEditorHandle.setMarkdown) control: a code span inside strong and a plain link read unchanged", async () => {
  await expectRows(CONTROL_ROWS, readSetMarkdown);
});
