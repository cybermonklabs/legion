import { beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { anchoredComment } from "../../__tests__/comment-fixture";
import { READING_MATH_LINE, READING_MATH_LINE_WORDS } from "../../__tests__/reading-math";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ThreadCard } from "./ThreadCard";
import type { Thread } from "./useMarginItems";

beforeAll(warmMarkdownRenderer);

for (const [nodeType, quote] of [
  ["native-math", READING_MATH_LINE_WORDS],
  ["literal-text", READING_MATH_LINE],
] as const) {
  for (const expanded of [true, false]) {
    test(`anchor-quote: the ${expanded ? "expanded" : "collapsed"} margin thread shows the ${nodeType} quote as characters`, () => {
      const comment = anchoredComment(quote);
      const thread: Thread = {
        anchor: comment.anchor,
        key: comment.id,
        lastReplyAt: undefined,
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
