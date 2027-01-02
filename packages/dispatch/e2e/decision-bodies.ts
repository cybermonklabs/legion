import { expect, type Locator } from "@playwright/test";

import type { Actor } from "../web/src/api/types";
import { insertItems } from "./hand-written-rows";
import { authorLiteral } from "./inbox-threads";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

export const TEXT_ONLY_LINE =
  "This question is text: it must be opened as an ask before anyone can answer it.";

function uuidLiteral(id: string | undefined): string {
  return id === undefined ? "null" : `${sqlLiteral(id)}::uuid`;
}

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
  const seeded = await insertItems(`
    with seeded as (
      insert into comments (issue_key, author, body, ask_id, reply_to, turn)
      values (${sqlLiteral(issueKey)}, ${authorLiteral(author)}, ${sqlLiteral(body)},
              ${uuidLiteral(askId)}, ${uuidLiteral(replyTo)}, ${turn})
      returning id
    )
    select id from seeded
  `);
  return seeded.trim();
}

export async function seedDecisionMessage({
  author,
  body,
  issueKey,
}: {
  author: Actor;
  body: string;
  issueKey: string;
}): Promise<string> {
  const seeded = await sql(`
    with seeded as (
      insert into comments (issue_key, author, body, moved)
      values (${sqlLiteral(issueKey)}, ${authorLiteral(author)}, ${sqlLiteral(body)}, true)
      returning id
    )
    select id from seeded
  `);
  return seeded.trim();
}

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
