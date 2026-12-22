/*
 * The SQL comment writer and block-index waits that `conversation-large-seed.ts` and
 * `doc-links-seed.ts` write their thousands of comments with (`writeCommentsWithEvents`,
 * `awaitBlockIndexCursor`, `awaitBlockIndexDrained`), and `tenAtATime`, which sends a run of
 * requests ten at a time.
 *
 * Why the seeds write their comments by SQL: thousands of comments through the API at about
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

import { pause } from "./issue-layout-seed-support";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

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
