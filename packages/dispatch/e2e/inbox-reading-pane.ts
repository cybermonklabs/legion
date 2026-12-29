import { expect, type Page } from "@playwright/test";
import type { InboxRow } from "../web/src/api/types";

import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  editArtifact,
  getArtifactText,
  getInbox,
  handAskOn,
  latestVersion,
  listMyReplies,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { blockId } from "./editor";
import { inboxList, inboxPane } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";

export const session = {
  actor: { id: "e2e-reading-pane", kind: "session" as const },
  as: "agent" as const,
};

export const INBOX = "/?assignee=everyone";

export { inboxAt } from "./inbox-pane-scroll";

export const SECTION_HEADING = "Rollout order";
export const DECISION_BLOCK = "rollout-order";
export const DECISION_QUESTION = "Which service moves first?";
const sectionLines = Array.from(
  { length: 36 },
  (_, index) =>
    `Rollout note ${index + 1}: the ledger and the mirror each keep a clock of their own.`
);
const decisionSpec = [
  `# ${SECTION_HEADING}`,
  "",
  ...sectionLines.flatMap((line) => [line, ""]),
  `:::ask{#${DECISION_BLOCK} urgency="med" multiple="false" state="open"}`,
  DECISION_QUESTION,
  "",
  "- Ledger first",
  "- Mirror first",
  ":::",
  "",
].join("\n");

export const APPROVAL_HEADING = "Ledger rollout";
export const PLACEHOLDER = "Placeholder for the rollout body.";
export const SCOPE_ANCHOR = "Scope anchor: the ledger keeps a clock of its own in both versions.";
export const WINDOW_ANCHOR = "Window anchor: the mirror keeps its retry budget in both versions.";
export const RETIRED_BLOCK = "Retired note: the nightly mirror job runs at 02:00 every day.";
export const WORDS_BEFORE = "The retry budget is three attempts per lease.";
export const WORDS_AFTER = "The retry budget is seven attempts per lease.";
export const REMOVED_WORD = "three";
export const ADDED_WORD = "seven";
export const CHANGED_BLOCKS = 22;
export const WORD_LEVEL_STEP = 10;
const changedParagraphs = Array.from({ length: CHANGED_BLOCKS }, (_, index) =>
  index === WORD_LEVEL_STEP
    ? { after: WORDS_AFTER, before: WORDS_BEFORE }
    : {
        after: `Step ${index + 1}: the mirror reads the clock before the ledger writes it.`,
        before: `Step ${index + 1}: the ledger writes the clock before the mirror reads it.`,
      }
);
const baselineBody = `${[
  SCOPE_ANCHOR,
  RETIRED_BLOCK,
  WINDOW_ANCHOR,
  ...changedParagraphs.map(({ before }) => before),
].join("\n\n")}\n`;

export const CHANGE_CLASSES = [
  "dispatch-change-block",
  "dispatch-change-added",
  "dispatch-change-removed",
  "dispatch-change-removed-words",
];

export const DOCUMENT_BLOCK = "mirror-window";
const documentContent = [
  "# Mirror runbook",
  "",
  "The mirror replays what the ledger wrote while it was away.",
  "",
  `:::ask{#${DOCUMENT_BLOCK} urgency="med" multiple="false" state="open"}`,
  "Which window does the mirror replay?",
  "",
  "- The last hour",
  "- The last day",
  ":::",
  "",
].join("\n");

export const ANCHOR_QUOTE = "replays the ledger";
export const ANCHORED_QUESTION = "Does a cold start replay the whole ledger?";
export const PLAIN_QUESTION = "Should the mirror keep retrying after a refused lease?";

export interface Seed {
  anchoredAskId: string;
  approvalArtifactId: string;
  approvalAskId: string;
  decisionAskId: string;
  decisionIssueKey: string;
  documentAskId: string;
  firstApprovalArtifactId: string;
  firstApprovalAskId: string;
  plainAskId: string;
}

const INDEX_PROBE = { intervals: [50, 50, 100, 200, 500] };

async function indexedRow(match: (row: InboxRow) => boolean): Promise<InboxRow> {
  let found: InboxRow | undefined;
  await expect
    .poll(async () => {
      found = (await getInbox()).find(match);
      return found !== undefined;
    }, INDEX_PROBE)
    .toBe(true);
  if (found === undefined) {
    throw new Error("the seeded question left the Inbox before it was read");
  }
  return found;
}

