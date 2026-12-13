import { beforeAll, expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { hashKey } from "@tanstack/react-query";

import { loadedEngine } from "../refs/engine-state";
import { type MarkdownEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { ownWords } from "./own-words";
import { quoteInto, quoteMarkdown, quoteWaiting, takeQuote, withQuote } from "./quote-reply";

// The quote is the one serializer's writing of the selection's tree, and its reading is the one
// parser's, so the rows load the engine before their first.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function engine(): MarkdownEngine {
  const loaded = loadedEngine();
  if (loaded === undefined) throw new Error("The Markdown engine did not load");
  return loaded;
}

/** A paragraph of `text`, its runs carrying `marks`. */
function paragraph(text: string, marks?: DocumentJSON["marks"]): DocumentJSON {
  return { content: [{ marks, text, type: "text" }], type: "paragraph" };
}

/** The quote of `blocks`, as a Quote reply hands it to a box. */
function quoteOf(...blocks: DocumentJSON[]): string {
  return quoteMarkdown(engine(), blocks);
}

/** The blocks a quote reads back as, inside the one block quote it writes: each block's type and
 *  words, and the marks over its words. */
function readBack(quote: string): unknown[] {
  const doc = engine().read(quote);
  expect(doc?.childCount).toBe(1);
  const blockquote = doc?.firstChild;
  expect(blockquote?.type.name).toBe("blockquote");
  const blocks: unknown[] = [];
  blockquote?.forEach((block) => {
    const marks: string[] = [];
    block.descendants((node) => {
      for (const mark of node.marks)
        if (!marks.includes(mark.type.name)) marks.push(mark.type.name);
      return true;
    });
    blocks.push({ marks, text: block.textContent, type: block.type.name });
  });
  return blocks;
}

test("a one-block selection is one quote line, a blank line after it, and the cursor under that", () => {
  const quoted = withQuote("", quoteOf(paragraph("go with B per the train")));
  expect(quoted).toEqual({
    caret: "> go with B per the train\n\n".length,
    text: "> go with B per the train\n\n",
  });
});

test("each block of a selection is its own quoted block", () => {
  const quote = quoteOf(
    paragraph("The R3 audit decides it."),
    paragraph("Recommended: ship it as is.", [{ type: "strong" }]),
    paragraph("Ship as is")
  );
  expect(quote).toBe(
    "> The R3 audit decides it.\n>\n> **Recommended: ship it as is.**\n>\n> Ship as is"
  );
  const quoted = withQuote("", quote);
  expect(quoted?.text).toBe(`${quote}\n\n`);
  expect(quoted?.caret).toBe(quoted?.text.length);
});

// The quote reads back as the blocks the selection holds: a code block keeps its empty line,
// a quote inside it stays a quote, and a list stays a list.
test("every block of a selection is quoted whole: a code block, a quote and a list", () => {
  const quote = quoteOf(
    {
      attrs: { language: "ts" },
      content: [{ text: "const a = 1;\n\nconst b = 2;", type: "text" }],
      type: "code_block",
    },
    { content: [paragraph("said before")], type: "blockquote" },
    {
      content: [{ content: [paragraph("one")], type: "list_item" }],
      type: "bullet_list",
    }
  );
  expect(readBack(quote)).toEqual([
    { marks: [], text: "const a = 1;\n\nconst b = 2;", type: "code_block" },
    { marks: [], text: "said before", type: "blockquote" },
    { marks: [], text: "one", type: "bullet_list" },
  ]);
});

test("a quote goes at the end of what the box holds, after a blank line", () => {
  const quote = quoteOf(paragraph("It writes nothing"));
  expect(withQuote("Ship it.", quote)?.text).toBe("Ship it.\n\n> It writes nothing\n\n");
  // The box's own trailing lines and spaces are the one blank line the quote stands after.
  expect(withQuote("Ship it.\n\n\n  ", quote)?.text).toBe("Ship it.\n\n> It writes nothing\n\n");
  // A box holding only blank space is an empty one.
  expect(withQuote(" \n", quote)?.text).toBe("> It writes nothing\n\n");
});

test("a second quote follows the first, and the cursor is under the newest", () => {
  const first = withQuote("", quoteOf(paragraph("the ledger moves first")));
  const second = withQuote(`${first?.text}Agreed.`, quoteOf(paragraph("the mirror replays")));
  expect(second?.text).toBe("> the ledger moves first\n\nAgreed.\n\n> the mirror replays\n\n");
  expect(second?.caret).toBe(second?.text.length);
  expect(second?.text.slice(0, second.caret).endsWith("> the mirror replays\n\n")).toBe(true);
});

test("a selection of no words quotes nothing", () => {
  expect(quoteMarkdown(engine(), [])).toBe("");
  expect(withQuote("Ship it.", " ")).toBeNull();
  expect(withQuote("Ship it.", "")).toBeNull();
});

test("the reader's own words are the text outside the block quotes the parser reads", () => {
  const box = "Flip. One thing I can't read here:\n\n> go with B per the train?\n>\n> Keep\n\n";
  expect(ownWords(box).trim()).toBe("Flip. One thing I can't read here:");
  // A quote alone holds none of the reader's words, whatever it asks.
  expect(ownWords("> Should it ship?\n\n").trim()).toBe("");
  // A quote after up to three spaces is a quote, and a line indented four under it carries on its
  // paragraph, so it is the quote's too; after a blank line, four spaces are the reader's own code.
  expect(ownWords("   > quoted\n    > typed").trim()).toBe("");
  expect(ownWords("   > quoted\n\n    > typed").trim()).toBe("> typed");
  // A `>` inside a line the reader typed is theirs.
  expect(ownWords("5 > 3, so yes").trim()).toBe("5 > 3, so yes");
});

// A quote waits for its box by the name of the box's send, which rows share: a thread's send is
// named by the thread's id. The row hands a quote to a box that never mounts, so the quote is
// left waiting, as a row that ends before its box takes the quote leaves it. A store the preload
// does not empty after each row keeps it, and the row run again (`--rerun-each`), or a later row
// whose box of that name mounts, finds a quote nobody handed it.
test("a box takes only the quote handed to it, from a store the row starts empty", () => {
  const send = ["thread-send", "thread-unmounted"];
  const name = hashKey(send);
  expect(quoteWaiting(name), "a quote waited before any was handed").toBe(false);
  quoteInto(send, "> the ledger moves first");
  expect(quoteWaiting(name), "the handed quote is not waiting").toBe(true);
  // A box of another name takes nothing of it.
  expect(takeQuote(hashKey(["thread-send", "thread-other"]))).toBeUndefined();
});
