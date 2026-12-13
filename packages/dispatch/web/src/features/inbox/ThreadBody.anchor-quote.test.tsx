import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { details } from "../../__tests__/issue-picks";
import { READING_MATH_LINE } from "../../__tests__/reading-math";
import { api } from "../../api/client";
import type { Comment, MyReplyThreadRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ThreadBody } from "./ThreadBody";

beforeAll(warmMarkdownRenderer);

for (const [nodeType, quote] of [
  ["native-math", "Compare x^2 first."],
  ["literal-text", READING_MATH_LINE],
] as const) {
  test(`anchor-quote: the inbox thread shows the ${nodeType} quote as characters`, async () => {
    const anchor = {
      artifact_id: "spec",
      block_id: "p1",
      mark_id: "mark-1",
      orphaned: false,
      quote,
      version: 1,
    };
    const root: Comment = {
      ...commentDeliveryFields(),
      anchor,
      ask_id: null,
      author: { id: "alice", kind: "user" },
      body: "Please compare.",
      created_at: "2026-11-19T11:30:00Z",
      edited_at: null,
      id: "quote-comment",
      issue_key: details.key,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    };
    const thread: MyReplyThreadRow = {
      anchor,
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
