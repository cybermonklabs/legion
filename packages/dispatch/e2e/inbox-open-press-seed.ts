/*
 * The rows `inbox-open-press.multiprocess.e2e.ts` presses: one Inbox for alice that holds a row of
 * each kind the Inbox opens, on owners as large as the largest that production holds.
 *
 * Each list a press reads grows, through the API, until it is at least as large as production's
 * largest in each unit `SHAPES` names (`ListSize`): its bytes on the wire as the browser reads it,
 * the same body decoded, the body read with neither display trees nor gzip, and the comments or
 * messages and threads it holds. The issue's comment list and the project document's, the issue's
 * message list, alice's read of her conversations with the session, and the thread of one
 * answered ask grow so; one comment thread and one conversation of alice's are as long as
 * production's longest. Every comment and message carries made-up words (`prose`), so that a list
 * compresses on the wire about as people's text does, and its size on the wire follows its size
 * decoded. The issue's spec, the project document and two decision documents, one later retired,
 * are long documents of generated sections, since an anchored thread and a decision block open
 * inside their document; the second thread of each document is anchored near its end.
 *
 * The kinds, each with two rows so that a context can press a second row of the same owner:
 * - `issue-comment`: a comment thread on the issue's Conversation;
 * - `spec-comment`: a comment thread anchored to text of the issue's spec;
 * - `document-comment`: a comment thread anchored to text of a project document;
 * - `unanchored-document-comment`: a comment thread on a project document with no anchor, which
 *   the pane draws once it has resolved the document (`ThreadBody.tsx`);
 * - `answered-ask`: the thread of an ask alice answered, with the session's replies;
 * - `issue-message`: an issue message conversation alice started;
 * - `agent`: a one-off message alice sent the session, with its replies;
 * - `open-ask`: an open question asked of alice, in no document;
 * - `approval`: an approval request of the issue's spec;
 * - `decision`: a decision block of a document on the issue;
 * - `retired-decision`: an ordinary decision question in an issue document retired by the
 *   server's pre-mortem conversion;
 * - `decision-reply`: the Reply row of a decision block alice answered, with the session's reply,
 *   which the pane draws through the block's document as the question row does.
 *
 * A small decoy thread is written last, on another issue: a context opens the Inbox at it, so
 * that the pressed row is never the one the page opened with.
 *
 * `small` writes every row on small owners, for loop runs that decide no percentile.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

import { request } from "node:http";
import { gunzipSync } from "node:zlib";
import type { BrowserContext } from "@playwright/test";

import { type Body, routeUrl } from "../web/src/api/paths";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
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

/** A list as one read answers it: `wire`, its body as it goes on the wire to the browser, gzip
 *  with display trees (`Dispatch-Trees: 1`), the bytes production's request log counts for a
 *  browser read; `decoded`, that body decompressed, the bytes the page parses; `plain`, the body
 *  read with neither display trees nor gzip, the bytes the request log counted for a browser read
 *  before display trees and counts for a client that takes neither; `items`, the comments or
 *  messages it holds; and `roots`, the threads it holds. */
export interface ListSize {
  readonly wire: number;
  readonly decoded: number;
  readonly plain: number;
  readonly items: number;
  readonly roots: number;
}

/** What one list grows to: in each unit it names, at least production's largest. */
export type ListTarget = Partial<ListSize>;

interface Shape {
  /** The sections of each generated document: a heading, a paragraph and a three-item list. */
  readonly sections: number;
  /** The issue's comment list. */
  readonly issueComments: ListTarget;
  /** The project document's comment list, to production's largest document list. */
  readonly documentComments: ListTarget;
  readonly messages: ListTarget;
  /** Alice's read of her conversations with the session. */
  readonly agents: ListTarget;
  /** The session's earlier conversations with alice, each taken as a live turn, so none is a
   *  row: more than the 50 that alice's read of them keeps whatever their read state
   *  (`listAgentMessages`), so that one of her two threads is older than all of them and the read
   *  holds it only while it is unread. */
  readonly earlierConversations: number;
  /** The second answered ask's thread, as `GET /api/v1/asks/{id}` answers it. */
  readonly ask: ListTarget;
  /** The session's replies in the second issue comment thread, and in alice's older
   *  conversation with the session: production's longest of each. */
  readonly longThread: number;
  readonly longConversation: number;
}

