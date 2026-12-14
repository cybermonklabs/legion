/**
 * Use the real stack so writes outside the tab reach the open Inbox through its live feed.
 * Chromium's DOM records what the two live regions say, including any text they replace.
 * @stack real writes made outside the tab reach the open Inbox only through the server's live feed
 */

import {
  bulkSnoozeRefused,
  dismissRefused,
  INBOX_ARRIVAL_WORDS,
  INBOX_HELD_ANSWERED_ELSEWHERE,
  INBOX_HELD_LEFT,
  inboxHeldMovedText,
  MARK_ALL_REFUSED_TEXT,
  MARK_ALL_STOPPED_TEXT,
} from "../web/src/features/inbox/inbox-words";
import { INBOX_ARRIVAL_MAX_WAIT_MS } from "../web/src/features/inbox/useInboxAnnouncements";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { STOP_TRYING_LABEL } from "../web/src/features/writes/write-words";
import { answerAsk, createAsk, createComment, createIssue, createProject, resolveAsk } from "./api";
import { barAction, listTrigger, pickFromList } from "./filters";
import { askCard, inboxList, inboxRow, selectRow } from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId, seedCommentThread } from "./inbox-threads";
import { holdPosts, refusePosts, WRITE_REFUSED } from "./sends";
import { expect, type Page, test } from "./test";

const ARRIVALS = "sr-inbox-arrivals";
const HELD = "sr-inbox-held";
const REGIONS = [ARRIVALS, HELD];
const DISMISS_ROUTE = "**/api/v1/me/inbox/dismiss";
const READ_ROUTE = "**/api/v1/me/inbox/read";
const ANSWER = { expected_edited_at: null, selected: [], text: "Store the ledger." };

async function seedIssue() {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", title: "Ledger handover" });
}

function ask(issue: string, question: string) {
  return createAsk(issue, { question }, asSession());
}

function region(page: Page, id: string) {
  return page.locator(`[data-sr="${id}"]`);
}

async function alert(page: Page, id: string, words: string) {
  const line = region(page, id).and(page.getByRole("alert"));
  await expect(line).toBeVisible();
  await expect(line).toHaveText(words);
}

/** Start with a fresh log, not the last message already in the DOM. A new text node with the
 * same words is a new announcement. A removal without new words is not. */
async function recordSpeech(page: Page) {
  for (const id of REGIONS) {
    await expect(region(page, id)).toHaveAttribute("role", "status");
    await expect(region(page, id)).toHaveAttribute("aria-live", "polite");
  }
  const recording = await page.evaluateHandle((ids) => {
    const words: Record<string, string[]> = {};
    const observers = ids.map((id) => {
      const region = document.querySelector(`[data-sr="${id}"]`);
      if (region === null) throw new Error(`Missing live region ${id}`);
      const heard: string[] = [];
      words[id] = heard;
      const observer = new MutationObserver((records) => {
        for (const [index, record] of records.entries()) {
          const text =
            record.type === "characterData"
              ? (records.slice(index + 1).find((next) => next.target === record.target)?.oldValue ??
                record.target.textContent ??
                "")
              : Array.from(record.addedNodes, (node) => node.textContent).join("");
          if (text.trim() !== "") heard.push(text);
        }
      });
      observer.observe(region, {
        characterData: true,
        characterDataOldValue: true,
        childList: true,
        subtree: true,
      });
      return observer;
    });
    return {
      stop: () => {
        for (const observer of observers) observer.disconnect();
      },
      words,
    };
  }, REGIONS);
  return {
    expectWords: async (arrivals: string[], held: string[]) => {
      try {
        await expect
          .poll(() => recording.evaluate(({ words }) => words))
          .toEqual({
            [ARRIVALS]: arrivals,
            [HELD]: held,
          });
      } finally {
        await recording.evaluate(({ stop }) => stop());
        await recording.dispose();
      }
    },
  };
}

async function openAsk(page: Page, id: string) {
  const card = await askCard(page, id);
  await card.getByRole("textbox", { name: "Your answer" }).focus();
  await page.mouse.move(0, 0);
}

test.use({ viewport: { height: 720, width: 1280 } });

// SLOW(>=2s): Five asks, two more writes and the Inbox refresh after each change.
test("[sr-inbox-arrivals] [sr-inbox-held] sums arrivals above the open ask and speaks only its own move", async ({
  page,
}) => {
  const issue = await seedIssue();
  const below = await ask(issue.key, "Keep the old ledger?");
  const held = await ask(issue.key, "Count outstanding leases?");
  const above = await ask(issue.key, "Start the handover?");
  await page.clock.install();
  await page.goto("/?group=waiting-on");
  const rows = inboxList(page).getByRole("listitem").and(page.locator("[data-inbox-row]"));
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", above.id);
  await expect(rows.nth(1)).toHaveAttribute("data-inbox-row", held.id);
  await expect(rows.nth(2)).toHaveAttribute("data-inbox-row", below.id);
  await openAsk(page, held.id);
  await expect(inboxRow(page, held.id)).toHaveAttribute("data-inbox-section", "human");

  const arrivals = await recordSpeech(page);
  const first = await ask(issue.key, "Store each lease?");
  const second = await ask(issue.key, "Audit the mirror?");
  await expect(rows).toHaveCount(5);
  await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", second.id);
  await expect(rows.nth(1)).toHaveAttribute("data-inbox-row", first.id);
  await expect(rows.nth(3)).toHaveAttribute("data-inbox-selected", "true");
  await page.clock.fastForward(INBOX_ARRIVAL_MAX_WAIT_MS);
  await arrivals.expectWords([INBOX_ARRIVAL_WORDS.asks(2)], []);

  const unrelated = await recordSpeech(page);
  await answerAsk(above.id, ANSWER, { login: "bob" });
  await expect(inboxRow(page, above.id)).toHaveCount(0);
  await expect(inboxRow(page, held.id)).toHaveAttribute("data-inbox-selected", "true");
  await page.clock.fastForward(INBOX_ARRIVAL_MAX_WAIT_MS);
  await unrelated.expectWords([], []);

  const move = await recordSpeech(page);
  await createComment(
    issue.key,
    { ask_id: held.id, body: "Checking the leases.", turn: "agent" },
    asSession()
  );
  const band = "Waiting on agents";
  await expect(
    inboxList(page).getByRole("button", { exact: true, name: `${band} (1)` })
  ).toBeVisible();
  await expect(inboxRow(page, held.id)).toHaveAttribute("data-inbox-section", "agent");
  await move.expectWords([], [inboxHeldMovedText(band)]);
});

