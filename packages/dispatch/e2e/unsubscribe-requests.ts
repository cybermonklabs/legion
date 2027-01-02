import { type Result, routeUrl } from "../web/src/api/paths";
import { baseUrl, e2eAgentToken, userHeaders } from "./api";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect } from "./test";

export type SubscriptionOwner =
  | { readonly kind: "issue"; readonly key: string }
  | { readonly kind: "document"; readonly id: string };

type OpenRequests = Result<"/api/v2/agents/{session_id}/unsubscribe-requests", "get">;

export function followPath(owner: SubscriptionOwner, sessionId: string): string {
  return routeUrl("/api/v2/follows/{follower}/{node}", {
    follower: sessionId,
    node: owner.kind === "issue" ? owner.key : owner.id,
  });
}

export async function requestElsewhere(owner: SubscriptionOwner, sessionId: string): Promise<void> {
  const path = followPath(owner, sessionId);
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify({
      kind: owner.kind === "issue" ? "issue" : "artifact",
      state: "stopped",
    }),
    headers: { ...(await userHeaders("bob")), "Content-Type": "application/json" },
    method: "PUT",
  });
  expect(response.status, `PUT ${path} answered ${await response.text()}`).toBe(202);
}

const asProgram = {
  Authorization: `Bearer ${e2eAgentToken}`,
  "Content-Type": "application/json",
} as const;

async function openUnsubscribeRequests(
  sessionId: string
): Promise<NonNullable<OpenRequests["items"]>> {
  const path = routeUrl("/api/v2/agents/{session_id}/unsubscribe-requests", {
    session_id: sessionId,
  });
  const response = await fetch(new URL(path, baseUrl), { headers: asProgram });
  if (!response.ok) {
    throw new Error(`GET ${path} answered ${response.status} ${await response.text()}`);
  }
  const answer: OpenRequests = await response.json();
  return answer.items ?? [];
}

export async function reportUnsubscribeRequest(sessionId: string): Promise<void> {
  const open = await openUnsubscribeRequests(sessionId);
  expect(open, `the open unsubscribe requests of ${sessionId}`).toHaveLength(1);
  for (const { event_id } of open) {
    const path = routeUrl("/api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report", {
      event_id,
      session_id: sessionId,
    });
    const response = await fetch(new URL(path, baseUrl), {
      body: JSON.stringify({ actor: { id: sessionId, kind: "session" } }),
      headers: asProgram,
      method: "PUT",
    });
    expect(response.status, `PUT ${path} answered ${await response.text()}`).toBe(204);
  }
}

function ownerColumns(owner: SubscriptionOwner) {
  return owner.kind === "issue"
    ? { column: "issue_key", id: sqlLiteral(owner.key), key: "key", table: "issues" }
    : { column: "artifact_id", id: `${sqlLiteral(owner.id)}::uuid`, key: "id", table: "artifacts" };
}

export async function subscriptionEvents(owner: SubscriptionOwner): Promise<string[]> {
  const { column, id } = ownerColumns(owner);
  const rows = await sql(
    `select type || case when payload -> 'reported' = 'true'::jsonb then ', reported' else '' end
     from events where ${column} = ${id} and type like 'subscription.%' order by id`
  );
  return rows === "" ? [] : rows.split("\n");
}

export async function plantOlderBuildRemoval(
  owner: SubscriptionOwner,
  sessionId: string,
  topics: readonly string[]
): Promise<void> {
  const { column, id, key, table } = ownerColumns(owner);
  const actor = { id: "alice", kind: "user" };
  const by = sqlLiteral(JSON.stringify(actor));
  const payload = sqlLiteral(JSON.stringify({ by: actor, session_id: sessionId, topics }));
  await sql(
    `with owner as (
       update ${table} set last_seq = last_seq + 2 where ${key} = ${id} returning last_seq
     ), requested as (
       insert into events (${column}, seq, type, actor, payload, notify)
       select ${id}, last_seq - 1, 'subscription.remove_requested', ${by}::jsonb,
         ${payload}::jsonb || '{"pending": true}', false from owner
       returning id
     ), removed as (
       insert into events (${column}, seq, type, actor, payload, notify)
       select ${id}, last_seq, 'subscription.removed', ${by}::jsonb,
         ${payload}::jsonb || jsonb_build_object('pending', false, 'request_event_id', requested.id),
         true from owner, requested
       returning id
     )
     insert into event_delivery_state (id, published_at)
     select id, now() from requested union all select id, now() from removed`
  );
  expect(await subscriptionEvents(owner), "the planted events").toEqual([
    "subscription.remove_requested",
    "subscription.removed",
  ]);
}
