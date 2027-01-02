import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { DisplayTree } from "@legion/contracts";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { loadedEngine, type MarkdownEngine, warmMarkdownRenderer } from "./markdown-engine";

interface PageText {
  readonly name: string;
  readonly text: string;
  readonly shown: readonly string[];
  readonly body_tree?: DisplayTree;
}

const PAGE_TEXTS: readonly PageText[] = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL(
        "../../../../../envoy/internal/dispatch/checkinreport/testdata/page-texts.json",
        import.meta.url
      )
    ),
    "utf8"
  )
);

const TASK_LINK = "dispatch://ACME-1/tasks/default/";

const PLAIN_NODES: Record<string, true> = {
  bullet_list: true,
  doc: true,
  list_item: true,
  paragraph: true,
  text: true,
};

function linesOf(doc: ProseMirrorNode): string[] {
  const lines: string[] = [];
  doc.forEach((block) => {
    if (block.type.name === "bullet_list") {
      block.forEach((item) => {
        lines.push(item.textContent);
      });
    } else {
      lines.push(block.textContent);
    }
  });
  return lines;
}

function strayMarkup(doc: ProseMirrorNode, text: string): string[] {
  const stray: string[] = [];
  doc.descendants((node) => {
    if (PLAIN_NODES[node.type.name] !== true) {
      stray.push(`a ${node.type.name} node`);
    }
    for (const mark of node.marks) {
      const href = String(mark.attrs.href ?? "");
      const plainLink =
        mark.type.name === "link" &&
        (href.startsWith(TASK_LINK) ||
          href.includes(node.text ?? "") ||
          text.includes(`](${href})`));
      if (mark.type.name !== "strong" && !plainLink) {
        stray.push(`a ${mark.type.name} mark on ${JSON.stringify(node.text)} (${href})`);
      }
    }
  });
  return stray;
}

describe("the text of a check-in report on the page", () => {
  let engine: MarkdownEngine;

  beforeAll(async () => {
    await warmMarkdownRenderer();
    const loaded = loadedEngine();
    if (loaded === undefined) {
      throw new Error("the Markdown engine did not load");
    }
    engine = loaded;
  });

  test("the fixture holds the examples and each hostile text", () => {
    expect(PAGE_TEXTS.map((page) => page.name).slice(0, 3)).toEqual([
      "usual",
      "blocked",
      "hostile",
    ]);
    expect(PAGE_TEXTS.length).toBeGreaterThan(100);
  });

  test("a link that stands alone in a field is a link on the page, and one that does not stays text", () => {
    const hostile = PAGE_TEXTS[2];
    if (hostile?.body_tree === undefined) {
      throw new Error("the fixture lacks the hostile example's tree");
    }
    for (const doc of [
      engine.parse(hostile.text, "space", "text"),
      engine.draw(hostile.body_tree),
    ]) {
      if (doc === undefined) {
        throw new Error(`the page did not read ${hostile.text}`);
      }
      const links: string[] = [];
      doc.descendants((node) => {
        for (const mark of node.marks) {
          const href = String(mark.attrs.href ?? "");
          if (mark.type.name === "link" && !href.startsWith(TASK_LINK) && href !== node.text) {
            links.push(`${node.text ?? ""} -> ${href}`);
          }
        }
      });
      expect(links).toEqual(["a link -> https://example.com"]);
    }
  });

  for (const page of PAGE_TEXTS) {
    test(`${page.name}: the page's own reading shows each field's words and no other markup`, () => {
      const parsed = engine.parse(page.text, "space", "text");
      if (parsed === undefined) {
        throw new Error(`the page did not read ${page.text}`);
      }
      expect(linesOf(parsed)).toEqual([...page.shown]);
      expect(strayMarkup(parsed, page.text)).toEqual([]);
    });

    if (page.body_tree !== undefined) {
      const tree = page.body_tree;
      test(`${page.name}: the server's tree draws the same words`, () => {
        const drawn = engine.draw(tree);
        if (drawn === undefined) {
          throw new Error(`the page did not draw the tree of ${page.text}`);
        }
        expect(linesOf(drawn)).toEqual([...page.shown]);
        expect(strayMarkup(drawn, page.text)).toEqual([]);
      });
    }
  }
});