// SLOW(>=2s): Open two asks and wait for the live feed to deliver each answer.
test("[sr-inbox-held] an answer by either login outside the tab is spoken", async ({ page }) => {
  const issue = await seedIssue();
  const first = await ask(issue.key, "Use a mirror?");
  const second = await ask(issue.key, "Keep the receipt?");
  await page.goto("/");
  for (const [target, login] of [
    [first, "bob"],
    [second, "alice"],
  ] as const) {
    await openAsk(page, target.id);
    const speech = await recordSpeech(page);
    await answerAsk(target.id, ANSWER, { login });
    await speech.expectWords([], [INBOX_HELD_ANSWERED_ELSEWHERE]);
  }
});

// SLOW(>=2s): Open the Inbox at two widths and wait for each resolve to reach the page.
test("[sr-inbox-held] a resolve says the item left in both Inbox layouts", async ({ page }) => {
  const issue = await seedIssue();
  for (const viewport of [
    { height: 720, width: 1280 },
    { height: 800, width: 1100 },
  ]) {
    const target = await ask(issue.key, `Keep a copy at ${viewport.width}?`);
    await page.setViewportSize(viewport);
    await page.goto("/");
    await openAsk(page, target.id);
    const speech = await recordSpeech(page);
    await resolveAsk(target.id, { kind: "resolved", reason: "The handover is done." }, asSession());
    await speech.expectWords([], [INBOX_HELD_LEFT]);
  }
});

// SLOW(>=2s): Seed an unread thread and two asks, then wait for four write outcomes.
test("[sr-inbox-dismiss-refused] [sr-inbox-mark-all-refused] [sr-inbox-mark-all-stopped] [sr-inbox-bulk-snooze-refused] Inbox write failures speak in their own alerts", async ({
  page,
}) => {
  const issue = await seedIssue();
  const first = await ask(issue.key, "Keep the receipt?");
  const second = await ask(issue.key, "Store the handover?");
  const thread = replyRowId(
    await seedCommentThread(issue.key, "Lease question", "A lease lasts an hour.")
  );
  await page.clock.install();
  await holdReadMarks(page);
  await page.goto("/");
  await selectRow(page, thread);
  const refuseDismiss = await refusePosts(page, DISMISS_ROUTE);
  await page.locator(`[data-inbox-dismiss="${thread}"]`).first().click();
  refuseDismiss();
  await alert(page, "sr-inbox-dismiss-refused", dismissRefused(1, WRITE_REFUSED.error));

  const refuseMark = await refusePosts(page, READ_ROUTE);
  await (await barAction(page, "Mark all read")).click();
  refuseMark();
  await alert(page, "sr-inbox-mark-all-refused", MARK_ALL_REFUSED_TEXT);
  await page.unroute(READ_ROUTE);

  await page.route("**/api/v1/me/asks/*/snooze", (route) => {
    if (route.request().method() !== "PUT") return route.fallback();
    return route.fulfill({
      json: { code: WRITE_REFUSED.code, error: WRITE_REFUSED.error },
      status: WRITE_REFUSED.status,
    });
  });
  for (const target of [first, second])
    await inboxRow(page, target.id).getByRole("checkbox").check();
  const bulk = page.getByRole("toolbar", { name: "Selected rows" });
  await pickFromList(listTrigger(bulk, "Snooze selected asks"), "Tomorrow");
  await alert(page, "sr-inbox-bulk-snooze-refused", bulkSnoozeRefused(2, 2, WRITE_REFUSED.error));
  await bulk.getByRole("button", { name: "Clear selection" }).click();

  // Stop lets an attempt in flight finish. When the row releases one, give it no verdict.
  await page.route(READ_ROUTE, (route) =>
    route.request().method() === "POST" ? route.abort("failed") : route.fallback()
  );
  const held = await holdPosts(page, READ_ROUTE);
  try {
    await (await barAction(page, "Mark all read")).click();
    await expect.poll(held.posts).toBe(1);
    await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
    await page.getByRole("button", { exact: true, name: STOP_TRYING_LABEL }).click();
    held.release();
    await held.settled();
    await alert(page, "sr-inbox-mark-all-stopped", MARK_ALL_STOPPED_TEXT);
  } finally {
    held.release();
    await page.unroute(READ_ROUTE);
  }
});
