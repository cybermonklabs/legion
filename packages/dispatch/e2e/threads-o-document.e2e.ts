/** @stack real
 *  Where `o` takes the reader from a row of an issue's Threads tab and of the Inbox is the
 *  server's: its thread reads, the issue's documents and the text of the document itself. */

import { setTimeout as sleep } from "node:timers/promises";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  patchIssue,
} from "./api";
import { documentEditor, indexedBlockAsk, markSpan } from "./editor";
import { nextFrames } from "./frames";
import { holdRequests } from "./held-press";
import { selectedRow } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { decisionBlock } from "./inbox-reading-pane";
import { asSession, replyRowId, seedMessageThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";

interface PageUnderTest {
  readonly name: string;
  readonly threads: (key: string) => string;
}

const PAGES: readonly PageUnderTest[] = [
  {
    name: "the issue page",
    threads: (key) => `${buildIssuePath({ key, kind: "threads" })}?threads=1`,
  },
];

const FAR = "far-decision";
const SECOND = "second-decision";
const PLAN = "plan-decision";
const FAR_QUESTION = "Which region goes first?";
const SECOND_QUESTION = "Which day does the rollout start?";
const PLAN_QUESTION = "Who signs the plan off?";
const FIRST_QUOTE = "names the rollout window";
const SECOND_QUOTE = "names the rollback plan";
const FIRST_COMMENT = "Keep the rollout window to one hour.";
const SECOND_COMMENT = "Write the rollback plan down before Monday.";
const QUESTION = "Should the rollout pause over the weekend?";
const MESSAGE = "The staging run finished clean.";
const PLAN_WORDS = "Paragraph 12 of the plan";
const DRAFT = "Half a reply";

function paragraphs(document: string, from: number, count: number): string[] {
  return Array.from({ length: count }, (_, index) => [
    `Paragraph ${from + index} of the ${document} says what the rollout needs at step ${from + index}, in words long enough to fill a line or two of the page.`,
    "",
  ]).flat();
}

const SPEC = [
  "# The rollout",
  "",
  ...paragraphs("spec", 1, 40),
  ...decisionBlock(FAR, FAR_QUESTION, ["The east", "The west"]),
  ...paragraphs("spec", 41, 30),
  ...decisionBlock(SECOND, SECOND_QUESTION, ["Monday", "Tuesday"]),
  ...paragraphs("spec", 71, 20),
].join("\n");

const PLAN_TEXT = [
  "# The plan",
  "",
  ...paragraphs("plan", 1, 30),
  ...decisionBlock(PLAN, PLAN_QUESTION, ["The lead", "The board"]),
  ...paragraphs("plan", 31, 20),
  `The first quoted sentence ${FIRST_QUOTE}.`,
  "",
  ...paragraphs("plan", 51, 25),
  `The second quoted sentence ${SECOND_QUOTE}.`,
  "",
  ...paragraphs("plan", 76, 20),
].join("\n");

interface Seeded {
  readonly far: string;
  readonly first: string;
  readonly key: string;
  readonly later: string;
  readonly laterMark: string;
  readonly message: string;
  readonly plan: string;
  readonly planId: string;
  readonly planSlug: string;
  readonly question: string;
  readonly second: string;
  readonly specId: string;
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "ODOC", name: "Open documents" });
  const issue = await createIssue({ project: "ODOC", spec: SPEC, title: "Roll the mirror out" });
  await patchIssue(issue.key, { assignee: "alice" });
  const { artifact: plan } = await createIssueArtifact(issue.key, {
    content: PLAN_TEXT,
    name: "plan.md",
  });
  const [far, second, planDecision] = await Promise.all(
    [FAR, SECOND, PLAN].map((block) => indexedBlockAsk(issue.key, block))
  );
  const first = await createComment(issue.key, {
    anchor: { artifact: plan.slug, quote: FIRST_QUOTE },
    body: FIRST_COMMENT,
  });
  const later = await createComment(issue.key, {
    anchor: { artifact: plan.slug, quote: SECOND_QUOTE },
    body: SECOND_COMMENT,
  });
  const laterMark = later.anchor?.mark_id;
  if (laterMark === undefined) throw new Error("the second comment on a quote holds no mark");
  const question = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: QUESTION },
    asSession()
  );
  const message = await seedMessageThread(issue.key, MESSAGE, "And the digest matches.");
  const specId = issue.primary_artifact_id;
  if (specId === undefined || specId === null) throw new Error("the issue holds no spec");
  return {
    far: far.id,
    first: first.id,
    key: issue.key,
    later: later.id,
    laterMark,
    message,
    plan: planDecision.id,
    planId: plan.id,
    planSlug: plan.slug,
    question: question.id,
    second: second.id,
    specId,
  };
}

