/*
 * The issue `conversation-large.e2e.ts` reads: one issue whose Conversation is as large as the
 * largest issue in production, LINUX-1301, whose Conversation tab crashed the page. On
 * 2026-12-07 LINUX-1301 held 2,830 comments - 909 comment threads (a root with no `reply_to` and
 * no `ask_id`), 1,631 replies and 290 comments on asks (`ask_id` set) - and 85 asks, 12 message
 * threads and 58 handoffs; its comment bodies run to a median of 817 characters and a 90th
 * percentile of 2,153, markdown with lists, inline code, links and `dispatch://` references. It
 * grows by up to a few hundred comments a day, so the seed writes 3,500 comments in its
 * proportions (`THREADS`, `REPLIES`, `ASK_COMMENTS`), which keeps a margin above it on the day of
 * any run for a while yet, and its asks, message threads and handoffs as it holds them. Only the
 * counts are copied: every word is generated here, and no text names a key of another project,
 * which the server would read as a reference.
 *
 * Which writes go by SQL, and why: the comments and their `comment.created` events, as
 * `scale-seed.ts` writes them (its head says why and how, in full). 3,500 comments through the
 * API at about 0.29 s each would take 17 minutes a row. Every other record - the project, the
 * issue, its asks, messages and handoffs - is written through the API (`e2e/api.ts`), ten at a
 * time where they are many. The comments go in one transaction, in one statement that inserts
 * them with the ids generated here, moves the issue's `last_seq` on by their count and logs one
 * `comment.created` event for each, so the server's block index gives each its node, its
 * reference tuples and its blocks, as it does for a comment the API writes. The insert also owes
 * the block index every comment's blocks (`comment_block_state`), which it takes 200 at a time
 * every 2 s, about 40 s for the issue: the seed waits for that drain (`awaitBlockIndexDrained`),
 * and for the display tree of every body to be stored (`awaitBodyTrees`), before the row's page
 * opens, so the server is idle while the browser is measured, and the page reads the comments as
 * it reads production's, whose trees each write stored.
 *
 * Each body (`commentBody`) is generated markdown of 800 to 1,200 characters - two short
 * paragraphs, a three-item list, inline code and a link - so a card costs the page what one of
 * LINUX-1301's costs, and each names the comment written before it in the issue by its
 * `dispatch://<key>/comment/<id>` reference, whose target the issue really holds: the ids are
 * generated here, before the insert, for that.
 *
 * After the writes the seed reads back through the API what it wrote - every comment, each
 * thread's root and replies and each ask's comments, every page of the paged comments route, the
 * asks, the message threads and the handoffs - and stops, naming what differs, rather than let a
 * row measure an issue it did not write.
 */

import { randomUUID } from "node:crypto";
import type { CommentThreadPage } from "@legion/contracts";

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
import { awaitBlockIndexCursor, awaitBlockIndexDrained, tenAtATime } from "./scale-seed";
import { sqlLiteral } from "./seed";

/** The project the issue stands in, which holds nothing else. */
const PROJECT = "LARGE";

/** The person who signs in, writes some of the comments and some of the message threads. */
const READER = "alice";
const READER_ACTOR: Actor = { id: READER, kind: "user" };

/** The sessions that write most of the comments, the asks, the handoffs and some message
 *  threads. Each id is a UUID, as an Envoy session's is (`session-ids.ts`). */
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

/** The comment threads: LINUX-1301's 909, with the margin the file's head gives. */
const THREADS = 1_125;

/** The replies, each in one of the threads: LINUX-1301's 1,631, with the same margin. */
const REPLIES = 2_025;

/** The comments on asks, each on one of the asks and in no thread: LINUX-1301's 290, with the
 *  same margin. */
const ASK_COMMENTS = 350;

/** Every comment the SQL writes. */
const COMMENTS = THREADS + REPLIES + ASK_COMMENTS;

/** How many replies each thread holds, five threads at a time: two of every five have none, one
 *  has one, one three and one five, so the 1,125 threads hold 2,025 replies. */
const REPLIES_BY_THREAD = [0, 3, 0, 1, 5] as const;

/** LINUX-1301's asks, each asked by a session and open. */
const ASKS = 85;

/** LINUX-1301's message threads, a root each with no reply. */
const MESSAGES = 12;

/** LINUX-1301's 58 handoffs, by phase: each entry's versions run from 1 up. */
const HANDOFFS: readonly { readonly phase: string; readonly versions: number }[] = [
  { phase: "plan", versions: 6 },
  { phase: "implement", versions: 26 },
  { phase: "test", versions: 16 },
  { phase: "review", versions: 10 },
];

/** The shortest and the longest comment body, in characters. */
const BODY_MIN = 800;
const BODY_MAX = 1_200;

