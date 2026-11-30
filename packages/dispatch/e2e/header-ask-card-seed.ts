/** The seeds of `header-ask-card.e2e.ts` (dispatch://INFRA-6758, c-fixes and c-quality): each
 *  is made-up data shaped as one of R1's copied issues, since this repository is public and names
 *  no real person or project. Every row seeds its own through these helpers. */
import { expect } from "@playwright/test";

import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { indexedBlockAsk } from "./editor";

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

/** An approval request shaped as INFRA-481's sample on the preview (R1's list, item 9): the spec
 *  approved at version 1 by a person, then written again to version 2, a Verification document
 *  at version 1, and one request that covers spec v2 and verification.md v1 together (opened with
 *  `include_verification`), with two replies under it. */
export async function seedApprovalOfTwo(): Promise<OpenAskSeed> {
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: "# Drain order\n\nThe queue drains before the replica moves.\n",
    title: "The queue's drain order before the replica moves",
  });
  await patchIssue(issue.key, { priority: 1 });
  const spec = issue.primary_artifact_id;
  const first = withOpenedAsk(
    await requestApproval(spec, { summary: "The first drain order." }, asker)
  );
  await answerAsk(first.ask.id, { expected_edited_at: null, selected: ["Approve"] });
  await editArtifact(
    spec,
    {
      ops: [{ after: "end", markdown: "The replica waits an hour after the drain.", op: "insert" }],
      summary: "v2",
    },
    asker
  );
  const verification = await createIssueArtifact(issue.key, {
    content: "# Verification\n\nThe replica answers within a minute of the drain.\n",
    name: "verification.md",
  });
  const opened = withOpenedAsk(
    await requestApproval(
      spec,
      { include_verification: true, summary: "The drain first, then the replica's hour." },
      asker
    )
  );
  for (let index = 0; index < 2; index += 1) {
    await createComment(
      issue.key,
      { ask_id: opened.ask.id, body: `Reply ${index + 1} on the two documents.` },
      index % 2 === 0 ? {} : asker
    );
  }
  expect(opened.ask.kind).toBe("approval");
  expect(opened.version).toBe(2);
  expect(opened.ask.approval?.approved).toMatchObject({
    by: { id: "alice", kind: "user" },
    version: 1,
  });
  expect(
    opened.ask.approval?.documents?.map((document) => [document.artifact_id, document.version])
  ).toEqual([
    [spec, 2],
    [verification.artifact.id, 1],
  ]);
  return { askId: opened.ask.id, issueKey: issue.key };
}

/** The id of `seedDecisionBlock`'s block in its document. */
const DECISION_BLOCK = "boot-image";

/** A decision asked in a document's ask block: the ask it opened, and where the block stands. */
export interface DecisionBlockSeed extends OpenAskSeed {
  blockId: string;
  /** The slug of the document that holds the block, which is not the issue's spec. */
  documentSlug: string;
}

/** A decision asked in an ask block, shaped as LINUX-1622's sample on the preview (R1's list,
 *  item 10): a document that is not the spec, `boot-test-envs.md`, written by the agent, holds a
 *  block with two choices, and `replies` replies stand under the ask the block opened. */
export async function seedDecisionBlock({
  replies = 2,
}: {
  replies?: number;
} = {}): Promise<DecisionBlockSeed> {
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: "# Boot\n\nThe test machines boot before each run.\n",
    title: "The test machines boot from one image before each run",
  });
  await patchIssue(issue.key, { priority: 2 });
  const document = await createIssueArtifact(
    issue.key,
    {
      content: [
        "# Boot test environments",
        "",
        "Each test machine boots from an image before its first run of the day.",
        "",
        `:::ask{#${DECISION_BLOCK} urgency="med" multiple="false" state="open"}`,
        "Which image do the test machines boot from?",
        "",
        "- The shared image: One image for every machine, rebuilt each night.",
        "- A machine's own image: Each machine keeps the image it last booted.",
        ":::",
        "",
      ].join("\n"),
      name: "boot-test-envs.md",
    },
    asker
  );
  const ask = await indexedBlockAsk(issue.key, DECISION_BLOCK);
  for (let index = 0; index < replies; index += 1) {
    await createComment(
      issue.key,
      { ask_id: ask.id, body: `Reply ${index + 1}: the nightly rebuild took an hour this week.` },
      index % 2 === 0 ? {} : asker
    );
  }
  expect(ask.block_artifact).toMatchObject({ id: document.artifact.id, primary: false });
  expect(ask.options).toHaveLength(2);
  return {
    askId: ask.id,
    blockId: DECISION_BLOCK,
    documentSlug: document.artifact.slug,
    issueKey: issue.key,
  };
}

/** The words of the spec that `seedAnchoredAsk`'s question quotes. */
const ANCHOR_QUOTE = "rebuilds its index overnight";

/** A question anchored to a quote of an issue's spec, shaped as INFRA-1196's margin card on the
 *  preview (R1's list, item 14), so the spec page's comments margin draws it as a card. It has an
 *  issue of its own, so the root's pages that other rows read stay as `seedRootIssue` makes them. */
export async function seedAnchoredAsk(): Promise<OpenAskSeed> {
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: `# Search\n\nThe search service ${ANCHOR_QUOTE} while the mirror is quiet.\n`,
    title: "The search index's overnight rebuild window",
  });
  await patchIssue(issue.key, { priority: 2 });
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: ANCHOR_QUOTE },
      options: [{ label: "Keep the overnight window" }, { label: "Move it to the weekend" }],
      question: "Does the rebuild still fit the quiet hours once the mirror doubles?",
    },
    asker
  );
  expect(ask.anchor).toMatchObject({
    artifact_id: issue.primary_artifact_id,
    orphaned: false,
    quote: ANCHOR_QUOTE,
  });
  return { askId: ask.id, issueKey: issue.key };
}

/** R1's shapes at once, for the 1024 px row, the audits and the surface inventory: the root
 *  (INFRA-1196's shape), an open question with two replies (INFRA-672's), an approval with
 *  replies (INFRA-6366's), the approval of two documents (INFRA-481's sample), the decision block
 *  (LINUX-1622's sample) and the anchored question (INFRA-1196's margin card). */
export interface R1Seeds {
  anchored: OpenAskSeed;
  approval: OpenAskSeed;
  approvalOfTwo: OpenAskSeed;
  decision: DecisionBlockSeed;
  question: OpenAskSeed;
  root: string;
}

export async function seedR1Shapes(): Promise<R1Seeds> {
  // The root makes the project the others write into; each of the others writes an issue of its
  // own, so they go out together.
  const root = await seedRootIssue();
  const [question, approval, approvalOfTwo, decision, anchored] = await Promise.all([
    seedOpenAsk({ replies: 2 }),
    seedApprovalWithReplies(3),
    seedApprovalOfTwo(),
    seedDecisionBlock({ replies: 2 }),
    seedAnchoredAsk(),
  ]);
  return { anchored, approval, approvalOfTwo, decision, question, root };
}
