/** @stack real the Inbox's pane reads the server's approvals, decisions, questions and threads with
 *  their replies, and the reader's writes go to it */
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getInbox,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import { asSession, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";

const INBOX = "/?assignee=everyone";
const agent = { actor: { id: "e2e-foot", kind: "session" as const }, as: "agent" as const };
const reader = { login: "alice" };

const WORDS =
  "The mirror keeps the lease while it retries, and the ledger reads the lease before each write, so a refused lease never reaches the ledger twice.";
const LONG_SPEC = [
  "# Ledger cluster move",
  "",
  ...Array.from({ length: 60 }, (_, n) => [`## Step ${n + 1}`, "", `Step ${n + 1}: ${WORDS}`, ""]),
]
  .flat()
  .join("\n");
const ALICE_ASKS = "Step 2 says about 25 minutes. Is that measured?";
const AGENT_ANSWERS = "Measured on staging last Thursday: 23 minutes for the whole move.";
const QUESTION = "Should the mirror keep retrying a refused lease, or hand it back at once?";
const OPTIONS = [
  { description: "The mirror retries for up to 60 seconds.", label: "Keep retrying" },
  { description: "The mirror asks again on its next cycle.", label: "Hand back at once" },
];
const BLOCK = "lease-window";

type Kind = "approval" | "decision" | "question" | "thread";

interface Seeded {
  readonly card: string;
  readonly row: string;
}

interface Config {
  readonly height: number;
  readonly width: number;
}

const WINDOWS: readonly Config[] = [
  { height: 900, width: 1440 },
  { height: 768, width: 1024 },
  { height: 844, width: 390 },
];

function replyText(place: number): string {
  return `Reply ${place}: ${place % 2 === 0 ? "the agent answers" : "alice asks"} about the lease window.`;
}

async function seedProject(): Promise<void> {
  await createProject({ key: "FOOT", name: "Foot" });
}

async function seedReplies(key: string, ask: string, count: number): Promise<void> {
  for (let place = 1; place <= count; place++) {
    await createComment(
      key,
      { ask_id: ask, body: replyText(place) },
      place % 2 === 1 ? reader : agent
    );
  }
}

async function seedApproval(): Promise<Seeded> {
  await seedProject();
  const issue = await createIssue({
    project: "FOOT",
    spec: LONG_SPEC,
    title: "Ledger cluster move",
  });
  const { ask } = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The mirror-first plan." }, agent)
  );
  await createComment(issue.key, { ask_id: ask.id, body: ALICE_ASKS }, reader);
  await createComment(issue.key, { ask_id: ask.id, body: AGENT_ANSWERS }, agent);
  return { card: "article[data-ask-card]", row: ask.id };
}

async function seedDecision(replies: number): Promise<Seeded> {
  await seedProject();
  const issue = await createIssue({
    project: "FOOT",
    spec: [
      "# Lease handover",
      "",
      LONG_SPEC,
      "",
      `:::ask{#${BLOCK} urgency="med" multiple="false" state="open"}`,
      "Which window does the mirror hold the lease for?",
      "",
      "- One minute",
      "- One hour",
      ":::",
      "",
    ].join("\n"),
    title: "Lease handover",
  });
  let ask = "";
  await expect
    .poll(async () => {
      ask = (await getInbox()).find((row) => row.block_id === BLOCK)?.id ?? "";
      return ask;
    })
    .not.toBe("");
  await seedReplies(issue.key, ask, replies);
  return { card: "article[data-ask-card]", row: ask };
}

async function seedQuestion(replies: number): Promise<Seeded> {
  await seedProject();
  const issue = await createIssue({ project: "FOOT", title: "Lease mirror" });
  const ask = await createAsk(issue.key, { options: OPTIONS, question: QUESTION }, agent);
  await seedReplies(issue.key, ask.id, replies);
  return { card: "article[data-ask-card]", row: ask.id };
}

async function seedThread(replies: number): Promise<Seeded> {
  await seedProject();
  await setLiveSessions([THREAD_SESSION]);
  const issue = await createIssue({ project: "FOOT", title: "Lease handover" });
  const root = await createComment(issue.key, {
    body: "How long does the mirror hold a refused lease before it hands it back?",
  });
  for (let place = 1; place <= replies; place++) {
    await createComment(
      issue.key,
      { body: replyText(place), reply_to: root.id },
      place % 2 === 0 ? asSession() : {}
    );
  }
  return { card: "article[data-inbox-thread-card]", row: replyRowId(root.id) };
}