/** The most threads one page of the paged comments route answers (`MaxThreadPageLimit`). */
const THREAD_PAGE_LIMIT = 100;

/** How often, and for how long, the seed reads whether the server has stored the display tree of
 *  every body: the read that builds them stores them on a goroutine of its own, after its answer
 *  (`displayTreeReader.resolve`, `api/text_trees.go`). */
const TREES_POLL_MS = 500;
const TREES_BOUND_MS = 60_000;

/** The issue as the rows read it: its key and title, and the id of every top-level card the
 *  Conversation draws, by kind. */
export interface LargeConversation {
  readonly key: string;
  readonly title: string;
  /** The root of each comment thread, the oldest first. */
  readonly roots: readonly string[];
  readonly asks: readonly string[];
  /** The root message of each message thread. */
  readonly messages: readonly string[];
  /** Each version of each phase's handoff. */
  readonly handoffs: readonly string[];
}

/** One comment the seed writes, in the order of its `created_at`, the oldest first. */
interface PlannedComment {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  /** The thread's root, for a reply; the API's writers flatten a reply's `reply_to` to its root
   *  and name the comment it answers in `answers`, which is the root here too. */
  readonly replyTo: string | null;
  readonly askId: string | null;
  /** Whose turn a comment on an open ask hands the ask to: a person's hands it to the agent, a
   *  session's to the person (migration 0028). */
  readonly turn: "agent" | "human" | null;
}

/** The subjects, commands and sentences the bodies are made of. None names an issue key. */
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

/** The `index`th entry of `list`, round the list. */
function nth<T>(list: readonly T[], index: number): T {
  const entry = list[index % list.length];
  if (entry === undefined) throw new Error("an empty list has no entry");
  return entry;
}

/**
 * The body of the `number`th comment: a paragraph that names the comment `reference` by its
 * `dispatch://` reference, a three-item list with inline code and a link, and a closing
 * paragraph, with sentences added to both paragraphs in turn until the body reaches its length.
 * The lengths run from `BODY_MIN` to 150 characters short of `BODY_MAX` across the comments,
 * since the sentence that reaches a length, under 100 characters, can carry a body past it.
 */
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

/**
 * Every comment, the oldest first: each thread's root followed by its replies
 * (`REPLIES_BY_THREAD`), by the reader one time in five and otherwise by a session, then the
 * comments on the asks, four or five on each, alternately the reader's and the session's. The
 * comments on the asks come last so that each is newer than its ask, which the API wrote before
 * the SQL ran. Each body names the comment before it, and the first names the last.
 */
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

/** A uuid, or SQL's null, as a value of a `uuid` column. */
function uuidOrNull(id: string | null): string {
  return id === null ? "null::uuid" : `${sqlLiteral(id)}::uuid`;
}

/**
 * The comments and their `comment.created` events, in one transaction and one statement, as
 * `scale-seed.ts`'s `writeComments` writes them (its file's head says why each step is there):
 * the transaction id first, `events_id_seq` moved past the block index's cursor, then the
 * comments with their ids, each a millisecond after the one before and the newest just before
 * the statement, the issue's `last_seq` moved on by their count, and one event for each in
 * `seq` order with no gap, whose payload is `model.CommentEventPayload`'s fields. Answers each
 * event's `seq` with its comment's id, the oldest first.
 */
async function writeComments(
  key: string,
  comments: readonly PlannedComment[]
): Promise<{ readonly id: string; readonly seq: number }[]> {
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
  const payload = `jsonb_build_object(
      'id', w.id::text, 'issue_key', ${issue}, 'artifact_id', null, 'author', w.author,
      'body', w.body, 'anchor', null, 'reply_to', w.reply_to::text, 'answers', w.answers::text,
      'ask_id', w.ask_id::text, 'turn', w.turn, 'resolved', false, 'resolved_by', null,
      'resolved_at', null, 'edited_at', null, 'deleted_at', null, 'deleted_by', null,
      'suggestion', null,
      'created_at', to_char(w.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
      'mentions', '[]'::jsonb, 'deliveries', '[]'::jsonb, 'reply_block', null,
      'artifact_name', '', 'suppress_route', false
    ) || case when w.reply_to is null then '{}'::jsonb
              else jsonb_build_object('thread_root_id', w.reply_to::text) end`;
  const out = await sql(
    "begin",
    "select pg_current_xact_id()",
    `select setval('events_id_seq', greatest(nextval('events_id_seq'),
       (select coalesce(max(event_id), 0) + 1 from block_index_event_cursors)))`,
    `with entered (n, id, author, body, reply_to, ask_id, turn) as (values
${entered}
     ),
     written as (
       insert into comments (id, issue_key, author, body, reply_to, answers, ask_id, turn, created_at)
       select id, ${issue}, author, body, reply_to, reply_to, ask_id, turn,
              now() - (${count} - n) * interval '1 millisecond'
       from entered
       returning id, author, body, reply_to, answers, ask_id, turn, created_at
     ),
     bumped as (
       update issues set last_seq = last_seq + ${count} where key = ${issue}
       returning last_seq - ${count} as before
     ),
     logged as (
       insert into events (issue_key, seq, type, actor, payload, notify, published_at)
       select ${issue}, ordered.seq, 'comment.created', ordered.author, ordered.payload, false, now()
       from (
         select bumped.before + row_number() over (order by w.created_at, w.id) as seq,
                w.author, ${payload} as payload
         from written w cross join bumped
         order by 1
       ) ordered
       returning seq, payload->>'id' as id
     )
     select seq || '|' || id from logged order by seq`,
    "commit"
  );
  return out.split("\n").flatMap((line) => {
    const written = /^(\d+)\|([0-9a-f-]{36})$/u.exec(line.trim());
    return written === null ? [] : [{ id: written[2] ?? "", seq: Number(written[1]) }];
  });
}