const LIST = "#issue-threads-panel [data-issue-threads-list]";
const PANE = "#issue-threads-panel [data-testid='inbox-pane']";
const REPLY_BOX = ":is([data-inbox-thread-body], [data-held-foot]) textarea";

function threadsRow(page: Page, rowId: string): Locator {
  return page.locator(`${LIST} [data-inbox-row="${rowId}"]`);
}

function threadsPane(page: Page): Locator {
  return page.locator(PANE);
}

function block(page: Page, id: string): Locator {
  return documentEditor(page).locator(`[data-block-id="${id}"]`).first();
}

function addressOf(page: Page): string {
  const url = new URL(page.url());
  return `${url.pathname}${url.search}${url.hash}`;
}

async function expectAt(page: Page, address: string, why: string): Promise<void> {
  await expect.poll(() => addressOf(page), { message: why }).toBe(address);
}

async function expectLandedAt(page: Page, place: string, why: string): Promise<void> {
  await expect
    .poll(
      () => {
        const url = new URL(page.url());
        return `${url.pathname}${url.hash}`;
      },
      { message: why }
    )
    .toBe(place);
}

async function focusOn(page: Page, rowId: string): Promise<void> {
  const row = threadsRow(page, rowId);
  await expect(row).toBeVisible();
  for (const step of ["j", "k"]) {
    for (let press = 0; press < 30; press += 1) {
      if (await row.evaluate((element) => element === document.activeElement)) return;
      await page.keyboard.press(step);
      await nextFrames(page);
    }
  }
  await expect(row, `j and k never reached the row ${rowId}`).toBeFocused();
}

async function whereIs(target: Locator): Promise<string> {
  if ((await target.count()) === 0) return "not drawn";
  return target.evaluate((element) => {
    const box = element.getBoundingClientRect();
    if (box.height === 0 || box.width === 0) return "drawn with no size";
    if (box.top < 0 || box.top >= window.innerHeight - 4) {
      return `outside the window: its top at ${Math.round(box.top)} px of ${window.innerHeight}`;
    }
    const x = box.left + Math.min(24, box.width / 2);
    const y = box.top + Math.min(8, box.height / 2);
    const hit = document.elementFromPoint(x, y);
    if (hit === null) return `under nothing at ${Math.round(y)} px`;
    const inText = hit.contains(element) && hit.closest("[aria-label='Document editor']") !== null;
    if (element.contains(hit) || inText) return "in view";
    const owner = hit.closest("[aria-label], [data-testid], [role], header, nav, footer");
    const ownerName =
      owner === null
        ? "the page"
        : (owner.getAttribute("aria-label") ??
          owner.getAttribute("data-testid") ??
          owner.getAttribute("role") ??
          owner.tagName.toLowerCase());
    const words = (hit.textContent ?? "").trim().slice(0, 40);
    return `under ${hit.tagName.toLowerCase()} "${words}" in ${ownerName} at ${Math.round(y)} px`;
  });
}

async function expectInView(target: Locator, what: string): Promise<void> {
  await expect
    .poll(() => whereIs(target), { message: `${what} stands in view below the header` })
    .toBe("in view");
  await sleep(1_000);
  expect(await whereIs(target), `${what} a second after it landed`).toBe("in view");
}

