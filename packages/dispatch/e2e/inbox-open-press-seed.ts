/*
 * The rows `inbox-open-press.e2e.ts` presses: one Inbox for alice that holds a row of each kind the
 * Inbox opens, on owners as large as the largest that production answered for an Inbox open.
 *
 * Production's largest unpaged comment list read for an Inbox open answered 1,358,780 bytes
 * (dispatch://LINUX-2409/artifact/expert-path-cross-build-20261211-12-md). The seed writes the
 * issue's comments, and the project document's, through the API, a hundred at a time, until each
 * list the web app reads (with display trees) answers at least that many bytes. The issue's spec,
 * the project document and a decision document are long documents of generated sections, since an
 * anchored thread and a decision block open inside their document; the second thread of each
 * document is anchored near its end.
 *
 * The kinds, each with two rows so that a context can press a second row of the same owner:
 * - `issue-comment`: a comment thread on the issue's Conversation;
 * - `spec-comment`: a comment thread anchored to text of the issue's spec;
 * - `document-comment`: a comment thread anchored to text of a project document;
 * - `answered-ask`: the thread of an ask alice answered, with the session's reply;
 * - `issue-message`: an issue message conversation alice started;
 * - `agent`: a one-off message alice sent the session, with its replies;
 * - `open-ask`: an open question asked of alice, in no document;
 * - `approval`: an approval request of the issue's spec;
 * - `decision`: a decision block of a document on the issue.
 *
 * A small decoy thread is written last, on another issue: each context opens the Inbox at it, so
 * that the pressed row is never the one the page opened with.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

import type { BrowserContext } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  getInbox,
  listMyReplies,
  requestApproval,
  withOpenedAsk,
} from "./api";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAcceptedSend,
  seedAgentThread,
  seedAskThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { decisionBlock } from "./inbox-reading-pane";
import { pause } from "./issue-layout-seed-support";
import { tenAtATime } from "./scale-seed";
import { signIn } from "./users";

const PROJECT = "PRESS";

/** The bytes of production's largest comment list read for an Inbox open. */
export const LARGEST_COMMENT_LIST_BYTES = 1_358_780;

/** The sections of each generated document: a heading, a paragraph and a three-item list each. */
const SECTIONS = 120;

/** Filler comments are written in batches of this many before the list is measured again. */
const COMMENT_BATCH = 100;
/** No seed writes more than this many filler comments. */
const COMMENT_CAP = 3_000;
/** The issue's filler message threads, each a session's root and a reply. */
const MESSAGE_THREADS = 120;
/** The session's earlier conversations with alice, each taken as a live turn, so none is a row. */
const AGENT_CONVERSATIONS = 40;

export const PRESS_KINDS = [
  "issue-comment",
  "spec-comment",
  "document-comment",
  "answered-ask",
  "issue-message",
  "agent",
  "open-ask",
  "approval",
  "decision",
] as const;
export type PressKind = (typeof PRESS_KINDS)[number];

/** One pressable row: its Inbox row id and the selector its drawn result matches in the pane. */
export interface PressRow {
  readonly row: string;
  readonly drawn: string;
}

export interface PressSeed {
  readonly issue: string;
  readonly documentId: string;
  /** The decoy row the page opens at. */
  readonly decoy: PressRow;
  readonly rows: Readonly<Record<PressKind, readonly [PressRow, PressRow]>>;
  /** Bytes of `GET /api/v1/issues/{key}/comments` with display trees, as the web app reads it. */
  readonly commentListBytes: number;
  readonly comments: number;
  readonly documentCommentListBytes: number;
}

const SENTENCES = [
  "The first reading took the whole list at once, and the second keeps only what the page draws.",
  "Nothing about the stored rows changes, so a reader on the build before sees the same thread.",
  "Each step ran twice, once with the cache warm and once from a cold start of the server.",
  "A retry after a refused write lands on the same row, since the key is the write's own.",
  "What the reader sees does not move while the rest of the list is drawn below it.",
  "The change keeps every route the deployed clients read, so no rollout needs both sides at once.",
  "The log of the run is kept beside the branch, so the reading can be checked again later.",
  "A person who opened the page before the change keeps the page they had until they reload it.",
] as const;

function nth<T>(list: readonly T[], index: number): T {
  const entry = list[index % list.length];
  if (entry === undefined) throw new Error("an empty list has no entry");
  return entry;
}

