// A decision block (`:::ask`) written into a text body draws a decision card nobody can answer
// where it stands, so the server refuses every body that holds one: 400 DECISION_BLOCK_IN_BODY
// on a comment, a reply, a message and a broadcast alike (INFRA-1201). A browser row that has
// to read such a card therefore has the server's seed hooks write the body (`seedComments` and
// `seedMessages`, `e2e/api.ts`), the way a bulk thread is seeded (`e2e/inbox-threads.ts`): a row
// into `comments` and `messages`, never into an index table. The triggers of migrations 0142 to
// 0144 owe the row its block index themselves, and the card is drawn from the body's Markdown by
// the read-only engine, so no caller here writes an index row.
import { expect, type Locator } from "@playwright/test";

import type { Actor } from "../web/src/api/types";
import { seedComments, seedMessages } from "./api";

/** The one line the card draws under a decision block a reader meets in a body. */
export const TEXT_ONLY_LINE =
  "This question is text: it must be opened as an ask before anyone can answer it.";

/**
 * One comment on `issueKey` by `author` whose `body` holds a decision block, written by the
 * comments seed hook as one row, and the new comment's id, which a row opens its thread by.
 *
 * `replyTo` is the head of the thread the comment hangs under, as the server stores it, and
 * `askId` the ask whose thread it sits in. A reply under an open ask records whose turn it is
 * as a write through the API would (`askReplyTurn`, `api/comment_create.go`): a human's reply
 * hands the turn to the agent, an agent's hands it back.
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
  const seeded = await seedComments({
    comment: {
      ask_id: askId,
      author: { id: author.id, kind: author.kind },
      body,
      issue_key: issueKey,
      reply_to: replyTo,
    },
  });
  if (seeded.id === undefined) {
    throw new Error("the comments seed hook answered no id for the comment it wrote");
  }
  return seeded.id;
}

/**
 * One message on `issueKey` by `author` whose `body` holds a decision block, written by the
 * messages seed hook as one row, and the new message's id, which the Conversation draws its turn
 * by (`data-turn="message:<id>"`). It is a root message of the issue, as a message written
 * through the API with no target and no `in_reply_to` is.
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
  const seeded = await seedMessages({
    message: { author: { id: author.id, kind: author.kind }, body, issue_key: issueKey },
  });
  if (seeded.id === undefined) {
    throw new Error("the messages seed hook answered no id for the message it wrote");
  }
  return seeded.id;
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
