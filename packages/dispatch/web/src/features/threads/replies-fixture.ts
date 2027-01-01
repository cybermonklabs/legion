import type { MyReplyAgentRow, MyReplyThreadRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { myRepliesOwnerQuery, whoAmIQuery } from "../../api/queries";
import type { RepliesOwner } from "./useMarkThreadRead";

export function replyRow(
  threadId: string,
  overrides: Partial<MyReplyThreadRow> = {}
): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Core" },
    kind: "comment",
    read_through: "2026-10-11T00:00:00Z",
    ref: `/issues/CORE-1/comments/${threadId}`,
    reply: {
      author: { id: "s1", kind: "session" },
      created_at: "2026-10-12T00:00:00Z",
      first_line: "Done.",
      id: `${threadId}-reply`,
      kind: "reply",
    },
    subject: "Root",
    thread_id: threadId,
    unread: true,
    unread_count: 1,
    version: 3,
    priority_from: null,
    resolved_priority: null,
    ...overrides,
  };
}

export function agentRow(
  threadId: string,
  overrides: Partial<MyReplyAgentRow> = {}
): MyReplyAgentRow {
  const { reply, subject, unread, unread_count } = replyRow(threadId);
  return {
    kind: "agent",
    ref: "/agents/s1/live",
    reply,
    session: { id: "s1", name: "Planner" },
    subject,
    thread_id: threadId,
    unread,
    unread_count,
    unread_reply_ids: [reply.id],
    priority_from: null,
    resolved_priority: null,
    ...overrides,
  };
}

export function plannerAgentRow(overrides: Partial<MyReplyAgentRow> = {}): MyReplyAgentRow {
  return agentRow("message-1", {
    ref: "/agents/planner/live",
    reply: {
      author: { id: "planner", kind: "session" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Looked at it.",
      id: "reply-1",
      kind: "reply",
    },
    session: { id: "planner", name: "Planner" },
    subject: "Have a look at the build",
    unread_reply_ids: ["reply-1"],
    ...overrides,
  });
}

export function seedUnread(
  queryClient: QueryClient,
  owner: RepliesOwner,
  threadIds: readonly string[]
): void {
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  queryClient.setQueryData(myRepliesOwnerQuery(owner).queryKey, {
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: threadIds.map((id) => replyRow(id)),
    total: threadIds.length,
  });
}
