/*
 * The rows `inbox-open-press.multiprocess.e2e.ts` presses: one Inbox for alice that holds a row of
 * each kind the Inbox opens, on owners as large as the largest that production answered for an
 * Inbox open.
 *
 * The seed writes the issue's comments, and the project document's, through the API, a hundred at
 * a time, until each list the web app reads (with display trees) is as large as `SHAPES` names,
 * and the issue's messages and the session's conversations with alice the same way. The issue's
 * spec, the project document and a decision document are long documents of generated sections,
 * since an anchored thread and a decision block open inside their document; the second thread of
 * each document is anchored near its end.
 *
 * The kinds, each with two rows so that a context can press a second row of the same owner:
 * - `issue-comment`: a comment thread on the issue's Conversation;
 * - `spec-comment`: a comment thread anchored to text of the issue's spec;
 * - `document-comment`: a comment thread anchored to text of a project document;
 * - `unanchored-document-comment`: a comment thread on a project document with no anchor, which
 *   the pane draws once it has resolved the document (`ThreadBody.tsx`);
 * - `answered-ask`: the thread of an ask alice answered, with the session's reply;
 * - `issue-message`: an issue message conversation alice started;
 * - `agent`: a one-off message alice sent the session, with its replies;
 * - `open-ask`: an open question asked of alice, in no document;
 * - `approval`: an approval request of the issue's spec;
 * - `decision`: a decision block of a document on the issue.
 *
 * A small decoy thread is written last, on another issue: a context opens the Inbox at it, so
 * that the pressed row is never the one the page opened with.
 *
 * `small` writes every row on small owners, for loop runs that decide no percentile.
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
  listAgentMessages,
  listMyReplies,
  putAgentState,
  replyToMessageDelivery,
  requestApproval,
  withOpenedAsk,
} from "./api";
import type { SeedSize } from "./inbox-open-press-record";
import { decisionBlock } from "./inbox-reading-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAcceptedSend,
  seedAgentThread,
  seedAskThread,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
import { pause } from "./issue-layout-seed-support";
import { sql } from "./psql";
import { tenAtATime } from "./scale-seed";
import { sqlLiteral } from "./seed";
import { signIn } from "./users";

const PROJECT = "PRESS";

/** The bytes of production's largest comment list read for an Inbox open. */
export const LARGEST_COMMENT_LIST_BYTES = 1_358_780;

/** What each size writes: the sections of each generated document (a heading, a paragraph and a
 *  three-item list each); the bytes each comment list grows to; the messages and bytes the
 *  issue's message list grows to, with filler threads of a session's root and a reply; and the
 *  session's earlier conversations with alice (each taken as a live turn, so none is a row), with
 *  the messages and bytes alice's read of the session's conversations grows to. Every byte count
 *  is of the body the web app reads, with display trees, after its transfer encoding. The
 *  production figures are the largest of production's own reads that the deployment's request log
 *  holds, by count and by bytes; the earlier conversations are more than the 50 that the
 *  conversations read keeps whatever their read state (`listAgentMessages`), so that one of
 *  alice's two threads is older than all of them and the read holds it only while it is unread. */
const SHAPES: Readonly<
  Record<
    SeedSize,
    {
      readonly sections: number;
      readonly commentListBytes: number;
      readonly messageList: { readonly messages: number; readonly bytes: number };
      readonly agents: {
        readonly conversations: number;
        readonly messages: number;
        readonly bytes: number;
      };
    }
  >
> = {
  production: {
    agents: { bytes: 1_900_000, conversations: 55, messages: 385 },
    commentListBytes: LARGEST_COMMENT_LIST_BYTES,
    messageList: { bytes: 3_189_897, messages: 1_022 },
    sections: 120,
  },
  small: {
    agents: { bytes: 0, conversations: 2, messages: 0 },
    commentListBytes: 0,
    messageList: { bytes: 0, messages: 0 },
    sections: 12,
  },
};

/** Filler comments are written in batches of this many before the list is measured again. */
const COMMENT_BATCH = 100;
/** No seed writes more than this many filler comments. */
const COMMENT_CAP = 3_000;
/** Filler message threads are written in batches of this many before the list is measured again,
 *  and no seed writes more than the cap. */
const MESSAGE_BATCH = 50;
const MESSAGE_CAP = 2_000;
/** No seed adds more rounds of follow-up replies to the session's earlier conversations. */
const AGENT_REPLY_ROUNDS = 40;

export const PRESS_KINDS = [
  "issue-comment",
  "spec-comment",
  "document-comment",
  "unanchored-document-comment",
  "answered-ask",
  "issue-message",
  "agent",
  "open-ask",
  "approval",
  "decision",
] as const;
export type PressKind = (typeof PRESS_KINDS)[number];

