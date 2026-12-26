import { randomUUID } from "node:crypto";
import type { AskTurn, CommentThreadPage } from "@legion/contracts";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import { routeUrl } from "../web/src/api/paths";
import type { Actor, HandoffSummary } from "../web/src/api/types";
import {
  createAsk,
  createHandoff,
  createIssue,
  createMessage,
  createProject,
  listComments,
  listIssueAsks,
  listIssueMessages,
} from "./api";
import { authorLiteral } from "./inbox-threads";
import { pause } from "./issue-layout-seed-support";
import { readAs } from "./issue-page-threads";
import { sql } from "./psql";
import {
  awaitBlockIndexCursor,
  awaitBlockIndexDrained,
  tenAtATime,
  type WrittenComment,
  writeCommentsWithEvents,
} from "./scale-seed";
import { sqlLiteral } from "./seed";

const PROJECT = "LARGE";

const READER = "alice";
const READER_ACTOR: Actor = { id: READER, kind: "user" };

const SESSIONS: readonly Actor[] = [
  {
    id: "019b1e76-3000-7000-8000-000000000001",
    kind: "session",
    origin: { session_title: "Planner (large conversation)" },
  },
  {
    id: "019b1e76-3000-7000-8000-000000000002",
    kind: "session",
    origin: { session_title: "Implementer (large conversation)" },
  },
  {
    id: "019b1e76-3000-7000-8000-000000000003",
    kind: "session",
    origin: { session_title: "Tester (large conversation)" },
  },
  {
    id: "019b1e76-3000-7000-8000-000000000004",
    kind: "session",
    origin: { session_title: "Reviewer (large conversation)" },
  },
];

const THREADS = 1_125;

const REPLIES = 2_025;

const ASK_COMMENTS = 350;

const COMMENTS = THREADS + REPLIES + ASK_COMMENTS;

const REPLIES_BY_THREAD = [0, 3, 0, 1, 5] as const;

const ASKS = 85;

const MESSAGES = 12;

const HANDOFFS: readonly { readonly phase: string; readonly versions: number }[] = [
  { phase: "plan", versions: 6 },
  { phase: "implement", versions: 26 },
  { phase: "test", versions: 16 },
  { phase: "review", versions: 10 },
];

const BODY_MIN = 800;
const BODY_MAX = 1_200;

const TREES_POLL_MS = 500;
const TREES_BOUND_MS = 60_000;

export interface LargeRecord {
  readonly id: string;
  readonly entries: readonly { readonly id: string; readonly words: string }[];
}

export interface LargeConversation {
  readonly key: string;
  readonly title: string;
  readonly roots: readonly string[];
  readonly asks: readonly string[];
  readonly messages: readonly string[];
  readonly handoffs: readonly string[];
  readonly listed: readonly string[];
  readonly agentsOnly: readonly string[];
  readonly largest: LargeRecord;
}

interface PlannedComment {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  readonly replyTo: string | null;
  readonly askId: string | null;
  readonly turn: AskTurn | null;
}

