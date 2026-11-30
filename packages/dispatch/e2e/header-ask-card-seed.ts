/** The seeds of `header-ask-card.e2e.ts` (dispatch://INFRA-6758, c-fixes and c-quality): each
 *  is made-up data shaped as one of R1's copied issues, since this repository is public and names
 *  no real person or project. Every row seeds its own through these helpers. */
import { expect } from "@playwright/test";

import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";

/** The agent that asks, as a Legion role's session asks. */
export const asker = {
  actor: { id: "e2e-header-card", kind: "session" as const },
  as: "agent" as const,
};

let projectMade = false;

/** The project every seed writes into, made once per row (the reset empties it). */
async function project(): Promise<string> {
  if (!projectMade) {
    await createProject({ key: "HAC", name: "Header and card" });
    projectMade = true;
  }
  return "HAC";
}

/** Forgets the project between rows: each row starts from an emptied database. */
export function forgetSeedProject(): void {
  projectMade = false;
}

export interface OpenAskSeed {
  askId: string;
  issueKey: string;
}

/**
 * An open question on an issue, shaped as INFRA-672's ask (the design's 17.1): a backlog issue
 * at P1, a question with two options, asked of the reader, with `replies` replies.
 */
export async function seedOpenAsk({
  priority = 1,
  replies = 0,
  status = "backlog",
  title = "Hold the ledger's cost under its monthly cap before the mirror moves",
  urgency = "high",
}: {
  priority?: 0 | 1 | 2 | 3;
  replies?: number;
  status?: string;
  title?: string;
  urgency?: "blocking" | "high" | "med" | "low";
} = {}): Promise<OpenAskSeed> {
  const key = await project();
  const issue = await createIssue({ project: key, title });
  await patchIssue(issue.key, { priority });
  if (status !== "triage") await patchIssue(issue.key, { status });
  const ask = await createAsk(
    issue.key,
    {
      options: [{ label: "Buy the commitment now" }, { label: "Hold until the offers settle" }],
      question: "Do we buy the flat commitment now, or hold until the vendor's offers settle?",
      urgency,
    },
    asker
  );
  for (let index = 0; index < replies; index += 1) {
    await createComment(
      issue.key,
      { ask_id: ask.id, body: `Reply ${index + 1}: the floor was measured again this week.` },
      index % 2 === 0 ? {} : asker
    );
  }
  return { askId: ask.id, issueKey: issue.key };
}

/** The nine statuses, in lifecycle order. */
export const STATUSES = [
  "triage",
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
  "done",
] as const;

/** One issue in each status but done, each with an open question, so the Inbox lists one row
 *  for each (a done issue closes its asks); and one done issue, whose header draws its status.
 *  Titles name no status, so a status word on screen can only be the icon's. */
export async function seedEachStatus(): Promise<{ status: string; issueKey: string }[]> {
  const made: { status: string; issueKey: string }[] = [];
  for (const [index, status] of STATUSES.entries()) {
    if (status === "done") {
      const key = await project();
      const issue = await createIssue({ project: key, title: "The ledger's old cap" });
      await patchIssue(issue.key, { status: "done" });
      made.push({ issueKey: issue.key, status });
      continue;
    }
    const seed = await seedOpenAsk({ status, title: `Ledger step ${index + 1} of the move` });
    made.push({ issueKey: seed.issueKey, status });
  }
  return made;
}

/** An issue shaped as INFRA-1196, the root of a tree: a long title, P0, in progress, with two
 *  children. */
export async function seedRootIssue(): Promise<string> {
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: "# The page\n\nThe issue page is redesigned from design research.\n",
    title:
      "The issue page is redesigned from design research: an ordered body and a header that fits, with nothing lost",
  });
  await patchIssue(issue.key, { priority: 0 });
  await patchIssue(issue.key, { status: "in_progress" });
  for (const title of ["The header and the ask card", "The ask body's first line"]) {
    await createIssue({ parent: issue.key, project: key, title });
  }
  return issue.key;
}

/** An approval request shaped as INFRA-6366's (the design's 17.3): the spec at version 2, with
 *  version 1 approved before it, and `replies` replies under the request. */
export async function seedApprovalWithReplies(replies = 3): Promise<OpenAskSeed> {
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: "# Rollout\n\nThe ledger moves first.\n",
    title: "The ledger's rollout order",
  });
  await patchIssue(issue.key, { priority: 1 });
  const first = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The first rollout." }, asker)
  );
  await answerAsk(first.ask.id, { expected_edited_at: null, selected: ["Approve"] });
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [{ after: "end", markdown: "The mirror follows a day later.", op: "insert" }],
      summary: "v2",
    },
    asker
  );
  const second = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The mirror's day." }, asker)
  );
  for (let index = 0; index < replies; index += 1) {
    await createComment(
      issue.key,
      { ask_id: second.ask.id, body: `Reply ${index + 1} on the request.` },
      index % 2 === 0 ? {} : asker
    );
  }
  expect(second.ask.kind).toBe("approval");
  return { askId: second.ask.id, issueKey: issue.key };
}

/** R1's shapes at once, for the 1024 px row and the audits: the root (INFRA-1196's shape), an
 *  open question with two replies (INFRA-672's), and an approval with replies (INFRA-6366's). */
export interface R1Seeds {
  approval: OpenAskSeed;
  question: OpenAskSeed;
  root: string;
}

export async function seedR1Shapes(): Promise<{
  approval: OpenAskSeed;
  question: OpenAskSeed;
  root: string;
}> {
  const root = await seedRootIssue();
  const question = await seedOpenAsk({ replies: 2 });
  const approval = await seedApprovalWithReplies(3);
  return { approval, question, root };
}