function seedKind(kind: Kind, replies: number): Promise<Seeded> {
  switch (kind) {
    case "approval":
      return seedApproval();
    case "decision":
      return seedDecision(replies);
    case "question":
      return seedQuestion(replies);
    case "thread":
      return seedThread(replies);
  }
}

async function openItem(page: Page, config: Config, seeded: Seeded): Promise<Locator> {
  await page.setViewportSize({ height: config.height, width: config.width });
  await page.goto(INBOX);
  await selectRow(page, seeded.row);
  const card = (config.width >= 1024 ? inboxPane(page) : readingView(page))
    .locator(seeded.card)
    .first();
  await expect(card, "the open item").toBeVisible();
  await expect(foot(card).getByRole("textbox").first(), "the box in the foot").toBeVisible();
  return card;
}

function foot(card: Locator): Locator {
  return card.locator("[data-held-foot]").last();
}

function line(card: Locator): Locator {
  return foot(card).locator("[data-foot-line]");
}

function conversation(card: Locator): Locator {
  return foot(card).locator("[data-foot-conversation]");
}

function scroller(card: Locator): Locator {
  return card.getByTestId("inbox-pane-scroller");
}

async function twoFrames(page: Page): Promise<void> {
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
}

interface Box {
  readonly bottom: number;
  readonly height: number;
  readonly top: number;
}

async function boxOf(locator: Locator, what: string): Promise<Box> {
  await expect(locator, what).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  return { bottom: box.y + box.height, height: box.height, top: box.y };
}

/** The reader's place: a line of the document's text near the column's top, and where it is. */
async function readersLine(card: Locator): Promise<{ text: string; top: number } | null> {
  return scroller(card).evaluate((column) => {
    let at = column.querySelector<HTMLElement>("[data-test-reader-line]");
    if (at === null) {
      const top = column.getBoundingClientRect().top + 120;
      at =
        [...column.querySelectorAll<HTMLElement>("[data-ask-documents] *")].find(
          (one) =>
            one.childElementCount === 0 &&
            (one.textContent ?? "").trim().length >= 20 &&
            one.getBoundingClientRect().top >= top
        ) ?? null;
      at?.setAttribute("data-test-reader-line", "");
    }
    return at === null
      ? null
      : { text: (at.textContent ?? "").trim().slice(0, 80), top: at.getBoundingClientRect().top };
  });
}

async function readToTheMiddle(page: Page, card: Locator): Promise<void> {
  await expect(
    card.locator("[data-ask-documents]").getByText(/^Step 60:/),
    "the document drawn"
  ).toBeAttached();
  await scroller(card).evaluate((column) => {
    column.scrollTop = Math.round((column.scrollHeight - column.clientHeight) / 2);
  });
  await twoFrames(page);
}

async function shownReplies(card: Locator): Promise<string[]> {
  return conversation(card).evaluate((part) =>
    [
      ...part.querySelectorAll(
        "[data-foot-replies] [data-reply], [data-foot-replies] [data-inbox-reply]"
      ),
    ].map((reply) => reply.textContent?.match(/Reply \d+/)?.[0] ?? "?")
  );
}

/** The form the rule gives the conversation as the item opens: open where the item and the foot
 *  (its line and box) leave at least 35 % of the pane. */
async function formByTheRule(card: Locator): Promise<"line" | "open"> {
  return card.evaluate((frame) => {
    const column = frame.querySelector("[data-held-foot-slot]")?.parentElement;
    const scroller = column?.querySelector<HTMLElement>(":scope > [data-inbox-pane-scroller]");
    const item = scroller?.firstElementChild;
    const held = column?.querySelector<HTMLElement>("[data-held-foot]");
    if (!column || !scroller || !(item instanceof HTMLElement) || !held) {
      throw new Error("the item has no column, scroller or foot");
    }
    const style = getComputedStyle(scroller);
    const padding = Number.parseFloat(style.paddingTop) + Number.parseFloat(style.paddingBottom);
    const replies = held.querySelector<HTMLElement>("[data-foot-replies]")?.offsetHeight ?? 0;
    const free = column.clientHeight - item.offsetHeight - padding - (held.offsetHeight - replies);
    return free >= 0.35 * column.clientHeight ? "open" : "line";
  });
}

async function repliesArea(card: Locator): Promise<{ client: number; scroll: number }> {
  return foot(card)
    .locator("[data-foot-replies]")
    .evaluate((area) => ({ client: area.clientHeight, scroll: area.scrollHeight }));
}