export async function seedInbox(): Promise<Seed> {
  await createProject({ key: "PANE", name: "Pane rollout" });

  const [decision, approval, firstApproval, { anchored, plain }, documentDecision] =
    await Promise.all([
      (async () => {
        const issue = await createIssue({
          project: "PANE",
          spec: decisionSpec,
          title: "Rollout order",
        });
        await patchIssue(issue.key, { priority: 0 });
        const row = await indexedRow((indexed) => indexed.block_id === DECISION_BLOCK);
        return { issueKey: issue.key, row };
      })(),
      (async () => {
        const issue = await createIssue({
          project: "PANE",
          spec: `# ${APPROVAL_HEADING}\n\n${PLACEHOLDER}\n`,
          title: "Ledger rollout",
        });
        await patchIssue(issue.key, { priority: 1 });
        const artifactId = issue.primary_artifact_id;
        await editArtifact(
          artifactId,
          {
            ops: [{ after: "end", markdown: baselineBody, op: "insert" }],
            summary: "The rollout body",
          },
          session
        );
        await editArtifact(
          artifactId,
          { ops: [{ find: PLACEHOLDER, op: "delete" }], summary: "Drop the placeholder" },
          session
        );
        const atThree = withOpenedAsk(
          await requestApproval(artifactId, { summary: "The ledger-first rollout." }, session)
        );
        expect(atThree.version).toBe(3);
        await answerAsk(
          atThree.ask.id,
          { expected_edited_at: null, selected: ["Approve"] },
          { login: "alice" }
        );
        await editArtifact(
          artifactId,
          {
            ops: [
              { find: RETIRED_BLOCK, op: "delete" as const },
              ...changedParagraphs.map(({ after, before }) => ({
                find: before,
                op: "replace" as const,
                with: after,
              })),
            ],
            summary: "The mirror-first rollout",
          },
          session
        );
        const atFour = withOpenedAsk(
          await requestApproval(artifactId, { summary: "The mirror-first rollout." }, session)
        );
        expect(atFour.version).toBe(4);
        return { artifactId, askId: atFour.ask.id };
      })(),
      (async () => {
        const issue = await createIssue({
          project: "PANE",
          spec: "# Lease handover\n\nThe lease moves with the ledger, never with the mirror.\n",
          title: "Lease handover",
        });
        await patchIssue(issue.key, { priority: 2 });
        return {
          ...withOpenedAsk(
            await requestApproval(
              issue.primary_artifact_id,
              { summary: "The first handover draft." },
              session
            )
          ),
          artifactId: issue.primary_artifact_id,
        };
      })(),
      (async () => {
        const anchoredIssue = await createIssue({
          project: "PANE",
          spec: "The mirror replays the ledger on a cold start.\n",
          title: "Cold start",
        });
        await patchIssue(anchoredIssue.key, { priority: 3 });
        const anchored = await createAsk(
          anchoredIssue.key,
          { anchor: { artifact: "spec", quote: ANCHOR_QUOTE }, question: ANCHORED_QUESTION },
          session
        );
        const plainIssue = await createIssue({ project: "PANE", title: "Retry budget" });
        await patchIssue(plainIssue.key, { priority: 3 });
        const plain = await createAsk(
          plainIssue.key,
          { options: [{ label: "Yes" }, { label: "No" }], question: PLAIN_QUESTION },
          session
        );
        return { anchored, plain };
      })(),
      (async () => {
        await createProjectDocument("PANE", {
          content: documentContent,
          name: "mirror-runbook.md",
        });
        return indexedRow((indexed) => indexed.block_id === DOCUMENT_BLOCK);
      })(),
    ]);
  expect(firstApproval.version).toBe(1);

  return {
    anchoredAskId: anchored.id,
    approvalArtifactId: approval.artifactId,
    approvalAskId: approval.askId,
    decisionAskId: decision.row.id,
    decisionIssueKey: decision.issueKey,
    documentAskId: documentDecision.id,
    firstApprovalArtifactId: firstApproval.artifactId,
    firstApprovalAskId: firstApproval.ask.id,
    plainAskId: plain.id,
  };
}

