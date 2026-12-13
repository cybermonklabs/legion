import { beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { READING_MATH_LINE } from "../../__tests__/reading-math";
import type { Comment } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ThreadCard } from "./ThreadCard";
import type { Thread } from "./useMarginItems";

beforeAll(warmMarkdownRenderer);

for (const [nodeType, quote] of [
  ["native-math", "Compare x^2 first."],
  ["literal-text", READING_MATH_LINE],
] as const) {
  for (const expanded of [true, false]) {
    test(`anchor-quote: the ${expanded ? "expanded" : "collapsed"} margin thread shows the ${nodeType} quote as characters`, () => {
      const comment: Comment = {
        ...commentDeliveryFields(),
        anchor: {
          artifact_id: "spec",
          block_id: "p1",
          mark_id: "mark-1",
          orphaned: false,
          quote,
          version: 1,
        },
        ask_id: null,
        author: { id: "alice", kind: "user" },
        body: "Please compare.",
        created_at: "2026-11-19T11:30:00Z",
        edited_at: null,
        id: "quote-comment",
        issue_key: "CORE-1",
        reply_to: null,
        resolved: false,
        resolved_at: null,
        resolved_by: null,
        suggestion: null,
        turn: null,
      };
      const thread: Thread = {
        anchor: comment.anchor,
        key: comment.id,
        replies: [],
        resolved: false,
        root: { comment, kind: "comment" },
      };
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
      const view = render(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <ThreadCard
              actionFailure={undefined}
              artifactSlug="spec"
              editingCommentId={undefined}
              expanded={expanded}
              hovered={false}
              isClosed
              onAction={() => {}}
              onEdit={async () => undefined}
              onEditingChange={() => {}}
              onRetryAction={() => {}}
              onToggle={() => {}}
              owner={{ key: "CORE-1", kind: "issue" }}
              pendingAction={false}
              savingCommentEditId={undefined}
              thread={thread}
              viewerLogin="alice"
            />
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        const shown = view.container.querySelector("blockquote");
        expect(shown?.textContent).toBe(quote);
        expect(shown?.querySelector("[data-math]")).toBeNull();
      } finally {
        view.unmount();
      }
    });
  }
}