for (const config of WINDOWS) {
  // SLOW(>=2s): one long approval with two replies seeded, then its conversation opened and closed.
  test(`S1 and S3 at ${config.width} px: a long approval opens with its conversation as one line above the box, and the line opens and closes it while the reader's line stays to the pixel`, async ({
    page,
  }) => {
    const card = await openItem(page, config, await seedApproval());
    await readToTheMiddle(page, card);
    await expect(conversation(card), "a long document leaves no room: one line").toHaveAttribute(
      "data-foot-conversation",
      "line"
    );
    await expect(line(card)).toContainText(AGENT_ANSWERS.slice(0, 24));
    await expect(line(card).locator("[data-foot-line-count]")).toContainText("2");
    const lineBox = await boxOf(line(card), "the line");
    const box = await boxOf(foot(card).getByRole("textbox").first(), "the box");
    expect(lineBox.bottom, "the line stands above the box").toBeLessThanOrEqual(box.top);
    const place = await readersLine(card);
    expect(place?.text, "a line of the document under the reader").toBeTruthy();

    await line(card).click();
    await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "open");
    await expect(foot(card).getByText(ALICE_ASKS)).toBeVisible();
    await expect(foot(card).getByText(AGENT_ANSWERS)).toBeVisible();
    const area = await repliesArea(card);
    expect(area.scroll, "two replies that fit stand in no scroller").toBeLessThanOrEqual(
      area.client + 1
    );
    await twoFrames(page);
    expect(await readersLine(card), "opening the conversation moves no line").toEqual(place);
    expect((await boxOf(line(card), "the line")).top, "the line stays where it is").toBe(
      lineBox.top
    );

    await line(card).click();
    await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "line");
    await twoFrames(page);
    expect(await readersLine(card), "closing it moves no line").toEqual(place);

    await line(card).click();
    await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "open");
    await page.keyboard.press("Escape");
    await expect(conversation(card), "Escape closes it").toHaveAttribute(
      "data-foot-conversation",
      "line"
    );
    expect(await readersLine(card)).toEqual(place);
  });
}

for (const [kind, count] of [
  ["question", 14],
  ["thread", 20],
] as const) {
  // SLOW(>=2s): one short item with many replies seeded, then its fold opened.
  test(`S8 at 1440 px: a ${kind} with ${count} replies shows its newest two replies last under the app's fold, in no scroller, and only replies unfolded past the room scroll, at most half of the pane`, async ({
    page,
  }) => {
    const card = await openItem(page, WINDOWS[0] as Config, await seedKind(kind, count));
    await page.waitForLoadState("networkidle");
    const form = await formByTheRule(card);
    await expect(conversation(card), "the form the rule gives").toHaveAttribute(
      "data-foot-conversation",
      form
    );
    if (form === "line") await line(card).click();
    await expect(line(card)).toHaveAttribute("aria-expanded", "true");
    await expect(line(card)).toContainText(`${count} replies`);
    const fold = foot(card).getByRole("button", { name: `Show ${count - 2} earlier replies` });
    await expect(fold).toBeVisible();
    await expect.poll(() => shownReplies(card)).toEqual([`Reply ${count - 1}`, `Reply ${count}`]);
    const folded = await repliesArea(card);
    expect(folded.scroll, "the newest replies fit: no scroller").toBeLessThanOrEqual(
      folded.client + 1
    );
    const areaBox = await boxOf(foot(card).locator("[data-foot-replies]"), "the replies");
    const lineBox = await boxOf(line(card), "the line");
    const box = await boxOf(foot(card).getByRole("textbox").first(), "the box");
    expect(areaBox.bottom, "the replies above the line").toBeLessThanOrEqual(lineBox.top + 1);
    expect(lineBox.bottom, "the line above the box").toBeLessThanOrEqual(box.top);

    await fold.click();
    await expect
      .poll(() => shownReplies(card))
      .toEqual(Array.from({ length: count }, (_, at) => `Reply ${at + 1}`));
    const unfolded = await repliesArea(card);
    const column = await card.evaluate((frame) => frame.clientHeight);
    expect(unfolded.scroll, "every reply is more than the room holds").toBeGreaterThan(
      unfolded.client
    );
    expect(unfolded.client, "the replies take at most half of the pane").toBeLessThanOrEqual(
      Math.ceil(column / 2) + 1
    );
    expect((await boxOf(line(card), "the line")).top, "the line stays where it is").toBe(
      lineBox.top
    );
  });
}

