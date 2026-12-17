/*
 * The copy of the issue with the most parts that the census of every INFRA issue found
 * (dispatch://INFRA-5574/artifact/load-measure-md, taken on 2026-11-23 with
 * `python3 $TMPDIR/arch/census.py census.jsonl 6`, GET only), which the header's row of
 * `issue-page-n-header.e2e.ts` loads (`seedLargestScaleCopy`), and the SQL comment writer and
 * block-index waits that `conversation-large-seed.ts` and `doc-links-seed.ts` write their
 * thousands of comments with (`writeCommentsWithEvents`, `awaitBlockIndexCursor`,
 * `awaitBlockIndexDrained`).
 *
 * The copy is of row 1 of the census's "Top 10 by parts": 69 documents of 45,738 blocks, the
 * largest of 5,600, 39 files, 113 comments, 5 asks, 0 messages. It is written as a load
 * of the issue page reads it, in a project of its own, with a second person who never read it
 * signed in (`SCALE_READER`). The load reads the blocks of the spec, the plan and the Verification
 * document alone (`treeDocumentIds`, `web/src/features/issue-page/useIssueTree.ts`) and lists the
 * other documents by the issue read, so the copy holds the three role documents and 66 small
 * documents beside them, 69 in all, and the census's blocks are none of it. Only the census's
 * counts are copied: every name and every word is generated here, and none of the text says an
 * issue key, which the server would read as a reference. The census records no children, threads,
 * things that wait on the reader or replies, so R21's floors (check `c-scale-whole`) are added
 * where a count is below them (`FLOORS`): 25 messages a session writes, each a thread of its own;
 * 25 children; six questions asked of the reader, the census's 5 raised to 6; and 60 replies on
 * the oldest comment, which are among its comments. Every record is written
 * through the API (`e2e/api.ts`), as a person or a session writes it, ten at a time where they are
 * many, its comments among them (`writeCommentsThroughApi`): each comment's write indexes its
 * blocks in its own request, so the block index owes the copy nothing.
 *
 * Why the other seeds write their comments by SQL: thousands of comments through the API at about
 * 0.29 s each would take many minutes (`attention.e2e.ts` writes 205 in under 60 s), and the API's
 * comment path is the one other source of these rows (`api/comment_create.go`'s
 * `queueIssueComment`). `writeCommentsWithEvents` writes them as the release before the block
 * index does in `docs/graph_previous_release_comment_test.go`'s `commentAsThePreviousRelease` and
 * `docs/block_index_fence_test.go`'s `recordIssueEvent`, in one transaction per issue: it takes its
 * transaction id first (`select pg_current_xact_id()`, the writer invariant `events/broker.go`'s
 * `lockEventOwner` keeps), inserts the comments, moves the issue's `last_seq` on by their count,
 * and inserts one `comment.created` event for each in `seq` order, with no gap from the old
 * `last_seq`, `notify` false and published at once, whose payload is `model.CommentEventPayload`'s
 * fields, `id` among them (`api/events.go` reads it). The comments name no node, as that release's
 * do; the server's block index gives them their nodes and their blocks from those events
 * (`docs/block_index_roll.go`), and the seed waits for it (`awaitBlockIndexDrained`). The block
 * index reads only the events after its own cursor (`readEventsAfterCursor`), which it writes on
 * its first tick whose horizon has proven an event, at that horizon, and which never moves back
 * but where a tick finds the event log reset under it. So a seed waits for that cursor before
 * its first comment (`awaitBlockIndexCursor`), else the cursor would start past the events, and
 * each transaction moves `events_id_seq` past every build's cursor before it inserts, as the
 * release before lands its events after the index's cursor. Reset handling is defined by
 * `docs/block_index_roll.go`'s `startAgainIfTheEventLogWasReset`: `checkTheEventLogUnderTheCursor`
 * checks the persisted pair through the pool or transaction, and `startAgainFromTheFirstEvent`
 * recovers outside the transaction, across processes and restarts. The sequence move stays for
 * older nullable cursor rows until their timestamps are bootstrapped.
 */

