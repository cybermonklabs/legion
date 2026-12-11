/** The world the driver of the check c-doc-links (`e2e/doc-links.e2e.ts`) reads, seeded through
 *  the API of the stack it runs on. This module holds no row.
 *
 *  Project CORE holds, in this order of keys (refused if the server mints any other):
 *  - CORE-1, the issue every linked comment, ask and message is on: the 150 comments, 40 asks and
 *    10 messages the first document links, the comment it links by a shortened id, a comment and
 *    a message each written with known words and then deleted by their author, and the comment,
 *    ask and message the first issue's Conversation posts link;
 *  - CORE-2 to CORE-11, the ten issues whose summaries the first document links;
 *  - CORE-12, the issue the feed-gap step writes its 3,050 comments on, while the page is offline
 *    (`writeNoise`);
 *  - CORE-13, the first issue: its spec links 230 records, one link per paragraph, each written
 *    as its own address (`[dispatch://…](dispatch://…)`, the autolink a document stores), and
 *    then holds 40 ask blocks `q1` to `q40`, whose first option writes `#q<n+1>` (`q40`'s writes
 *    `#q1`), a question block of the same document; each block's ask is open, so the issue
 *    margin's Needs you list draws a card for each, and the ask of `q5` holds two replies with
 *    known words, written as the API writes an ask's reply (a comment with its `ask_id`); its
 *    Conversation holds one comment, one ask and one message, each linking the Conversation's
 *    readable comment, ask and message and the deleted comment, the ask open too;
 *  - CORE-14, the second issue: its spec links 15 comments, 4 asks, 1 message and 1 summary;
 *  - five project documents the first document links, and one more whose ten paragraphs it links
 *    as blocks.
 *
 *  The records are written by an agent session (`referenceAgent`), which also edits and deletes
 *  them; the two specs are bob's, so a block ask's edit is bob's, a person's, and never the
 *  reader's own. The documents are generated here, not read from the Markdown corpus, because
 *  every link holds an id the server mints at seeding; the ask block is the one shape
 *  `questionBlock` of `e2e/reference-surfaces.ts` writes, with an option naming the next block.
 *  Everything is written through the API but the feed-gap step's noise, which is written by SQL
 *  as the suite's scale seed writes its comments (`writeNoise` says why).
 *
 *  Every id the seed mints is given a token (`tokens`), so two runs on two builds compare what
 *  each page draws once each id is written as its token (`normalizerOf`, `e2e/doc-links-page.ts`).
 */

import { randomBytes, randomUUID } from "node:crypto";

import { expect } from "@playwright/test";

import type { Actor } from "../web/src/api/types";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  createProjectDocument,
  deleteComment,
  deleteMessage,
  getArtifactBlocks,
  getArtifactText,
} from "./api";
import { readKeys } from "./doc-links-network";
import { authorLiteral } from "./inbox-threads";
import { sql } from "./psql";
import { referenceAgent, settledQuestions } from "./reference-surfaces";
import { writeCommentsWithEvents } from "./scale-seed";
import { sqlLiteral } from "./seed";

/** The project every seeded record is in. */
const PROJECT = "CORE";

/** How many records of each kind the first document links, as the check names them. */
const FIRST_PAGE = {
  askBlocks: 40,
  asks: 40,
  blocks: 10,
  comments: 150,
  documents: 5,
  messages: 10,
  summaries: 10,
} as const;

/** How many records of each kind the second document links, as the check names them. */
const SECOND_PAGE = { asks: 4, comments: 15, messages: 1, summaries: 1 } as const;

/** The most events a resumed live feed is replayed (`maxLiveReplay`,
 *  `packages/envoy/internal/dispatch/api/live_events.go`): one behind further, and its replay is
 *  not complete. */
export const LIVE_REPLAY_MAX = 3_000;

/** How many comments the feed-gap step writes while the page is offline: past
 *  `LIVE_REPLAY_MAX`, each with its own `comment.created` event, so the replay cannot be
 *  complete. */
export const NOISE_POSTS = 3_050;

/** How many writes the seed sends at once. */
const WRITERS = 6;

/** The issue key no issue holds. CORE holds fourteen issues, so this one never exists. */
const MISSING_ISSUE = "CORE-999";

/** The ask block whose ask holds two replies, and their words: one block the steps edit nothing
 *  of, so its margin card's thread stands as the seed wrote it. */
const REPLIED_BLOCK = "q5";
const REPLY_TEXTS = [
  "The first reply on block q5 keeps its words.",
  "The second reply on block q5 keeps its words.",
] as const;

