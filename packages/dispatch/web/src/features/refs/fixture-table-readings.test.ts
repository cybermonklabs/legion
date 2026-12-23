import { beforeAll, expect, test } from "bun:test";
import { DOMSerializer } from "@legion/proof-editor/display";
import type { ParagraphReading } from "@legion/proof-editor/reading";

import { fixture, type PmdocFixture, pmdocFixtures } from "../../__tests__/pmdoc-fixtures";
import {
  footnote,
  html,
  type LeafRow,
  leafMarksInOneDocumentReading,
  listsSpacedByIndentedCodeReading,
  row,
} from "../../__tests__/pmdoc-leaf-readings";
import { loadedEngine, type MarkdownEngine, warmMarkdownRenderer } from "./markdown-engine";

let engine: MarkdownEngine;
let serializer: DOMSerializer;

beforeAll(async () => {
  await warmMarkdownRenderer();
  const loaded = loadedEngine();
  if (loaded === undefined) {
    throw new Error("the shared Markdown engine did not load");
  }
  engine = loaded;
  serializer = DOMSerializer.fromSchema(loaded.schema);
});

function draw(entry: PmdocFixture): Element {
  const doc = engine.parse(entry.markdown);
  if (doc === undefined) {
    throw new Error(`the engine refused ${entry.name}`);
  }
  const root = document.createElement("div");
  root.appendChild(serializer.serializeFragment(doc.content, { document }));
  return root;
}

function texts(element: Element, selector: string): string[] {
  return [...element.querySelectorAll(selector)].map((found) => found.textContent ?? "");
}

function paragraphReadings(root: Element): ParagraphReading[] {
  return [...root.querySelectorAll("p")].map((paragraph) => ({
    emphasized: texts(paragraph, "em"),
    strong: texts(paragraph, "strong"),
    struck: texts(paragraph, "del"),
    text: (paragraph.textContent ?? "").replace(/\s+/g, " ").trim(),
  }));
}

function tableRows(root: Element): string[][][] {
  return [...root.querySelectorAll("table")].map((table) =>
    [...table.querySelectorAll("tr")].map((row) => texts(row, "th, td"))
  );
}

interface TableReading {
  readonly entry: PmdocFixture;
  readonly leaves: readonly LeafRow[];
  readonly paragraphs: readonly ParagraphReading[];
  readonly tables: readonly string[][][];
}

let tableReadings: TableReading[] | undefined;

function wholeTable(): TableReading[] {
  tableReadings ??= pmdocFixtures.map((entry) => {
    const root = draw(entry);
    return {
      entry,
      leaves: leafRows(root),
      paragraphs: paragraphReadings(root),
      tables: tableRows(root),
    };
  });
  return tableReadings;
}

test("every document of the table reads in a DOM as the table says it reads", () => {
  const differing: string[] = [];
  for (const { entry, paragraphs, tables } of wholeTable()) {
    const readings = [
      { drawn: paragraphs, stored: entry.reading.paragraphs, what: "paragraphs" },
      { drawn: tables, stored: entry.reading.tables, what: "tables" },
    ];
    for (const { drawn, stored, what } of readings) {
      if (JSON.stringify(drawn) !== JSON.stringify(stored)) {
        differing.push(
          `${entry.name} ${what}\n  stored: ${JSON.stringify(stored)}\n  drawn:  ${JSON.stringify(drawn)}`
        );
      }
    }
  }
  expect(differing).toEqual([]);
});

function leafRows(root: Element): LeafRow[] {
  return [...root.querySelectorAll("p")].map((paragraph) => ({
    leaves: [
      ...paragraph.querySelectorAll(
        'span[data-type="html"], img:not(.ProseMirror-separator), sup[data-type="footnote_reference"]'
      ),
    ].map((leaf) => {
      const marks: string[] = [];
      for (
        let ancestor = leaf.parentElement;
        ancestor !== null && ancestor !== paragraph;
        ancestor = ancestor.parentElement
      ) {
        const tag = ancestor.tagName.toLowerCase();
        if (tag === "strong" || tag === "em" || tag === "del" || tag === "a") {
          marks.push(tag);
        }
      }
      return {
        identity:
          leaf.getAttribute("data-value") ??
          leaf.getAttribute("src") ??
          leaf.getAttribute("data-label") ??
          "",
        kind: leaf.tagName.toLowerCase(),
        marks,
      };
    }),
    text: paragraph.textContent ?? "",
  }));
}

