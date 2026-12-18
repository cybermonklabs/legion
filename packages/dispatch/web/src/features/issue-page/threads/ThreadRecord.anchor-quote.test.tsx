import { beforeAll, expect, test } from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { waitFor } from "@testing-library/react";

import {
  READING_MATH_LINE,
  READING_MATH_LINE_WORDS,
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
} from "../../../__tests__/reading-math";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import commentsInBody from "./fixtures/comments-in.json";
import { answerThreads, drawThreads, stubWindow, threadsAt } from "./threads-view-fixture";

beforeAll(warmMarkdownRenderer);

for (const [nodeType, quote] of [
  ["native-math", READING_MATH_LINE_WORDS],
  ["literal-text", READING_MATH_LINE],
] as const) {
  test(`anchor-quote: the opened thread record shows the ${nodeType} quote as characters`, async () => {
    const captured = (commentsInBody as unknown as CommentThreadPage).threads?.find(
      (row) => row.comment.anchor !== null && row.comment.author.kind === "user"
    );
    const anchor = captured?.comment.anchor;
    if (captured === undefined || anchor === undefined || anchor === null) {
      throw new Error("The captured page holds no anchored human comment.");
    }
    const row = { ...captured, comment: { ...captured.comment, anchor: { ...anchor, quote } } };
    const viewport = stubWindow(1440);
    answerThreads({ comments: () => ({ ...commentsInBody, threads: [row] }) });
    const drawn = drawThreads(threadsAt(row.comment.id));
    try {
      const shown = await waitFor(() => {
        const element = drawn.view.container.querySelector("[data-thread-quote]");
        expect(element).not.toBeNull();
        return element;
      });
      expect(shown?.textContent).toBe(quote);
      expect(shown?.querySelector("[data-math]")).toBeNull();
    } finally {
      drawn.done();
      viewport.restore();
    }
  });

  test(`anchor-quote: the opened reply record shows the ${nodeType} quote as characters`, async () => {
    const captured = (commentsInBody as unknown as CommentThreadPage).threads?.find((row) =>
      row.replies?.some((reply) => reply.reply_block !== null)
    );
    const quoted = captured?.replies?.find((reply) => reply.reply_block !== null);
    const block = quoted?.reply_block;
    if (captured === undefined || quoted === undefined || block === undefined || block === null) {
      throw new Error("The captured page holds no reply quoting a passage.");
    }
    const row = {
      ...captured,
      comment: { ...captured.comment, anchor: null },
      replies: captured.replies?.map((reply) =>
        reply.id === quoted.id
          ? { ...reply, reply_block: { ...block, quote, text: quote } }
          : reply.id === quoted.answers
            ? {
                ...reply,
                body: READING_MATH_TEXT,
                body_tree: nodeType === "native-math" ? READING_MATH_TREE : READING_MATH_TEXT_TREE,
              }
            : reply
      ),
    };
    const viewport = stubWindow(1440);
    answerThreads({ comments: () => ({ ...commentsInBody, threads: [row] }) });
    const drawn = drawThreads(threadsAt(quoted.id));
    try {
      const shown = await waitFor(() => {
        const element = drawn.view.container.querySelector("[data-thread-quote]");
        expect(element).not.toBeNull();
        return element;
      });
      expect(shown?.textContent).toBe(quote);
      expect(shown?.querySelector("[data-math]")).toBeNull();
    } finally {
      drawn.done();
      viewport.restore();
    }
  });
}
