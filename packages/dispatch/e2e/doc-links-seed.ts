import { randomBytes, randomUUID } from "node:crypto";
import type { Actor } from "@legion/contracts";
import { expect } from "@playwright/test";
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

const PROJECT = "CORE";

const FIRST_PAGE = {
  askBlocks: 40,
  asks: 40,
  blocks: 10,
  comments: 150,
  documents: 5,
  messages: 10,
  summaries: 10,
} as const;

const SECOND_PAGE = { asks: 4, comments: 15, messages: 1, summaries: 1 } as const;

export const LIVE_REPLAY_MAX = 3_000;

export const NOISE_POSTS = 3_050;

const WRITERS = 6;

const MISSING_ISSUE = "CORE-999";

const REPLIED_BLOCK = "q5";
const REPLY_TEXTS = [
  "The first reply on block q5 keeps its words.",
  "The second reply on block q5 keeps its words.",
] as const;

const NOISE_WRITER: Actor = {
  id: "e2e-doc-links-noise",
  kind: "session",
  origin: { session_title: "Noise writer" },
};

type LinkFamily = "ask" | "block" | "comment" | "document" | "message" | "summary";

type PostKind = keyof ConversationPosts;

interface SeededLink {
  readonly written: string;
  readonly destination: string;
  readonly key: string;
  readonly family: LinkFamily;
  readonly readable: boolean;
}

export interface SeededPage {
  readonly issue: string;
  readonly links: readonly SeededLink[];
}

export interface ConversationPosts {
  readonly ask: string;
  readonly comment: string;
  readonly message: string;
}

interface DeletedPost {
  readonly id: string;
  readonly text: string;
  readonly read: string;
}

export interface DocLinksWorld {
  readonly target: string;
  readonly noise: string;
  readonly first: SeededPage & {
    readonly blockAsks: Readonly<Record<string, string>>;
    readonly posts: ConversationPosts;
  };
  readonly second: SeededPage;
  readonly comments: readonly string[];
  readonly asks: readonly string[];
  readonly messages: readonly string[];
  readonly short: { readonly id: string; readonly written: string };
  readonly deleted: { readonly comment: DeletedPost; readonly message: DeletedPost };
  readonly missing: {
    readonly ask: string;
    readonly askRead: string;
    readonly issue: string;
    readonly issueRead: string;
  };
  readonly linked: ConversationPosts;
  readonly replied: {
    readonly ask: string;
    readonly block: string;
    readonly texts: readonly string[];
  };
  readonly tokens: Readonly<Record<string, string>>;
}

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

async function idsOf(count: number, make: (n: number) => Promise<{ id: string }>) {
  return (await inParallel(count, make)).map((made) => made.id);
}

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

export async function eventHead(): Promise<number> {
  return eventCount("select coalesce(max(id), 0) from events");
}

export async function eventsAfter(after: number): Promise<number> {
  return eventCount(`select count(*) from events where id > ${after}`);
}

async function eventCount(query: string): Promise<number> {
  const read = (await sql(query)).trim();
  if (!/^\d+$/u.test(read)) throw new Error(`${query} read ${JSON.stringify(read)}, not a number`);
  return Number(read);
}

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

function specOf(title: string, links: readonly SeededLink[], askBlocks: number): string {
  return [
    `# ${title}`,
    "Each paragraph below links one record by its address.",
    ...links.map((link) => `[${link.written}](${link.written})`),
    ...Array.from({ length: askBlocks }, (_, index) => askBlock(index + 1, askBlocks)),
    "",
  ].join("\n\n");
}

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

function uniquePrefix(id: string, ids: readonly string[]): string {
  for (let length = 8; length < id.length; length += 1) {
    const prefix = id.slice(0, length);
    if (ids.every((other) => other === id || !other.startsWith(prefix))) return prefix;
  }
  return id;
}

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
  const postLink = (
    family: PostKind,
    id: string,
    destination: string,
    readable = true
  ): SeededLink => ({
    destination,
    family,
    key: readKeys[family](id),
    readable,
    written: post(family, id),
  });
  const issueLink = (key: string, readable = true): SeededLink => ({
    destination: `/issues/${key}`,
    family: "summary",
    key: readKeys.summary(key),
    readable,
    written: `dispatch://${key}`,
  });
  const commentLinks = comments.map((id) =>
    postLink("comment", id, `/issues/${target.key}/comments/${id}`)
  );
  const askLinks = asks.map((id) => postLink("ask", id, `/issues/${target.key}/asks/${id}`));
  const messageLinks = messages.map((id) =>
    postLink("message", id, `/issues/${target.key}/messages/${id}`)
  );
  const summaryLinks = summaries.map((key) => issueLink(key));
  const firstLinks: SeededLink[] = [
    ...commentLinks,
    ...askLinks,
    ...messageLinks,
    ...summaryLinks,
    ...documents.map(
      (slug): SeededLink => ({
        destination: `/projects/${PROJECT}/documents/${slug}`,
        family: "document",
        key: readKeys.document(PROJECT, slug),
        readable: true,
        written: `dispatch://${PROJECT}/artifact/${slug}`,
      })
    ),
    ...blocks.map((id): SeededLink => {
      const written = `dispatch://${PROJECT}/artifact/${blockSource.slug}#b-${id}`;
      return {
        destination: `/projects/${PROJECT}/documents/${blockSource.slug}#b-${id}`,
        family: "block",
        key: readKeys.block(written),
        readable: true,
        written,
      };
    }),
    {
      ...postLink("comment", short.id, `/issues/${target.key}/comments/${prefix}`),
      written: post("comment", prefix),
    },
    postLink(
      "comment",
      deletedComment.id,
      `/issues/${target.key}/comments/${deletedComment.id}`,
      false
    ),
    postLink(
      "message",
      deletedMessage.id,
      `/issues/${target.key}/messages/${deletedMessage.id}`,
      false
    ),
    postLink("ask", missingAsk, `/issues/${target.key}/asks/${missingAsk}`, false),
    issueLink(MISSING_ISSUE, false),
  ];
  const secondLinks: SeededLink[] = [
    ...commentLinks.slice(0, SECOND_PAGE.comments),
    ...askLinks.slice(0, SECOND_PAGE.asks),
    ...messageLinks.slice(0, SECOND_PAGE.messages),
    ...summaryLinks.slice(0, SECOND_PAGE.summaries),
  ];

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
        read: `/api/v2/comments/${deletedComment.id}`,
        text: deletedCommentText,
      },
      message: {
        id: deletedMessage.id,
        read: `/api/v2/comments/${deletedMessage.id}`,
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
      issueRead: `/api/v2/issues?${new URLSearchParams({ key: MISSING_ISSUE, limit: "1" })}`,
    },
    noise: noise.key,
    replied: { ask: repliedAsk, block: REPLIED_BLOCK, texts: REPLY_TEXTS },
    second: { issue: second.key, links: secondLinks },
    short: { id: short.id, written: post("comment", prefix) },
    target: target.key,
    tokens,
  };
}
