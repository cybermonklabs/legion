import { beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { issueAsksQuery } from "../../api/queries";
import type { CommentWithTrees } from "../../api/types";
import { conversationItemId, eventItemId, pinnedItemMarker } from "../issue/pins";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { historyLogKey } from "./history-log";
import { IssuePins } from "./IssuePins";
import { CONTROL_LABELS } from "./page-words";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

const KEY = "CORE-1";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("a pinned comment that quotes two paragraphs is drawn by the first paragraph's words", () => {
  const id = "4a7c2e19-8b3d-4f60-a5e1-6c9d0b2f3e47";
  const body = "> Yes\n>\n> Keep the old page.";
  const comment: CommentWithTrees = {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    body_tree: displayTree(body),
    created_at: "2026-11-05T01:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueCommentsQuery(KEY).queryKey, [comment]);
  client.setQueryData(issueMessagesQuery(KEY).queryKey, []);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssuePins
          dismissed={[pinnedItemMarker(conversationItemId("comment", id))]}
          issueKey={KEY}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const pins = view.getByRole("region", { name: CONTROL_LABELS.pinned });
    expect(
      within(pins).getByRole("link").textContent,
      "the pin is not drawn by its quote's first paragraph"
    ).toBe("Yes");
  } finally {
    view.unmount();
  }
});

test("a pin of an event its reader may no longer see draws no words of it", () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueCommentsQuery(KEY).queryKey, []);
  client.setQueryData(issueMessagesQuery(KEY).queryKey, []);
  client.setQueryData(historyLogKey(KEY), {
    pageParams: [null],
    pages: [
      [
        {
          actor: { id: "dispatch", kind: "system" },
          created_at: "2026-11-05T01:00:00Z",
          id: 7,
          issue_key: KEY,
          notify: false,
          payload: {},
          seq: 3,
          type: "event.withheld",
        },
      ],
    ],
  });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssuePins dismissed={[pinnedItemMarker(eventItemId({ id: 7 }))]} issueKey={KEY} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const pins = view.getByRole("region", { name: CONTROL_LABELS.pinned });
    expect(within(pins).getByRole("link").textContent).toBe(CONTROL_LABELS.history);
    expect(pins.textContent).not.toContain("event.withheld");
  } finally {
    view.unmount();
  }
});
