/** The Inbox's reading column as its real-stack rows read it: the seeds that make its questions,
 *  and where a block stands in the scrolled column. Shared by `inbox-reading-pane.e2e.ts`. What
 *  `seedInbox` writes is data in `inbox-reading-pane-texts.ts`, which the stubbed rows
 *  (`inbox-reading-pane.stub.e2e.ts`) and their state read too.
 *
 *  Every document here is made up: this repository is public, so nothing names a real person,
 *  host or project.
 */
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
import {
  ANCHORED_ASK,
  ANCHORED_ISSUE,
  APPROVAL_ISSUE,
  APPROVE,
  BASELINE_EDIT,
  DECISION_BLOCK,
  DECISION_ISSUE,
  DOCUMENT_BLOCK,
  LEASE_ISSUE,
  LEASE_REQUEST,
  LEDGER_FIRST_REQUEST,
  MIRROR_FIRST_EDIT,
  MIRROR_FIRST_REQUEST,
  PANE_PROJECT,
  PLACEHOLDER_EDIT,
  PLAIN_ASK,
  PLAIN_ISSUE,
  RUNBOOK_DOCUMENT,
  type Seed,
  session,
} from "./inbox-reading-pane-texts";
import { replyRowId } from "./inbox-threads";

/** The four classes `features/doc/change-marks.ts` draws an approval's marks with. */
export const CHANGE_CLASSES = [
  "dispatch-change-block",
  "dispatch-change-added",
  "dispatch-change-removed",
  "dispatch-change-removed-words",
];

/** The block index lands about 150 ms after the write that asks for it (measured), which falls
 *  inside Playwright's own 100/250/500 ladder: that ladder would not look again until a
 *  quarter-second after the row was already there, and every row of this file pays the seed. */
const INDEX_PROBE = { intervals: [50, 50, 100, 200, 500] };

/** The Inbox row `match` names, once the server has indexed the block or opened the question. */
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

/**
 * Six made-up questions, in the order the Inbox lists them (the issue's priority first): the
 * decision block of a spec, the request to approve version 4 of a spec approved at version 3, a
 * first request to approve another document, an anchored question, a question in no document, and
 * the decision block of a project document, which no issue priority orders.
 */