async function pressOWithTextHeld(page: Page, artifactId: string): Promise<void> {
  const held = await holdRequests(page, "GET", new RegExp(`/api/v1/artifacts/${artifactId}/text$`));
  try {
    await page.keyboard.press("o");
    await expect
      .poll(() => held.count(), { message: "o read the document's text" })
      .toBeGreaterThan(0);
    await sleep(2_500);
  } finally {
    await held.release();
  }
}

async function expectStays(page: Page, rowId: string, shown: string | undefined, why: string) {
  const before = addressOf(page);
  const steps = await page.evaluate(() => history.length);
  await page.keyboard.press("o");
  await nextFrames(page);
  await sleep(500);
  expect(addressOf(page), `o on ${why} moved the page`).toBe(before);
  expect(await page.evaluate(() => history.length), `o on ${why} added a step`).toBe(steps);
  await expect(threadsRow(page, rowId), `o on ${why} moved the focus`).toBeFocused();
  if (shown === undefined) await expect(threadsPane(page)).toHaveCount(0);
  else await expect(threadsPane(page)).toContainText(shown);
}

async function helpOffersO(page: Page): Promise<boolean> {
  await page.keyboard.press("Shift+Slash");
  const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  await expect(help).toBeVisible();
  await expect(help.getByText("Next row", { exact: true }).first()).toBeVisible();
  const row = help
    .locator("li")
    .filter({ has: page.getByText("Open its document at this item", { exact: true }) });
  const offered = (await row.count()) > 0 && (await row.first().getAttribute("data-enabled"));
  await page.keyboard.press("Escape");
  await expect(help).toHaveCount(0);
  return offered === "true";
}

async function seedMany(): Promise<Seeded> {
  const seeded = await seed();
  for (let index = 1; index <= 14; index += 1) {
    await seedMessageThread(seeded.key, `Filler thread ${index} of the rollout.`, "Noted.");
  }
  return seeded;
}

async function expectBackAtTheRow(page: Page, seeded: Seeded, rowId: string): Promise<void> {
  const row = threadsRow(page, rowId);
  const at = addressOf(page);
  const top = await topOf(row);
  const next = await rowAfter(page, LIST, rowId);
  await page.keyboard.press("o");
  await expectCommentLanded(page, seeded);
  await page.goBack();
  await expectAt(page, at, "Back returned to the list");
  await expect(row, "Back put the focus on the row").toBeFocused();
  const back = await topOf(row);
  expect(
    Math.abs(back - top),
    `the row stood at ${top} px and is back at ${back} px`
  ).toBeLessThanOrEqual(4);
  await page.keyboard.press("j");
  await expect(threadsRow(page, next), "j went on from the row").toBeFocused();
}

async function expectInboxBackAtTheRow(page: Page, seeded: Seeded, address: string): Promise<void> {
  const spec = buildIssuePath({ key: seeded.key, kind: "spec" });
  await page.goto(address);
  const row = page.locator(`[data-inbox-row="${seeded.far}"]`).first();
  await expect(row).toBeVisible();
  await row.focus();
  const top = await topOf(row);
  await page.keyboard.press("o");
  await expectLandedAt(page, `${spec}#b-${FAR}`, "the Inbox's o on the far decision");
  await page.goBack();
  await expect(row, "Back put the focus on the Inbox's row").toBeFocused();
  const back = await topOf(row);
  expect(
    Math.abs(back - top),
    `the Inbox's row stood at ${top} px and is back at ${back} px`
  ).toBeLessThanOrEqual(4);
}

async function rowAfter(page: Page, list: string, rowId: string): Promise<string> {
  const next = await page.evaluate(
    ([selector, id]) => {
      const rows = [...document.querySelectorAll(`${selector} [data-inbox-row]`)];
      const at = rows.findIndex((row) => row.getAttribute("data-inbox-row") === id);
      return rows[at + 1]?.getAttribute("data-inbox-row") ?? "";
    },
    [list, rowId]
  );
  expect(next, `a row follows ${rowId}`).not.toBe("");
  return next;
}

