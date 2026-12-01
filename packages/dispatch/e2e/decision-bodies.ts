// A decision block (`:::ask`) written into a text body draws a decision card nobody can answer
// where it stands, so the server refuses every body that holds one: 400 DECISION_BLOCK_IN_BODY
// on a comment, a reply, a message and a broadcast alike (INFRA-1201). A browser row that has
// to read such a card therefore writes the body straight into Postgres, the way a bulk thread
// is seeded (`e2e/inbox-threads.ts`): into `comments` and `messages`, never into an index table.
// The triggers of migrations 0142 to 0144 owe the row its block index themselves, and the card
// is drawn from the body's Markdown by the read-only engine, so no caller here writes an index
// row.
//
// Each post is written with its creating event, in the same statement, as the server writes it
// (`creatingEvent`). A read of a list that changes while it is read stands its later pages at
// one instant (`web/src/api/whole-list.ts`), and the server keeps a comment or a message at that
// instant only where its creating event stands at or before it (`asof/shadows_posts.go`,
// `commentsShadow` and `messagesShadow`): a row seeded with no event counts at the present and
// at no instant, so the first page and the later pages of such a read count different totals and
// the read never settles (INFRA-4771).
import { expect, type Locator } from "@playwright/test";

import type { Actor } from "../web/src/api/types";
import { authorLiteral } from "./inbox-threads";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

/** The one line the card draws under a decision block a reader meets in a body. */
export const TEXT_ONLY_LINE =
  "This question is text: it must be opened as an ask before anyone can answer it.";

/** A uuid column's value, or SQL null where the row carries none. */
function uuidLiteral(id: string | undefined): string {
  return id === undefined ? "null" : `${sqlLiteral(id)}::uuid`;
}

/** A `timestamptz` column as the payload of an event spells a time: UTC, in microseconds
 *  (`created_at` of `model.CommentEventPayload`), as `e2e/scale-seed.ts` writes it. */
function payloadTime(column: string): string {
  return `to_char(${column} at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`;
}

/**
 * The two CTEs that follow a post's `seeded` CTE and write its creating event, as
 * `events/broker.go`'s `QueueAppendWithLogins` writes an event of an issue.
 *
 * `seeded` is the post's `insert ... returning`, holding at least its `author` and `created_at`,
 * and `payload` an SQL expression over it: the post as the server's write leaves it
 * (`model.CommentEventPayload`, `model.MessageEventPayload`), its body whole, since a seeded body
 * is far inside the `DISPATCH_EVENT_BODY_MAX` units an event carries whole (`model.EventBody`).
 * It leaves out `thread_logins` and `ask_sessions`, which only the routing of a notified event
 * reads.
 *
 * `bumped` takes the issue's next `seq` and moves the issue row on to the event, as the server's
 * insert does: `last_seq`, the pair `last_event_at` and `last_event_at_seq`, and `updated_at`.
 * Its row lock orders this write against the server's own appends on the issue, which lock the
 * same row before they read `last_seq`. `logged` inserts the event with the post's author as its
 * actor and `created_at` the transaction's `now()`, the clock the server's event takes: at or
 * before the row's own, which is a message's `now()` and a comment's `clock_timestamp()`
 * (migration 0065). It is written with `notify` false and published at once, as
 * `e2e/scale-seed.ts` writes its events: a notified event reaches the outbox, which would route
 * the post to the sessions of the issue, and a seed asked for no delivery.
 */
function creatingEvent(issueKey: string, type: string, payload: string): string {
  const issue = sqlLiteral(issueKey);
  return `
    bumped as (
      update issues
      set last_seq = last_seq + 1, last_event_at = now(), last_event_at_seq = last_seq + 1,
          updated_at = greatest(updated_at, now())
      where key = ${issue}
      returning last_seq as seq
    ),
    logged as (
      insert into events (issue_key, seq, type, actor, payload, notify, published_at)
      select ${issue}, bumped.seq, ${sqlLiteral(type)}, seeded.author, ${payload}, false, now()
      from seeded cross join bumped
    )`;
}

/**
 * One comment on `issueKey` by `author` whose `body` holds a decision block, written as one
 * `insert into comments` with its `comment.created` event (`creatingEvent`), and the new
 * comment's id, which a row opens its thread by.
 *
 * `replyTo` is the head of the thread the comment hangs under, as the server stores it, and
 * `askId` the ask whose thread it sits in. A reply under an open ask records whose turn it is
 * as a write through the API would (`askReplyTurn`, `api/comment_create.go`): a human's reply
 * hands the turn to the agent, an agent's hands it back. The event says the same of the thread
 * as the server's does (`commentEventThread`): `thread_root_id` of a reply to a comment, and
 * the ask's question, its state and, while it is open, whom it waits on, of a reply under an
 * ask.
 */