import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getIssue,
  handAskOn,
  listComments,
  listIssueAsks,
  listIssueMessages,
  uploadIssueFile,
} from "./api";
import { asPlanner, pause } from "./issue-layout-seed-support";
import { planDocument, specDocument, verificationDocument } from "./issue-layout-seed-text";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

/** The project the copy stands in, which holds nothing else. */
const PROJECT = "SCALE";

/** The person the header's row signs in as: one who never read the copy, and whom six of its
 *  questions wait on. */
const SCALE_READER = "bob";

/** R21's floors where the census counts less, or nothing. */
const FLOORS = {
  /** Children of the copy. */
  children: 25,
  /** Replies on one comment of the copy. */
  replies: 60,
  /** Messages a session writes on the copy, each a thread of its own. */
  threads: 25,
  /** Questions asked of the reader on the copy. */
  waiting: 6,
} as const;

/** The role documents the copy holds: the spec, the Verification document and the plan. */
const ROLE_DOCUMENTS = 3;

/** The requirements of the copy's spec, which its checks and its plan's tasks serve one each. */
const REQUIREMENTS = 8;

/** The blocks of each document beyond the role documents: three paragraphs. */
const SMALL_DOCUMENT_BLOCKS = 3;

/** The bytes of every file the copy uploads, decoded once. */
const FIGURE_BYTES = new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64"));

/** How often a seed reads whether the block index has taken in what it wrote: the block index's
 *  own step while a batch is full (`blockIndexStep`, `docs/block_index.go`). */
const DRAIN_POLL_MS = 2_000;

/** How long a seed waits for it. The reconciliation's first tick can wait its whole interval,
 *  30 s (`BlockIndexReconcileInterval`), and each tick after takes 200 comments' blocks
 *  (`blockIndexItemBatch`) and 1,000 events (`blockIndexEventPage`, `docs/block_index_roll.go`)
 *  every 2 s while a batch is full: the 3,500 comments `conversation-large-seed.ts` writes by SQL
 *  are 18 ticks, 36 s, so about 66 s in all. The bound is more than four times that, for a loaded
 *  Job. */
const DRAIN_BOUND_MS = 300_000;

/** How long a seed waits for the block index's event cursor: the block index writes it on its
 *  first tick whose horizon has proven an event, and an idle server ticks every 30 s
 *  (`BlockIndexReconcileInterval`). The bound is two such ticks. */
const CURSOR_BOUND_MS = 60_000;

/** The copy's counts beside its floors (the file's head gives the census line). */
const COPY = {
  /** The questions, of which the first `FLOORS.waiting` are asked of the reader. */
  asks: FLOORS.waiting,
  /** The issue of INFRA whose size the copy takes. */
  census: "INFRA-3149",
  comments: 113,
  /** The documents beyond the three role documents, each `SMALL_DOCUMENT_BLOCKS` long. */
  documents: 66,
  files: 39,
  /** How the copy's text names the issue it copies: by its size, and never by its key. */
  label: "the issue with the most parts",
} as const;

/** The copy as the header's row reads it. */
export interface ScaleCopy {
  /** The issue of INFRA whose size the copy takes. */
  readonly census: string;
  readonly key: string;
}

/** One comment the SQL wrote, with the `seq` of its `comment.created` event. */
export interface WrittenComment {
  readonly id: string;
  readonly seq: number;
}

/** `count` requests, ten at a time, each answered in the order of its index. */
export async function tenAtATime<T>(
  count: number,
  send: (index: number) => Promise<T>
): Promise<T[]> {
  const answered: T[] = [];
  for (let start = 0; start < count; start += 10) {
    answered.push(
      ...(await Promise.all(
        Array.from({ length: Math.min(10, count - start) }, (_value, offset) =>
          send(start + offset)
        )
      ))
    );
  }
  return answered;
}