async function topOf(quote: Locator): Promise<number> {
  return quote.evaluate((element) => Math.round(element.getBoundingClientRect().top));
}

function commentAddress(seeded: Seeded): string {
  const plan = buildIssuePath({ key: seeded.key, kind: "artifact", slug: seeded.planSlug });
  return `${plan}?comment=${seeded.later}`;
}

async function expectCommentLanded(page: Page, seeded: Seeded, control = false): Promise<number> {
  await expect
    .poll(
      () => {
        const url = new URL(page.url());
        return `${url.pathname}?comment=${url.searchParams.get("comment")}`;
      },
      { message: "o opened the second comment in the plan" }
    )
    .toBe(commentAddress(seeded));
  await expect(documentEditor(page), "the plan is the written document drawn").toContainText(
    PLAN_WORDS
  );
  const quote = markSpan(page, seeded.laterMark);
  const sheet = page.getByRole("dialog", { name: "Thread" });
  await expect
    .poll(async () => ((await sheet.isVisible()) ? "the sheet" : await whereIs(quote)), {
      message: "the second comment's quote stands in view, or its sheet covers the plan",
    })
    .toMatch(/^(the sheet|in view)$/);
  if (await sheet.isVisible()) {
    await expect(sheet, "the sheet shows the second comment").toContainText(SECOND_COMMENT);
    const under = await topOf(quote);
    await sheet.getByRole("button", { exact: true, name: "Back" }).click();
    await expect(sheet).toHaveCount(0);
    expect(await topOf(quote), "closing the sheet scrolled the plan").toBe(under);
  }
  await expectInView(quote, "the second comment's quote");
  const top = await topOf(quote);
  if (control) {
    await quote.evaluate((element) => {
      const box = element.getBoundingClientRect();
      const cover = document.createElement("div");
      cover.setAttribute("data-planted-cover", "");
      cover.style.cssText = `position:fixed;left:0;right:0;top:${box.top - 8}px;height:${box.height + 16}px;z-index:2147483647;background:white`;
      document.body.append(cover);
    });
    expect(
      await whereIs(quote),
      "the check of the second quote passes under a planted cover"
    ).not.toBe("in view");
    await page.evaluate(() => document.querySelector("[data-planted-cover]")?.remove());
    await documentEditor(page)
      .getByText(FIRST_QUOTE)
      .first()
      .evaluate((element) => element.scrollIntoView({ block: "center" }));
    expect(
      await whereIs(quote),
      "the check of the second quote passes with the first quote in view"
    ).not.toBe("in view");
  }
  return top;
}

