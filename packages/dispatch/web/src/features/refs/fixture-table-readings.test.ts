import { beforeAll, expect, test } from "bun:test";
import { DOMSerializer } from "@legion/proof-editor/display";

import { fixture, type PmdocFixture } from "../../__tests__/pmdoc-fixtures";
import {
  footnote,
  html,
  type LeafRow,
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

function leafRows(root: Element): LeafRow[] {
  return [...root.querySelectorAll("p")].map((paragraph) => ({
    leaves: [
      ...paragraph.querySelectorAll(
        'span[data-type="html"], img:not(.ProseMirror-separator), sup[data-type="footnote_reference"]'
      ),
    ].map((leaf) => {
      const marks: string[] = [];
      const ownLink =
        leaf.tagName === "IMG" &&
        leaf.hasAttribute("data-link") &&
        leaf.parentElement?.tagName === "A" &&
        leaf.parentElement.childElementCount === 1
          ? leaf.parentElement
          : null;
      for (
        let ancestor = leaf.parentElement;
        ancestor !== null && ancestor !== paragraph;
        ancestor = ancestor.parentElement
      ) {
        const tag = ancestor.tagName.toLowerCase();
        if (
          ancestor !== ownLink &&
          (tag === "strong" || tag === "em" || tag === "del" || tag === "a")
        ) {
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