/** `count` requests, each sent once the one before it is answered, in the order of its index. */
async function oneAtATime<T>(count: number, send: (index: number) => Promise<T>): Promise<T[]> {
  const answered: T[] = [];
  for (let index = 0; index < count; index += 1) answered.push(await send(index));
  return answered;
}

/** A generated document of `blocks` paragraphs, each one block. */
function generatedDocument(number: number, blocks: number): string {
  const paragraphs = Array.from(
    { length: blocks },
    (_value, index) => `Paragraph ${index + 1} of record ${number} of the copy.`
  );
  return `${paragraphs.join("\n\n")}\n`;
}

/**
 * Comments of the issue `key` and their `comment.created` events, in one transaction (the file's
 * head says why by SQL, and `conversation-large-seed.ts` writes its comments the same way):
 * `inserts` are the common table expressions that insert the `count` comments, the last of them
 * `written`, which holds each comment's `id`, `author`, `body`, `reply_to`, `answers`, `ask_id`,
 * `turn` and `created_at`. The events take the issue's next `seq`s in the comments' order, and the
 * statement answers each comment with its event's `seq`, the oldest first. After its transaction
 * id and before its insert, the transaction moves `events_id_seq` past the block index's cursor,
 * so the events' ids are after it (the file's head says why).
 */