test("no mark reaches an inline leaf, and a declaration is raw HTML, in the two leaf-mark documents", () => {
  expect(leafRows(draw(fixture("leaf-marks-in-one-document")))).toEqual(
    leafMarksInOneDocumentReading
  );
  expect(leafRows(draw(fixture("marks-on-addresses-before-inline-html")))).toEqual([
    row("(www.a'b@c.test/a~b<b>**", html("<b>")),
    row("www.a!b@c.test/q?a=1&b=2<b> and more", html("<b>")),
    row("**www.api.github.com/ab<b>***"),
    row("(HTTPS://localhost/a`b<b>*`", html("<b>")),
    row("www.api.github.com/q?a=1&b=2<b>", html("<b>")),
  ]);
});

test("every declaration spelling that is raw HTML draws a leaf, and the rest draw text", () => {
  expect(leafRows(draw(fixture("html-declarations")))).toEqual([
    row("p <!a> q", html("<!a>")),
    row("p <!a b> q", html("<!a b>")),
    row('p <!a "x"> q', html('<!a "x">')),
    row("p <!a>q", html("<!a>")),
    row("p <!a>b", html("<!a>")),
    row("p <!a> q", html("<!a>")),
    row("p <!a> q", html("<!a>")),
    row("p <!a> q", html("<!a>")),
    row("p <!a> q", html("<!a>")),
    row("p <!a> q", html("<!a>")),
    row("a"),
    row("p <!a> q", html("<!a>")),
    row("p <!a> q", html("<!a>")),
    row("Textz.", footnote("z")),
    row("p <!a> q", html("<!a>")),
    row("p <!a\nb> q", html("<!a\nb>")),
    row("p <!A> q", html("<!A>")),
    row("p <!DOCTYPE html> q", html("<!DOCTYPE html>")),
    row("p <!> q"),
    row("p <!1> q"),
    row("p <! a> q"),
    row("p <!a> q"),
    row("p <!a> q"),
  ]);
});

test("no mark element stands between an inline leaf and its paragraph, in any document of the table", () => {
  const wrapped: string[] = [];
  for (const { entry, leaves: paragraphs } of wholeTable()) {
    for (const { leaves } of paragraphs) {
      for (const leaf of leaves) {
        if (leaf.marks.length > 0) {
          wrapped.push(
            `${entry.name}: ${leaf.kind} ${leaf.identity} inside ${leaf.marks.join(", ")}`
          );
        }
      }
    }
  }
  expect(wrapped).toEqual([]);
});

function codeReading(root: Element): {
  code: string[];
  items: (string | null)[];
  lists: (string | null)[];
} {
  return {
    code: texts(root, "pre code"),
    items: [...root.querySelectorAll("li")].map((item) => item.getAttribute("data-spread")),
    lists: [...root.querySelectorAll("ul, ol")].map((list) => list.getAttribute("data-spread")),
  };
}

test("an indented code block's whitespace lines stay in the block and spread no list or item", () => {
  expect(codeReading(draw(fixture("lists-spaced-by-indented-code-whitespace-lines")))).toEqual(
    listsSpacedByIndentedCodeReading
  );
  expect(codeReading(draw(fixture("indented-code-trailing-whitespace-lines")))).toEqual({
    code: [
      "      x\n    \n   ",
      "code",
      "code\n",
      "code\n\t",
      "      x\n   \n  ",
      "    x\n  \n ",
      "    x\n  ",
      "    x\n      ",
      "x\n  ",
      "code\n  ",
      "  x\n    \n   ",
      "x",
      "x",
    ],
    items: ["true", "true", "false", "true", "true", "false"],
    lists: ["false", "false", "false", "false", "false", "false"],
  });
  expect(
    codeReading(draw(fixture("indented-code-ending-in-a-whitespace-line-with-no-line-feed")))
  ).toEqual({ code: ["code\n"], items: [], lists: [] });
});
