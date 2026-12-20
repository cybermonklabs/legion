/**
 * The seeded page of INFRA-6758 t-header-sidebar's rows (`e2e/issue-header-sidebar.stub.e2e.ts`)
 * and of the Details census they read (`e2e/tools/details-census.ts`): one issue with a value in
 * every property today's page drew, under a parent whose title runs long, blocked by two issues
 * and blocking one, with a pull request; an issue whose title is 1,000 characters long; on the
 * first, what waits on the reader (plan PR 5 row 12): an open question an agent asked her and an
 * unread reply in her thread, so the Dashboard's list counts 2 where the open questions that
 * wait on a person count 1; and seven issues whose primary document stands in each approval
 * state c-fixes row 34 names.
 */
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  handAskOn,
  listMyReplies,
  patchIssue,
  requestApproval,
  reviewArtifact,
} from "./api";
import { pause } from "./issue-layout-seed-support";

/** The agent that asks, replies and writes the documents, as a Legion role's session does. */
const agent = {
  actor: { id: "e2e-header-sidebar", kind: "session" as const },
  as: "agent" as const,
};

/** The approval states of c-fixes row 34, each the primary document of an issue of its own. */
export const REVIEW_STATES = [
  "asks the reader",
  "asks another person",
  "stale",
  "changes requested",
  "approved",
  "draft, a request open on another document",
  "draft, no request",
] as const;

export type ReviewState = (typeof REVIEW_STATES)[number];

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
  /** The issue of each approval state. */
  readonly reviews: Readonly<Record<ReviewState, string>>;
  readonly title: string;
  /** What waits on the reader on `issue`: the question's id and the thread's root comment. */
  readonly waiting: { readonly question: string; readonly thread: string };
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

/** An issue of the project whose spec holds a line, past the possible-duplicate guard. */
async function issueWithSpec(title: string): Promise<{ key: string; spec: string }> {
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: `# ${title}\n\nThe ledger moves first.\n`,
    title,
  });
  return { key: issue.key, spec: issue.primary_artifact_id };
}

/** Each issue of c-fixes row 34, its spec standing in its approval state for the reader. */
async function seedReviewStates(): Promise<Record<ReviewState, string>> {
  const reviews: Partial<Record<ReviewState, string>> = {};
  for (const state of REVIEW_STATES) {
    const { key, spec } = await issueWithSpec(`Review: ${state}`);
    reviews[state] = key;
    switch (state) {
      case "asks the reader":
        await requestApproval(spec, { summary: "The ledger's order." }, agent);
        break;
      case "asks another person": {
        const requested = await requestApproval(spec, { summary: "The ledger's order." }, agent);
        if (requested.ask === null) throw new Error(`${key}'s approval request opened no ask`);
        await handAskOn(requested.ask.id, "bob");
        break;
      }
      case "stale":
        await reviewArtifact(spec, { state: "approved" }, { login: "alice" });
        await editArtifact(
          spec,
          { ops: [{ after: "end", markdown: "And the mirror second.\n", op: "insert" }] },
          agent
        );
        break;
      case "changes requested":
        await reviewArtifact(
          spec,
          { reason: "Name the rollback path.", state: "changes_requested" },
          { login: "alice" }
        );
        break;
      case "approved":
        await reviewArtifact(spec, { state: "approved" }, { login: "alice" });
        break;
      case "draft, a request open on another document": {
        const notes = await createIssueArtifact(
          key,
          { content: "# Notes\n\nThe mirror waits.\n", name: "notes.md" },
          agent
        );
        await requestApproval(notes.artifact.id, { summary: "The notes." }, agent);
        break;
      }
      case "draft, no request":
        break;
    }
  }
  return reviews as Record<ReviewState, string>;
}

/** What waits on the reader on `key`: an open question an agent asks her, and her comment with
 *  an agent's reply she has not read, once `me/replies` lists it as unread. */
async function seedWaiting(key: string): Promise<HeaderSidebarScene["waiting"]> {
  const question = await createAsk(key, { question: "Which order does the ledger take?" }, agent);
  const thread = await createComment(key, { body: "Does the mirror move with the ledger?" });
  await createComment(key, { body: "It moves second.", reply_to: thread.id }, agent);
  const deadline = Date.now() + 20_000;
  for (;;) {
    const rows = (await listMyReplies({ issue: key, state: "unread" })).rows ?? [];
    if (rows.some((row) => row.thread_id === thread.id)) break;
    if (Date.now() > deadline) throw new Error(`${key}'s reply thread never read as unread`);
    await pause(100);
  }
  return { question: question.id, thread: thread.id };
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
  const waiting = await seedWaiting(issue.key);
  const reviews = await seedReviewStates();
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
    reviews,
    title,
    waiting,
  };
}