export async function writeCommentsWithEvents(
  key: string,
  count: number,
  inserts: string
): Promise<WrittenComment[]> {
  const issue = sqlLiteral(key);
  // `model.CommentEventPayload`'s fields of the comment `w` holds, as the release before the
  // block index marshals them (`commentAsThePreviousRelease`), and on a reply the thread's root,
  // as the comment route writes it (`thread_root_id`).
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
    `with ${inserts},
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

/**
 * The copy's comments through the API, as its writer and the planner session write them: the
 * writer's roots, the first alone, so it is the oldest, and the rest ten at a time, then the
 * floor's 60 replies by the planner session on that first one. Each write indexes its comment's
 * blocks in its own request, so the block index owes none of them. Fails unless the comments read
 * lists every one, 60 replies on the first.
 */
async function writeCommentsThroughApi(key: string): Promise<void> {
  const where = `the copy of ${COPY.census} (${key})`;
  const root = (index: number) => ({ body: `Comment ${index + 1} on the copy of ${COPY.label}.` });
  const first = await createComment(key, root(0));
  const roots = await tenAtATime(COPY.comments - FLOORS.replies - 1, (index) =>
    createComment(key, root(index + 1))
  );
  const replies = await tenAtATime(FLOORS.replies, (index) =>
    createComment(
      key,
      {
        body: `Reply ${index + 1} to the first comment on the copy of ${COPY.label}.`,
        reply_to: first.id,
      },
      asPlanner
    )
  );
  const written = [first, ...roots, ...replies].map((comment) => comment.id);
  const listed = await listComments(key);
  const ids = new Set(listed.map((comment) => comment.id));
  const missing = written.filter((id) => !ids.has(id)).length;
  const repliesListed = listed.filter((comment) => comment.reply_to === first.id).length;
  if (listed.length !== COPY.comments || missing > 0 || repliesListed !== FLOORS.replies) {
    throw new Error(
      `${where}: GET /api/v1/issues/${key}/comments lists ${listed.length} comments, ${missing} of the ${COPY.comments} written missing, and ${repliesListed} replies on the first, where ${FLOORS.replies} were written`
    );
  }
}

/** Writes the copy, and answers its key: the issue and its spec, its Verification document and
 *  its plan, then through the API its children, its other documents, its files, its questions,
 *  six of them asked of the reader, and its messages, each kind ten at a time and the kinds at
 *  once, then its comments (`writeCommentsThroughApi`). */
async function writeCopy(): Promise<string> {
  const copyOf = `the copy of ${COPY.label}`;
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument({ openQuestion: false, requirements: REQUIREMENTS, summary: true }),
    title: `A copy of the size of ${COPY.label}`,
  });
  const key = issue.key;
  await Promise.all([
    createIssueArtifact(key, {
      content: verificationDocument({
        checks: REQUIREMENTS,
        issueKey: key,
        requirements: REQUIREMENTS,
      }),
      name: "verification.md",
    }),
    createIssueArtifact(key, {
      content: planDocument({ issueKey: key, planTasks: REQUIREMENTS, requirements: REQUIREMENTS }),
      name: "plan.md",
    }),
  ]);
  // A create of a document or a file of this issue holds the issue's owner lock until it commits
  // (`requireOpenOwnerStatus`, packages/envoy/internal/dispatch/api/artifacts.go), so the server
  // runs them one after another however many are sent. Sent ten at once, the last waits behind
  // nine and, on a busy runner, past the 45 s a caller's write has for its locks and its document
  // work (`docs.WriteRequestBound`), which answers it 503 DOC_SERVICE_UNAVAILABLE. So each is sent
  // once the one before it is answered, and none beside the other writes below.
  await oneAtATime(COPY.documents, (index) =>
    createIssueArtifact(key, {
      content: generatedDocument(index + 1, SMALL_DOCUMENT_BLOCKS),
      name: `record-${String(index + 1).padStart(2, "0")}.md`,
    })
  );
  await oneAtATime(COPY.files, (index) =>
    uploadIssueFile(key, {
      bytes: FIGURE_BYTES,
      contentType: "image/png",
      name: `figure-${String(index + 1).padStart(2, "0")}.png`,
    })
  );
  await Promise.all([
    tenAtATime(FLOORS.children, (index) =>
      createIssue({
        force: true,
        parent: key,
        project: PROJECT,
        title: `Child ${index + 1} of ${copyOf}`,
      })
    ),
    tenAtATime(COPY.asks, async (index) => {
      const ask = await createAsk(
        key,
        { question: `Which way does part ${index + 1} of ${copyOf} go?` },
        asPlanner
      );
      if (index < FLOORS.waiting) await handAskOn(ask.id, SCALE_READER);
    }),
    tenAtATime(FLOORS.threads, (index) =>
      createMessage(key, { body: `Thread ${index + 1} a session opens on ${copyOf}.` }, asPlanner)
    ),
  ]);
  await writeCommentsThroughApi(key);
  return key;
}

/** Waits, reading every `DRAIN_POLL_MS` within `CURSOR_BOUND_MS`, until the server's block index
 *  has written its event cursor (`block_index_event_cursors`), and answers how long it took: the
 *  events a seed's comments write by SQL before it would start behind it (the file's head says
 *  why). */
export async function awaitBlockIndexCursor(): Promise<number> {
  const started = Date.now();
  for (;;) {
    const read = (await sql("select count(*) from block_index_event_cursors")).trim();
    if (!/^\d+$/u.test(read)) {
      throw new Error(`the block index's cursors read ${JSON.stringify(read)}, not a count`);
    }
    if (Number(read) > 0) return Date.now() - started;
    if (Date.now() - started > CURSOR_BOUND_MS) {
      throw new Error(
        `the block index wrote no event cursor ${CURSOR_BOUND_MS / 1000} s after the seed began, so the comments written by SQL would start behind it`
      );
    }
    await pause(DRAIN_POLL_MS);
  }
}

/** Waits, reading every `DRAIN_POLL_MS` within `DRAIN_BOUND_MS`, until the server's block index
 *  has taken in what a seed wrote on the issues `keys`: no document version owes its blocks, no
 *  comment of those issues owes its own (`comment_block_state.owed_at`), and every one of them
 *  names its node. Answers how long it took. */