/** The agent session the noise is written as, so it is neither the reader's nor the records'. */
const NOISE_WRITER: Actor = {
  id: "e2e-doc-links-noise",
  kind: "session",
  origin: { session_title: "Noise writer" },
};

/** Which kind of record a link names. */
type LinkFamily = "ask" | "block" | "comment" | "document" | "message" | "summary";

/** The kinds of post a link can name by its id. */
type PostKind = "ask" | "comment" | "message";

/** One link a seeded document writes, in the order of its paragraphs. */
interface SeededLink {
  /** The address the link's words and target both are. */
  readonly written: string;
  /** What the link reads, keyed as `readKeys` keys a read. */
  readonly key: string;
  readonly family: LinkFamily;
  /** False for the four records whose single read answers no text of them. */
  readonly readable: boolean;
}

/** One seeded document view: its issue and the links its spec writes. */
export interface SeededPage {
  readonly issue: string;
  readonly links: readonly SeededLink[];
}

/** The three posts of the first issue's Conversation, by kind. */
export interface ConversationPosts {
  readonly ask: string;
  readonly comment: string;
  readonly message: string;
}

/** A post written with known words and then deleted: its id, those words, and its single read. */
interface DeletedPost {
  readonly id: string;
  readonly text: string;
  readonly read: string;
}

export interface DocLinksWorld {
  /** CORE-1, the issue every linked comment, ask and message is on. */
  readonly target: string;
  /** CORE-12, the issue the feed-gap step writes its posts on. */
  readonly noise: string;
  readonly first: SeededPage & {
    /** The block ask each question block `q<n>` of the first spec settled into, by block id. */
    readonly blockAsks: Readonly<Record<string, string>>;
    readonly posts: ConversationPosts;
  };
  readonly second: SeededPage;
  /** The linked comments, asks and messages, in the order of their tokens. */
  readonly comments: readonly string[];
  readonly asks: readonly string[];
  readonly messages: readonly string[];
  /** The comment the first document links by a shortened id, and that link's address. */
  readonly short: { readonly id: string; readonly written: string };
  readonly deleted: { readonly comment: DeletedPost; readonly message: DeletedPost };
  /** The ask id and the issue key no record holds, and each one's single read. */
  readonly missing: {
    readonly ask: string;
    readonly askRead: string;
    readonly issue: string;
    readonly issueRead: string;
  };
  /** The readable comment, ask and message the Conversation's posts link. */
  readonly linked: ConversationPosts;
  /** The ask block whose ask holds two replies, its ask, and the replies' words in the order
   *  they were written. */
  readonly replied: {
    readonly ask: string;
    readonly block: string;
    readonly texts: readonly string[];
  };
  /** Each id the seed minted, to the token a ledger writes in its place. */
  readonly tokens: Readonly<Record<string, string>>;
}

/** Runs `make` for 1 to `count`, `WRITERS` at a time, and answers what each answered, in order. */
async function inParallel<T>(count: number, make: (n: number) => Promise<T>): Promise<T[]> {
  const made: (T | undefined)[] = Array.from({ length: count }, () => undefined);
  let next = 0;
  const writer = async () => {
    while (next < count) {
      const index = next;
      next += 1;
      made[index] = await make(index + 1);
    }
  };
  await Promise.all(Array.from({ length: WRITERS }, writer));
  return made.map((value, index) => {
    if (value === undefined) throw new Error(`write ${index + 1} of ${count} answered nothing`);
    return value;
  });
}

/** The ids of what `make` wrote for 1 to `count`, in order. */
async function idsOf(count: number, make: (n: number) => Promise<{ id: string }>) {
  return (await inParallel(count, make)).map((made) => made.id);
}

/** Writes `count` comments on the noise issue, each with its own `comment.created` event, in one
 *  transaction, and answers how many it wrote. They are written by SQL as the suite's scale seed
 *  writes its comments and their events, each event as the API's comment route writes it
 *  (`writeCommentsWithEvents`, `e2e/scale-seed.ts`, whose head says why), because the check's cut
 *  lasts 20 s and 3,050 comments through the API, at about 0.29 s each, would take minutes. The
 *  caller waits for the block index's cursor first (`awaitBlockIndexCursor`), as that seed does. */
