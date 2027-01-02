/** @stack real
 *  Where `o` takes the reader from a row of an issue's Threads tab and of the Inbox is the
 *  server's: its thread reads, the issue's documents and the text of the document itself. */

import { setTimeout as sleep } from "node:timers/promises";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import type { ConversationChoice } from "./conversation-option";
import { setDefaultFont } from "./default-font";
import { documentEditor, indexedBlockAsk, markSpan } from "./editor";
import { nextFrames } from "./frames";
import { holdRequests } from "./held-press";
import {
  backToList,
  inboxList,
  openFootConversation,
  readingView,
  readingViewOf,
  selectedRow,
} from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { decisionBlock } from "./inbox-reading-pane";
import { asSession, replyRowId, seedMessageThread, THREAD_SESSION } from "./inbox-threads";
import { issueDetailsButton, openIssueDetails } from "./issue-details";
import { drawerPlace } from "./issue-page-drawer";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";

interface PageUnderTest {
  readonly name: string;
  readonly threads: (key: string) => string;
}

const PAGES: readonly PageUnderTest[] = [
  {
    name: "the issue page",
    threads: (key) => buildIssuePath({ key, kind: "threads" }),
  },
];

test.use({ conversation: "rule" });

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
const THREADS_WIDTHS = [
  [1440, "columns"],
  [1024, "columns"],
  [1023, "single"],
  [800, "single"],
] as const;
const INBOX_LIST = "[data-testid='inbox-list']";

const INBOX_READERS: readonly (readonly [ConversationChoice, string])[] = [
  ["today", "a reader who keeps the old Conversation"],
  ["rule", "a reader with nothing stored"],
];

interface InboxDecision {
  readonly block: string;
  readonly id: string;
  readonly name: string;
}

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
  const second = await indexedBlockAsk(issue.key, SECOND);
  const far = await indexedBlockAsk(issue.key, FAR);
  const planDecision = await indexedBlockAsk(issue.key, PLAN);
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

async function walkToThread(page: Page, rowId: string): Promise<void> {
  await walkTo(page, LIST, threadsRow(page, rowId), `the row ${rowId}`, threadsAddressNames);
}

function inboxAddressNames(url: URL, rowId: string): boolean {
  return url.searchParams.get("item") === rowId;
}

function threadsAddressNames(url: URL, rowId: string): boolean {
  const reply = replyRowId("");
  const record = rowId.startsWith(reply) ? rowId.slice(reply.length) : rowId;
  return url.pathname.endsWith(`/threads/${encodeURIComponent(record)}`);
}

/** Walks a list by `j` and `k` to one row. Beside the list the keys move the selection, the
 *  address follows it, and the focus stays where it was: on the page's body, or on the row the
 *  selection moves to. In one column they move the focus. */
async function walkTo(
  page: Page,
  list: string,
  row: Locator,
  name: string,
  addressNames: (url: URL, rowId: string) => boolean
): Promise<void> {
  await expect(row).toBeVisible();
  const target = (await row.getAttribute("data-inbox-row")) ?? "";
  const beside = (await page.getByTestId("inbox-pane").count()) > 0;
  const fromBody = await page.evaluate(() => document.activeElement === document.body);
  const at = () =>
    page.evaluate(
      ({ beside, list }) => {
        const rows = document.querySelector(list);
        const here = beside
          ? rows?.querySelector("[data-inbox-selected='true']")
          : document.activeElement?.closest("[data-inbox-row]");
        return here?.getAttribute("data-inbox-row") ?? "none";
      },
      { beside, list }
    );
  const order = await page
    .locator(`${list} [data-inbox-row]`)
    .evaluateAll((rows) => rows.map((each) => each.getAttribute("data-inbox-row") ?? ""));
  const walked: string[] = [await at()];
  for (let press = 0; press < 40 && walked.at(-1) !== target; press += 1) {
    const from = walked.at(-1) ?? "none";
    const step = order.indexOf(from) > order.indexOf(target) ? "k" : "j";
    await page.keyboard.press(step);
    await expect.poll(at, { message: `${step} moved on from ${from}` }).not.toBe(from);
    walked.push(await at());
  }
  console.log(
    `j and k walked ${beside ? "the selection" : "the focus"} through ${walked.join(" > ")}`
  );
  if (!beside) {
    await expect(row, `j and k never reached ${name}`).toBeFocused();
    return;
  }
  await expect(
    page.locator(`${list} [data-inbox-selected='true']`),
    `j and k never reached ${name}`
  ).toHaveAttribute("data-inbox-row", target);
  await expect
    .poll(() => addressNames(new URL(page.url()), target), {
      message: `the address names ${name}`,
    })
    .toBe(true);
  if (fromBody) {
    await expect
      .poll(() => page.evaluate(() => document.activeElement === document.body), {
        message: `j and k beside the list left the focus on the page on the way to ${name}`,
      })
      .toBe(true);
  } else {
    await expect(row, `the focus went with the selection to ${name}`).toBeFocused();
  }
}