/** The sentence a comment anchors to in section `section` of the document tagged `tag`. */
function anchorText(tag: string, section: number): string {
  return `Anchor ${section} of the ${tag} holds this line`;
}

/** A long document: `SECTIONS` sections of a heading, a paragraph that holds the section's
 *  anchor text, and a list with inline code, with `middle` (if given) after the middle section. */
function longDocument(title: string, tag: string, middle: readonly string[] = []): string {
  const blocks = [`# ${title}`];
  for (let section = 0; section < SECTIONS; section += 1) {
    blocks.push(
      `## Part ${section + 1}`,
      `${anchorText(tag, section)}. ${nth(SENTENCES, section)} ${nth(SENTENCES, section + 3)}`,
      [
        `- \`bun run build:web\` passes with ${(section % 7) + 2} warnings that were there before.`,
        `- The read answers in ${100 + (section % 9) * 25} ms, against ${300 + (section % 5) * 50} ms before.`,
        `- The [run log](https://example.com/runs/${section}) names no new failure.`,
      ].join("\n")
    );
    if (section === Math.floor(SECTIONS / 2) && middle.length > 0) blocks.push(middle.join("\n"));
  }
  return `${blocks.join("\n\n")}\n`;
}

/** A comment body of about 1,000 characters: a paragraph, a list and a closing paragraph. */
function commentBody(number: number): string {
  const opening = `Note ${number}: ${nth(SENTENCES, number)} ${nth(SENTENCES, number + 1)} ${nth(SENTENCES, number + 2)}`;
  const list = [
    `- \`go test ./internal/dispatch/api\` passes, with ${(number % 7) + 2} warnings.`,
    `- The page answers in ${100 + (number % 9) * 25} ms on the pod.`,
    `- The [run log](https://example.com/runs/${number}) names no new failure.`,
  ].join("\n");
  const closing = `${nth(SENTENCES, number + 4)} ${nth(SENTENCES, number + 5)} ${nth(SENTENCES, number + 6)}`;
  return `${opening}\n\n${list}\n\n${closing}\n`;
}

/** The bytes the web app reads for `path`: one GET as alice with display trees. */
async function answeredBytes(path: string, cookie: string, baseURL: string): Promise<number> {
  const response = await fetch(new URL(path, baseURL), {
    headers: { Cookie: cookie, "Dispatch-Trees": "1" },
  });
  if (!response.ok) throw new Error(`GET ${path} answered ${response.status}`);
  return (await response.arrayBuffer()).byteLength;
}

/** Waits for alice's Inbox to list every row in `ids`: her questions from `GET /api/v1/inbox`, her
 *  thread rows from `GET /api/v1/me/replies`. */
async function awaitRows(ids: readonly string[]): Promise<void> {
  const deadline = Date.now() + 60_000;
  for (;;) {
    const threads = (await listMyReplies({ kind: ["reply", "agent"], state: "inbox" })).rows ?? [];
    const listed = new Set([
      ...(await getInbox()).map((row) => row.id),
      ...threads.map((row) =>
        row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
      ),
    ]);
    const missing = ids.filter((id) => !listed.has(id));
    if (missing.length === 0) return;
    if (Date.now() > deadline) throw new Error(`the Inbox does not list ${missing.join(", ")}`);
    await pause(500);
  }
}

/** A comment thread alice wrote (her root, optionally anchored) with the session's reply. */
async function aliceThread(
  write: (input: {
    body: string;
    reply_to?: string;
    anchor?: { artifact: string; quote: string };
  }, asAgent: boolean) => Promise<{ id: string }>,
  body: string,
  reply: string,
  anchor?: { artifact: string; quote: string }
): Promise<string> {
  const root = await write({ body, ...(anchor === undefined ? {} : { anchor }) }, false);
  await write({ body: reply, reply_to: root.id }, true);
  return root.id;
}

const threadDrawn = (id: string) => `#inbox-pane [data-inbox-thread="${id}"]`;
const askDrawn = (id: string) =>
  `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-approval-question="${id}"])`;

