/** Shared search fixtures and browser controls. */
import { expect, type Page } from "@playwright/test";

import type { SearchResultKind } from "../web/src/api/types";
import {
  baseUrl,
  createComment,
  createIssue,
  createMessage,
  createProject,
  userHeaders,
} from "./api";

// Match both search routes. This tree's page sends every search to /api/v1/search/results
// (`api.search`, web/src/api/client.ts); the pinned main build that the task-drawing rows serve as
// Dispatch B (e2e/task-drawing/builds.ts) still sends some to /api/v1/search, and those rows read
// that page's searches through this too.
export const searchPath = (url: URL): boolean =>
  url.pathname === "/api/v1/search" || url.pathname === "/api/v1/search/results";

export const searchTerm = "astrolabe";
export const searchSpec =
  "# Instruments\n\nThe astrolabe measures altitude. Every astrolabe is brass.\n";
export const searchSession = {
  actor: { kind: "session" as const, id: "e2e-search" },
  as: "agent" as const,
};

export interface SearchFixture {
  readonly commentID: string;
  readonly commentIssueKey: string;
  readonly firstIssueKey: string;
}

export async function seedSearchFixture(): Promise<SearchFixture> {
  await createProject({ key: "CORE", name: "Core" });
  const firstIssue = await createIssue({
    project: "CORE",
    spec: searchSpec,
    title: "Navigation instruments",
  });
  const secondIssue = await createIssue({ project: "CORE", title: "Other work" });
  const comment = await createComment(secondIssue.key, { body: "Move the astrolabe diagram." });
  const thirdIssue = await createIssue({ project: "CORE", title: "Unrelated" });
  await createMessage(thirdIssue.key, { body: "No instruments here." }, searchSession);
  // Every row the search for the term answers, before a spec types it.
  await searchable(searchTerm, "issue", firstIssue.key);
  await searchable(searchTerm, "document", firstIssue.primary_artifact_id);
  await searchable(searchTerm, "comment", comment.id);

  return {
    commentID: comment.id,
    commentIssueKey: secondIssue.key,
    firstIssueKey: firstIssue.key,
  };
}

/**
 * Waits, for at most 5 s, until the keyword search for `words` answers the item `id` of `kind` to
 * `login`. Search reads `search_items`, which the server's search items worker fills from the live
 * tables on a one-second tick, so a write becomes searchable within about one tick of its commit,
 * not at once. A spec that searches for what it has just written calls this first, so its search
 * reads the write rather than racing the worker.
 */
export async function searchable(
  words: string,
  kind: SearchResultKind,
  id: string,
  login = "alice"
): Promise<void> {
  const url = new URL("/api/v1/search/results", baseUrl);
  url.search = new URLSearchParams({
    keywords_only: "true",
    kind,
    limit: "50",
    q: words,
  }).toString();
  const headers = await userHeaders(login);
  await expect
    .poll(
      async () => {
        const response = await fetch(url, { headers });
        if (!response.ok) return `${response.status} ${await response.text()}`;
        const body = (await response.json()) as { results: { id: string; kind: string }[] };
        return body.results.some((hit) => hit.kind === kind && hit.id === id);
      },
      { message: `the search for ${JSON.stringify(words)} answers ${kind} ${id}`, timeout: 5_000 }
    )
    .toBe(true);
}

export async function openSearchFromRail(page: Page, isPhone: boolean): Promise<void> {
  await page.goto("/");
  if (isPhone) {
    await page.getByRole("button", { name: "Open navigation" }).click();
  }
  await page.getByRole("button", { name: /^search/i }).click();
}