export const OPEN_PROJECT = "OPEN";
export const OPEN_SPEC_HEADING = "Spec heading only here";
export const OPEN_TALK_HEADING = "Talk heading only here";
export const OPEN_RUNBOOK_HEADING = "Runbook heading";
export const OPEN_TALK_DECISION = "open-talk-decision";
export const OPEN_BEFORE_HEADING = "open-talk-before-heading";
const OPEN_SPEC_DECISION = "open-spec-decision";
const OPEN_RUNBOOK_DECISION = "open-runbook-decision";
const OPEN_ANSWERED = "open-talk-answered";
const ANSWERED_OPTIONS = ["The host", "The guest"] as const;

export function decisionBlock(id: string, question: string, options: readonly string[]): string[] {
  return [
    `:::ask{#${id} urgency="med" multiple="false" state="open"}`,
    question,
    "",
    ...options.map((option) => `- ${option}`),
    ":::",
    "",
  ];
}

const openSpec = [
  `# ${OPEN_SPEC_HEADING}`,
  "",
  "The spec says what the talk covers.",
  "",
  ...decisionBlock(OPEN_SPEC_DECISION, "Which part of the talk comes first?", [
    "The demo",
    "The slides",
  ]),
].join("\n");

const talkContent = [
  "The talk runs for forty minutes.",
  "",
  ...decisionBlock(OPEN_BEFORE_HEADING, "Does the talk need a rehearsal?", ["Yes", "No"]),
  `# ${OPEN_TALK_HEADING}`,
  "",
  "The talk paragraph that a quote points at.",
  "",
  ...decisionBlock(OPEN_TALK_DECISION, "Which room holds the talk?", [
    "The small room",
    "The hall",
  ]),
  ...decisionBlock(OPEN_ANSWERED, "Who closes the talk?", ANSWERED_OPTIONS),
].join("\n");

const runbookContent = [
  `# ${OPEN_RUNBOOK_HEADING}`,
  "",
  "The runbook says how the room is set up.",
  "",
  ...decisionBlock(OPEN_RUNBOOK_DECISION, "Which step of the set-up runs first?", [
    "The lights",
    "The sound",
  ]),
].join("\n");

export interface OpenPageSeed {
  talkDecision: string;
  specDecision: string;
  approval: string;
  approvalVersion: number;
  quoted: string;
  quotedBlockId: string;
  plain: string;
  runbookDecision: string;
  beforeHeading: string;
  answeredAskId: string;
  answeredThread: string;
  headings: { runbook: string; spec: string; talk: string };
  issueKey: string;
  runbookSlug: string;
  talkSlug: string;
}