export async function awaitBlockIndexDrained(keys: readonly string[]): Promise<number> {
  const issues = `array[${keys.map(sqlLiteral).join(", ")}]`;
  const started = Date.now();
  for (;;) {
    const read = await sql(`
      select (select count(*) from document_block_versions where version is null)
        || '|' || (select count(*) from comment_block_state s join comments c on c.id = s.comment_id
                   where c.issue_key = any(${issues}) and s.owed_at is not null)
        || '|' || (select count(*) from comments where issue_key = any(${issues}) and node_kind is null)
    `);
    const owed = read.split("|").map(Number);
    if (owed.length !== 3 || owed.some((count) => !Number.isInteger(count))) {
      throw new Error(`the block index's backlog read ${JSON.stringify(read)}, not three counts`);
    }
    if (owed.every((count) => count === 0)) return Date.now() - started;
    if (Date.now() - started > DRAIN_BOUND_MS) {
      throw new Error(
        `the block index has not taken in ${keys.join(", ")} ${DRAIN_BOUND_MS / 1000} s after they were written: ${owed[0]} document versions owe their blocks, ${owed[1]} comments owe theirs and ${owed[2]} name no node`
      );
    }
    await pause(DRAIN_POLL_MS);
  }
}

/** Fails, naming the count, unless the API reads the copy `key` as its counts and the floors size
 *  it: its documents, files, children, questions and the six of them that wait on the reader, and
 *  its messages. */
async function expectCopyWritten(key: string): Promise<void> {
  const where = `the copy of ${COPY.census} (${key})`;
  const [issue, asks, messageList] = await Promise.all([
    getIssue(key),
    listIssueAsks(key),
    listIssueMessages(key),
  ]);
  const artifacts = issue.artifacts ?? [];
  const documents = artifacts.filter((artifact) => artifact.kind === "doc").length;
  const files = artifacts.filter((artifact) => artifact.kind === "image").length;
  const wanted = ROLE_DOCUMENTS + COPY.documents;
  const children = (issue.children ?? []).length;
  if (documents !== wanted || files !== COPY.files || children !== FLOORS.children) {
    throw new Error(
      `${where}'s issue read lists ${documents} documents, ${files} files and ${children} children, where the seed wrote ${wanted}, ${COPY.files} and ${FLOORS.children}`
    );
  }
  const waiting = asks.filter((ask) => ask.waiting_on_person === SCALE_READER).length;
  const messages = messageList.length;
  if (asks.length !== COPY.asks || waiting !== FLOORS.waiting || messages !== FLOORS.threads) {
    throw new Error(
      `${where} reads ${asks.length} questions, ${waiting} of them waiting on ${SCALE_READER}, and ${messages} messages, where the seed wrote ${COPY.asks}, ${FLOORS.waiting} and ${FLOORS.threads}`
    );
  }
  console.log(
    `SCALE seed ${COPY.census} as ${key}: ${documents} documents, ${files} files, ${COPY.comments} comments (${FLOORS.replies} replies on one), ${asks.length} questions (${waiting} waiting on ${SCALE_READER}), ${messages} messages, ${children} children`
  );
}

/**
 * Writes the copy into a project of its own as a load of the issue page reads it
 * (the file's head says how), for the header's reading of its labels (the plan's g24, check
 * `c-header-labels`). It reads once that the block index owes the copy nothing
 * (`awaitBlockIndexDrained`) and every count back through the API (`expectCopyWritten`) before
 * the row's first load. The reader signed in as the copy's questions were asked of them
 * (`handAskOn`), and has read none of it.
 */
export async function seedLargestScaleCopy(): Promise<{
  readonly copy: ScaleCopy;
  readonly reader: string;
}> {
  await createProject({ key: PROJECT, name: "The largest issues" });
  const key = await writeCopy();
  const took = await awaitBlockIndexDrained([key]);
  console.log(
    `SCALE drain: the block index took in the copy of ${COPY.census} in ${took / 1000} s`
  );
  await expectCopyWritten(key);
  return { copy: { census: COPY.census, key }, reader: SCALE_READER };
}
