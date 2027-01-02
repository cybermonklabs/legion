import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { eventRefreshTargets } from "./event-refresh";
import { agentCommentsQuery } from "./queries";
import { refreshQueries } from "./query-refresh";

const ROOT = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d";
const REPLY = "b1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d";
const NEW = "c1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d";
const HOLDER = "019a1c01-0d7b-7a2a-8e93-000000000a01";
const OTHER = "019a1c01-0d7b-7a2a-8e93-000000000a02";

function refreshedConversations(type: string, payload: Record<string, unknown>): string[] {
  const client = new QueryClient();
  client.setQueryData<unknown>(agentCommentsQuery(HOLDER).queryKey, [
    { id: ROOT, replies: [{ id: REPLY }] },
  ]);
  client.setQueryData<unknown>(agentCommentsQuery(OTHER).queryKey, [{ id: "another-post" }]);
  const event = {
    actor: { id: HOLDER, kind: "session" },
    artifact_id: null,
    created_at: "2026-11-23T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload: { issue_key: "CORE-1", mentions: [], ...payload },
    project: "CORE",
    seq: 1,
    type,
  } as unknown as DispatchEvent;
  refreshQueries(client, eventRefreshTargets(event, "alice"));
  return [HOLDER, OTHER].filter(
    (session) => client.getQueryState(agentCommentsQuery(session).queryKey)?.isInvalidated === true
  );
}

test("a reply that mentions no one refreshes the conversation that holds its thread, and no other", () => {
  expect(refreshedConversations("comment.created", { id: NEW, reply_to: ROOT })).toEqual([HOLDER]);
  expect(refreshedConversations("comment.created", { id: NEW, reply_to: null })).toEqual([]);
});

test("an edit, a delete and a withdrawal of a held post refresh the conversation that holds it", () => {
  for (const type of ["comment.edited", "comment.deleted"]) {
    for (const post of [ROOT, REPLY]) {
      expect(refreshedConversations(type, { id: post, reply_to: null }), type).toEqual([HOLDER]);
    }
  }
  expect(
    refreshedConversations("comment.withdrawn", { comment_id: REPLY, session_id: OTHER })
  ).toEqual([HOLDER, OTHER]);
});