export async function writeNoise(world: DocLinksWorld, count: number): Promise<number> {
  const issue = sqlLiteral(world.noise);
  const written = await writeCommentsWithEvents(
    world.noise,
    count,
    `written as (
       insert into comments (issue_key, author, body, created_at)
       select ${issue}, ${authorLiteral(NOISE_WRITER)},
              ${sqlLiteral("Noise comment ")} || g || ${sqlLiteral(" past the replay bound.")},
              now() + g * interval '1 microsecond'
       from generate_series(1, ${count}) g
       returning id, author, body, reply_to, answers, null::uuid as ask_id, null::text as turn,
                 created_at
     )`
  );
  if (written.length !== count) {
    throw new Error(`the noise wrote ${written.length} comments and events, not ${count}`);
  }
  return written.length;
}

/** The newest id of the event log, 0 where it holds none. */
export async function eventHead(): Promise<number> {
  return eventCount("select coalesce(max(id), 0) from events");
}

/** How many events the log holds past the id `after`. */
export async function eventsAfter(after: number): Promise<number> {
  return eventCount(`select count(*) from events where id > ${after}`);
}

async function eventCount(query: string): Promise<number> {
  const read = (await sql(query)).trim();
  if (!/^\d+$/u.test(read)) throw new Error(`${query} read ${JSON.stringify(read)}, not a number`);
  return Number(read);
}

/** The `:::ask` block of question `q<n>` of `of` blocks: `questionBlock`'s shape
 *  (`e2e/reference-surfaces.ts`), whose first option names the next block of the same document. */
function askBlock(n: number, of: number): string {
  const next = (n % of) + 1;
  return [
    `:::ask{#q${n} urgency="med" multiple="false"}`,
    `Which way does block q${n} go?`,
    "",
    `- Follow #q${next}`,
    "- Hold",
    ":::",
  ].join("\n");
}

/** A spec of a heading, a line, one paragraph for each of `links` holding that link alone, and
 *  `askBlocks` question blocks. */
function specOf(title: string, links: readonly SeededLink[], askBlocks: number): string {
  return [
    `# ${title}`,
    "Each paragraph below links one record by its address.",
    ...links.map((link) => `[${link.written}](${link.written})`),
    ...Array.from({ length: askBlocks }, (_, index) => askBlock(index + 1, askBlocks)),
    "",
  ].join("\n\n");
}

/** The block id of each of `texts`, paragraphs of the document `artifact`, in their order, read
 *  once the server has indexed every one of them. */
async function paragraphBlocks(artifact: string, texts: readonly string[]): Promise<string[]> {
  const read = async () => {
    const { markdown } = await getArtifactText(artifact);
    const blocks = await getArtifactBlocks(artifact);
    return texts.map(
      (text) => blocks.find((block) => markdown.slice(block.from, block.to) === text)?.id
    );
  };
  await expect
    .poll(async () => (await read()).every((id) => id !== undefined), {
      message: "the block source document's paragraphs are indexed as blocks",
      timeout: 60_000,
    })
    .toBe(true);
  return (await read()).map((id) => {
    if (id === undefined) throw new Error("a paragraph of the block source lost its block");
    return id;
  });
}

/** The shortest prefix of `id`, from 8 characters, that no other of `ids` starts with. */
function uniquePrefix(id: string, ids: readonly string[]): string {
  for (let length = 8; length < id.length; length += 1) {
    const prefix = id.slice(0, length);
    if (ids.every((other) => other === id || !other.startsWith(prefix))) return prefix;
  }
  return id;
}

