import { expect, type Locator, type Page } from "@playwright/test";
import type { InboxRow } from "../web/src/api/types";
import { compareTimestamps } from "../web/src/lib/timestamps";

import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getInbox,
  listComments,
  markThreadRead,
} from "./api";
import { hidePhoneOptions } from "./inbox-filter";
import { inboxPane } from "./inbox-pane";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { chooseView } from "./inbox-view";
import { clickWithRendererDiagnosis, settledState, standingValue } from "./settled";
export const ROOT = "How far back does a replay go?";
export const REPLIES = [1, 2, 3, 4, 5, 6].map((place) => `Reply ${place} about the replay budget.`);
export const DECISION_BLOCK = "replay-window";
export const DECISION_QUESTION = "Which window does the mirror replay?";
export const decisionSpec = [
  "# Replay window",
  "",
  "The mirror replays the ledger on a cold start.",
  "",
  `:::ask{#${DECISION_BLOCK} urgency="med" multiple="false" state="open"}`,
  DECISION_QUESTION,
  "",
  "- The last hour",
  "- The last day",
  ":::",
  "",
].join("\n");

async function indexedRow(match: (row: InboxRow) => boolean): Promise<InboxRow> {
  await expect.poll(async () => (await getInbox()).some(match)).toBe(true);
  const row = (await getInbox()).find(match);
  if (row === undefined) throw new Error("the seeded question left the Inbox before it was read");
  return row;
}

export interface Seeded {
  readonly askId: string;
  readonly askIssue: string;
  readonly blockAsk: string;
  readonly blockIssue: string;
  readonly comment: string;
  readonly commentIssue: string;
}

export async function seedThreads(replies: readonly string[] = REPLIES): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });

  const commentIssue = await createIssue({
    project: "CORE",
    spec: "# Replay budget\n\nThe mirror replays the ledger on a cold start.\n",
    title: "Replay budget",
  });
  const comment = await createComment(commentIssue.key, {
    anchor: { artifact: "spec", quote: "replays the ledger" },
    body: ROOT,
  });
  for (const body of replies) {
    await createComment(commentIssue.key, { body, reply_to: comment.id }, asSession());
  }

  const askIssue = await createIssue({ project: "CORE", title: "Lease handover" });
  const ask = await createAsk(
    askIssue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the lease handover?" },
    asSession()
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
  for (const body of replies) {
    await createComment(askIssue.key, { ask_id: ask.id, body }, asSession());
  }

  const blockIssue = await createIssue({
    force: true,
    project: "CORE",
    spec: decisionSpec,
    title: "Replay window",
  });
  const block = await indexedRow((row) => row.block_id === DECISION_BLOCK);
  await answerAsk(block.id, { expected_edited_at: null, selected: ["The last hour"] });
  for (const body of replies) {
    await createComment(blockIssue.key, { ask_id: block.id, body }, asSession());
  }

  return {
    askId: ask.id,
    askIssue: askIssue.key,
    blockAsk: block.id,
    blockIssue: blockIssue.key,
    comment: comment.id,
    commentIssue: commentIssue.key,
  };
}

export async function readThrough(issueKey: string, root: string, through: number): Promise<void> {
  const replies = (await listComments(issueKey))
    .filter((comment) => comment.reply_to === root)
    .sort((left, right) => compareTimestamps(left.created_at, right.created_at));
  await markThreadRead(root, replies[through - 1]?.created_at ?? "");
}

export async function readAskThrough(
  issueKey: string,
  askId: string,
  through: number
): Promise<void> {
  const replies = (await listComments(issueKey)).sort((left, right) =>
    compareTimestamps(left.created_at, right.created_at)
  );
  await markThreadRead(askId, replies[through - 1]?.created_at ?? "");
}

type Measure = "document" | "top";