async function whereIs(target: Locator): Promise<string> {
  if ((await target.count()) === 0) return "not drawn";
  return target.evaluate((element) => {
    const box = element.getBoundingClientRect();
    if (box.height === 0 || box.width === 0) return "drawn with no size";
    if (Math.round(box.top) < 0 || box.top >= window.innerHeight - 4) {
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

interface SeededMany extends Seeded {
  readonly newest: { readonly id: string; readonly words: string };
}

async function seedMany(): Promise<SeededMany> {
  const seeded = await seed();
  let newest = { id: "", words: "" };
  for (let index = 1; index <= 14; index += 1) {
    const words = `Filler thread ${index} of the rollout.`;
    newest = { id: await seedMessageThread(seeded.key, words, "Noted."), words };
  }
  return { ...seeded, newest };
}

function readMarksOf(page: Page): readonly string[] {
  const marks: string[] = [];
  page.on("request", (request) => {
    const mark = /\/api\/v1\/me\/threads\/([^/]+)\/read$/.exec(new URL(request.url()).pathname);
    if (request.method() === "PUT" && mark?.[1] !== undefined) marks.push(mark[1]);
  });
  return marks;
}

async function expectBackAtTheRow(
  page: Page,
  list: string,
  row: Locator,
  landed: () => Promise<void>
): Promise<string> {
  const rowId = (await row.getAttribute("data-inbox-row")) ?? "";
  const at = addressOf(page);
  const top = await topOf(row);
  const next = await rowAfter(page, list, rowId);
  await page.keyboard.press("o");
  await landed();
  await page.goBack();
  await expectAt(page, at, "Back returned to the list");
  await expectInView(row, "the row the reader left");
  await expect(row, "Back put the focus on the row").toBeFocused();
  const back = await topOf(row);
  expect(
    Math.abs(back - top),
    `the row stood at ${top} px and is back at ${back} px`
  ).toBeLessThanOrEqual(4);
  return next;
}

async function decisionWithARowAfter(page: Page, seeded: Seeded): Promise<InboxDecision> {
  const decisions: readonly InboxDecision[] = [
    { block: FAR, id: seeded.far, name: "the far decision's row" },
    { block: SECOND, id: seeded.second, name: "the second decision's row" },
    { block: PLAN, id: seeded.plan, name: "the plan decision's row" },
  ];
  await expect(inboxList(page).locator(`[data-inbox-row="${seeded.far}"]`)).toBeAttached();
  const order = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-inbox-row") ?? ""));
  const found = decisions.find(({ id }) => {
    const at = order.indexOf(id);
    return at !== -1 && at < order.length - 1;
  });
  console.log(
    `the Inbox lists ${order.length} rows; the case takes ${found?.name ?? "no decision"}`
  );
  expect(found, "a seeded decision has a row after it in the Inbox").toBeDefined();
  return found as InboxDecision;
}
async function landedFromTheInbox(
  page: Page,
  reader: string,
  place: string,
  decision: InboxDecision
): Promise<void> {
  await expectLandedAt(page, place, `for ${reader}, the Inbox's o on ${decision.name}`);
  await expectInView(block(page, decision.block), `for ${reader}, ${decision.name}'s block`);
  console.log(
    `for ${reader}, o on ${decision.name} opened ${addressOf(page)} with its block in view; Back next`
  );
}
function replyOf(scope: Locator, decision: InboxDecision): Locator {
  return scope
    .locator(
      `xpath=.//textarea[ancestor::*[starts-with(@data-testid, "ask-")][1][@data-testid="ask-${decision.id}"]]`
    )
    .and(scope.getByRole("textbox", { name: "Ask a question back" }));
}
async function expectWordsKept(
  scope: Locator,
  decision: InboxDecision,
  reader: string
): Promise<void> {
  await expect(
    replyOf(scope, decision),
    `for ${reader}, the words typed before o stayed in ${decision.name}'s box`
  ).toHaveValue(DRAFT);
  const boxes = await scope
    .getByRole("textbox", { name: "Ask a question back" })
    .evaluateAll((drawn) =>
      drawn.map((box) => ({
        value: (box as HTMLTextAreaElement).value,
        within: box.closest("[data-testid^='ask-']")?.getAttribute("data-testid") ?? "none",
      }))
    );
  console.log(
    `for ${reader}, after Back the boxes labelled Ask a question back are ${JSON.stringify(boxes)}; ${decision.name} is ask-${decision.id}`
  );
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

const LATER_REPLY = "Monday it is.";

async function seedInboxItems(seeded: Seeded): Promise<{ readonly approval: string }> {
  await createComment(seeded.key, { body: LATER_REPLY, reply_to: seeded.later }, asSession());
  const requested = withOpenedAsk(
    await requestApproval(
      seeded.specId,
      { summary: "The rollout as the spec says it." },
      asSession()
    )
  );
  return { approval: requested.ask.id };
}

async function pressOInInbox(page: Page, rowId: string): Promise<void> {
  await page.goto(inboxAt(rowId));
  const selected = selectedRow(page).and(page.locator(`[data-inbox-row="${rowId}"]`));
  const reading = page.locator(
    `[data-testid='inbox-reading-view'][data-inbox-reading-row="${rowId}"]`
  );
  await expect
    .poll(async () => (await selected.isVisible()) || (await reading.isVisible()), {
      message: `the Inbox opened the row ${rowId}`,
    })
    .toBe(true);
  await page.locator("body").focus();
  await page.keyboard.press("o");
}

// SLOW(>=2s): it seeds two documents and eight threads, and follows o out of the Inbox three times.
test("with nothing stored the Inbox's o opens the document at the item for a decision, a comment on a quote and an approval of a document, beside the list at 1440 px and in one column on a phone @phone", async ({
  page,
}) => {
  if ((page.viewportSize()?.width ?? 0) >= 1024) {
    await page.setViewportSize({ height: 900, width: 1440 });
  }
  const width = page.viewportSize()?.width ?? 0;
  const seeded = await seed();
  const { approval } = await seedInboxItems(seeded);
  const spec = buildIssuePath({ key: seeded.key, kind: "spec" });
  const specWords = "Paragraph 12 of the spec";

  await pressOInInbox(page, seeded.far);
  await expectLandedAt(
    page,
    `${spec}#b-${FAR}`,
    `the Inbox's o on the far decision at ${width} px`
  );
  await expectInView(block(page, FAR), `the far decision's block from the Inbox at ${width} px`);

  await pressOInInbox(page, replyRowId(seeded.later));
  await expectCommentLanded(page, seeded);

  await pressOInInbox(page, approval);
  await expect
    .poll(
      () => {
        const url = new URL(page.url());
        return `${url.pathname}?ask=${url.searchParams.get("ask")}`;
      },
      { message: `the Inbox's o on the spec's approval at ${width} px` }
    )
    .toBe(`${spec}?ask=${approval}`);
  await expect(documentEditor(page), "the spec is the written document drawn").toContainText(
    specWords
  );
});

for (const under of PAGES) {
  // SLOW(>=2s): it seeds two documents and six threads, and follows o out of the tab once.
  test(`on ${under.name} with the browser's text at 32 px o opens a decision taller than the window at its start, not in its middle @phone`, async ({
    page,
  }) => {
    if ((page.viewportSize()?.width ?? 0) >= 1024) {
      await page.setViewportSize({ height: 900, width: 800 });
    }
    const seeded = await seed();
    const spec = buildIssuePath({ key: seeded.key, kind: "spec" });
    await page.goto(under.threads(seeded.key));
    await setDefaultFont(page, 32);
    await walkToThread(page, seeded.far);
    await page.keyboard.press("o");
    await expectLandedAt(page, `${spec}#b-${FAR}`, "o on the far decision opened the spec");
    const decision = block(page, FAR);
    await expect
      .poll(
        () =>
          decision.evaluate((element) =>
            Math.round(element.getBoundingClientRect().height - window.innerHeight)
          ),
        { message: "the far decision is taller than the window at 32 px" }
      )
      .toBeGreaterThan(0);
    await expectInView(decision, "the start of the far decision");
  });

  // SLOW(>=2s): it seeds two documents and six threads, and follows o out of the tab nine times.
  test(`on ${under.name} beside the list o opens the document of a decision, a comment on a quote and a decision of another document with the item in view, from the row j opened and from the thread, Back brings back its thread, o on a question and a message moves nothing, and a refused document shows no words of it`, async ({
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

    await walkToThread(page, seeded.far);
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
    await expect(
      threadsRow(page, seeded.far),
      "Back after o with the focus on the page put the focus on the selected row, as in the Inbox"
    ).toBeFocused();
    await expect(threadsPane(page)).toContainText(FAR_QUESTION);

    await walkToThread(page, seeded.second);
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

    await walkToThread(page, seeded.plan);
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

    await walkToThread(page, replyRowId(seeded.later));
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

    await walkToThread(page, seeded.question);
    await expect(threadsPane(page)).toContainText(QUESTION);
    await expectStays(page, seeded.question, QUESTION, "a question in no document");
    expect(await helpOffersO(page), "the help offers o on a question in no document").toBe(false);
    await walkToThread(page, seeded.far);
    expect(await helpOffersO(page), "the help offers o on a decision of the spec").toBe(true);
    await walkToThread(page, replyRowId(seeded.message));
    await expect(threadsPane(page)).toContainText(MESSAGE);
    await expectStays(page, replyRowId(seeded.message), MESSAGE, "a message");

    await page.goto(under.threads(key));
    await page.route(new RegExp(`/api/v[12]/artifacts/${seeded.planId}(?:[/?]|$)`), (route) =>
      route.request().method() === "GET"
        ? route.fulfill({
            json: { code: "FORBIDDEN", error: "this reader may not read the document" },
            status: 403,
          })
        : route.fallback()
    );
    await walkToThread(page, seeded.plan);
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
    await expect(
      threadsRow(page, seeded.plan),
      "Back from the refused plan put the focus on the selected row, as in the Inbox"
    ).toBeFocused();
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

    await walkToThread(page, seeded.far);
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

    await walkToThread(page, replyRowId(seeded.later));
    await page.keyboard.press("o");
    const viaO = await expectCommentLanded(page, seeded, true);
    await page.goBack();
    await expectAt(page, threads, "Back returned to the list from the plan");
    await expect(threadsRow(page, replyRowId(seeded.later))).toBeVisible();

    await walkToThread(page, seeded.question);
    await expectStays(page, seeded.question, undefined, "a question in no document");
    await walkToThread(page, replyRowId(seeded.message));
    await expectStays(page, replyRowId(seeded.message), undefined, "a message");

    await walkToThread(page, replyRowId(seeded.first));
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

  for (const [width, drawn] of THREADS_WIDTHS) {
    // SLOW(>=2s): it seeds a document and twenty threads, waits out a read mark's dwell beside the list, and follows o out of the list and back.
    test(`on ${under.name} with Details open from the first paint at ${width} px the Threads tab draws ${drawn === "columns" ? "two columns" : "one column"}, and Back after o puts the row the reader left where it stood with the focus on it${drawn === "columns" ? " and the words in its reply box, r reaches those words," : ", the words typed in its reading view stay,"} and j goes on from it`, async ({
      page,
    }) => {
      test.slow();
      const seeded = await seedMany();
      const marks = readMarksOf(page);
      const threads = under.threads(seeded.key);
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto(threads);
      await openIssueDetails(page);
      await page.setViewportSize({ height: 900, width });
      await page.goto(threads);
      await expect(
        issueDetailsButton(page),
        `Details open from the first paint at ${width} px`
      ).toHaveAttribute("aria-expanded", "true");
      await expect(page.locator(`${LIST} [data-inbox-row]`).first()).toBeVisible();
      const box = page.locator("[data-issue-threads]");
      const layout = await box.getAttribute("data-issue-threads");
      const across = await box.evaluate((drawn) => Math.round(drawn.getBoundingClientRect().width));
      console.log(
        `at ${width} px with Details open the Threads tab is ${across} px across and draws ${layout}`
      );
      expect(layout, `the Threads tab's layout at ${width} px`).toBe(drawn);
      const later = replyRowId(seeded.later);
      const words = `${DRAFT} at ${width} px`;
      if (drawn === "columns") {
        await expect(threadsPane(page), "the first visible thread is open").toContainText(
          seeded.newest.words
        );
        await openFootConversation(threadsPane(page));
        await expect
          .poll(() => marks.includes(seeded.newest.id), {
            message: "the first thread's read mark went out",
            timeout: DWELL_MS + 10_000,
          })
          .toBe(true);
        await walkToThread(page, later);
        await expect(threadsPane(page)).toContainText(SECOND_COMMENT);
        const reply = threadsPane(page).locator(REPLY_BOX).first();
        await reply.fill(words);
        await page.keyboard.press("Escape");
        await expect(
          threadsRow(page, later),
          "Escape from the words gave the row the focus"
        ).toBeFocused();
        const next = await expectBackAtTheRow(page, LIST, threadsRow(page, later), async () => {
          await expectCommentLanded(page, seeded);
        });
        await expect(reply, "the words stayed in the reply box").toHaveValue(words);
        await page.keyboard.press("r");
        await expect(reply, "r put the caret in the reply box of the row's thread").toBeFocused();
        await page.keyboard.press("Escape");
        await expect(
          threadsRow(page, later),
          "Escape from the words went back to the row"
        ).toBeFocused();
        expect(next).toBe(replyRowId(seeded.first));
        await page.keyboard.press("j");
        await expect(threadsRow(page, next), "j went on from the row").toBeFocused();
        await expect(threadsPane(page), "j opened the next thread").toContainText(FIRST_COMMENT);
      } else {
        await expect(threadsPane(page), "the single layout opens no thread by itself").toHaveCount(
          0
        );
        await walkToThread(page, later);
        await page.keyboard.press("Enter");
        await expect(readingViewOf(page, later), "Enter opened the row's thread").toBeVisible();
        await readingView(page).locator(REPLY_BOX).first().fill(words);
        await readingView(page)
          .getByRole("button", { exact: true, name: "Back to the issue's threads" })
          .click();
        await expect(readingView(page)).toHaveCount(0);
        await expect(threadsRow(page, later), "the list gave the row the focus").toBeFocused();
        const next = await expectBackAtTheRow(page, LIST, threadsRow(page, later), async () => {
          await expectCommentLanded(page, seeded);
        });
        await page.keyboard.press("j");
        await expect(threadsRow(page, next), "j went on from the row").toBeFocused();
        await page.keyboard.press("k");
        await expect(threadsRow(page, later), "k went back to the row").toBeFocused();
        await page.keyboard.press("Enter");
        await expect(
          readingViewOf(page, later),
          "Enter opened the row's thread again"
        ).toBeVisible();
        await expect(
          readingView(page).locator(REPLY_BOX).first(),
          "the words typed before o stayed in the reply box"
        ).toHaveValue(words);
      }
      console.log(`at ${width} px in ${drawn} Back after o reached the list and put the row back`);
    });
  }

  // SLOW(>=2s): it seeds a document and twenty threads, and follows o out of the list and back.
  test(`on ${under.name} in its new frame with Details docked open from the first paint at 1440 px, o from the list opens the second of two quoted comments in one document, and Back puts the focus on its row with the words in its reply box and Details open, and j goes on from it`, async ({
    context,
    page,
    signedIn,
  }) => {
    test.slow();
    if (signedIn === false) throw new Error("the case reads a signed-in reader's page");
    await withIssuePage(context, signedIn);
    const seeded = await seedMany();
    const threads = under.threads(seeded.key);
    const detailsDocked = async () => {
      const place = await drawerPlace(page);
      return { docked: place.docked, open: place.open };
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threads);
    await expect(page.locator(`${LIST} [data-inbox-row]`).first()).toBeVisible();
    expect(
      await detailsDocked(),
      "Details open and docked from the first paint at 1440 px"
    ).toEqual({ docked: true, open: true });
    await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
      "data-issue-threads",
      "columns"
    );
    const later = replyRowId(seeded.later);
    const words = `${DRAFT} beside the docked Details`;
    await walkToThread(page, later);
    await expect(threadsPane(page)).toContainText(SECOND_COMMENT);
    const reply = threadsPane(page).locator(REPLY_BOX).first();
    await reply.fill(words);
    await page.keyboard.press("Escape");
    await expect(
      threadsRow(page, later),
      "Escape from the words gave the row the focus"
    ).toBeFocused();
    const next = await expectBackAtTheRow(page, LIST, threadsRow(page, later), async () => {
      await expectCommentLanded(page, seeded);
      expect(
        await whereIs(documentEditor(page).getByText(FIRST_QUOTE).first()),
        "o from the second comment's row landed on the first quote of the same plan"
      ).not.toBe("in view");
    });
    await expect(reply, "the words stayed in the reply box").toHaveValue(words);
    expect(await detailsDocked(), "Details open and docked after Back").toEqual({
      docked: true,
      open: true,
    });
    expect(next).toBe(replyRowId(seeded.first));
    await page.keyboard.press("j");
    await expect(threadsRow(page, next), "j went on from the row").toBeFocused();
    await expect(threadsPane(page), "j opened the next thread").toContainText(FIRST_COMMENT);
  });

  // SLOW(>=2s): it seeds a document and twenty threads, and follows o out of the reading view and back.
  test(`on ${under.name} on a phone at 390 px, Enter on a row, o from its open thread, Back and Back to the issue's threads put the row where it stood @phone`, async ({
    page,
  }) => {
    test.slow();
    const seeded = await seedMany();
    const threads = under.threads(seeded.key);
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(threads);
    await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
      "data-issue-threads",
      "single"
    );
    const later = replyRowId(seeded.later);
    const row = threadsRow(page, later);
    await walkToThread(page, later);
    await expectInView(row, "the row before Enter");
    const top = await topOf(row);
    await page.keyboard.press("Enter");
    await expect(readingViewOf(page, later), "Enter opened the row's thread").toBeVisible();
    await page.keyboard.press("o");
    await expectCommentLanded(page, seeded);
    await page.goBack();
    await expect(readingViewOf(page, later), "Back returned to the open thread").toBeVisible();
    await readingView(page)
      .getByRole("button", { exact: true, name: "Back to the issue's threads" })
      .click();
    await expect(readingView(page)).toHaveCount(0);
    await expectInView(row, "the row the reader left");
    const back = await topOf(row);
    expect(
      Math.abs(back - top),
      `the row stood at ${top} px and is back at ${back} px`
    ).toBeLessThanOrEqual(4);
  });
}

for (const [conversation, reader] of INBOX_READERS) {
  test.describe(`for ${reader}`, () => {
    test.use({ conversation });

    // SLOW(>=2s): it seeds a document and twenty threads, and follows o out of the Inbox and back.
    test("in the Inbox's two columns at 1440 px, Back after o on a decision puts its row where it stood with the focus on it and the words in its reading pane, and j goes on from it", async ({
      page,
    }) => {
      test.slow();
      const seeded = await seedMany();
      const spec = buildIssuePath({ key: seeded.key, kind: "spec" });
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto("/?assignee=everyone");
      const decision = await decisionWithARowAfter(page, seeded);
      const far = inboxList(page).locator(`[data-inbox-row="${decision.id}"]`);
      await walkTo(page, INBOX_LIST, far, decision.name, inboxAddressNames);
      await expect(selectedRow(page), `j opened ${decision.name}`).toHaveAttribute(
        "data-inbox-row",
        decision.id
      );
      const atDecision = addressOf(page);
      await page.keyboard.press("o");
      await landedFromTheInbox(page, reader, `${spec}#b-${decision.block}`, decision);
      await page.goBack();
      await expectAt(page, atDecision, "Back returned to the Inbox");
      await expect(
        far,
        "Back after o with the focus on the page put the focus on the selected row"
      ).toBeFocused();
      await replyOf(page.getByTestId("inbox-pane"), decision).fill(DRAFT);
      await page.keyboard.press("Escape");
      await expect(far, "Escape from the words gave the Inbox's row the focus").toBeFocused();
      await far.evaluate((row) => row.scrollIntoView({ block: "center" }));
      const next = await expectBackAtTheRow(page, INBOX_LIST, far, async () => {
        await landedFromTheInbox(page, reader, `${spec}#b-${decision.block}`, decision);
      });
      await expectWordsKept(page.getByTestId("inbox-pane"), decision, reader);
      await page.keyboard.press("j");
      await expect(
        inboxList(page).locator(`[data-inbox-row="${next}"]`),
        "j went on from the Inbox's row"
      ).toBeFocused();
      await expect(selectedRow(page), "j opened the next item").toHaveAttribute(
        "data-inbox-row",
        next
      );
      console.log(
        `in the Inbox at 1440 px in columns, for ${reader}, Back after o reached the list and put the row back`
      );
    });

    // SLOW(>=2s): it seeds a document and twenty threads, and follows o out of the Inbox and back.
    test("in the Inbox's one column at 800 px, Back after o on a decision puts its row where it stood with the focus on it, the words typed in its reading view stay, and j goes on from it", async ({
      page,
    }) => {
      test.slow();
      const seeded = await seedMany();
      const spec = buildIssuePath({ key: seeded.key, kind: "spec" });
      await page.setViewportSize({ height: 900, width: 800 });
      await page.goto("/?assignee=everyone");
      await expect(readingView(page)).toHaveCount(0);
      const decision = await decisionWithARowAfter(page, seeded);
      const far = inboxList(page).locator(`[data-inbox-row="${decision.id}"]`);
      await walkTo(page, INBOX_LIST, far, decision.name, inboxAddressNames);
      await page.keyboard.press("Enter");
      await expect(readingViewOf(page, decision.id), `Enter opened ${decision.name}`).toBeVisible();
      await replyOf(readingView(page), decision).fill(DRAFT);
      await backToList(page);
      await expect(far, `the list gave ${decision.name} the focus`).toBeFocused();
      await far.evaluate((row) => row.scrollIntoView({ block: "center" }));
      const next = await expectBackAtTheRow(page, INBOX_LIST, far, async () => {
        await landedFromTheInbox(page, reader, `${spec}#b-${decision.block}`, decision);
      });
      await page.keyboard.press("j");
      await expect(
        inboxList(page).locator(`[data-inbox-row="${next}"]`),
        "j went on from the Inbox's row"
      ).toBeFocused();
      await page.keyboard.press("k");
      await expect(far, `k went back to ${decision.name}`).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(
        readingViewOf(page, decision.id),
        `Enter opened ${decision.name} again`
      ).toBeVisible();
      await expectWordsKept(readingView(page), decision, reader);
      console.log(
        `in the Inbox at 800 px in one column, for ${reader}, Back after o reached the list and put the row back`
      );
    });
  });
}

const INBOX_READ = /\/api\/v2\/me\/inbox(?:\?|$)/;
const PAST_THE_KEPT_READ = "06:00";
const MOVED_HERE = "data-reader-moved-here";

async function keysTo(page: Page, list: string, row: Locator): Promise<void> {
  await expect(row).toBeVisible();
  const target = (await row.getAttribute("data-inbox-row")) ?? "";
  const at = () =>
    page.evaluate((rows) => {
      const box = document.querySelector(rows);
      const focused = document.activeElement?.closest("[data-inbox-row]");
      const here =
        focused != null && box?.contains(focused) === true
          ? focused
          : box?.querySelector("[data-inbox-selected='true']");
      return here?.getAttribute("data-inbox-row") ?? "none";
    }, list);
  const order = await page
    .locator(`${list} [data-inbox-row]`)
    .evaluateAll((rows) => rows.map((each) => each.getAttribute("data-inbox-row") ?? ""));
  for (let press = 0; press < 40; press += 1) {
    const from = await at();
    if (from === target) break;
    const step = order.indexOf(from) > order.indexOf(target) ? "k" : "j";
    await page.keyboard.press(step);
    await expect.poll(at, { message: `${step} moved on from ${from}` }).not.toBe(from);
  }
  expect(await at(), `j and k reached the row ${target}`).toBe(target);
  await row.evaluate((element) => element.scrollIntoView({ block: "center" }));
}

async function expectRowBack(row: Locator, top: number, what: string): Promise<void> {
  await expectInView(row, what);
  await expect(row, `${what} has the focus`).toBeFocused();
  const back = await topOf(row);
  expect(
    Math.abs(back - top),
    `${what} stood at ${top} px and is back at ${back} px`
  ).toBeLessThanOrEqual(4);
}

async function inboxRowLeft(
  page: Page,
  seeded: Seeded
): Promise<{ readonly decision: InboxDecision; readonly row: Locator }> {
  await page.goto("/?assignee=everyone");
  const decision = await decisionWithARowAfter(page, seeded);
  const row = inboxList(page).locator(`[data-inbox-row="${decision.id}"]`);
  await keysTo(page, INBOX_LIST, row);
  return { decision, row };
}

async function backToALateInboxRow(
  page: Page,
  seeded: Seeded,
  meanwhile: (decision: InboxDecision) => Promise<void>
): Promise<{ readonly decision: InboxDecision; readonly row: Locator; readonly top: number }> {
  const spec = buildIssuePath({ key: seeded.key, kind: "spec" });
  const { decision, row } = await inboxRowLeft(page, seeded);
  const at = addressOf(page);
  const top = await topOf(row);
  await page.keyboard.press("o");
  await landedFromTheInbox(page, "a reader", `${spec}#b-${decision.block}`, decision);
  await page.clock.fastForward(PAST_THE_KEPT_READ);
  await page.clock.runFor(1);
  const held = await holdRequests(
    page,
    "GET",
    INBOX_READ,
    (request) => new URL(request.url()).searchParams.get("shape") !== "counts"
  );
  try {
    await page.goBack();
    await expectAt(page, at, "Back returned to the Inbox");
    await expect
      .poll(() => held.count(), { message: "Back read the Inbox's list again" })
      .toBeGreaterThan(0);
    expect(await row.count(), "the row is drawn while the list's read is out").toBe(0);
    await sleep(1_000);
    expect(await row.count(), "the row is drawn a second later, with the read still out").toBe(0);
    await meanwhile(decision);
  } finally {
    await held.release();
  }
  await expect(row, "the list drew the row once its read was let go").toBeVisible();
  return { decision, row, top };
}

// SLOW(>=2s): it seeds a document and twenty threads, and follows o out of the Inbox and back with the list's read held.
test("in the Inbox, after more than five minutes in the document, Back while the list is read again puts the row the reader left where it stood with the focus on it once the list draws it @phone", async ({
  page,
}) => {
  test.slow();
  await page.clock.install();
  if ((page.viewportSize()?.width ?? 0) >= 1024) {
    await page.setViewportSize({ height: 900, width: 1440 });
  }
  const width = page.viewportSize()?.width ?? 0;
  const seeded = await seedMany();
  const { row, top } = await backToALateInboxRow(page, seeded, async () => {});
  await expectRowBack(row, top, `at ${width} px the row drawn late`);
  const addresses = await page.evaluate(() =>
    [...document.querySelectorAll("script[src],link[rel=stylesheet],link[rel=modulepreload]")].map(
      (element) => element.getAttribute("src") ?? element.getAttribute("href") ?? ""
    )
  );
  console.log(`at ${width} px the page's script and style addresses: ${addresses.join(" ")}`);
});

const READER_MOVES = [
  {
    how: "presses in the search field",
    move: async (page: Page): Promise<Locator> => {
      const field = page.getByRole("searchbox", { name: "Search asks" });
      await field.click();
      return field;
    },
    tag: "",
  },
  {
    how: "tabs to a control",
    move: async (page: Page): Promise<Locator> => {
      await page.keyboard.press("Tab");
      const reached = await page.evaluate((mark) => {
        const focused = document.activeElement;
        if (focused === null || focused === document.body || focused.tagName === "MAIN") {
          return "nothing";
        }
        focused.setAttribute(mark, "");
        const name = focused.getAttribute("aria-label") ?? focused.textContent?.trim().slice(0, 40);
        return `${focused.tagName.toLowerCase()} "${name ?? ""}"`;
      }, MOVED_HERE);
      console.log(`Tab while the list loads reached ${reached}`);
      return page.locator(`[${MOVED_HERE}]`);
    },
    tag: " @phone",
  },
] as const;

for (const { how, move, tag } of READER_MOVES) {
  // SLOW(>=2s): it seeds a document and twenty threads, follows o out of the Inbox and back with the list's read held, and waits out the row's landing.
  test(`in the Inbox, after more than five minutes in the document, a reader who ${how} while Back reads the list again keeps the focus there when the list draws the row, and the page does not scroll away${tag}`, async ({
    page,
  }) => {
    test.slow();
    await page.clock.install();
    if ((page.viewportSize()?.width ?? 0) >= 1024) {
      await page.setViewportSize({ height: 900, width: 1440 });
    }
    const width = page.viewportSize()?.width ?? 0;
    const seeded = await seedMany();
    let control: Locator = page.locator(`[${MOVED_HERE}]`);
    let stood = 0;
    let scrolled = 0;
    const { row } = await backToALateInboxRow(page, seeded, async () => {
      control = await move(page);
      await expect(
        control,
        `at ${width} px the reader's move gave a control the focus`
      ).toBeFocused();
      stood = await topOf(control);
      scrolled = await page.evaluate(() => Math.round(window.scrollY));
    });
    await sleep(2_500);
    await expect(
      control,
      `at ${width} px the control keeps the focus the reader gave it`
    ).toBeFocused();
    await expect(row, "the row drawn late took no focus").not.toBeFocused();
    expect(await whereIs(control), "the control the reader chose").toBe("in view");
    const now = await topOf(control);
    expect(
      Math.abs(now - stood),
      `the control stood at ${stood} px and is at ${now} px`
    ).toBeLessThanOrEqual(4);
    expect(await page.evaluate(() => Math.round(window.scrollY)), "the page scrolled").toBe(
      scrolled
    );
  });
}

// SLOW(>=2s): it seeds a document and twenty threads, follows o out of the Inbox and back with the list's read held, and waits out the row's landing.
test("in the Inbox, after more than five minutes in the document, a reader who types in the search field while Back reads the list again keeps the words and the caret there, and the list draws the rows that match", async ({
  page,
}) => {
  test.slow();
  await page.clock.install();
  await page.setViewportSize({ height: 900, width: 1440 });
  const seeded = await seedMany();
  const field = page.getByRole("searchbox", { name: "Search asks" });
  const questions: Readonly<Record<string, string>> = {
    [FAR]: FAR_QUESTION,
    [PLAN]: PLAN_QUESTION,
    [SECOND]: SECOND_QUESTION,
  };
  let words = "";
  const { decision } = await backToALateInboxRow(page, seeded, async (left) => {
    words = questions[left.block] ?? "";
    await field.click();
    await page.keyboard.type(words);
    await expect(field, "the words went into the search field").toHaveValue(words);
  });
  await sleep(2_500);
  await expect(field, "the search field keeps the focus").toBeFocused();
  await expect(field, "the words typed while the list loaded stay").toHaveValue(words);
  expect(
    await field.evaluate((box) =>
      box instanceof HTMLInputElement ? [box.selectionStart, box.selectionEnd] : []
    ),
    "the caret stays after the last word"
  ).toEqual([words.length, words.length]);
  await expect
    .poll(
      () =>
        inboxList(page)
          .locator("[data-inbox-row]")
          .evaluateAll((rows) => rows.map((each) => each.getAttribute("data-inbox-row"))),
      { message: `the list draws the rows that match "${words}"` }
    )
    .toEqual([decision.id]);
});

// SLOW(>=2s): it seeds two documents and twenty threads, and follows o out of the Threads tab once.
test("on a phone, Back after o from the focused row of an issue's Threads puts the row where it stood with the focus on it @phone-only", async ({
  page,
}) => {
  test.slow();
  const seeded = await seedMany();
  const threads = buildIssuePath({ key: seeded.key, kind: "threads" });
  await page.goto(threads);
  await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
    "data-issue-threads",
    "single"
  );
  const row = threadsRow(page, replyRowId(seeded.later));
  await keysTo(page, LIST, row);
  const top = await topOf(row);
  await page.keyboard.press("o");
  await expectCommentLanded(page, seeded);
  await page.goBack();
  await expectAt(page, threads, "Back after o from the row returned to the list");
  await expectRowBack(row, top, "the row o left from");
});

// SLOW(>=2s): it seeds a document and twenty threads, and follows o out of the Inbox twice.
test("on a phone, Back after o from the focused row of the Inbox puts the row where it stood with the focus on it, and Back after o from the open item brings the item back, whose own Back puts the row where it stood with the focus on it @phone-only", async ({
  page,
}) => {
  test.slow();
  const seeded = await seedMany();
  const spec = buildIssuePath({ key: seeded.key, kind: "spec" });
  const { decision, row } = await inboxRowLeft(page, seeded);
  const list = addressOf(page);
  const top = await topOf(row);
  await page.keyboard.press("o");
  await landedFromTheInbox(page, "a reader", `${spec}#b-${decision.block}`, decision);
  await page.goBack();
  await expectAt(page, list, "Back after o from the row returned to the list");
  await expectRowBack(row, top, "the row o left from");

  await page.keyboard.press("Enter");
  await expect(readingViewOf(page, decision.id), `Enter opened ${decision.name}`).toBeVisible();
  const open = addressOf(page);
  await page.keyboard.press("o");
  await landedFromTheInbox(page, "a reader", `${spec}#b-${decision.block}`, decision);
  await page.goBack();
  await expectAt(page, open, "Back after o from the open item returned to the item");
  await expect(readingViewOf(page, decision.id), "Back brought the item back").toBeVisible();
  await backToList(page);
  await expectAt(page, list, "the item's own Back returned to the list");
  await expectRowBack(row, top, "the row of the item o left from");
});