for (const kind of ["approval", "decision", "question", "thread"] as const) {
  // SLOW(>=2s): one item of each kind with three replies seeded, then its line pressed twice.
  test(`a ${kind}'s conversation has its line above the box closed and open, and the line closes and opens it`, async ({
    page,
  }) => {
    const card = await openItem(page, WINDOWS[0] as Config, await seedKind(kind, 3));
    await expect(line(card)).toBeVisible();
    await page.waitForLoadState("networkidle");
    await expect(conversation(card), "the form the rule gives").toHaveAttribute(
      "data-foot-conversation",
      await formByTheRule(card)
    );
    const first = await line(card).getAttribute("aria-expanded");
    for (const expanded of first === "true" ? ["false", "true"] : ["true", "false"]) {
      await line(card).click();
      await expect(line(card)).toHaveAttribute("aria-expanded", expanded);
      await expect(conversation(card)).toHaveAttribute(
        "data-foot-conversation",
        expanded === "true" ? "open" : "line"
      );
      const lineBox = await boxOf(line(card), "the line");
      const box = await boxOf(foot(card).getByRole("textbox").first(), "the box");
      expect(lineBox.bottom, "the line above the box").toBeLessThanOrEqual(box.top);
      expect(
        await scroller(card).evaluate(
          (column) =>
            column.querySelector("[data-reply], [data-inbox-reply]:not(:first-child)") !== null
        ),
        "no reply stands in the item"
      ).toBe(false);
    }
  });
}

/** The box in the foot: its label draws the field's frame, and its bottom edge is where the
 *  reader's eye rests while typing. */
function answerBox(card: Locator): Locator {
  return foot(card).locator("[data-whole-lines]").first();
}

async function wholeLines(card: Locator): Promise<{ lines: number; scrolls: boolean }> {
  return answerBox(card)
    .locator("textarea")
    .evaluate((field) => {
      const lineHeight = Number.parseFloat(getComputedStyle(field).lineHeight);
      return {
        lines: Math.round((field.clientHeight / lineHeight) * 100) / 100,
        scrolls: field.scrollHeight > field.clientHeight + 1,
      };
    });
}

for (const config of WINDOWS) {
  // SLOW(>=2s): one long approval seeded, then typed into, refused and sent at one width.
  test(`S2 and S5 at ${config.width} px: the approval's box starts one line high, grows to whole lines, names who it reaches only above it while it holds text, and its bottom does not move as the reader types, is refused or sends`, async ({
    page,
  }) => {
    const card = await openItem(page, config, await seedApproval());
    const box = answerBox(card);
    const touch = await page.evaluate(
      () => matchMedia("(width < 80rem) and (any-pointer: coarse)").matches
    );
    const head = foot(card).locator("[data-ask-box-head]");
    const reaches = foot(card).getByRole("button", { name: /^Reaches/ });
    const start = await boxOf(box, "the box");
    expect(Math.round(start.height), "an empty box is one 44 px row").toBe(44);
    await expect(reaches, "an empty box names nobody").toHaveCount(0);

    await box.click();
    await page.keyboard.type("The rollback step names no owner.");
    await expect(reaches, "a box with text names who it reaches").toBeVisible();
    const reach = await boxOf(reaches, "Reaches");
    expect(reach.bottom, "Reaches stands above the box").toBeLessThanOrEqual(start.top + 1);
    expect(
      Math.abs((await boxOf(box, "the box")).bottom - start.bottom),
      "S2: typing"
    ).toBeLessThanOrEqual(1);

    for (let line = 1; line <= 8; line++) {
      await page.keyboard.press("Shift+Enter");
      await page.keyboard.type(`Line ${line} of the note.`);
    }
    const shown = await wholeLines(card);
    expect(shown.scrolls, "the box scrolls past its cap").toBe(true);
    expect(shown.lines, "the box stops at whole lines").toBeCloseTo(touch ? 5 : 6, 1);
    expect(
      Math.abs((await boxOf(box, "the box")).bottom - start.bottom),
      "S2: growing"
    ).toBeLessThanOrEqual(1);

    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("Backspace");
    await expect(reaches, "the emptied box names nobody").toHaveCount(0);
    await foot(card).locator("[data-ask-request-changes]").click();
    await expect(head, "S5: the reason's label stands above the box").toContainText("Reason");
    expect(
      Math.abs((await boxOf(box, "the box")).bottom - start.bottom),
      "S5: asked for a reason"
    ).toBeLessThanOrEqual(1);
    const send = foot(card).getByRole("button", { name: "Send request for changes" });
    // A refused button keeps its place and answers a press with its reason.
    await send.click({ force: true });
    await expect(head.locator("p"), "S5: the refusal stands above the box").not.toHaveCount(0);
    expect(
      Math.abs((await boxOf(box, "the box")).bottom - start.bottom),
      "S5: refused"
    ).toBeLessThanOrEqual(1);

    await box.click();
    await page.keyboard.type("Please name an owner for the rollback step.");
    await send.click();
    await expect(foot(card).locator("[data-ask-request-changes]")).toHaveCount(0);
  });
}
