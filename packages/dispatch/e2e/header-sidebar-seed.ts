/**
 * The seeded page of INFRA-6758 t-header-sidebar's rows (`e2e/issue-header-sidebar.stub.e2e.ts`)
 * and of the Details census they read (`e2e/tools/details-census.ts`): one issue with a value in
 * every property today's page drew, under a parent whose title runs long, blocked by two issues
 * and blocking one, with a pull request; and an issue whose title is 1,000 characters long.
 */
import { createIssue, createProject, patchIssue } from "./api";

export interface HeaderSidebarScene {
  /** The issues the seeded issue waits on, and the one that waits on it. */
  readonly blocked: string;
  readonly blockers: readonly string[];
  /** The issue the rows read. */
  readonly issue: string;
  /** The issue whose title is 1,000 characters long. */
  readonly long: string;
  readonly longTitle: string;
  readonly parent: string;
  readonly parentTitle: string;
  readonly project: string;
  readonly pullRequest: string;
  readonly title: string;
}

const PROJECT = "HSB";

/** Words of a title, repeated to `length` characters and cut after a whole word. */
function titleOf(words: string, length: number): string {
  let title = words;
  while (title.length < length) title = `${title} ${words}`;
  return title
    .slice(0, length)
    .replace(/\s+\S*$/u, "")
    .padEnd(length, "x");
}

export async function seedHeaderSidebar(): Promise<HeaderSidebarScene> {
  await createProject({ key: PROJECT, name: "Header and sidebar" });
  const parentTitle = titleOf("The parent whose title runs on well past the head's room", 200);
  const parent = await createIssue({ project: PROJECT, title: parentTitle });
  const title = "The issue the head and the sidebar draw";
  const issue = await createIssue({ project: PROJECT, title });
  const blockers = [
    await createIssue({ project: PROJECT, title: "The first issue it waits on" }),
    await createIssue({ project: PROJECT, title: "The second issue it waits on" }),
  ];
  const blocked = await createIssue({ project: PROJECT, title: "The issue that waits on it" });
  const pullRequest = "https://github.com/sjawhar/legion/pull/1051";
  await patchIssue(issue.key, {
    blocked_by: blockers.map((blocker) => blocker.key),
    due_date: "2026-12-31",
    external_links: [
      { kind: "github_pr", url: pullRequest },
      { kind: "url", url: "https://example.com/header-sidebar-notes" },
    ],
    labels: ["api", "frontend"],
    parent: parent.key,
    priority: 1,
  });
  await patchIssue(blocked.key, { blocked_by: [issue.key] });
  const longTitle = titleOf("A title of a thousand characters wraps whole and is never cut", 1_000);
  const long = await createIssue({ project: PROJECT, title: longTitle });
  // A pull request links from one issue alone (`EXTERNAL_LINK_TAKEN`), so this one has its own.
  await patchIssue(long.key, {
    external_links: [{ kind: "github_pr", url: "https://github.com/sjawhar/legion/pull/1052" }],
  });
  return {
    blocked: blocked.key,
    blockers: blockers.map((blocker) => blocker.key),
    issue: issue.key,
    long: long.key,
    longTitle,
    parent: parent.key,
    parentTitle,
    project: PROJECT,
    pullRequest,
    title,
  };
}