export async function seedInbox(): Promise<Seed> {
  await createProject(PANE_PROJECT);

  // Every question is its own issue or document, and the Inbox orders them by the priorities set
  // here rather than by the order they were made, so each chain goes out beside the others
  // instead of after them. Only the two that share priority 3 stay in order, and they are made in
  // one chain of their own, since that tie is broken by which was made first.
  const [decision, approval, firstApproval, { anchored, plain }, documentDecision] =
    await Promise.all([
      (async () => {
        const issue = await createIssue({
          project: PANE_PROJECT.key,
          spec: DECISION_ISSUE.spec,
          title: DECISION_ISSUE.title,
        });
        await patchIssue(issue.key, { priority: DECISION_ISSUE.priority });
        const row = await indexedRow((indexed) => indexed.block_id === DECISION_BLOCK);
        return { issueKey: issue.key, row };
      })(),
      (async () => {
        const issue = await createIssue({
          project: PANE_PROJECT.key,
          spec: APPROVAL_ISSUE.spec,
          title: APPROVAL_ISSUE.title,
        });
        await patchIssue(issue.key, { priority: APPROVAL_ISSUE.priority });
        const artifactId = issue.primary_artifact_id;
        await editArtifact(artifactId, BASELINE_EDIT, session);
        await editArtifact(artifactId, PLACEHOLDER_EDIT, session);
        const atThree = withOpenedAsk(
          await requestApproval(artifactId, LEDGER_FIRST_REQUEST, session)
        );
        expect(atThree.version).toBe(3);
        await answerAsk(atThree.ask.id, APPROVE, { login: "alice" });
        await editArtifact(artifactId, MIRROR_FIRST_EDIT, session);
        const atFour = withOpenedAsk(
          await requestApproval(artifactId, MIRROR_FIRST_REQUEST, session)
        );
        expect(atFour.version).toBe(4);
        return { artifactId, askId: atFour.ask.id };
      })(),
      (async () => {
        const issue = await createIssue({
          project: PANE_PROJECT.key,
          spec: LEASE_ISSUE.spec,
          title: LEASE_ISSUE.title,
        });
        await patchIssue(issue.key, { priority: LEASE_ISSUE.priority });
        return {
          ...withOpenedAsk(
            await requestApproval(issue.primary_artifact_id, LEASE_REQUEST, session)
          ),
          artifactId: issue.primary_artifact_id,
        };
      })(),
      (async () => {
        const anchoredIssue = await createIssue({
          project: PANE_PROJECT.key,
          spec: ANCHORED_ISSUE.spec,
          title: ANCHORED_ISSUE.title,
        });
        await patchIssue(anchoredIssue.key, { priority: ANCHORED_ISSUE.priority });
        const anchored = await createAsk(anchoredIssue.key, ANCHORED_ASK, session);
        const plainIssue = await createIssue({
          project: PANE_PROJECT.key,
          title: PLAIN_ISSUE.title,
        });
        await patchIssue(plainIssue.key, { priority: PLAIN_ISSUE.priority });
        const plain = await createAsk(plainIssue.key, PLAIN_ASK, session);
        return { anchored, plain };
      })(),
      (async () => {
        await createProjectDocument(PANE_PROJECT.key, RUNBOOK_DOCUMENT);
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

// ---------------------------------------------------------------------------
// Open page: one issue with a spec and a second document, a project document, and a question
// of each kind the column draws.
// ---------------------------------------------------------------------------

export const OPEN_PROJECT = "OPEN";
/** The heading of each document, which neither of the other two holds. */
export const OPEN_SPEC_HEADING = "Spec heading only here";
export const OPEN_TALK_HEADING = "Talk heading only here";
export const OPEN_RUNBOOK_HEADING = "Runbook heading";
/** The decision blocks, each id once across the three documents, since `indexedRow` matches a
 *  row by its block id alone. */
export const OPEN_TALK_DECISION = "open-talk-decision";
export const OPEN_BEFORE_HEADING = "open-talk-before-heading";
const OPEN_SPEC_DECISION = "open-spec-decision";
const OPEN_RUNBOOK_DECISION = "open-runbook-decision";
const OPEN_ANSWERED = "open-talk-answered";
const ANSWERED_OPTIONS = ["The host", "The guest"] as const;

/** A decision block as this file's documents write one, with the blank line after it. */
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

/** `talk.md`: a decision block above any heading, then the heading, the paragraph question 4
 *  quotes, and two decision blocks under it. */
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

/** The questions of `seedOpenPage`, each by the Inbox row it is listed as and numbered as the
 *  row walks them, and what their addresses are built from. */
export interface OpenPageSeed {
  /** 1: a decision block under the heading of the issue's second document. */
  talkDecision: string;
  /** 2: a decision block under the heading of the issue's spec. */
  specDecision: string;
  /** 3: the request to approve the second document, and the version it names. */
  approval: string;
  approvalVersion: number;
  /** 4: a question on a quote of the second document, and the block the quote sits in. */
  quoted: string;
  quotedBlockId: string;
  /** 5: a question in no document. */
  plain: string;
  /** 6: a decision block under the heading of a project document, handed to alice. */
  runbookDecision: string;
  /** 7: a decision block of the second document that no heading stands above. */
  beforeHeading: string;
  /** 8: the answered decision block under the second document's heading, by its ask id, and the
   *  Reply thread row its answer and the session's reply make (`reply:<ask id>`). */
  answeredAskId: string;
  answeredThread: string;
  /** The block id of each document's heading. */
  headings: { runbook: string; spec: string; talk: string };
  issueKey: string;
  runbookSlug: string;
  talkSlug: string;
}

/**
 * One question of each kind an issue holds, a project document's decision block, and the Reply
 * thread of an answered decision block, all waiting on alice, who makes the project and the issue
 * and so is their assignee. The order is the point: answering question 8 writes its block's state
 * and saves a new version of `talk.md`, and a request to approve keeps the person's turn only
 * while no write has moved the document past the version it names, so every write to `talk.md`
 * comes before question 3.
 */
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

  // Question 8's answer writes its block's state in the answer's own transaction, and the
  // settlement that write arms saves it as a new version of `talk.md` once the settle delay has
  // passed (`DISPATCH_TEST_SETTLE_DELAY`, `e2e/run-server.sh`). The live text's markdown holds no
  // ask's state, so the seed waits until the text answers the ask answered in its `asks`, read
  // from the ask, and until a version past the newest one before the answer is saved.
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

  // The session's reply in question 8's thread, after alice's answer: her Reply thread.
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

/**
 * Where the pane's scrolled column, its drawn section heading and the block `blockId` stand, in
 * viewport pixels. The column is the scrolling ancestor of the drawn document inside `inbox-pane`:
 * the pane holds its head above it, so the top of the column is not the top of the pane.
 */
export function paneOffsets(page: Page, blockId: string) {
  return page.evaluate((id) => {
    const pane = document.querySelector<HTMLElement>('[data-testid="inbox-pane"]');
    if (pane === null) {
      throw new Error("the reading pane is not on the page");
    }
    const block = pane.querySelector<HTMLElement>(`[data-dispatch-ask-block="${CSS.escape(id)}"]`);
    const heading = pane.querySelector<HTMLElement>("h1");
    if (block === null || heading === null) {
      throw new Error("the pane has not drawn the document's heading and its decision block");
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
    return {
      block: block.getBoundingClientRect().top,
      columnBottom: columnBox.bottom,
      columnTop: columnBox.top,
      heading: heading.getBoundingClientRect().top,
    };
  }, blockId);
}
