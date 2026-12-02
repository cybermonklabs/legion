/** Shared search fixtures and browser controls. */
import type { Page } from "@playwright/test";

import { createComment, createIssue, createMessage, createProject } from "./api";

// The path every palette search takes, whatever tier asks it: `/api/v2/search-results`, with
// the keystroke tier's `keywords_only` and a project or an issue page's `number_project` in its
// query. A stub or a hold in either file matches the path, so no tier's request gets past it.
export const searchPath = (url: URL): boolean => url.pathname === "/api/v2/search-results";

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

  return {
    commentID: comment.id,
    commentIssueKey: secondIssue.key,
    firstIssueKey: firstIssue.key,
  };
}

export async function openSearchFromRail(page: Page, isPhone: boolean): Promise<void> {
  await page.goto("/");
  if (isPhone) {
    await page.getByRole("button", { name: "Open navigation" }).click();
  }
  await page.getByRole("button", { name: /^search/i }).click();
}