const SUBJECTS = [
  "the reading pane",
  "the event feed",
  "the comment margin",
  "the build cache",
  "the schema change",
  "the release notes",
  "the retry budget",
  "the live socket",
  "the search index",
  "the handoff record",
] as const;
const COMMANDS = [
  "bun run build:web",
  "go test ./internal/dispatch/api",
  "bun run test:harness",
  "jj log -r @-",
  "bunx biome check web/src",
  "go vet ./...",
] as const;
const SENTENCES = [
  "The first reading took the whole list at once, and the second one keeps only what the page draws.",
  "Nothing about the stored rows changes, so a reader on the build before sees the same thread.",
  "The numbers below are from the pod, which runs at about a third of a CI runner's speed.",
  "A retry after a refused write lands on the same row, since the key is the write's own.",
  "The order is the newest activity first, and two threads with one time order by their id.",
  "Each step ran twice, once with the cache warm and once from a cold start of the server.",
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

function commentBody(number: number, key: string, reference: string): string {
  const subject = nth(SUBJECTS, number);
  const length = BODY_MIN + ((number * 157) % (BODY_MAX - BODY_MIN - 150));
  let opening =
    `Note ${number} on ${subject}: ${nth(SENTENCES, number)} It follows on from ` +
    `dispatch://${key}/comment/${reference}, written just before it.`;
  const list = [
    `- \`${nth(COMMANDS, number)}\` passes on the branch, with ${(number % 7) + 2} warnings that were there before.`,
    `- ${subject.charAt(0).toUpperCase()}${subject.slice(1)} answers in ${100 + (number % 9) * 25} ms on the pod, against ${300 + (number % 5) * 50} ms before.`,
    `- The [run log](https://example.com/runs/${number}) names no new failure.`,
  ].join("\n");
  let closing: string = nth(SENTENCES, number + 3);
  for (let added = 0; opening.length + list.length + closing.length + 4 < length; added += 1) {
    const sentence = nth(SENTENCES, number + 5 + added);
    if (added % 2 === 0) closing = `${closing} ${sentence}`;
    else opening = `${opening} ${sentence}`;
  }
  return `${opening}\n\n${list}\n\n${closing}\n`;
}

function planComments(key: string, asks: readonly string[]): PlannedComment[] {
  const ids = Array.from({ length: COMMENTS }, () => randomUUID());
  const idAt = (index: number) => ids[index] ?? "";
  const shape: Omit<PlannedComment, "body" | "id">[] = [];
  const authorOf = (index: number): Actor =>
    index % 5 === 0 ? READER_ACTOR : nth(SESSIONS, index);
  for (let thread = 0; thread < THREADS; thread += 1) {
    const root = idAt(shape.length);
    shape.push({ askId: null, author: authorOf(shape.length), replyTo: null, turn: null });
    for (let reply = 0; reply < nth(REPLIES_BY_THREAD, thread); reply += 1) {
      shape.push({ askId: null, author: authorOf(shape.length), replyTo: root, turn: null });
    }
  }
  const replies = shape.length - THREADS;
  if (replies !== REPLIES) {
    throw new Error(`the seed plans ${replies} replies on its ${THREADS} threads, not ${REPLIES}`);
  }
  for (let comment = 0; comment < ASK_COMMENTS; comment += 1) {
    const person = comment % 2 === 0;
    shape.push({
      askId: nth(asks, comment),
      author: person ? READER_ACTOR : nth(SESSIONS, comment),
      replyTo: null,
      turn: person ? "agent" : "human",
    });
  }
  return shape.map((comment, index) => ({
    ...comment,
    body: commentBody(index + 1, key, idAt((index + COMMENTS - 1) % COMMENTS)),
    id: idAt(index),
  }));
}

function uuidOrNull(id: string | null): string {
  return id === null ? "null::uuid" : `${sqlLiteral(id)}::uuid`;
}

async function writeComments(
  key: string,
  comments: readonly PlannedComment[]
): Promise<WrittenComment[]> {
  const count = comments.length;
  const issue = sqlLiteral(key);
  const entered = comments
    .map(
      (comment, index) =>
        `(${index + 1}, ${uuidOrNull(comment.id)}, ${authorLiteral(comment.author)}, ` +
        `${sqlLiteral(comment.body)}, ${uuidOrNull(comment.replyTo)}, ` +
        `${uuidOrNull(comment.askId)}, ${comment.turn === null ? "null" : sqlLiteral(comment.turn)}::text)`
    )
    .join(",\n");
  return writeCommentsWithEvents(
    key,
    count,
    `entered (n, id, author, body, reply_to, ask_id, turn) as (values
${entered}
     ),
     written as (
       insert into comments (id, issue_key, author, body, reply_to, answers, ask_id, turn, created_at)
       select id, ${issue}, author, body, reply_to, reply_to, ask_id, turn,
              now() - (${count} - n) * interval '1 millisecond'
       from entered
       returning id, author, body, reply_to, answers, ask_id, turn, created_at
     )`
  );
}

async function awaitBodyTrees(key: string): Promise<number> {
  const started = Date.now();
  for (;;) {
    const read = (
      await sql(`select count(*) from comments c where c.issue_key = ${sqlLiteral(key)}
                   and not exists (select 1 from text_trees t
                                   where t.sum = sha256(convert_to(c.body, 'UTF8')))`)
    ).trim();
    if (!/^\d+$/u.test(read)) {
      throw new Error(`the comments with no stored tree read ${JSON.stringify(read)}, not a count`);
    }
    if (Number(read) === 0) return Date.now() - started;
    if (Date.now() - started > TREES_BOUND_MS) {
      throw new Error(
        `${read} of ${key}'s ${COMMENTS} comment bodies have no stored display tree ${TREES_BOUND_MS / 1000} s after the comments were read with their trees`
      );
    }
    await pause(TREES_POLL_MS);
  }
}

function sameIds(left: readonly string[], right: readonly string[]): boolean {
  const set = new Set(left);
  return (
    set.size === left.length && left.length === right.length && right.every((id) => set.has(id))
  );
}

async function expectWritten(
  seed: LargeConversation,
  comments: readonly PlannedComment[],
  events: readonly WrittenComment[]
): Promise<void> {
  const { key } = seed;
  const before = (events[0]?.seq ?? 1) - 1;
  const outOfOrder = events.filter(
    (event, index) => event.seq !== before + index + 1 || event.id !== comments[index]?.id
  ).length;
  if (events.length !== COMMENTS || outOfOrder > 0) {
    throw new Error(
      `${key}: the SQL logged ${events.length} comment.created events where ${COMMENTS} were written, ${outOfOrder} of them out of seq order after seq ${before} or naming another comment`
    );
  }
  const listed = await listComments(key, undefined, { headers: { "Dispatch-Trees": "1" } });
  const roots = listed.filter((comment) => comment.reply_to === null && comment.ask_id === null);
  const rootIds = new Set(seed.roots);
  const replies = listed.filter(
    (comment) => comment.reply_to !== null && rootIds.has(comment.reply_to)
  ).length;
  const askIds = new Set(seed.asks);
  const onAsks = listed.filter(
    (comment) => comment.ask_id !== null && askIds.has(comment.ask_id)
  ).length;
  if (
    !sameIds(
      listed.map((comment) => comment.id),
      comments.map((comment) => comment.id)
    ) ||
    !sameIds(
      roots.map((comment) => comment.id),
      seed.roots
    ) ||
    replies !== REPLIES ||
    onAsks !== ASK_COMMENTS
  ) {
    throw new Error(
      `GET /api/v1/issues/${key}/comments lists ${listed.length} comments, ${roots.length} of them thread roots, ${replies} replies in the seed's threads and ${onAsks} on the seed's asks, where the SQL wrote ${COMMENTS}: ${THREADS} roots, ${REPLIES} replies and ${ASK_COMMENTS} on asks`
    );
  }
  const paged: string[] = [];
  let cursor: string | null | undefined;
  let pages = 0;
  do {
    const page = await readAs<CommentThreadPage>(
      routeUrl(
        "/api/v1/issues/{key}/comments",
        { key },
        { before: cursor ?? undefined, limit: MAX_THREAD_PAGE_LIMIT, order: "activity" }
      ),
      READER
    );
    paged.push(...(page.threads ?? []).map((row) => row.comment.id));
    cursor = page.before;
    pages += 1;
  } while (cursor !== null && pages <= Math.ceil(THREADS / MAX_THREAD_PAGE_LIMIT));
  if (cursor !== null || !sameIds(paged, seed.roots)) {
    throw new Error(
      `GET /api/v1/issues/${key}/comments?order=activity&limit=${MAX_THREAD_PAGE_LIMIT} answered ${paged.length} threads over ${pages} pages, ${cursor === null ? "the last" : "none"} of them with before null, where the seed wrote ${THREADS} threads`
    );
  }
  const [asks, messages, handoffs] = await Promise.all([
    listIssueAsks(key),
    listIssueMessages(key),
    readAs<HandoffSummary[]>(routeUrl("/api/v1/issues/{key}/handoffs", { key }), READER),
  ]);
  if (
    !sameIds(
      asks.map((ask) => ask.id),
      seed.asks
    ) ||
    !sameIds(
      messages.map((read) => read.message.id),
      seed.messages
    ) ||
    !sameIds(
      handoffs.map((handoff) => handoff.id),
      seed.handoffs
    )
  ) {
    throw new Error(
      `${key} reads ${asks.length} asks, ${messages.length} message threads and ${handoffs.length} handoffs, where the seed wrote ${seed.asks.length}, ${seed.messages.length} and ${seed.handoffs.length}`
    );
  }
}

function threadFacts(
  comments: readonly PlannedComment[],
  asks: readonly { readonly id: string; readonly question: string }[]
): Pick<LargeConversation, "agentsOnly" | "largest" | "listed"> {
  const under = new Map<string, PlannedComment[]>();
  for (const comment of comments) {
    const parent = comment.replyTo ?? comment.askId;
    if (parent === null) continue;
    const replies = under.get(parent);
    if (replies === undefined) under.set(parent, [comment]);
    else replies.push(comment);
  }
  const entry = (comment: PlannedComment) => ({
    id: comment.id,
    words: comment.body.slice(0, comment.body.indexOf(":")),
  });
  const listed: string[] = [];
  const agentsOnly: string[] = [];
  const records: LargeRecord[] = [];
  for (const root of comments) {
    if (root.replyTo !== null || root.askId !== null) continue;
    const thread = [root, ...(under.get(root.id) ?? [])];
    if (!thread.some((comment) => comment.author.kind === "user")) {
      agentsOnly.push(root.id);
      continue;
    }
    listed.push(root.id);
    records.push({ entries: thread.map(entry), id: root.id });
  }
  for (const ask of asks) {
    records.push({
      entries: [{ id: ask.id, words: ask.question }, ...(under.get(ask.id) ?? []).map(entry)],
      id: ask.id,
    });
  }
  const [first, ...rest] = records;
  if (first === undefined) throw new Error("the seed plans no thread the Threads list draws");
  return {
    agentsOnly,
    largest: rest.reduce(
      (most, record) => (record.entries.length > most.entries.length ? record : most),
      first
    ),
    listed,
  };
}

export async function seedLargeConversation(): Promise<LargeConversation> {
  const started = Date.now();
  await createProject({ key: PROJECT, name: "The largest conversation" });
  const cursor = await awaitBlockIndexCursor();
  const title = "A conversation the size of the largest issue";
  const { key } = await createIssue({ project: PROJECT, title });
  const asked = await tenAtATime(ASKS, async (index) => {
    const question = `Which way does part ${index + 1} of ${nth(SUBJECTS, index)} go?`;
    const ask = await createAsk(key, { question }, { actor: nth(SESSIONS, index), as: "agent" });
    return { id: ask.id, question };
  });
  const asks = asked.map((ask) => ask.id);
  const messages = await tenAtATime(MESSAGES, async (index) => {
    const body = `Thread ${index + 1} on ${nth(SUBJECTS, index)}: ${nth(SENTENCES, index)}`;
    const message = await createMessage(
      key,
      { body },
      index % 2 === 0 ? {} : { actor: nth(SESSIONS, index), as: "agent" }
    );
    return message.id;
  });
  const handoffs = (
    await Promise.all(
      HANDOFFS.map(async ({ phase, versions }, phaseIndex) => {
        const ids: string[] = [];
        for (let version = 1; version <= versions; version += 1) {
          const written = await createHandoff(
            key,
            phase,
            {
              proof: [`${nth(COMMANDS, version)} passes`, `version ${version} of the ${phase}`],
              summary: nth(SENTENCES, version + phaseIndex),
            },
            nth(SESSIONS, phaseIndex)
          );
          ids.push(written.id);
        }
        return ids;
      })
    )
  ).flat();
  const apiWritten = Date.now();
  const comments = planComments(key, asks);
  const events = await writeComments(key, comments);
  const sqlWritten = Date.now();
  const seed: LargeConversation = {
    ...threadFacts(comments, asked),
    asks,
    handoffs,
    key,
    messages,
    roots: comments
      .filter((comment) => comment.replyTo === null && comment.askId === null)
      .map((comment) => comment.id),
    title,
  };
  const drained = await awaitBlockIndexDrained([key]);
  await expectWritten(seed, comments, events);
  const trees = await awaitBodyTrees(key);
  const lengths = comments.map((comment) => comment.body.length).sort((a, b) => a - b);
  console.log(
    `LARGE seed ${key}: ${COMMENTS} comments (${THREADS} threads, ${REPLIES} replies, ${ASK_COMMENTS} on asks; bodies ${lengths[0]} to ${lengths.at(-1)} characters, median ${lengths[Math.floor(lengths.length / 2)]}), ${asks.length} asks, ${messages.length} message threads, ${handoffs.length} handoffs; the block index's cursor stood after ${cursor / 1000} s, the API writes took ${(apiWritten - started) / 1000} s, the SQL ${(sqlWritten - apiWritten) / 1000} s, the block index's drain ${drained / 1000} s, the body trees ${trees / 1000} s, ${(Date.now() - started) / 1000} s in all`
  );
  return seed;
}