export async function seedInboxOpenPress(
  context: BrowserContext,
  baseURL: string
): Promise<PressSeed> {
  await signIn(context, "alice");
  const cookie = (await context.cookies())
    .map((entry) => `${entry.name}=${entry.value}`)
    .join("; ");
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Inbox open press" });
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: longDocument("Press spec", "spec"),
    title: "An issue as large as the largest pressed in production",
  });
  const key = issue.key;
  const onIssue = (input: Parameters<typeof createComment>[1], asAgent: boolean) =>
    createComment(key, input, asAgent ? asSession() : {});

  // Alice's own threads first, so the filler after them is newer, as a busy issue's is.
  const issueThreads = await Promise.all(
    [0, 1].map((index) =>
      aliceThread(onIssue, commentBody(9_000 + index), `Reply ${index + 1} from the session.`)
    )
  );
  const specThreads = await Promise.all(
    [30, SECTIONS - 2].map((section) =>
      aliceThread(onIssue, commentBody(9_100 + section), `Reply on part ${section + 1}.`, {
        artifact: "spec",
        quote: anchorText("spec", section),
      })
    )
  );
  const answered = await Promise.all(
    [0, 1].map((index) =>
      seedAskThread(key, `Which way does part ${index + 1} go?`, `Noted, part ${index + 1}.`)
    )
  );
  const messageThreads: string[] = [];
  for (const index of [0, 1]) {
    const root = await createMessage(key, { body: commentBody(9_200 + index) });
    await createMessage(
      key,
      { body: `Message reply ${index + 1}.`, in_reply_to: root.id },
      asSession()
    );
    messageThreads.push(root.id);
  }
  await tenAtATime(MESSAGE_THREADS, async (index) => {
    const root = await createMessage(key, { body: commentBody(5_000 + index) }, asSession());
    await createMessage(
      key,
      { body: commentBody(6_000 + index), in_reply_to: root.id },
      asSession()
    );
  });
  const openAsks = await Promise.all(
    [0, 1].map(async (index) => {
      const ask = await createAsk(
        key,
        {
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: `Does part ${index + 3} ship this week? ${nth(SENTENCES, index)}`,
        },
        asSession()
      );
      await createComment(key, { ask_id: ask.id, body: commentBody(9_300 + index) }, asSession());
      return ask.id;
    })
  );

  // The filler, until the list the web app reads is as large as production's largest.
  const listPath = `/api/v1/issues/${encodeURIComponent(key)}/comments`;
  let written = 0;
  let commentListBytes = await answeredBytes(listPath, cookie, baseURL);
  while (commentListBytes < LARGEST_COMMENT_LIST_BYTES) {
    if (written >= COMMENT_CAP) {
      throw new Error(
        `${written} filler comments answer ${commentListBytes} bytes, under ${LARGEST_COMMENT_LIST_BYTES}`
      );
    }
    const start = written;
    await tenAtATime(COMMENT_BATCH, async (index) => {
      const number = start + index;
      // Two of every five are replies to the root written five before them.
      const root = await createComment(key, { body: commentBody(number) }, asSession());
      if (number % 5 < 2) {
        await createComment(
          key,
          { body: commentBody(number + 10_000), reply_to: root.id },
          asSession()
        );
      }
    });
    written += COMMENT_BATCH;
    commentListBytes = await answeredBytes(listPath, cookie, baseURL);
  }

  // A project document with anchored threads.
  const document = await createProjectDocument(PROJECT, {
    content: longDocument("Press runbook", "runbook"),
    name: "press-runbook.md",
  });
  const documentId = document.artifact.id;
  const slug = document.artifact.slug;
  const onDocument = (input: Parameters<typeof createArtifactComment>[1], asAgent: boolean) =>
    createArtifactComment(documentId, input, asAgent ? asSession() : {});
  const documentThreads = await Promise.all(
    [40, SECTIONS - 2].map((section) =>
      aliceThread(onDocument, commentBody(9_400 + section), `Runbook reply ${section + 1}.`, {
        artifact: slug,
        quote: anchorText("runbook", section),
      })
    )
  );
  // The document's filler, anchored across its sections, until its comment list is as large as
  // the issue's.
  const documentPath = `/api/v1/artifacts/${documentId}/comments`;
  let documentWritten = 0;
  let documentCommentListBytes = await answeredBytes(documentPath, cookie, baseURL);
  while (documentCommentListBytes < LARGEST_COMMENT_LIST_BYTES) {
    if (documentWritten >= COMMENT_CAP) {
      throw new Error(
        `${documentWritten} document comments answer ${documentCommentListBytes} bytes, under ${LARGEST_COMMENT_LIST_BYTES}`
      );
    }
    const start = documentWritten;
    await tenAtATime(COMMENT_BATCH, (index) =>
      createArtifactComment(
        documentId,
        {
          anchor: { artifact: slug, quote: anchorText("runbook", (start + index) % SECTIONS) },
          body: commentBody(20_000 + start + index),
        },
        asSession()
      )
    );
    documentWritten += COMMENT_BATCH;
    documentCommentListBytes = await answeredBytes(documentPath, cookie, baseURL);
  }

  // The session's earlier conversations, then alice's two threads with it.
  await tenAtATime(AGENT_CONVERSATIONS, (index) =>
    seedAcceptedSend({ body: commentBody(30_000 + index), reply: commentBody(31_000 + index) })
  );
  const agentThreads: string[] = [];
  for (const index of [0, 1]) {
    agentThreads.push(
      await seedAgentThread({
        body: `Agent question ${index + 1}: ${nth(SENTENCES, index)}`,
        replies: [commentBody(32_000 + index), commentBody(33_000 + index)],
      })
    );
  }

  // The approval request of the spec, and a decision block in a long document of the issue.
  const approval = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The press spec." }, asSession())
  ).ask.id;
  const decisions = ["press-first", "press-second"];
  await createIssueArtifact(key, {
    content: longDocument("Press decisions", "decisions", [
      ...decisionBlock(nth(decisions, 0), "Which reading ships first?", ["The list", "The thread"]),
      ...decisionBlock(nth(decisions, 1), "Which reading ships second?", ["The list", "The thread"]),
    ]),
    name: "press-decisions.md",
  });
  const decisionAsks: string[] = [];
  const deadline = Date.now() + 60_000;
  while (decisionAsks.length < decisions.length) {
    const rows = await getInbox();
    decisionAsks.splice(
      0,
      decisionAsks.length,
      ...decisions.flatMap((block) => {
        const found = rows.find((row) => row.block_id === block);
        return found === undefined ? [] : [found.id];
      })
    );
    if (decisionAsks.length === decisions.length) break;
    if (Date.now() > deadline) throw new Error("the decision blocks opened no asks");
    await pause(500);
  }
  // The approval request of the spec makes a second approval-request row impossible on one
  // document; the second row of the kind is the same row, pressed again after another.
  const approvalRows: readonly [PressRow, PressRow] = [
    { drawn: askDrawn(approval), row: approval },
    { drawn: askDrawn(approval), row: approval },
  ];

  // The decoy, written last.
  const decoyIssue = await createIssue({ project: PROJECT, title: "A small decoy" });
  const decoyRoot = await aliceThread(
    (input, asAgent) => createComment(decoyIssue.key, input, asAgent ? asSession() : {}),
    "A small thread the Inbox opens at.",
    "The decoy's reply."
  );

  const thread = (ids: readonly string[], toRow: (id: string) => string) =>
    ids.map((id) => ({ drawn: threadDrawn(id), row: toRow(id) })) as unknown as readonly [
      PressRow,
      PressRow,
    ];
  const asks = (ids: readonly string[]) =>
    ids.map((id) => ({ drawn: askDrawn(id), row: id })) as unknown as readonly [
      PressRow,
      PressRow,
    ];
  const rows: Record<PressKind, readonly [PressRow, PressRow]> = {
    agent: thread(agentThreads, agentRowId),
    "answered-ask": thread(answered, replyRowId),
    approval: approvalRows,
    decision: asks(decisionAsks),
    "document-comment": thread(documentThreads, replyRowId),
    "issue-comment": thread(issueThreads, replyRowId),
    "issue-message": thread(messageThreads, replyRowId),
    "open-ask": asks(openAsks),
    "spec-comment": thread(specThreads, replyRowId),
  };
  await awaitRows([
    replyRowId(decoyRoot),
    ...Object.values(rows).flatMap((pair) => pair.map((entry) => entry.row)),
  ]);
  return {
    commentListBytes,
    comments: written,
    decoy: { drawn: threadDrawn(decoyRoot), row: replyRowId(decoyRoot) },
    documentCommentListBytes,
    documentId,
    issue: key,
    rows,
  };
}
