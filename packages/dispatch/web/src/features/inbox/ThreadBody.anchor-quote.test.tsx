import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { anchoredComment } from "../../__tests__/comment-fixture";
import { details } from "../../__tests__/issue-picks";
import { READING_MATH_LINE, READING_MATH_LINE_WORDS } from "../../__tests__/reading-math";
import { api } from "../../api/client";
import type { MyReplyThreadRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ThreadBody } from "./ThreadBody";

beforeAll(warmMarkdownRenderer);

for (const [nodeType, quote] of [
  ["native-math", READING_MATH_LINE_WORDS],
  ["literal-text", READING_MATH_LINE],
] as const) {
  test(`anchor-quote: the inbox thread shows the ${nodeType} quote as characters`, async () => {
    const root = anchoredComment(quote);
    const thread: MyReplyThreadRow = {
      anchor: root.anchor ?? undefined,
      issue: { key: details.key, title: details.title },
      kind: "comment",
      priority_from: null,
      read_through: root.created_at,
      ref: `/issues/${details.key}/comments/${root.id}`,
      reply: {
        author: root.author,
        created_at: root.created_at,
        first_line: root.body,
        id: root.id,
        kind: "comment",
      },
      resolved_priority: null,
      subject: root.body,
      thread_id: root.id,
      unread: false,
      unread_count: 0,
      version: 1,
    };
    const comments = spyOn(api, "listComments").mockResolvedValue([root]);
    const issue = spyOn(api, "getIssue").mockResolvedValue(details);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ThreadBody quote thread={thread} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await screen.findByText("Please compare.");
      const shown = view.container.querySelector("[data-inbox-thread-quote]");
      expect(shown?.textContent).toBe(quote);
      expect(shown?.querySelector("[data-math]")).toBeNull();
    } finally {
      view.unmount();
      comments.mockRestore();
      issue.mockRestore();
    }
  });
}