const SHAPES: Readonly<Record<SeedSize, Shape>> = {
  production: {
    agents: { items: 385, plain: 329_033, roots: 47, wire: 291_381 },
    ask: { decoded: 1_626_528, items: 335, wire: 284_686 },
    documentComments: { decoded: 1_118_449, items: 231, roots: 77, wire: 183_297 },
    earlierConversations: 55,
    issueComments: { decoded: 46_619_145, items: 2_593, roots: 902, wire: 9_233_450 },
    longConversation: 91,
    longThread: 84,
    messages: { decoded: 3_189_897, items: 1_022, plain: 1_473_161, roots: 1_022, wire: 633_116 },
    sections: 120,
  },
  small: {
    agents: {},
    ask: {},
    documentComments: {},
    earlierConversations: 2,
    issueComments: {},
    longConversation: 2,
    longThread: 1,
    messages: {},
    sections: 12,
  },
};

/** No list takes more rounds of filler than this to reach its target. */
const ROUNDS = 60;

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
  "retired-decision",
  "decision-reply",
] as const;
export type PressKind = (typeof PRESS_KINDS)[number];

/** Whether a kind's result is a comment thread, whose comment reads must hold no other thread's
 *  comments. */
export const COMMENT_KINDS: Readonly<Record<PressKind, boolean>> = {
  agent: false,
  "answered-ask": false,
  approval: false,
  decision: false,
  "decision-reply": false,
  "document-comment": true,
  "issue-comment": true,
  "issue-message": false,
  "open-ask": false,
  "retired-decision": false,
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
  /** Each list the seed grew, as it measured it once grown, beside what it grew it to. */
  readonly lists: Readonly<
    Record<
      "issueComments" | "documentComments" | "messages" | "agents" | "ask",
      { readonly size: ListSize; readonly target: ListTarget }
    >
  >;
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

/** 4,096 made-up words of two or three syllables. */
const WORDS = Array.from({ length: 4_096 }, (_, index) => {
  const syllables = ["ba", "de", "ki", "lo", "mu", "na", "pe", "ri", "so", "tu", "va", "ze"];
  const word = [index % 12, Math.floor(index / 12) % 12, Math.floor(index / 144) % 12]
    .slice(0, index % 3 === 0 ? 2 : 3)
    .map((at) => nth(syllables, at))
    .join("");
  return `${word}${Math.floor(index / 1_728) || ""}`;
});

/** `count` made-up words drawn from `WORDS` by a generator seeded with `seed`, so every run writes
 *  the same text: text that compresses about as people's text does, where a few repeated sentences
 *  compress many times further. */
function prose(seed: number, count: number): string {
  let state = (seed * 2_654_435_761) >>> 0 || 1;
  const words: string[] = [];
  for (let index = 0; index < count; index += 1) {
    state = (Math.imul(state, 1_103_515_245) + 12_345) >>> 0;
    words.push(nth(WORDS, state >>> 20));
  }
  return words.join(" ");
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

/** A comment or message body: an opening sentence, `paragraphs` paragraphs of about 1,100
 *  characters of made-up words, a list and a closing sentence. */
function commentBody(number: number, paragraphs = 2): string {
  const opening = `Note ${number}: ${nth(SENTENCES, number)}`;
  const list = [
    `- \`go test ./internal/dispatch/api\` passes, with ${(number % 7) + 2} warnings.`,
    `- The page answers in ${100 + (number % 9) * 25} ms on the pod.`,
    `- The [run log](https://example.com/runs/${number}) names no new failure.`,
  ].join("\n");
  const text = Array.from({ length: paragraphs }, (_, at) => prose(number * 8 + at, 160));
  return `${opening}\n\n${text.join("\n\n")}\n\n${list}\n\n${nth(SENTENCES, number + 4)}\n`;
}

/** One GET of `path` as the cookie's person, with `headers`: its status, its body's bytes as they
 *  came, and their encoding. */
function get(
  url: URL,
  headers: Record<string, string>
): Promise<{ status: number; bytes: Buffer; encoding: string | undefined }> {
  const { promise, resolve, reject } = Promise.withResolvers<{
    status: number;
    bytes: Buffer;
    encoding: string | undefined;
  }>();
  request(url, { headers }, (response) => {
    const chunks: Buffer[] = [];
    response.on("data", (chunk: Buffer) => chunks.push(chunk));
    response.on("error", reject);
    response.on("end", () =>
      resolve({
        bytes: Buffer.concat(chunks),
        encoding: response.headers["content-encoding"],
        status: response.statusCode ?? 0,
      })
    );
  })
    .on("error", reject)
    .end();
  return promise;
}

/** How a list counts what it holds. */
type Counted = (body: unknown) => { items: number; roots: number };

/** A flat comment list: each comment, and each that answers no comment and no ask. */
const commentCount: Counted = (body) => {
  const comments = body as { reply_to?: string | null; ask_id?: string | null }[];
  return {
    items: comments.length,
    roots: comments.filter((comment) => !comment.reply_to && !comment.ask_id).length,
  };
};
/** A message list, or alice's conversations: each root with its replies. */
const threadCount: Counted = (body) => {
  const threads = body as { replies?: unknown[] }[];
  return {
    items: threads.reduce((total, thread) => total + 1 + (thread.replies?.length ?? 0), 0),
    roots: threads.length,
  };
};
/** An ask's thread: its replies. */
const askCount: Counted = (body) => ({
  items: (body as { replies?: unknown[] }).replies?.length ?? 0,
  roots: 1,
});

/** Reads `path` as the web app does and as a plain client does, and measures it (`ListSize`). */
async function measure(
  path: string,
  cookie: string,
  baseURL: string,
  counted: Counted
): Promise<{ size: ListSize; body: unknown }> {
  const url = new URL(path, baseURL);
  const [browser, plain] = await Promise.all([
    get(url, { "Accept-Encoding": "gzip", Cookie: cookie, "Dispatch-Trees": "1" }),
    get(url, { "Accept-Encoding": "identity", Cookie: cookie }),
  ]);
  if (browser.status !== 200 || plain.status !== 200) {
    throw new Error(`GET ${path} answered ${browser.status} and ${plain.status}`);
  }
  const decoded = browser.encoding === "gzip" ? gunzipSync(browser.bytes) : browser.bytes;
  const body: unknown = JSON.parse(decoded.toString("utf8"));
  return {
    body,
    size: {
      decoded: decoded.byteLength,
      plain: plain.bytes.byteLength,
      wire: browser.bytes.byteLength,
      ...counted(body),
    },
  };
}

/** The units in which `size` is under `target`. */
function short(size: ListSize, target: ListTarget): string[] {
  return (Object.keys(target) as (keyof ListSize)[]).filter(
    (unit) => size[unit] < (target[unit] ?? 0)
  );
}

/** Writes `round` after round of filler until the list at `path` is at least `target` in each
 *  unit it names, measuring it after each round (`prepare` runs before each measurement). */
async function grow(
  path: string,
  cookie: string,
  baseURL: string,
  counted: Counted,
  target: ListTarget,
  round: (number: number) => Promise<unknown>,
  prepare: (body: unknown) => Promise<unknown> = async () => undefined
): Promise<{ size: ListSize; body: unknown }> {
  const measured = async () => {
    await prepare((await measure(path, cookie, baseURL, counted)).body);
    return measure(path, cookie, baseURL, counted);
  };
  let list = await measured();
  for (let number = 0; short(list.size, target).length > 0; number += 1) {
    if (number >= ROUNDS) {
      throw new Error(
        `${number} rounds leave ${path} at ${JSON.stringify(list.size)}, under ${JSON.stringify(target)} in ${short(list.size, target).join(", ")}`
      );
    }
    await round(number);
    list = await measured();
  }
  return list;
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

async function awaitDecisionAsks(blocks: readonly string[]): Promise<string[]> {
  const deadline = Date.now() + 60_000;
  for (;;) {
    const rows = await getInbox();
    const asks = blocks.flatMap((block) => {
      const found = rows.find((row) => row.block_id === block);
      return found === undefined ? [] : [found.id];
    });
    if (asks.length === blocks.length) return asks;
    if (Date.now() > deadline) {
      throw new Error(`the decision blocks ${blocks.join(", ")} opened no asks`);
    }
    await pause(500);
  }
}

type CommentInput = {
  body: string;
  reply_to?: string;
  anchor?: { artifact: string; quote: string };
};

/** A comment thread alice wrote (her root, optionally anchored) with the session's `replies`, one
 *  after another: every comment ID of it, root first. */
async function aliceThread(
  write: (input: CommentInput, asAgent: boolean) => Promise<{ id: string }>,
  body: string,
  replies: readonly string[],
  anchor?: { artifact: string; quote: string }
): Promise<string[]> {
  const root = await write({ body, ...(anchor === undefined ? {} : { anchor }) }, false);
  const ids = [root.id];
  for (const reply of replies) ids.push((await write({ body: reply, reply_to: root.id }, true)).id);
  return ids;
}

/** The ID of every message of alice's conversation with the session that `root` starts, root
 *  first, as `GET /api/v1/agents/{session}/messages` answers it. */
async function agentThreadMembers(root: string): Promise<string[]> {
  const conversations = (await listAgentMessages(THREAD_SESSION.session_id)) as unknown as {
    message: { id: string };
    replies?: { id: string }[];
  }[];
  const found = conversations.find((entry) => entry.message.id === root);
  if (found === undefined) throw new Error(`the session's conversations hold no root ${root}`);
  return [root, ...(found.replies ?? []).map((reply) => reply.id)];
}

const threadDrawn = (id: string) => `#inbox-pane [data-inbox-thread="${id}"]`;
const askDrawn = (id: string) =>
  `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-approval-question="${id}"], [data-inbox-decision="${id}"])`;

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
  const issueThreads = [
    await aliceThread(onIssue, commentBody(9_000), ["Reply 1 from the session."]),
    await aliceThread(
      onIssue,
      commentBody(9_001),
      Array.from({ length: shape.longThread }, (_, index) => commentBody(60_000 + index))
    ),
  ];
  const specThreads = await Promise.all(
    anchoredSections(30).map((section) =>
      aliceThread(onIssue, commentBody(9_100 + section), [`Reply on part ${section + 1}.`], {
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
  const [, longAsk] = answeredAsks;
  if (longAsk === undefined) throw new Error("the seed answered no second ask");
  const ask = await grow(`/api/v1/asks/${longAsk}`, cookie, baseURL, askCount, shape.ask, (round) =>
    tenAtATime(50, (index) =>
      createComment(
        key,
        { ask_id: longAsk, body: commentBody(70_000 + round * 50 + index) },
        asSession()
      )
    )
  );
  const messageThreads: string[][] = [];
  for (const index of [0, 1]) {
    const root = await createMessage(key, { body: commentBody(9_200 + index) });
    const reply = await createMessage(
      key,
      { body: `Message reply ${index + 1}.`, in_reply_to: root.id },
      asSession()
    );
    messageThreads.push([root.id, reply.id]);
  }
  const messages = await grow(
    `/api/v1/issues/${encodeURIComponent(key)}/messages`,
    cookie,
    baseURL,
    threadCount,
    shape.messages,
    (round) =>
      tenAtATime(100, async (index) => {
        const number = round * 100 + index;
        const root = await createMessage(key, { body: commentBody(5_000 + number) }, asSession());
        await createMessage(
          key,
          { body: commentBody(50_000 + number), in_reply_to: root.id },
          asSession()
        );
      })
  );
  const openAsks = await Promise.all(
    [0, 1].map(async (index) => {
      const opened = await createAsk(
        key,
        {
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: `Does part ${index + 3} ship this week? ${nth(SENTENCES, index)}`,
        },
        asSession()
      );
      await createComment(
        key,
        { ask_id: opened.id, body: commentBody(9_300 + index) },
        asSession()
      );
      return opened.id;
    })
  );

  // Two of every five filler roots take a reply. An issue's filler comment is longer than a
  // thread's, so that its list reaches production's largest in bytes near its count; a
  // document's is a thread's length, since a document's margin holds at most 1 MiB of comment
  // text, and its rounds are smaller, so that its list stops near its own targets.
  const commentRound =
    (
      write: (input: CommentInput) => Promise<{ id: string }>,
      base: number,
      roots: number,
      paragraphs: number
    ) =>
    (round: number) =>
      tenAtATime(roots, async (index) => {
        const number = base + round * roots + index;
        const root = await write({ body: commentBody(number, paragraphs) });
        if (number % 5 < 2) {
          await write({ body: commentBody(number + 500_000, paragraphs), reply_to: root.id });
        }
      });
  const issueComments = await grow(
    `/api/v1/issues/${encodeURIComponent(key)}/comments`,
    cookie,
    baseURL,
    commentCount,
    shape.issueComments,
    commentRound((input) => createComment(key, input, asSession()), 100_000, 200, 6)
  );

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
      aliceThread(onDocument, commentBody(9_400 + section), [`Runbook reply ${section + 1}.`], {
        artifact: slug,
        quote: anchorText("runbook", section),
      })
    )
  );
  const unanchoredThreads = await Promise.all(
    [0, 1].map((index) =>
      aliceThread(onDocument, commentBody(9_500 + index), [`Runbook note reply ${index + 1}.`])
    )
  );
  // The document's filler, its roots anchored across its sections.
  let anchored = 0;
  const documentComments = await grow(
    `/api/v1/artifacts/${documentId}/comments`,
    cookie,
    baseURL,
    commentCount,
    shape.documentComments,
    commentRound(
      (input) => {
        anchored += 1;
        return createArtifactComment(
          documentId,
          input.reply_to === undefined
            ? {
                ...input,
                anchor: { artifact: slug, quote: anchorText("runbook", anchored % shape.sections) },
              }
            : input,
          asSession()
        );
      },
      300_000,
      25,
      2
    )
  );

  // Alice's older conversation with the session, then the session's earlier conversations, each
  // moved after it and read by alice, until her read of them is as large as production's largest,
  // then her newer conversation. Both of hers stay unread.
  const conversation = (index: number, replies: number) =>
    seedAgentThread({
      body: `Agent question ${index + 1}: ${nth(SENTENCES, index)}`,
      replies: Array.from({ length: replies }, (_, reply) =>
        commentBody(32_000 + index * 1_000 + reply)
      ),
    });
  const olderConversation = await conversation(1, shape.longConversation);
  const earlier = await tenAtATime(shape.earlierConversations, (index) =>
    seedAcceptedSend({ body: commentBody(30_000 + index), reply: commentBody(31_000 + index) })
  );
  const earlierRoots = new Set(earlier);
  const agents = await grow(
    `/api/v1/agents/${encodeURIComponent(THREAD_SESSION.session_id)}/messages`,
    cookie,
    baseURL,
    threadCount,
    shape.agents,
    (round) =>
      tenAtATime(earlier.length, (index) =>
        replyToMessageDelivery(
          nth(earlier, index),
          { attempt: 1, body: commentBody(40_000 + round * 1_000 + index) },
          sessionActor(),
          { followUp: true }
        )
      ),
    async (body) => {
      const unread = (body as { message: { id: string }; replies?: { id: string }[] }[])
        .filter((entry) => earlierRoots.has(entry.message.id))
        .flatMap((entry) => (entry.replies ?? []).map((reply) => reply.id));
      if (unread.length > 0) {
        await putAgentState(THREAD_SESSION.session_id, { read_replies: unread });
      }
    }
  );
  const conversations = [await conversation(0, 2), olderConversation];

  // The approval request of the spec, and a decision block in a long document of the issue.
  const approval = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The press spec." }, asSession())
  ).ask.id;
  // Four decision blocks: the first two stay open as question rows; alice answers the last two,
  // and the session's reply under each makes a Reply row on a decision-block ask.
  const decisions = ["press-first", "press-second", "press-reply-first", "press-reply-second"];
  await createIssueArtifact(key, {
    content: longDocument("Press decisions", "decisions", shape.sections, [
      ...decisionBlock(nth(decisions, 0), "Which reading ships first?", ["The list", "The thread"]),
      ...decisionBlock(nth(decisions, 1), "Which reading ships second?", [
        "The list",
        "The thread",
      ]),
      ...decisionBlock(nth(decisions, 2), "Which list ships first?", ["The short", "The long"]),
      ...decisionBlock(nth(decisions, 3), "Which list ships second?", ["The short", "The long"]),
    ]),
    name: "press-decisions.md",
  });
  const decisionAsks = await awaitDecisionAsks(decisions);
  const answeredDecisions = decisionAsks.slice(2);
  for (const [index, id] of answeredDecisions.entries()) {
    await answerAsk(id, { expected_edited_at: null, selected: ["The short"] });
    await createComment(
      key,
      { ask_id: id, body: `Noted, list ${index + 1} ships short.` },
      asSession()
    );
  }
  // The approval request of the spec makes a second approval-request row impossible on one
  // document; the second row of the kind is the same row, pressed again after another.
  const approvalRows: readonly [PressRow, PressRow] = [
    { drawn: askDrawn(approval), row: approval },
    { drawn: askDrawn(approval), row: approval },
  ];

  // The asks open before the retirement, since the block index writes nothing for a retired
  // document.
  const retiredDecisions = ["press-retired-first", "press-retired-second"];
  const retiredDocument = await createIssueArtifact(key, {
    content: longDocument("Press retired decisions", "retired-decisions", shape.sections, [
      "## Verdict",
      "",
      "Retained questions must open without a live document room.",
      "",
      "## Risk 0, a question left waiting on a refused room",
      "",
      "- **Early warning:** the selected question never completes.",
      "- **Prevention:** resolve the question from authoritative document facts.",
      "",
      "## What a world-class implementation looks like",
      "",
      "The current question and its eligible actions remain available.",
      "",
      "## The smallest first slice that proves the model",
      "",
      "Open both questions after the server retires their document.",
      "",
      "## Questions retained after retirement",
      "",
      ...decisionBlock(nth(retiredDecisions, 0), "Which retained reading ships first?", [
        "The list",
        "The thread",
      ]),
      ...decisionBlock(nth(retiredDecisions, 1), "Which retained reading ships second?", [
        "The list",
        "The thread",
      ]),
    ]),
    name: "press-retired-questions.md",
  });
  const retiredDecisionAsks = await awaitDecisionAsks(retiredDecisions);
  const conversionRoute = "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert";
  const conversion: Body<typeof conversionRoute, "post"> = {
    prevented_by: [
      { checks: [], reason: "This seed opens the retained questions, not a check.", risk: 0 },
    ],
  };
  const conversionPath = routeUrl(conversionRoute, { key, slug: retiredDocument.artifact.slug });
  // The pre-mortem conversion is the one route that retires a document, and `e2e/api.ts` holds
  // no wrapper of it.
  const converted = await fetch(new URL(conversionPath, baseURL), {
    body: JSON.stringify(conversion),
    headers: {
      "Content-Type": "application/json",
      Cookie: cookie,
      Origin: new URL(baseURL).origin,
    },
    method: "POST",
  });
  if (!converted.ok) {
    throw new Error(`POST ${conversionPath} failed: ${converted.status} ${await converted.text()}`);
  }

  // The decoy, written last.
  const decoyIssue = await createIssue({ project: PROJECT, title: "A small decoy" });
  const decoy = await aliceThread(
    (input, asAgent) => createComment(decoyIssue.key, input, asAgent ? asSession() : {}),
    "A small thread the Inbox opens at.",
    ["The decoy's reply."]
  );
  const [decoyRoot] = decoy;
  if (decoyRoot === undefined) throw new Error("the decoy has no root");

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
  const conversationMembers = await Promise.all(conversations.map(agentThreadMembers));
  const rows: Record<PressKind, readonly [PressRow, PressRow]> = {
    agent: pair(conversationMembers, agentRowId, threadDrawn, true),
    // `seedAskThread` answers the ask's ID alone, so an ask's thread names no members.
    "answered-ask": pair(
      answeredAsks.map((id) => [id]),
      replyRowId,
      threadDrawn,
      false
    ),
    approval: approvalRows,
    decision: pair(
      decisionAsks.slice(0, 2).map((id) => [id]),
      own,
      askDrawn,
      false
    ),
    "decision-reply": pair(
      answeredDecisions.map((id) => [id]),
      replyRowId,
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
    "retired-decision": pair(
      retiredDecisionAsks.map((id) => [id]),
      own,
      askDrawn,
      false
    ),
    "spec-comment": pair(specThreads, replyRowId, threadDrawn, true),
    "unanchored-document-comment": pair(unanchoredThreads, replyRowId, threadDrawn, true),
  };
  members[replyRowId(decoyRoot)] = decoy;
  await awaitRows([
    replyRowId(decoyRoot),
    ...Object.values(rows).flatMap((entries) => entries.map((entry) => entry.row)),
  ]);
  return {
    decoy: { drawn: threadDrawn(decoyRoot), row: replyRowId(decoyRoot) },
    documentId,
    issue: key,
    lists: {
      agents: { size: agents.size, target: shape.agents },
      ask: { size: ask.size, target: shape.ask },
      documentComments: { size: documentComments.size, target: shape.documentComments },
      issueComments: { size: issueComments.size, target: shape.issueComments },
      messages: { size: messages.size, target: shape.messages },
    },
    members,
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