/** Waits, reading every `TREES_POLL_MS` within `TREES_BOUND_MS`, until `text_trees` holds a tree
 *  of every comment body of `key`, by the body's SHA-256 (`pmdoc.TextSum`), and answers how long
 *  it took. */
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

/** The same ids, whatever their order. */
function sameIds(left: readonly string[], right: readonly string[]): boolean {
  const set = new Set(left);
  return (
    set.size === left.length && left.length === right.length && right.every((id) => set.has(id))
  );
}

/** Fails, naming what differs, unless the API reads back what the seed wrote on `key`: each
 *  `comment.created` event at the `seq` after the one before it, every comment (read with its
 *  display tree, which the server then stores), each thread's root and its replies, each ask's
 *  comments, every page of the paged comments route, the asks, the message threads and the
 *  handoffs. */
async function expectWritten(
  seed: LargeConversation,
  comments: readonly PlannedComment[],
  events: readonly { readonly id: string; readonly seq: number }[]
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
        { before: cursor ?? undefined, limit: THREAD_PAGE_LIMIT, order: "activity" }
      ),
      READER
    );
    paged.push(...(page.threads ?? []).map((row) => row.comment.id));
    cursor = page.before;
    pages += 1;
  } while (cursor !== null && pages <= Math.ceil(THREADS / THREAD_PAGE_LIMIT));
  if (cursor !== null || !sameIds(paged, seed.roots)) {
    throw new Error(
      `GET /api/v1/issues/${key}/comments?order=activity&limit=${THREAD_PAGE_LIMIT} answered ${paged.length} threads over ${pages} pages, ${cursor === null ? "the last" : "none"} of them with before null, where the seed wrote ${THREADS} threads`
    );
  }
  const [asks, messages, handoffs] = await Promise.all([
    listIssueAsks(key),
    listIssueMessages(key),
    readAs<HandoffSummary[]>(`/api/v1/issues/${encodeURIComponent(key)}/handoffs`, READER),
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

/**
 * Writes the issue into a project of its own and answers it as the rows read it: through the API
 * its asks, message threads and handoffs, then its comments by SQL once the block index has
 * written its event cursor (`awaitBlockIndexCursor`), then waits for the block index to take the
 * comments in (`awaitBlockIndexDrained`), reads everything back (`expectWritten`) and waits for
 * the server to store every body's display tree (`awaitBodyTrees`). It logs the counts and how
 * long each part took.
 */
export async function seedLargeConversation(): Promise<LargeConversation> {
  const started = Date.now();
  await createProject({ key: PROJECT, name: "The largest conversation" });
  const cursor = await awaitBlockIndexCursor();
  const title = "A conversation the size of the largest issue";
  const { key } = await createIssue({ project: PROJECT, title });
  const asks = await tenAtATime(ASKS, async (index) => {
    const ask = await createAsk(
      key,
      { question: `Which way does part ${index + 1} of ${nth(SUBJECTS, index)} go?` },
      { actor: nth(SESSIONS, index), as: "agent" }
    );
    return ask.id;
  });
  const messages = await tenAtATime(MESSAGES, async (index) => {
    const body = `Thread ${index + 1} on ${nth(SUBJECTS, index)}: ${nth(SENTENCES, index)}`;
    const message = await createMessage(
      key,
      { body },
      index % 2 === 0 ? {} : { actor: nth(SESSIONS, index), as: "agent" }
    );
    return message.id;
  });
  // Each phase's versions are written one after another, since a version is the phase's next;
  // the four phases are written side by side.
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
              summary: `${nth(SENTENCES, version + phaseIndex)}`,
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