async function orderBy(items: Record<string, Locator>, measure: Measure): Promise<string[]> {
  const parts = Object.entries(items);
  for (const [, locator] of parts) {
    await expect(locator.first()).toBeVisible();
  }
  const page = parts[0]?.[1].page();
  if (page === undefined) return [];
  const places = await standingValue("a part", async () => {
    const taken = await Promise.allSettled(
      parts.map(([, locator]) => locator.first().elementHandle())
    );
    try {
      const nodes = taken.map((result) => {
        if (result.status === "rejected") throw result.reason;
        return result.value;
      });
      return await page.evaluate(
        ({ by, elements }) => {
          if (!elements.every((element) => element.getClientRects().length > 0)) return null;
          if (by === "top") return elements.map((element) => element.getBoundingClientRect().y);
          return elements.map(
            (element) =>
              elements.filter(
                (other) =>
                  (other.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
              ).length
          );
        },
        { by: measure, elements: nodes }
      );
    } finally {
      await Promise.all(
        taken.map((result) => (result.status === "fulfilled" ? result.value.dispose() : undefined))
      );
    }
  });
  return parts
    .map(([name], index): [string, number] => {
      const place = places[index];
      if (typeof place !== "number") {
        throw new Error(`a part never stood on the page for one read: no ${measure} for ${name}`);
      }
      return [name, place];
    })
    .sort((left, right) => left[1] - right[1])
    .map(([name]) => name);
}

export function verticalOrder(items: Record<string, Locator>): Promise<string[]> {
  return orderBy(items, "top");
}

export function documentOrder(items: Record<string, Locator>): Promise<string[]> {
  return orderBy(items, "document");
}

export function collapsedParts(
  scope: Locator,
  folded: number,
  box: Locator
): Record<string, Locator> {
  return {
    box,
    fold: scope.getByRole("button", {
      name: `Show ${folded} earlier ${folded === 1 ? "reply" : "replies"}`,
    }),
    root: scope.getByText(ROOT).first(),
    "reply-5": scope.getByText(REPLIES[4] ?? "").first(),
    "reply-6": scope.getByText(REPLIES[5] ?? "").first(),
  };
}

export function foldParts(scope: Locator, folded: number): Record<string, Locator> {
  return {
    box: scope.getByRole("textbox", { name: "Reply" }),
    fold: scope.getByRole("button", {
      name: `Show ${folded} earlier ${folded === 1 ? "reply" : "replies"}`,
    }),
    "reply-5": scope.getByText(REPLIES[4] ?? "").first(),
    "reply-6": scope.getByText(REPLIES[5] ?? "").first(),
  };
}

export async function expand(card: Locator): Promise<void> {
  const replies = card.getByRole("list", { name: "Replies" });
  const collapsed = card.locator('button[aria-expanded="false"]').first();
  const shown = await settledState("the thread card", [
    ["collapsed", collapsed],
    ["open", replies],
  ]);
  if (shown === "collapsed") await clickWithRendererDiagnosis("the thread card", collapsed);
  await expect(replies).toHaveCount(1);
}

export async function setThreadOrder(page: Page, value: "newest" | "oldest"): Promise<void> {
  if (!page.url().endsWith("/")) await page.goto("/");
  await chooseView(page, "Thread order", value);
  await page.getByRole("button", { exact: true, name: "View" }).click();
  await expect(page.getByRole("dialog", { name: "View" })).toHaveCount(0);
  await hidePhoneOptions(page);
}

export async function openInPane(page: Page, id: string): Promise<Locator> {
  const row = page.locator(`[data-inbox-row="${id}"]`);
  await expect(row).toBeVisible();
  await row.locator("time").first().click();
  await expect(row).toHaveAttribute("data-inbox-selected", "true");
  const body = inboxPane(page).locator("[data-inbox-thread-body]");
  await expect(body).toBeVisible();
  return body;
}

export const FOLD_ORDERS = [
  ["oldest", ["fold", "reply-5", "reply-6", "box"]],
  ["newest", ["box", "reply-6", "reply-5", "fold"]],
] as const;
