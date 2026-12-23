import { expect, test } from "bun:test";
import { hashKey } from "@tanstack/react-query";

import {
  ownWords,
  quoteBlocks,
  quoteEdit,
  quoteInto,
  quoteWaiting,
  takeQuote,
} from "./quote-reply";

test("a one-block selection is one quote line, a blank line after it, and the cursor under that", () => {
  const text = "> go with B per the train\n\n";
  expect(quoteEdit("", ["go with B per the train"])).toEqual({
    end: 0,
    quoted: { caret: text.length, text },
    start: 0,
    text,
  });
});

test("each block of a selection is its own quoted block, a bare `>` between two", () => {
  const blocks = ["The R3 audit decides it.", "**Recommended: ship it as is.**", "Ship as is"];
  expect(quoteBlocks(blocks)).toBe(
    "> The R3 audit decides it.\n>\n> **Recommended: ship it as is.**\n>\n> Ship as is"
  );
  const quoted = quoteEdit("", blocks)?.quoted;
  expect(quoted?.text).toBe(
    "> The R3 audit decides it.\n>\n> **Recommended: ship it as is.**\n>\n> Ship as is\n\n"
  );
  expect(quoted?.caret).toBe(quoted?.text.length);
});

test("every line of a block is quoted: a code block's empty line is a bare `>`, a nested quote two marks", () => {
  expect(quoteBlocks(["```ts\nconst a = 1;\n\nconst b = 2;\n```", "> said before", "- one"])).toBe(
    "> ```ts\n> const a = 1;\n>\n> const b = 2;\n> ```\n>\n> > said before\n>\n> - one"
  );
});

test("a quote goes at the end of what the box holds, after a blank line", () => {
  const quote = "> It writes nothing\n\n";
  expect(quoteEdit("Ship it.", ["It writes nothing"])).toMatchObject({
    end: 8,
    quoted: { text: `Ship it.\n\n${quote}` },
    start: 8,
    text: `\n\n${quote}`,
  });
  expect(quoteEdit("Ship it.\n\n\n  ", ["It writes nothing"])).toMatchObject({
    end: 13,
    quoted: { text: `Ship it.\n\n${quote}` },
    start: 8,
    text: `\n\n${quote}`,
  });
  expect(quoteEdit(" \n", ["It writes nothing"])).toMatchObject({
    end: 2,
    quoted: { text: quote },
    start: 0,
    text: quote,
  });
});

test("a second quote follows the first, and the cursor is under the newest", () => {
  const first = quoteEdit("", ["the ledger moves first"]);
  const second = quoteEdit(`${first?.quoted.text}Agreed.`, ["the mirror replays"])?.quoted;
  expect(second?.text).toBe("> the ledger moves first\n\nAgreed.\n\n> the mirror replays\n\n");
  expect(second?.caret).toBe(second?.text.length);
  expect(second?.text.slice(0, second.caret).endsWith("> the mirror replays\n\n")).toBe(true);
});

test("a selection of no words quotes nothing", () => {
  expect(quoteBlocks([])).toBe("");
  expect(quoteBlocks(["  ", ""])).toBe("");
  expect(quoteEdit("Ship it.", [" "])).toBeNull();
});

test("the reader's own words are the lines that are not a quote's", () => {
  const box = "Flip. One thing I can't read here:\n\n> go with B per the train?\n>\n> Keep\n\n";
  expect(ownWords(box).trim()).toBe("Flip. One thing I can't read here:");
  expect(ownWords("> Should it ship?\n\n").trim()).toBe("");
  expect(ownWords("   > quoted\n    > typed").trim()).toBe("> typed");
  expect(ownWords("5 > 3, so yes").trim()).toBe("5 > 3, so yes");
});

test("a box takes only the quote handed to it, from a store the row starts empty", () => {
  const send = ["thread-send", "thread-unmounted"];
  const name = hashKey(send);
  expect(quoteWaiting(name), "a quote waited before any was handed").toBe(false);
  quoteInto(send, ["the ledger moves first"]);
  expect(quoteWaiting(name), "the handed quote is not waiting").toBe(true);
  expect(takeQuote(hashKey(["thread-send", "thread-other"]))).toBeUndefined();
});