/** Whether a kind's result is a comment thread, whose reads `R3` holds to the selected thread. */
export const COMMENT_KINDS: Readonly<Record<PressKind, boolean>> = {
  agent: false,
  "answered-ask": false,
  approval: false,
  decision: false,
  "document-comment": true,
  "issue-comment": true,
  "issue-message": false,
  "open-ask": false,
  "spec-comment": true,
  "unanchored-document-comment": true,
};

/** One pressable row: its Inbox row id and the selector its drawn result matches in the pane. */
export interface PressRow {
  readonly row: string;
  readonly drawn: string;
}

export interface PressSeed {
  readonly size: SeedSize;
  readonly issue: string;
  readonly documentId: string;
  /** The decoy row the page opens at. */
  readonly decoy: PressRow;
  readonly rows: Readonly<Record<PressKind, readonly [PressRow, PressRow]>>;
  /** For each row whose result is a thread (the decoy's included): the ID of every comment or
   *  message the thread holds, its root first, each as its result's `data-inbox-thread-turn`. */
  readonly members: Readonly<Record<string, readonly string[]>>;
  /** Bytes of `GET /api/v1/issues/{key}/comments` with display trees, as the web app reads it. */
  readonly commentListBytes: number;
  readonly comments: number;
  readonly documentCommentListBytes: number;
  /** Bytes and messages of `GET /api/v1/issues/{key}/messages`, as the web app reads it. */
  readonly messageListBytes: number;
  readonly messages: number;
  /** Bytes, conversations and messages of alice's `GET /api/v1/agents/{session}/messages`. */
  readonly agentListBytes: number;
  readonly agentConversations: number;
  readonly agentMessages: number;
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

/** A long document: `sections` sections of a heading, a paragraph that holds the section's anchor
 *  text, and a list with inline code, with `middle` (if given) after the middle section. */
function longDocument(
  title: string,
  tag: string,
  sections: number,
  middle: readonly string[] = []
): string {
  const blocks = [`# ${title}`];
  for (let section = 0; section < sections; section += 1) {
    blocks.push(
      `## Part ${section + 1}`,
      `${anchorText(tag, section)}. ${nth(SENTENCES, section)} ${nth(SENTENCES, section + 3)}`,
      [
        `- \`bun run build:web\` passes with ${(section % 7) + 2} warnings that were there before.`,
        `- The read answers in ${100 + (section % 9) * 25} ms, against ${300 + (section % 5) * 50} ms before.`,
        `- The [run log](https://example.com/runs/${section}) names no new failure.`,
      ].join("\n")
    );
    if (section === Math.floor(sections / 2) && middle.length > 0) blocks.push(middle.join("\n"));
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

/** One GET as alice with display trees, as the web app reads it: its bytes and its body. */
async function answered(
  path: string,
  cookie: string,
  baseURL: string
): Promise<{ bytes: number; body: unknown }> {
  const response = await fetch(new URL(path, baseURL), {
    headers: { Cookie: cookie, "Dispatch-Trees": "1" },
  });
  if (!response.ok) throw new Error(`GET ${path} answered ${response.status}`);
  const bytes = await response.arrayBuffer();
  return { body: JSON.parse(new TextDecoder().decode(bytes)), bytes: bytes.byteLength };
}

/** The messages of a message list or a conversations read: each root and each of its replies. */
function messagesOf(body: unknown): number {
  return (body as { replies?: unknown[] }[]).reduce(
    (total, entry) => total + 1 + (entry.replies?.length ?? 0),
    0
  );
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

type CommentInput = {
  body: string;
  reply_to?: string;
  anchor?: { artifact: string; quote: string };
};

/** A comment thread alice wrote (her root, optionally anchored) with the session's reply: its two
 *  comment IDs, root first. */
async function aliceThread(
  write: (input: CommentInput, asAgent: boolean) => Promise<{ id: string }>,
  body: string,
  reply: string,
  anchor?: { artifact: string; quote: string }
): Promise<readonly [string, string]> {
  const root = await write({ body, ...(anchor === undefined ? {} : { anchor }) }, false);
  const answer = await write({ body: reply, reply_to: root.id }, true);
  return [root.id, answer.id];
}

/** The ID of every message of alice's conversation with the session that `root` starts, root
 *  first, as `GET /api/v1/agents/{session}/messages` answers it. */
async function agentThreadMembers(root: string): Promise<string[]> {
  const conversations = (await listAgentMessages(THREAD_SESSION.session_id)) as unknown as {
    message?: { id: string };
    id?: string;
    replies?: { id: string }[];
  }[];
  const found = conversations.find((entry) => (entry.message?.id ?? entry.id) === root);
  if (found === undefined) throw new Error(`the session's conversations hold no root ${root}`);
  return [root, ...(found.replies ?? []).map((reply) => reply.id)];
}

const threadDrawn = (id: string) => `#inbox-pane [data-inbox-thread="${id}"]`;
const askDrawn = (id: string) =>
  `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-approval-question="${id}"])`;

export async function seedInboxOpenPress(
  context: BrowserContext,
  baseURL: string,
  size: SeedSize
): Promise<PressSeed> {
  const shape = SHAPES[size];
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
    spec: longDocument("Press spec", "spec", shape.sections),
    title: "An issue as large as the largest pressed in production",
  });
  const key = issue.key;
  const onIssue = (input: CommentInput, asAgent: boolean) =>
    createComment(key, input, asAgent ? asSession() : {});
  // The anchored threads of a document: one in its first half, one near its end.
  const anchoredSections = (first: number) => [
    Math.min(first, Math.floor(shape.sections / 4)),
    shape.sections - 2,
  ];

  // Alice's own threads first, so the filler after them is newer, as a busy issue's is.
  const issueThreads = await Promise.all(
    [0, 1].map((index) =>
      aliceThread(onIssue, commentBody(9_000 + index), `Reply ${index + 1} from the session.`)
    )
  );
  const specThreads = await Promise.all(
    anchoredSections(30).map((section) =>
      aliceThread(onIssue, commentBody(9_100 + section), `Reply on part ${section + 1}.`, {
        artifact: "spec",
        quote: anchorText("spec", section),
      })
    )
  );
  const answeredAsks = await Promise.all(
    [0, 1].map((index) =>
      seedAskThread(key, `Which way does part ${index + 1} go?`, `Noted, part ${index + 1}.`)
    )
  );
  const messageThreads: (readonly [string, string])[] = [];
  for (const index of [0, 1]) {
    const root = await createMessage(key, { body: commentBody(9_200 + index) });
    const reply = await createMessage(
      key,
      { body: `Message reply ${index + 1}.`, in_reply_to: root.id },
      asSession()
    );
    messageThreads.push([root.id, reply.id]);
  }
  // The filler, until the list the web app reads holds as many messages and bytes as
  // production's largest.
  const messagePath = `/api/v1/issues/${encodeURIComponent(key)}/messages`;
  let messageThreadsWritten = 0;
  let messageList = await answered(messagePath, cookie, baseURL);
  while (
    messagesOf(messageList.body) < shape.messageList.messages ||
    messageList.bytes < shape.messageList.bytes
  ) {
    if (messageThreadsWritten >= MESSAGE_CAP) {
      throw new Error(
        `${messageThreadsWritten} filler message threads answer ${messagesOf(messageList.body)} messages and ${messageList.bytes} bytes, under ${shape.messageList.messages} and ${shape.messageList.bytes}`
      );
    }
    const start = messageThreadsWritten;
    await tenAtATime(MESSAGE_BATCH, async (index) => {
      const root = await createMessage(
        key,
        { body: commentBody(5_000 + start + index) },
        asSession()
      );
      await createMessage(
        key,
        { body: commentBody(50_000 + start + index), in_reply_to: root.id },
        asSession()
      );
    });
    messageThreadsWritten += MESSAGE_BATCH;
    messageList = await answered(messagePath, cookie, baseURL);
  }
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
  let commentListBytes = (await answered(listPath, cookie, baseURL)).bytes;
  while (commentListBytes < shape.commentListBytes) {
    if (written >= COMMENT_CAP) {
      throw new Error(
        `${written} filler comments answer ${commentListBytes} bytes, under ${shape.commentListBytes}`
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
    commentListBytes = (await answered(listPath, cookie, baseURL)).bytes;
  }

  // A project document with anchored threads and threads on no anchor.
  const document = await createProjectDocument(PROJECT, {
    content: longDocument("Press runbook", "runbook", shape.sections),
    name: "press-runbook.md",
  });
  const documentId = document.artifact.id;
  const slug = document.artifact.slug;
  const onDocument = (input: CommentInput, asAgent: boolean) =>
    createArtifactComment(documentId, input, asAgent ? asSession() : {});
  const documentThreads = await Promise.all(
    anchoredSections(40).map((section) =>
      aliceThread(onDocument, commentBody(9_400 + section), `Runbook reply ${section + 1}.`, {
        artifact: slug,
        quote: anchorText("runbook", section),
      })
    )
  );
  const unanchoredThreads = await Promise.all(
    [0, 1].map((index) =>
      aliceThread(onDocument, commentBody(9_500 + index), `Runbook note reply ${index + 1}.`)
    )
  );
  // The document's filler, anchored across its sections, until its comment list is as large as
  // the issue's.
  const documentPath = `/api/v1/artifacts/${documentId}/comments`;
  let documentWritten = 0;
  let documentCommentListBytes = (await answered(documentPath, cookie, baseURL)).bytes;
  while (documentCommentListBytes < shape.commentListBytes) {
    if (documentWritten >= COMMENT_CAP) {
      throw new Error(
        `${documentWritten} document comments answer ${documentCommentListBytes} bytes, under ${shape.commentListBytes}`
      );
    }
    const start = documentWritten;
    await tenAtATime(COMMENT_BATCH, (index) =>
      createArtifactComment(
        documentId,
        {
          anchor: {
            artifact: slug,
            quote: anchorText("runbook", (start + index) % shape.sections),
          },
          body: commentBody(20_000 + start + index),
        },
        asSession()
      )
    );
    documentWritten += COMMENT_BATCH;
    documentCommentListBytes = (await answered(documentPath, cookie, baseURL)).bytes;
  }

  // Alice's older thread with the session, then the session's earlier conversations, each moved
  // after it and read by alice, until her read of them holds as many messages and bytes as
  // production's largest, then her newer thread. Both of her threads stay unread.
  const agentThread = (index: number) =>
    seedAgentThread({
      body: `Agent question ${index + 1}: ${nth(SENTENCES, index)}`,
      replies: [commentBody(32_000 + index), commentBody(33_000 + index)],
    });
  const olderAgentThread = await agentThread(1);
  const earlier = await tenAtATime(shape.agents.conversations, (index) =>
    seedAcceptedSend({ body: commentBody(30_000 + index), reply: commentBody(31_000 + index) })
  );
  const earlierRoots = new Set(earlier);
  const agentPath = `/api/v1/agents/${encodeURIComponent(THREAD_SESSION.session_id)}/messages`;
  const readEarlier = async () => {
    const unread = (
      (await answered(agentPath, cookie, baseURL)).body as {
        message: { id: string };
        replies?: { id: string }[];
      }[]
    )
      .filter((conversation) => earlierRoots.has(conversation.message.id))
      .flatMap((conversation) => (conversation.replies ?? []).map((reply) => reply.id));
    if (unread.length > 0) {
      await putAgentState(THREAD_SESSION.session_id, { read_replies: unread });
    }
    return answered(agentPath, cookie, baseURL);
  };
  let agentList = await readEarlier();
  for (
    let round = 0;
    messagesOf(agentList.body) < shape.agents.messages || agentList.bytes < shape.agents.bytes;
    round += 1
  ) {
    if (round >= AGENT_REPLY_ROUNDS) {
      throw new Error(
        `${round} rounds of replies answer ${messagesOf(agentList.body)} messages and ${agentList.bytes} bytes, under ${shape.agents.messages} and ${shape.agents.bytes}`
      );
    }
    await tenAtATime(earlier.length, (index) =>
      replyToMessageDelivery(
        nth(earlier, index),
        { attempt: 1, body: commentBody(40_000 + round * 1_000 + index) },
        sessionActor(),
        { followUp: true }
      )
    );
    agentList = await readEarlier();
  }
  const agentThreads = [await agentThread(0), olderAgentThread];
  agentList = await answered(agentPath, cookie, baseURL);

  // The approval request of the spec, and a decision block in a long document of the issue.
  const approval = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The press spec." }, asSession())
  ).ask.id;
  const decisions = ["press-first", "press-second"];
  await createIssueArtifact(key, {
    content: longDocument("Press decisions", "decisions", shape.sections, [
      ...decisionBlock(nth(decisions, 0), "Which reading ships first?", ["The list", "The thread"]),
      ...decisionBlock(nth(decisions, 1), "Which reading ships second?", [
        "The list",
        "The thread",
      ]),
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
  const decoy = await aliceThread(
    (input, asAgent) => createComment(decoyIssue.key, input, asAgent ? asSession() : {}),
    "A small thread the Inbox opens at.",
    "The decoy's reply."
  );

  const members: Record<string, readonly string[]> = {};
  /** The two rows of a kind, each drawn as `drawn` of its first ID; a thread's IDs are its
   *  members, root first. */
  const pair = (
    entries: readonly (readonly string[])[],
    toRow: (id: string) => string,
    drawn: (id: string) => string,
    thread: boolean
  ): readonly [PressRow, PressRow] => {
    const [first, second] = entries.map((ids) => {
      const [head] = ids;
      if (head === undefined) throw new Error("a row with no ID");
      if (thread) members[toRow(head)] = ids;
      return { drawn: drawn(head), row: toRow(head) };
    });
    if (first === undefined || second === undefined) throw new Error("a kind needs two rows");
    return [first, second];
  };
  const own = (id: string) => id;
  const agentMembers = await Promise.all(agentThreads.map(agentThreadMembers));
  const rows: Record<PressKind, readonly [PressRow, PressRow]> = {
    agent: pair(agentMembers, agentRowId, threadDrawn, true),
    // `seedAskThread` answers the ask's ID alone, so an ask's thread names no members.
    "answered-ask": pair(
      answeredAsks.map((id) => [id]),
      replyRowId,
      threadDrawn,
      false
    ),
    approval: approvalRows,
    decision: pair(
      decisionAsks.map((id) => [id]),
      own,
      askDrawn,
      false
    ),
    "document-comment": pair(documentThreads, replyRowId, threadDrawn, true),
    "issue-comment": pair(issueThreads, replyRowId, threadDrawn, true),
    "issue-message": pair(messageThreads, replyRowId, threadDrawn, true),
    "open-ask": pair(
      openAsks.map((id) => [id]),
      own,
      askDrawn,
      false
    ),
    "spec-comment": pair(specThreads, replyRowId, threadDrawn, true),
    "unanchored-document-comment": pair(unanchoredThreads, replyRowId, threadDrawn, true),
  };
  members[replyRowId(decoy[0])] = decoy;
  await awaitRows([
    replyRowId(decoy[0]),
    ...Object.values(rows).flatMap((pair) => pair.map((entry) => entry.row)),
  ]);
  return {
    agentConversations: (agentList.body as unknown[]).length,
    agentListBytes: agentList.bytes,
    agentMessages: messagesOf(agentList.body),
    commentListBytes,
    comments: written,
    decoy: { drawn: threadDrawn(decoy[0]), row: replyRowId(decoy[0]) },
    documentCommentListBytes,
    documentId,
    issue: key,
    members,
    messageListBytes: messageList.bytes,
    messages: messagesOf(messageList.body),
    rows,
    size,
  };
}

/** Alice's read marks of her threads and of her conversations with the session, as they stand:
 *  each table's rows as one JSON array. */
export interface ReaderMarks {
  readonly threads: string;
  readonly agents: string;
  readonly agentReplies: string;
}

export async function readerMarks(): Promise<ReaderMarks> {
  const [threads, agents, agentReplies] = await Promise.all([
    sql(
      "select coalesce(jsonb_agg(jsonb_build_object('thread_id', thread_id, 'read_through', read_through)), '[]') from user_threads where login = 'alice'"
    ),
    sql(
      "select coalesce(jsonb_agg(jsonb_build_object('session_id', session_id, 'read_through', read_through)), '[]') from user_agent_read where login = 'alice'"
    ),
    sql(
      "select coalesce(jsonb_agg(jsonb_build_object('session_id', session_id, 'reply_id', reply_id)), '[]') from user_agent_reply_read where login = 'alice'"
    ),
  ]);
  return { agentReplies, agents, threads };
}

/** Puts alice's read marks back to `marks`, so each first open finds its thread as unread as the
 *  seed left it. Each table is written directly, since the routes only move a mark forward
 *  (`PUT /api/v1/me/threads/{id}/read`, `PUT /api/v1/me/agents/{session_id}/state`). */
export async function restoreReaderMarks(marks: ReaderMarks): Promise<void> {
  await sql(
    `update user_threads set read_through = saved.read_through from jsonb_to_recordset(${sqlLiteral(marks.threads)}::jsonb) as saved(thread_id uuid, read_through timestamptz) where user_threads.login = 'alice' and user_threads.thread_id = saved.thread_id`,
    "delete from user_agent_read where login = 'alice'",
    `insert into user_agent_read (login, session_id, read_through) select 'alice', saved.session_id, saved.read_through from jsonb_to_recordset(${sqlLiteral(marks.agents)}::jsonb) as saved(session_id text, read_through timestamptz)`,
    "delete from user_agent_reply_read where login = 'alice'",
    `insert into user_agent_reply_read (login, session_id, reply_id) select 'alice', saved.session_id, saved.reply_id from jsonb_to_recordset(${sqlLiteral(marks.agentReplies)}::jsonb) as saved(session_id text, reply_id uuid)`
  );
}