export async function seedOpenPage(): Promise<OpenPageSeed> {
  await createProject({ key: OPEN_PROJECT, name: "Open page" });
  const issue = await createIssue({ project: OPEN_PROJECT, spec: openSpec, title: "Talk week" });
  const { artifact: talk } = await createIssueArtifact(issue.key, {
    content: talkContent,
    name: "talk.md",
  });
  const { artifact: runbook } = await createProjectDocument(OPEN_PROJECT, {
    content: runbookContent,
    name: "runbook.md",
  });
  const [talkDecision, specDecision, runbookDecision, beforeHeading, answered] = await Promise.all([
    indexedRow((row) => row.block_id === OPEN_TALK_DECISION),
    indexedRow((row) => row.block_id === OPEN_SPEC_DECISION),
    indexedRow((row) => row.block_id === OPEN_RUNBOOK_DECISION),
    indexedRow((row) => row.block_id === OPEN_BEFORE_HEADING),
    indexedRow((row) => row.block_id === OPEN_ANSWERED),
  ]);

  const beforeAnswer = await latestVersion(talk.id);
  await answerAsk(
    answered.id,
    { expected_edited_at: null, selected: [ANSWERED_OPTIONS[0]] },
    { login: "alice" }
  );
  await expect
    .poll(async () => {
      const { asks } = await getArtifactText(talk.id);
      return asks?.find((entry) => entry.block_id === OPEN_ANSWERED)?.state;
    }, INDEX_PROBE)
    .toBe("answered");
  await expect.poll(() => latestVersion(talk.id), INDEX_PROBE).toBeGreaterThan(beforeAnswer);

  const quoted = await createAsk(
    issue.key,
    {
      anchor: { artifact: talk.slug, quote: "a quote points at" },
      question: "Does every talk quote its sources?",
    },
    session
  );
  const quotedBlockId = quoted.anchor?.block_id;
  if (quotedBlockId === undefined || quotedBlockId === null) {
    throw new Error("question 4's quote names no block");
  }
  const plain = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Should the talk be recorded?" },
    session
  );
  await handAskOn(runbookDecision.id, "alice");

  await createComment(
    issue.key,
    { ask_id: answered.id, body: "The host closes it, then." },
    session
  );
  await expect
    .poll(
      async () => ((await listMyReplies()).rows ?? []).some((row) => row.thread_id === answered.id),
      { ...INDEX_PROBE, message: "item 8 is alice's Reply thread" }
    )
    .toBe(true);

  const approval = withOpenedAsk(
    await requestApproval(talk.id, { summary: "The talk as it stands." }, session)
  );

  const [talkHeading, specHeading, runbookHeading] = await Promise.all([
    blockId(talk.id, `# ${OPEN_TALK_HEADING}`),
    blockId(issue.primary_artifact_id, `# ${OPEN_SPEC_HEADING}`),
    blockId(runbook.id, `# ${OPEN_RUNBOOK_HEADING}`),
  ]);
  return {
    answeredAskId: answered.id,
    answeredThread: replyRowId(answered.id),
    approval: approval.ask.id,
    approvalVersion: approval.version,
    beforeHeading: beforeHeading.id,
    headings: { runbook: runbookHeading, spec: specHeading, talk: talkHeading },
    issueKey: issue.key,
    plain: plain.id,
    quoted: quoted.id,
    quotedBlockId,
    runbookDecision: runbookDecision.id,
    runbookSlug: runbook.slug,
    specDecision: specDecision.id,
    talkDecision: talkDecision.id,
    talkSlug: talk.slug,
  };
}

export async function expectTwoColumns(page: Page): Promise<void> {
  const list = inboxList(page);
  const pane = inboxPane(page);
  await expect(list).toBeVisible();
  await expect(pane).toBeVisible();
  const [listBox, paneBox] = await Promise.all([list.boundingBox(), pane.boundingBox()]);
  if (listBox === null || paneBox === null) {
    throw new Error("the Inbox drew no box for one of its two columns");
  }
  expect(paneBox.x).toBeGreaterThanOrEqual(listBox.x + listBox.width);
}

export function paneOffsets(page: Page, blockId: string) {
  return page.evaluate((id) => {
    const pane = document.querySelector<HTMLElement>('[data-testid="inbox-pane"]');
    if (pane === null) {
      throw new Error("the reading pane is not on the page");
    }
    const block = pane.querySelector<HTMLElement>(`[data-dispatch-ask-block="${CSS.escape(id)}"]`);
    const heading = pane.querySelector<HTMLElement>("h1");
    const head = pane.querySelector<HTMLElement>("[data-ask-card-head]");
    if (block === null || heading === null || head === null) {
      throw new Error(
        "the pane has not drawn the card's head, the document's heading and its block"
      );
    }
    let column = pane;
    for (let node = heading.parentElement; node !== null && node !== pane; ) {
      const overflow = window.getComputedStyle(node).overflowY;
      if (overflow === "auto" || overflow === "scroll") {
        column = node;
        break;
      }
      node = node.parentElement;
    }
    const columnBox = column.getBoundingClientRect();
    const drawnParts = (node: Element): Element[] =>
      window.getComputedStyle(node).display === "contents"
        ? [...node.children].flatMap(drawnParts)
        : [node];
    const headParts = drawnParts(head).map((part) => part.getBoundingClientRect());
    if (headParts.length === 0) {
      throw new Error("the card's head stands around no drawn part");
    }
    const headBox = {
      bottom: Math.max(...headParts.map((part) => part.bottom)),
      top: Math.min(...headParts.map((part) => part.top)),
    };
    return {
      block: block.getBoundingClientRect().top,
      columnBottom: columnBox.bottom,
      columnTop: columnBox.top,
      head: headBox.top,
      headBottom: headBox.bottom,
      heading: heading.getBoundingClientRect().top,
    };
  }, blockId);
}