export async function seedDecisionBody({
  askId,
  author,
  body,
  issueKey,
  replyTo,
}: {
  askId?: string;
  author: Actor;
  body: string;
  issueKey: string;
  replyTo?: string;
}): Promise<string> {
  const turn =
    askId === undefined ? "null" : sqlLiteral(author.kind === "user" ? "agent" : "human");
  const payload = `jsonb_build_object(
      'id', seeded.id::text, 'issue_key', ${sqlLiteral(issueKey)}, 'artifact_id', null,
      'author', seeded.author, 'body', seeded.body, 'anchor', null,
      'reply_to', seeded.reply_to::text, 'answers', null, 'ask_id', seeded.ask_id::text,
      'turn', seeded.turn, 'resolved', false, 'resolved_by', null, 'resolved_at', null,
      'edited_at', null, 'deleted_at', null, 'deleted_by', null, 'suggestion', null,
      'created_at', ${payloadTime("seeded.created_at")}, 'mentions', '[]'::jsonb,
      'deliveries', '[]'::jsonb, 'reply_block', null, 'artifact_name', '', 'suppress_route', false
    ) || case when seeded.reply_to is null then '{}'::jsonb
              else jsonb_build_object('thread_root_id', seeded.reply_to::text) end
    || coalesce((
      select jsonb_build_object('ask_question', a.question, 'ask_state', a.state)
             || case when a.state = 'open' then jsonb_build_object('ask_waiting_on', seeded.turn)
                     else '{}'::jsonb end
      from asks a
      where a.id = seeded.ask_id), '{}'::jsonb)`;
  // The insert stands in a CTE the statement selects from: psql prints an `INSERT 0 1` status
  // line under the rows an `insert ... returning` answers with, and a `select` is the id alone.
  const seeded = await sql(`
    with seeded as (
      insert into comments (issue_key, author, body, ask_id, reply_to, turn)
      values (${sqlLiteral(issueKey)}, ${authorLiteral(author)}, ${sqlLiteral(body)},
              ${uuidLiteral(askId)}, ${uuidLiteral(replyTo)}, ${turn})
      returning id, author, body, ask_id, reply_to, turn, created_at
    ),
    ${creatingEvent(issueKey, "comment.created", payload)}
    select id from seeded
  `);
  return seeded.trim();
}

/**
 * One message on `issueKey` by `author` whose `body` holds a decision block, written as one
 * `insert into messages` with its `message.created` event (`creatingEvent`), and the new
 * message's id, which the Conversation draws its turn by (`data-turn="message:<id>"`). It is a
 * root message of the issue, as a message written through the API with no target and no
 * `in_reply_to` is.
 */
export async function seedDecisionMessage({
  author,
  body,
  issueKey,
}: {
  author: Actor;
  body: string;
  issueKey: string;
}): Promise<string> {
  const payload = `jsonb_build_object(
      'id', seeded.id::text, 'issue_key', ${sqlLiteral(issueKey)}, 'author', seeded.author,
      'body', seeded.body, 'target', null, 'in_reply_to', null, 'broadcast_id', null,
      'created_at', ${payloadTime("seeded.created_at")}, 'edited_at', null, 'deleted_at', null,
      'deleted_by', null, 'deliveries', '[]'::jsonb, 'reply_block', null
    )`;
  const seeded = await sql(`
    with seeded as (
      insert into messages (issue_key, author, body)
      values (${sqlLiteral(issueKey)}, ${authorLiteral(author)}, ${sqlLiteral(body)})
      returning id, author, body, created_at
    ),
    ${creatingEvent(issueKey, "message.created", payload)}
    select id from seeded
  `);
  return seeded.trim();
}

/**
 * Requires `scope` to draw exactly `count` decision cards and each of them to carry the one
 * line a card in a body draws, once, and nothing a reader could answer it with: no option
 * control and no Answer button. A row that finds no card fails on the count.
 */
export async function expectTextOnlyDecisions(scope: Locator, count: number): Promise<void> {
  const cards = scope.locator('section[data-proof-block-type="ask"]');
  await expect(cards).toHaveCount(count);
  for (let index = 0; index < count; index += 1) {
    const card = cards.nth(index);
    const line = card.locator("[data-dispatch-ask-text-only]");
    await expect(line).toHaveCount(1);
    await expect(line).toHaveText(TEXT_ONLY_LINE);
    await expect(card.getByRole("radio")).toHaveCount(0);
    await expect(card.getByRole("checkbox")).toHaveCount(0);
    await expect(card.getByRole("button", { exact: true, name: "Answer" })).toHaveCount(0);
  }
}