/** Seeds the world above; see this module's head comment. */
export async function seedDocLinks(): Promise<DocLinksWorld> {
  const tokens: Record<string, string> = {};
  const token = (id: string, name: string) => {
    tokens[id] = `{${name}}`;
  };

  await createProject({ key: PROJECT, name: "Core" });
  const target = await createIssue({ project: PROJECT, title: "Linked records" });
  const summaries: string[] = [];
  for (let n = 1; n <= FIRST_PAGE.summaries; n += 1) {
    summaries.push((await createIssue({ project: PROJECT, title: `Summary target ${n}` })).key);
  }
  const noise = await createIssue({ project: PROJECT, title: "Noise past the replay bound" });

  const documents: string[] = [];
  for (let n = 1; n <= FIRST_PAGE.documents; n += 1) {
    const { artifact } = await createProjectDocument(PROJECT, {
      content: `# Linked document ${n}\n\nIt holds one paragraph of its own.\n`,
      name: `linked-document-${n}.md`,
    });
    documents.push(artifact.slug);
    token(artifact.id, `document-${n}`);
  }
  const paragraphs = Array.from(
    { length: FIRST_PAGE.blocks },
    (_, index) => `Block source paragraph ${index + 1} holds its own words.`
  );
  const { artifact: blockSource } = await createProjectDocument(PROJECT, {
    content: ["# Block source", ...paragraphs, ""].join("\n\n"),
    name: "block-source.md",
  });
  token(blockSource.id, "block-source");
  const blocks = await paragraphBlocks(blockSource.id, paragraphs);
  for (const [index, id] of blocks.entries()) token(id, `block-${index + 1}`);

  const comments = await idsOf(FIRST_PAGE.comments, (n) =>
    createComment(target.key, { body: `Linked comment ${n} keeps its words.` }, referenceAgent)
  );
  const asks = await idsOf(FIRST_PAGE.asks, (n) =>
    createAsk(target.key, { question: `Linked question ${n}: which way?` }, referenceAgent)
  );
  const messages = await idsOf(FIRST_PAGE.messages, (n) =>
    createMessage(target.key, { body: `Linked message ${n} keeps its words.` }, referenceAgent)
  );
  const short = await createComment(
    target.key,
    { body: "The comment linked by a shortened id keeps its words." },
    referenceAgent
  );
  const linkedComment = await createComment(
    target.key,
    { body: "The comment the Conversation links keeps its words." },
    referenceAgent
  );
  const linkedAsk = await createAsk(
    target.key,
    { question: "The question the Conversation links: which way?" },
    referenceAgent
  );
  const linkedMessage = await createMessage(
    target.key,
    { body: "The message the Conversation links keeps its words." },
    referenceAgent
  );

  // The words each deleted post was written with carry a mark of this run, so a response that
  // holds them is found whatever else it holds.
  const mark = randomBytes(8).toString("hex");
  const deletedCommentText = `Withdrawn comment words ${mark}`;
  const deletedMessageText = `Withdrawn message words ${mark}`;
  const deletedComment = await createComment(
    target.key,
    { body: deletedCommentText },
    referenceAgent
  );
  await deleteComment(deletedComment.id, referenceAgent);
  const deletedMessage = await createMessage(
    target.key,
    { body: deletedMessageText },
    referenceAgent
  );
  await deleteMessage(deletedMessage.id, referenceAgent);
  const missingAsk = randomUUID();

  for (const [index, id] of comments.entries()) token(id, `comment-${index + 1}`);
  for (const [index, id] of asks.entries()) token(id, `ask-${index + 1}`);
  for (const [index, id] of messages.entries()) token(id, `message-${index + 1}`);
  token(short.id, "comment-short");
  token(linkedComment.id, "comment-linked");
  token(linkedAsk.id, "ask-linked");
  token(linkedMessage.id, "message-linked");
  token(deletedComment.id, "comment-deleted");
  token(deletedMessage.id, "message-deleted");
  token(missingAsk, "ask-missing");
  const commentIds = [...comments, short.id, linkedComment.id, deletedComment.id];
  const prefix = uniquePrefix(short.id, commentIds);
  token(prefix, "comment-short-prefix");

  const post = (kind: PostKind, id: string) => `dispatch://${target.key}/${kind}/${id}`;
  const postLink = (family: PostKind, id: string, readable = true): SeededLink => ({
    family,
    key: readKeys[family](id),
    readable,
    written: post(family, id),
  });
  const issueLink = (key: string, readable = true): SeededLink => ({
    family: "summary",
    key: readKeys.summary(key),
    readable,
    written: `dispatch://${key}`,
  });
  const commentLinks = comments.map((id) => postLink("comment", id));
  const askLinks = asks.map((id) => postLink("ask", id));
  const messageLinks = messages.map((id) => postLink("message", id));
  const summaryLinks = summaries.map((key) => issueLink(key));
  const firstLinks: SeededLink[] = [
    ...commentLinks,
    ...askLinks,
    ...messageLinks,
    ...summaryLinks,
    ...documents.map(
      (slug): SeededLink => ({
        family: "document",
        key: readKeys.document(PROJECT, slug),
        readable: true,
        written: `dispatch://${PROJECT}/artifact/${slug}`,
      })
    ),
    ...blocks.map((id): SeededLink => {
      const written = `dispatch://${PROJECT}/artifact/${blockSource.slug}#b-${id}`;
      return { family: "block", key: readKeys.block(written), readable: true, written };
    }),
    { ...postLink("comment", short.id), written: post("comment", prefix) },
    postLink("comment", deletedComment.id, false),
    postLink("message", deletedMessage.id, false),
    postLink("ask", missingAsk, false),
    issueLink(MISSING_ISSUE, false),
  ];
  const secondLinks: SeededLink[] = [
    ...commentLinks.slice(0, SECOND_PAGE.comments),
    ...askLinks.slice(0, SECOND_PAGE.asks),
    ...messageLinks.slice(0, SECOND_PAGE.messages),
    ...summaryLinks.slice(0, SECOND_PAGE.summaries),
  ];

  // Bob writes both specs, so each block ask is a person's other than the reader's, and bob can
  // reword one. The two specs share their shape, which the duplicate check would refuse.
  const firstTitle = "Document with many links";
  const first = await createIssue(
    {
      force: true,
      project: PROJECT,
      spec: specOf(firstTitle, firstLinks, FIRST_PAGE.askBlocks),
      title: firstTitle,
    },
    { login: "bob" }
  );
  const secondTitle = "Document with fewer links";
  const second = await createIssue(
    {
      force: true,
      project: PROJECT,
      spec: specOf(secondTitle, secondLinks, 0),
      title: secondTitle,
    },
    { login: "bob" }
  );
  token(first.primary_artifact_id, "spec-first");
  token(second.primary_artifact_id, "spec-second");

  const made = [target.key, ...summaries, noise.key, first.key, second.key];
  const want = Array.from({ length: made.length }, (_, index) => `${PROJECT}-${index + 1}`);
  if (made.join(" ") !== want.join(" ")) {
    throw new Error(`setup: the world made the keys ${made.join(" ")}, not ${want.join(" ")}`);
  }

  const blockIds = Array.from({ length: FIRST_PAGE.askBlocks }, (_, index) => `q${index + 1}`);
  const settled = await settledQuestions(first.key, "spec", blockIds);
  const blockAsks: Record<string, string> = {};
  for (const block of blockIds) {
    const ask = settled[block];
    if (ask === undefined) throw new Error(`setup: question block ${block} settled into no ask`);
    blockAsks[block] = ask.id;
    token(ask.id, `block-ask-${block}`);
  }

  const repliedAsk = blockAsks[REPLIED_BLOCK];
  if (repliedAsk === undefined) throw new Error(`setup: no ask block ${REPLIED_BLOCK}`);
  for (const [index, body] of REPLY_TEXTS.entries()) {
    const reply = await createComment(first.key, { ask_id: repliedAsk, body }, referenceAgent);
    token(reply.id, `block-ask-${REPLIED_BLOCK}-reply-${index + 1}`);
  }

  const cited = [
    post("comment", linkedComment.id),
    post("ask", linkedAsk.id),
    post("message", linkedMessage.id),
    post("comment", deletedComment.id),
  ];
  const listing = ["", ...cited.map((address) => `- ${address}`), ""].join("\n");
  const postComment = await createComment(
    first.key,
    { body: `This comment links four records:\n${listing}` },
    referenceAgent
  );
  const postAsk = await createAsk(
    first.key,
    { question: `Which goes first: ${cited.join(" or ")} ?` },
    referenceAgent
  );
  const postMessage = await createMessage(
    first.key,
    { body: `This message links four records:\n${listing}` },
    referenceAgent
  );
  token(postComment.id, "post-comment");
  token(postAsk.id, "post-ask");
  token(postMessage.id, "post-message");

  return {
    asks,
    comments,
    deleted: {
      comment: {
        id: deletedComment.id,
        read: `/api/v1/comments/${deletedComment.id}`,
        text: deletedCommentText,
      },
      message: {
        id: deletedMessage.id,
        read: `/api/v1/issues/${target.key}/messages/${deletedMessage.id}`,
        text: deletedMessageText,
      },
    },
    first: {
      blockAsks,
      issue: first.key,
      links: firstLinks,
      posts: { ask: postAsk.id, comment: postComment.id, message: postMessage.id },
    },
    linked: { ask: linkedAsk.id, comment: linkedComment.id, message: linkedMessage.id },
    messages,
    missing: {
      ask: missingAsk,
      askRead: `/api/v1/asks/${missingAsk}`,
      issue: MISSING_ISSUE,
      issueRead: `/api/v1/issues/${MISSING_ISSUE}/summary`,
    },
    noise: noise.key,
    replied: { ask: repliedAsk, block: REPLIED_BLOCK, texts: REPLY_TEXTS },
    second: { issue: second.key, links: secondLinks },
    short: { id: short.id, written: post("comment", prefix) },
    target: target.key,
    tokens,
  };
}
