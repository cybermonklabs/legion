import { baseUrl, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect } from "./test";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

export interface Written {
  readonly address: string;
  readonly revision: string;
}

export interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly parent?: { readonly kind: string; readonly id: string } | null;
  readonly superseded?: { readonly by: string; readonly state: string };
  readonly text?: string;
}

async function send(path: string, body: object, as: "session" | "alice"): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

export async function comment(key: string, under: string, body: string, as: "session" | "alice") {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

export async function operate(
  key: string,
  op: object,
  as: "session" | "alice" = "session"
): Promise<Written> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, as);
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written;
}

export async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly nodes: readonly ReadNode[] }).nodes;
}

export async function storedAt(key: string, words: readonly string[]): Promise<readonly string[]> {
  const nodes = await readNodes(key);
  return words.map((each) =>
    nodes
      .filter((node) => node.text === each)
      .map((node) => `${node.parent?.kind ?? "issue"}/${node.parent?.id ?? key}`)
      .join(" and ")
  );
}

export async function childrenOf(key: string, parent: string): Promise<readonly string[]> {
  return (await readNodes(key))
    .filter((node) => node.parent?.id === parent)
    .map((node) => node.text ?? "");
}
