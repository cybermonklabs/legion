import { expect } from "@playwright/test";
import { baseUrl, createIssue, createProject, getArtifact, userHeaders } from "../../api";

export const fixtureActor = {
  id: "synthetic-outline-writer",
  kind: "session" as const,
  origin: { session_title: "Synthetic writer" },
};
export const asFixtureAgent = { actor: fixtureActor, as: "agent" as const };

/** ASCII words with a distinct beginning and end, at the exact character boundary. */
export function wordsAtLength(length: number, head: string, tail: string): string {
  const room = length - head.length - tail.length - 2;
  if (room < 0) throw new Error(`text boundary ${length} cannot hold both sentinels`);
  const middle = "amber birch cedar dune elm fern grove heath iris jade kelp lime moss ";
  return `${head}\n${middle.repeat(Math.ceil(room / middle.length)).slice(0, room)}\n${tail}`;
}

export function requirement(id: string, text: string): string {
  return `:::requirement{#${id}}\n${text}\n:::\n`;
}

export async function seedOwner(
  project: string,
  spec = requirement("r-one", "Amber stays whole.")
) {
  await createProject({ key: project, name: "Synthetic shapes" });
  const issue = await createIssue({
    force: true,
    project,
    spec,
    title: "Synthetic outline shapes",
  });
  const artifact = await getArtifact(issue.primary_artifact_id);
  return { artifact, issue, key: issue.key, project };
}

/** A supported product route not yet wrapped by e2e/api.ts; no SQL or test-only write. */
export async function fixtureRequest<T>(
  path: string,
  body?: object,
  method = body === undefined ? "GET" : "POST"
): Promise<T> {
  const response = await fetch(new URL(path, baseUrl), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: { ...(await userHeaders()), "Content-Type": "application/json" },
    method,
  });
  expect(
    response.ok,
    `${method} ${path}: ${response.status} ${await response.clone().text()}`
  ).toBe(true);
  return (response.status === 204 ? undefined : await response.json()) as T;
}