for (const under of PAGES) {
  // SLOW(>=2s): it seeds two documents and six threads, and follows o out of the tab nine times.
  test(`on ${under.name} beside the list o opens the document of a decision, a comment on a quote and a decision of another document with the item in view, from the row j opened and from the thread, Back brings back its thread, o on a question and a message moves nothing, a refused document shows no words of it, and the Inbox's o on the same decision lands on the same block`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    const seeded = await seed();
    const { key } = seeded;
    const spec = buildIssuePath({ key, kind: "spec" });
    const planPage = buildIssuePath({ key, kind: "artifact", slug: seeded.planSlug });
    await page.goto(under.threads(key));
    await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
      "data-issue-threads",
      "columns"
    );

    await focusOn(page, seeded.far);
    await expect(threadsPane(page)).toContainText(FAR_QUESTION);
    const atFar = addressOf(page);
    await pressOWithTextHeld(page, seeded.specId);
    await expectLandedAt(
      page,
      `${spec}#b-${FAR}`,
      "o on the far decision opened the spec at its block"
    );
    await expectInView(block(page, FAR), "the far decision's block");
    await page.goBack();
    await expectAt(page, atFar, "Back returned to the Threads tab");
    await expect(threadsRow(page, seeded.far)).toBeVisible();
    await expect(threadsPane(page)).toContainText(FAR_QUESTION);

    await focusOn(page, seeded.second);
    await expect(threadsPane(page)).toContainText(SECOND_QUESTION);
    await page.keyboard.press("l");
    await expect
      .poll(() =>
        page.evaluate(
          (pane) => document.querySelector(pane)?.contains(document.activeElement),
          PANE
        )
      )
      .toBe(true);
    const atSecond = addressOf(page);
    await page.keyboard.press("o");
    await expectLandedAt(
      page,
      `${spec}#b-${SECOND}`,
      "o in the second decision's thread opened the spec at its block"
    );
    await expectInView(block(page, SECOND), "the second decision's block");
    await expect(block(page, FAR)).toBeAttached();
    await page.goBack();
    await expectAt(page, atSecond, "Back returned to the second decision");
    await expect(threadsPane(page)).toContainText(SECOND_QUESTION);

    await focusOn(page, seeded.plan);
    await expect(threadsPane(page)).toContainText(PLAN_QUESTION);
    await page.keyboard.press("o");
    await expectLandedAt(
      page,
      `${planPage}#b-${PLAN}`,
      "o on the plan's decision opened the plan at its block"
    );
    await expectInView(block(page, PLAN), "the plan decision's block");
    await page.goBack();
    await expect(threadsPane(page)).toContainText(PLAN_QUESTION);

    await focusOn(page, replyRowId(seeded.later));
    await expect(threadsPane(page)).toContainText(SECOND_COMMENT);
    const atLater = addressOf(page);
    await page.keyboard.press("o");
    await expectCommentLanded(page, seeded);
    await page.goBack();
    await expectAt(page, atLater, "Back returned to the comment's thread");
    await expect(threadsPane(page)).toContainText(SECOND_COMMENT);
    await page.goForward();
    await expectCommentLanded(page, seeded, true);
    await page.goBack();
    await expectAt(page, atLater, "Back after Forward returned to the comment's thread");

    await focusOn(page, seeded.question);
    await expect(threadsPane(page)).toContainText(QUESTION);
    await expectStays(page, seeded.question, QUESTION, "a question in no document");
    expect(await helpOffersO(page), "the help offers o on a question in no document").toBe(false);
    await focusOn(page, seeded.far);
    expect(await helpOffersO(page), "the help offers o on a decision of the spec").toBe(true);
    await focusOn(page, replyRowId(seeded.message));
    await expect(threadsPane(page)).toContainText(MESSAGE);
    await expectStays(page, replyRowId(seeded.message), MESSAGE, "a message");

    await page.goto(under.threads(key));
    await page.route(new RegExp(`/api/v1/artifacts/${seeded.planId}(?:[/?]|$)`), (route) =>
      route.request().method() === "GET"
        ? route.fulfill({
            json: { code: "FORBIDDEN", error: "this reader may not read the document" },
            status: 403,
          })
        : route.fallback()
    );
    await focusOn(page, seeded.plan);
    const atRefused = addressOf(page);
    await page.keyboard.press("o");
    await expectLandedAt(page, `${planPage}#b-${PLAN}`, "o on the refused plan's decision");
    await sleep(2_000);
    await expect(page.getByText(PLAN_WORDS), "the refused plan showed its words").toHaveCount(0);
    console.log(
      `the refused plan's page reads: ${(await page.locator("main").innerText()).slice(0, 600)}`
    );
    await page.goBack();
    await expectAt(page, atRefused, "Back from the refused plan");

    await page.goto(inboxAt(seeded.far));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seeded.far);
    await page.locator("body").focus();
    await page.keyboard.press("o");
    await expectLandedAt(page, `${spec}#b-${FAR}`, "the Inbox's o on the far decision");
    await expectInView(block(page, FAR), "the far decision's block from the Inbox");
  });

  // SLOW(>=2s): it seeds two documents and six threads, and follows o out of the tab twice.
  test(`on ${under.name} in the single layout o opens the document of a decision and of a comment on a quote with the item in view from the focused row and from the open thread, Back returns to the list, and o on a question and a message moves nothing @phone`, async ({
    page,
  }) => {
    if ((page.viewportSize()?.width ?? 0) >= 1024) {
      await page.setViewportSize({ height: 900, width: 800 });
    }
    const seeded = await seed();
    const { key } = seeded;
    const spec = buildIssuePath({ key, kind: "spec" });
    const threads = under.threads(key);
    await page.goto(threads);
    await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
      "data-issue-threads",
      "single"
    );

    await focusOn(page, seeded.far);
    await expect(threadsPane(page)).toHaveCount(0);
    await pressOWithTextHeld(page, seeded.specId);
    await expectLandedAt(
      page,
      `${spec}#b-${FAR}`,
      "o on the far decision opened the spec at its block"
    );
    await expectInView(block(page, FAR), "the far decision's block");
    await page.goBack();
    await expectAt(page, threads, "Back returned to the list");
    await expect(threadsRow(page, seeded.far)).toBeVisible();

    await focusOn(page, replyRowId(seeded.later));
    await page.keyboard.press("o");
    const viaO = await expectCommentLanded(page, seeded, true);
    await page.goBack();
    await expectAt(page, threads, "Back returned to the list from the plan");
    await expect(threadsRow(page, replyRowId(seeded.later))).toBeVisible();

    await focusOn(page, seeded.question);
    await expectStays(page, seeded.question, undefined, "a question in no document");
    await focusOn(page, replyRowId(seeded.message));
    await expectStays(page, replyRowId(seeded.message), undefined, "a message");

    await focusOn(page, replyRowId(seeded.first));
    await page.keyboard.press("Enter");
    await expect(threadsPane(page)).toContainText(FIRST_COMMENT);
    await threadsPane(page).getByTestId("inbox-pane-scroller").focus();
    await page.keyboard.press("o");
    await expect(documentEditor(page)).toContainText(PLAN_WORDS);

    await page.goto(commentAddress(seeded));
    const direct = await expectCommentLanded(page, seeded);
    expect(
      Math.abs(direct - viaO),
      `the comment's own link puts the quote at ${direct} px and o at ${viaO} px`
    ).toBeLessThanOrEqual(2);
  });

  // SLOW(>=2s): it seeds two documents and twenty threads, and follows o out of two lists.
  test(`on ${under.name} and in the Inbox, Back after o puts the row the reader left where it stood, with the focus on it and the unsent words in its reply box, and j goes on from it`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    const seeded = await seedMany();
    await page.goto(under.threads(seeded.key));
    const later = replyRowId(seeded.later);
    await focusOn(page, later);
    await expect(threadsPane(page)).toContainText(SECOND_COMMENT);
    const reply = threadsPane(page).locator(REPLY_BOX).first();
    await reply.click();
    await page.keyboard.type(DRAFT);
    await threadsPane(page).getByText(SECOND_COMMENT).first().click();
    await expect(reply, "a click on the thread's words left the reply box").not.toBeFocused();
    await expectBackAtTheRow(page, seeded, later);
    await expect(reply, "the unsent words stayed in the reply box").toHaveValue(DRAFT);
    await expectInboxBackAtTheRow(page, seeded, inboxAt(seeded.far));
  });

  // SLOW(>=2s): it seeds two documents and twenty threads, and follows o out of two lists.
  test(`on ${under.name} and in the Inbox in the single layout, Back after o puts the row the reader left where it stood, with the focus on it, and j goes on from it @phone`, async ({
    page,
  }) => {
    if ((page.viewportSize()?.width ?? 0) >= 1024) {
      await page.setViewportSize({ height: 900, width: 800 });
    }
    const seeded = await seedMany();
    await page.goto(under.threads(seeded.key));
    await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
      "data-issue-threads",
      "single"
    );
    const later = replyRowId(seeded.later);
    await focusOn(page, later);
    await expect(threadsPane(page)).toHaveCount(0);
    await expectBackAtTheRow(page, seeded, later);
    await expectInboxBackAtTheRow(page, seeded, "/?assignee=everyone");
  });
}
