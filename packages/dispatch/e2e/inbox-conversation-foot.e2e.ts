/** @stack real the Inbox's pane reads the server's approvals, decisions, questions and threads with
 *  their replies, and the reader's writes go to it */
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getInbox,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { turnOnCheckIn } from "./check-ins";
import { pressFaults } from "./design-audits";
import { holdFirstRequest } from "./editor";
import { openDisplayMenu, pickDisplay, shutDisplayMenu } from "./filters";
import { drawer } from "./inbox-drawer";
import { inboxPane, openFootConversation, readingView, selectRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { keyboardFollowsFocus, PHONE_KEYBOARD } from "./phone-keyboard";
import { inboxRead, openInboxDrawer } from "./pick-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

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

type Kind = "agent" | "answered" | "approval" | "decision" | "message" | "question" | "thread";

interface Seeded {
  readonly card: string;
  readonly key?: string;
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

async function seedApproval(project = true): Promise<Seeded> {
  if (project) await seedProject();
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
  return { card: "article[data-ask-card]", key: issue.key, row: ask.id };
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

async function seedQuestion(replies: number, project = true): Promise<Seeded> {
  if (project) await seedProject();
  const issue = await createIssue({ project: "FOOT", title: "Lease mirror" });
  const ask = await createAsk(issue.key, { options: OPTIONS, question: QUESTION }, agent);
  await seedReplies(issue.key, ask.id, replies);
  return { card: "article[data-ask-card]", key: issue.key, row: ask.id };
}

async function seedThread(replies: number, project = true): Promise<Seeded> {
  if (project) await seedProject();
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
  return { card: "article[data-inbox-thread-card]", key: issue.key, row: replyRowId(root.id) };
}

async function seedMessage(replies: number, project = true): Promise<Seeded> {
  if (project) await seedProject();
  await setLiveSessions([THREAD_SESSION]);
  const issue = await createIssue({ project: "FOOT", title: "Lease message" });
  const root = await createMessage(issue.key, { body: "Which build holds the lease?" });
  for (let place = 1; place <= replies; place++) {
    await createMessage(
      issue.key,
      { body: replyText(place), in_reply_to: root.id },
      place % 2 === 0 || place === replies ? asSession() : {}
    );
  }
  return { card: "article[data-inbox-thread-card]", row: replyRowId(root.id) };
}

async function seedAgent(replies: number): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  const thread = await seedAgentThread({
    body: "Who holds the lease now?",
    delivery: "aside",
    replies: Array.from({ length: replies }, (_, at) => replyText(at + 1)),
  });
  return { card: "article[data-inbox-thread-card]", row: agentRowId(thread) };
}

async function seedAnswered(replies: number, project = true): Promise<Seeded> {
  if (project) await seedProject();
  await setLiveSessions([THREAD_SESSION]);
  const issue = await createIssue({ project: "FOOT", title: "Lease answer" });
  const ask = await seedAskThread(issue.key, "Ship the lease?", replyText(1));
  for (let place = 2; place <= replies; place++) {
    await createComment(issue.key, { ask_id: ask, body: replyText(place) }, asSession());
  }
  return { card: "article[data-ask-card]", row: replyRowId(ask) };
}

function seedKind(kind: Kind, replies: number): Promise<Seeded> {
  switch (kind) {
    case "agent":
      return seedAgent(replies);
    case "answered":
      return seedAnswered(replies);
    case "message":
      return seedMessage(replies);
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

async function formByTheRule(card: Locator): Promise<"line" | "open"> {
  await expect(
    scroller(card).locator('[aria-busy="true"]'),
    "the item is drawn before the rule is read"
  ).toHaveCount(0);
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

    await line(card).click();
    await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "open");
    const copy = foot(card).locator("[data-reply] [data-copy-ref] button").last();
    await copy.focus();
    await expect(copy, "a control of a reply holds the focus").toBeFocused();
    await page.keyboard.press("Escape");
    await expect(conversation(card), "Escape on a reply's control closes it").toHaveAttribute(
      "data-foot-conversation",
      "line"
    );
    await expect(line(card), "the focus goes to the line").toBeFocused();
    await twoFrames(page);
    expect(await readersLine(card), "the focus moves no line").toEqual(place);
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

for (const kind of [
  "agent",
  "answered",
  "approval",
  "decision",
  "message",
  "question",
  "thread",
] as const) {
  // SLOW(>=2s): one item of each kind with three replies seeded, then its line pressed twice.
  test(`a ${kind}'s conversation has its line above the box closed and open, and the line closes and opens it`, async ({
    page,
  }) => {
    const card = await openItem(page, WINDOWS[0] as Config, await seedKind(kind, 3));
    await expect(line(card)).toBeVisible();
    await expect(
      foot(card).getByRole("textbox").first(),
      "every kind's box names what it writes"
    ).toHaveAttribute(
      "placeholder",
      kind === "approval" || kind === "decision" || kind === "question" ? /\S/ : "Reply"
    );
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

for (const config of WINDOWS) {
  // SLOW(>=2s): six items of six kinds seeded, then each opened at one width.
  test(`at ${config.width} px the box and its foot stand in one place for every kind of item`, async ({
    page,
  }) => {
    const kinds: Readonly<Record<string, Seeded>> = {
      approval: await seedApproval(),
      question: await seedQuestion(3, false),
      thread: await seedThread(3, false),
      message: await seedMessage(3, false),
      answered: await seedAnswered(3, false),
      agent: await seedAgent(3),
    };
    const places: Record<string, { box: number; line: number; row: number }> = {};
    for (const [kind, seeded] of Object.entries(kinds)) {
      const card = await openItem(page, config, seeded);
      await expect(line(card), kind).toBeVisible();
      await page.waitForLoadState("networkidle");
      if ((await line(card).getAttribute("aria-expanded")) === "true") await line(card).click();
      await expect(line(card)).toHaveAttribute("aria-expanded", "false");
      await twoFrames(page);
      const bottom = (await boxOf(card, `the ${kind}'s card`)).bottom;
      const textbox = foot(card).getByRole("textbox").first();
      places[kind] = {
        box: Math.round(bottom - (await boxOf(textbox, `the ${kind}'s box`)).top),
        line: Math.round(bottom - (await boxOf(line(card), `the ${kind}'s line`)).top),
        row: Math.round((await boxOf(foot(card), `the ${kind}'s foot`)).height),
      };
    }
    const first = places.approval;
    expect(places, "every kind's line, box and foot").toEqual(
      Object.fromEntries(Object.keys(kinds).map((kind) => [kind, first]))
    );
  });
}

// SLOW(>=2s): an approval seeded, then opened at five widths.
test("by touch each button at the foot of an approval takes a 44 px press of its own, and they stand in one row of one height", async ({
  browser,
}) => {
  const seeded = await seedApproval();
  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    for (const width of [1440, 1280, 1024, 800, 390]) {
      const card = await openItem(page, { height: 844, width }, seeded);
      const controls = foot(card).locator("[data-ask-box-controls]");
      const buttons = controls.getByRole("button", {
        name: /^(Reply|More actions|Approve|Request changes)$/,
      });
      await expect(buttons, `the buttons at ${width} px`).toHaveCount(4);
      await page.waitForLoadState("networkidle");
      const rows = new Set<string>();
      for (const button of await buttons.all()) {
        const name = (await button.getAttribute("aria-label")) ?? (await button.textContent());
        const box = await boxOf(button, `${name}`);
        rows.add(`${Math.round(box.top)} to ${Math.round(box.bottom)}`);
        expect
          .soft(
            await pressFaults(button, "[data-ask-box-controls] button, [data-held-foot] textarea"),
            `${name} at ${width} px`
          )
          .toEqual([]);
      }
      expect.soft([...rows], `the rows of the foot at ${width} px`).toHaveLength(1);
    }
  } finally {
    await alice.close();
  }
});

interface DrawnReplies {
  readonly atTop: string;
  readonly inView: readonly string[];
  readonly order: readonly string[];
  readonly scrolled: number;
  readonly spare: number;
  readonly topOf: Readonly<Record<string, number>>;
}

async function drawnReplies(card: Locator): Promise<DrawnReplies> {
  return foot(card)
    .locator("[data-foot-replies]")
    .evaluate((area) => {
      const room = area.getBoundingClientRect();
      const replies = [...area.querySelectorAll("[data-reply], [data-inbox-thread-turn]")]
        .map((reply) => {
          const box = reply.getBoundingClientRect();
          return {
            bottom: box.bottom - room.top,
            label: reply.textContent?.match(/Reply \d+|Mine/)?.[0] ?? "?",
            top: box.top - room.top,
          };
        })
        .sort((one, other) => one.top - other.top);
      return {
        atTop: replies.find((reply) => reply.bottom > 1)?.label ?? "none",
        inView: replies
          .filter((reply) => reply.top >= -1 && reply.top < room.height)
          .map((reply) => reply.label),
        order: replies.map((reply) => reply.label),
        scrolled: area.scrollTop,
        spare: area.scrollHeight - area.clientHeight,
        topOf: Object.fromEntries(replies.map((reply) => [reply.label, reply.top])),
      };
    });
}

async function showEarlierReplies(card: Locator): Promise<void> {
  await foot(card)
    .getByRole("button", { name: /^Show \d+ earlier repl/ })
    .click();
  await expect(foot(card).getByRole("button", { name: "Show fewer replies" })).toBeVisible();
}

function scrollReplies(card: Locator, place: number): Promise<void> {
  return foot(card)
    .locator("[data-foot-replies]")
    .evaluate((area, top) => {
      area.scrollTop = top;
    }, place);
}

type Conversed = "approval" | "question" | "thread";

async function seedTallReplies(
  kind: Conversed
): Promise<{ say: (body: string) => Promise<unknown>; seeded: Seeded }> {
  const seeded = await seedKind(kind, 0);
  const root = seeded.row.replace(/^reply:/, "");
  const say = (body: string) =>
    createComment(
      seeded.key ?? "",
      kind === "thread" ? { body, reply_to: root } : { ask_id: root, body },
      asSession()
    );
  for (let place = 1; place <= 6; place++) await say(`${replyText(place)}\n\n${WORDS}`);
  return { say, seeded };
}

const LABELS = Array.from({ length: 6 }, (_, place) => `Reply ${place + 1}`);

function labelled(replies: DrawnReplies): readonly string[] {
  return replies.order.filter((label) => label !== "?");
}

async function readNewestFirst(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.localStorage.setItem("dispatch.inbox.thread-order:alice", "newest");
  });
}

for (const config of [
  { height: 900, width: 1440 },
  { height: 844, width: 390 },
] as const) {
  const phone = config.width < 1024 ? " @phone" : "";
  for (const kind of ["approval", "thread"] as const) {
    // SLOW(>=2s): one item with six tall replies seeded, read with Thread order on "Newest first", then a reply sent.
    test(`Part 5 at ${config.width} px: with Thread order on Newest first ${kind === "approval" ? "an approval of a long document" : "a comment thread"} opens its conversation at the newest reply, at the top of the replies and above the box, and shows the reader's own reply there after Send${phone}`, async ({
      page,
    }) => {
      const { seeded } = await seedTallReplies(kind);
      await readNewestFirst(page);
      const card = await openItem(page, config, seeded);
      if (kind === "approval") {
        await expect(conversation(card), "a long document leaves no room").toHaveAttribute(
          "data-foot-conversation",
          "line"
        );
        await expect(line(card), "the closed line names the newest reply").toContainText("Reply 6");
      }
      await openFootConversation(foot(card));
      await twoFrames(page);
      if (kind === "approval") {
        const folded = await drawnReplies(card);
        expect(folded.scrolled, "the conversation opens at its newest reply").toBe(0);
        expect(folded.atTop).toBe("Reply 6");
        await showEarlierReplies(card);
        await scrollReplies(card, 0);
        await twoFrames(page);
      }

      const opened = await drawnReplies(card);
      expect(labelled(opened), "the replies stand newest first").toEqual([...LABELS].reverse());
      expect(opened.spare, "more replies than the foot has room for").toBeGreaterThan(100);
      expect(opened.scrolled, "the conversation opens at its newest reply").toBe(0);
      expect(opened.atTop).toBe("Reply 6");
      const replies = await boxOf(foot(card).locator("[data-foot-replies]"), "the replies");
      const lineBox = await boxOf(line(card), "the line");
      const box = foot(card).getByRole("textbox").first();
      const boxPlace = await boxOf(box, "the box");
      expect(replies.bottom, "the replies above the line").toBeLessThanOrEqual(lineBox.top + 1);
      expect(lineBox.bottom, "the line above the box").toBeLessThanOrEqual(boxPlace.top);

      await scrollReplies(card, opened.spare);
      await box.click();
      await page.keyboard.type("Mine: the lease goes back at once.");
      await foot(card)
        .getByRole("button", { name: /^(Reply|Send)$/ })
        .click();
      await expect(box, "the reply is sent").toHaveValue("");
      await expect
        .poll(async () => (await drawnReplies(card)).order[0], {
          message: "the reader's own reply stands first",
        })
        .toBe("Mine");
      await twoFrames(page);
      const sent = await drawnReplies(card);
      expect(sent.scrolled, "the reader's own reply is shown").toBe(0);
      expect(sent.inView).toContain("Mine");

      await line(card).click();
      await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "line");
      await expect(line(card), "the closed line names the newest reply").toContainText("Mine");
    });
  }

  // SLOW(>=2s): one thread with six tall replies seeded, then two more posted while its conversation is read.
  test(`at ${config.width} px under Newest first a reply that arrives comes in above: a reader at the newest sees it, and a reader on older words keeps them in place${phone}`, async ({
    page,
  }) => {
    const { say, seeded } = await seedTallReplies("thread");
    await readNewestFirst(page);
    const card = await openItem(page, config, seeded);
    await openFootConversation(foot(card));
    await twoFrames(page);
    expect((await drawnReplies(card)).atTop).toBe("Reply 6");

    await say(`${replyText(7)}\n\n${WORDS}`);
    await expect(conversation(card).getByText("Reply 7")).toBeVisible();
    await twoFrames(page);
    const newest = await drawnReplies(card);
    expect(newest.scrolled, "the reader at the newest sees the reply that arrived").toBe(0);
    expect(newest.atTop).toBe("Reply 7");

    await scrollReplies(card, Math.round(newest.topOf["Reply 5"] ?? 0));
    await twoFrames(page);
    const before = await drawnReplies(card);
    expect(before.atTop, "the reader is on older words").toBe("Reply 5");
    await say(`${replyText(8)}\n\n${WORDS}`);
    await expect
      .poll(async () => (await drawnReplies(card)).order[0], { message: "the reply comes in" })
      .toBe("Reply 8");
    await twoFrames(page);
    const after = await drawnReplies(card);
    expect(
      Math.abs((after.topOf["Reply 5"] ?? Number.NaN) - (before.topOf["Reply 5"] ?? 0)),
      "the words under the reader do not move"
    ).toBeLessThanOrEqual(1);
  });
}

interface Typed {
  readonly caret: readonly [number, number];
  readonly focused: boolean;
  readonly top: number;
  readonly value: string;
}

function typedBox(box: Locator): Promise<Typed> {
  return box.evaluate((field) => {
    if (!(field instanceof HTMLTextAreaElement)) throw new Error("the box is no textarea");
    return {
      caret: [field.selectionStart, field.selectionEnd] as const,
      focused: document.activeElement === field,
      top: field.getBoundingClientRect().top,
      value: field.value,
    };
  });
}

function topOf(locator: Locator): Promise<number> {
  return locator.evaluate((node) => node.getBoundingClientRect().top);
}

for (const config of [
  { height: 900, width: 1440 },
  { height: 844, width: 390 },
] as const) {
  const phone = config.width < 1024;
  for (const placed of ["as they opened", "scrolled by the reader to the newest"] as const) {
    // SLOW(>=2s): one question with six tall replies seeded, then two more posted while the reader types in its box.
    test(`at ${config.width} px under Oldest first, with the replies ${placed}, a reader who types in the box while two replies arrive keeps the caret, the words, the question and the first reply in view in place${phone ? " with the keyboard open @phone" : ""}`, async ({
      page,
    }) => {
      const { say, seeded } = await seedTallReplies("question");
      const card = await openItem(page, config, seeded);
      await openFootConversation(foot(card));
      await twoFrames(page);
      if (placed === "scrolled by the reader to the newest") {
        await scrollReplies(card, (await drawnReplies(card)).spare);
        await twoFrames(page);
        expect((await drawnReplies(card)).inView, "the newest reply in view").toContain("Reply 6");
      }
      if (phone) await keyboardFollowsFocus(page, config.height - PHONE_KEYBOARD);
      const box = foot(card).getByRole("textbox").first();
      await box.click();
      await page.keyboard.type("The lease goes back at once");
      for (let step = 0; step < 8; step++) await page.keyboard.press("ArrowLeft");
      await twoFrames(page);
      const question = card.getByText(QUESTION).first();
      const typed = await typedBox(box);
      const questionTop = await topOf(question);
      const replies = await drawnReplies(card);
      expect(typed.caret, "the caret inside the words").toEqual([19, 19]);

      await say(`${replyText(7)}\n\n${WORDS}`);
      await say(`${replyText(8)}\n\n${WORDS}`);
      await expect(
        conversation(card).getByText(/^Reply 8:/),
        "both replies arrived"
      ).toBeAttached();
      await twoFrames(page);
      await twoFrames(page);
      const after = await typedBox(box);
      expect(after.focused, "the box keeps the focus").toBe(true);
      expect(after.value, "the words").toBe(typed.value);
      expect(after.caret, "the caret").toEqual(typed.caret);
      expect(Math.abs(after.top - typed.top), "the box stays in place").toBeLessThanOrEqual(1);
      expect(
        Math.abs((await topOf(question)) - questionTop),
        "the question stays in place"
      ).toBeLessThanOrEqual(1);
      const arrived = await drawnReplies(card);
      expect(arrived.atTop, "the first reply in view").toBe(replies.atTop);
      expect(
        Math.abs(
          (arrived.topOf[replies.atTop] ?? Number.NaN) - (replies.topOf[replies.atTop] ?? 0)
        ),
        "the first reply in view stays in place"
      ).toBeLessThanOrEqual(1);
      await page.keyboard.type(" now");
      await expect(box, "the next keys go in at the caret").toHaveValue(
        "The lease goes back now at once"
      );
    });
  }
}

for (const kind of ["approval", "thread"] as const) {
  // SLOW(>=2s): one item with six tall replies seeded, its order then changed twice in View while the conversation is open.
  test(`at 1440 px a change of Thread order in View turns the open conversation of ${kind === "approval" ? "an approval" : "a comment thread"} around at once and shows its newest reply`, async ({
    page,
  }) => {
    const { seeded } = await seedTallReplies(kind);
    const card = await openItem(page, WINDOWS[0] as Config, seeded);
    await openFootConversation(foot(card));
    await twoFrames(page);
    if (kind === "approval") {
      await showEarlierReplies(card);
      await twoFrames(page);
    }
    const opened = await drawnReplies(card);
    expect(labelled(opened), "Oldest first to begin with").toEqual(LABELS);

    for (const [order, expected] of [
      ["newest", [...LABELS].reverse()],
      ["oldest", LABELS],
    ] as const) {
      await scrollReplies(card, Math.round(opened.spare / 2));
      const menu = await openDisplayMenu(page);
      await pickDisplay(menu, "Thread order", order);
      await expect
        .poll(async () => labelled(await drawnReplies(card)), {
          message: `the replies stand ${order} first`,
        })
        .toEqual(expected);
      await twoFrames(page);
      const turned = await drawnReplies(card);
      expect(turned.inView, `${order} first shows the newest reply`).toContain("Reply 6");
      expect(
        order === "newest" ? turned.scrolled : turned.spare - turned.scrolled,
        `${order} first stands at the newest reply's end`
      ).toBeLessThanOrEqual(1);
      await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "open");
      await shutDisplayMenu(page);
    }
  });
}

function answerBox(card: Locator): Locator {
  return foot(card).locator("[data-held-foot-box] textarea").first();
}

async function sendFace(send: Locator): Promise<{ fill: string; ink: string }> {
  return send.evaluate(async (button) => {
    await Promise.all(
      document
        .getAnimations()
        .filter((animation) => animation instanceof CSSTransition)
        .map((animation) => animation.finished.catch(() => undefined))
    );
    let fill = "";
    for (
      let node: Element | null = button;
      node !== null && fill === "";
      node = node.parentElement
    ) {
      const color = getComputedStyle(node).backgroundColor;
      if (!/^transparent$|[,/] 0\)$/u.test(color)) fill = color;
    }
    return { fill, ink: getComputedStyle(button).color };
  });
}

for (const config of [WINDOWS[0], WINDOWS[2]] as Config[]) {
  test(`at ${config.width} px an answered question's Reply looks as a question's Ask back does, with the box empty and with words in it`, async ({
    page,
  }) => {
    const asked = await seedQuestion(0);
    const answered = await seedAnswered(1, false);
    const faces: Record<string, unknown> = {};
    for (const [kind, seeded, name] of [
      ["question", asked, "Ask back"],
      ["answered", answered, "Reply"],
    ] as const) {
      const card = await openItem(page, config, seeded);
      const send = foot(card).getByRole("button", { exact: true, name });
      const empty = await sendFace(send);
      await answerBox(card).fill("Hold the lease until the ledger answers.");
      await expect(send, `${name} takes a press once the box holds words`).not.toHaveAttribute(
        "aria-disabled",
        "true"
      );
      const written = await sendFace(send);
      await answerBox(card).fill("");
      faces[kind] = { empty, written };
    }
    expect(faces.answered).toEqual(faces.question);
  });
}

async function footRoom(card: Locator): Promise<{ pane: number; taken: number }> {
  await expect(scroller(card).locator('[aria-busy="true"]')).toHaveCount(0);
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
    return {
      pane: column.clientHeight,
      taken: item.offsetHeight + padding + held.offsetHeight - replies,
    };
  });
}

for (const config of WINDOWS.slice(0, 2)) {
  // SLOW(>=2s): one question with three replies seeded, then opened in two window heights beside the bound.
  test(`replies at the foot at ${config.width} px: an item opens with its replies open where it and the rest of the foot leave 36 % of the pane free, and folded where they leave 34 %`, async ({
    page,
  }) => {
    const seeded = await seedQuestion(3);
    const first = await footRoom(await openItem(page, config, seeded));
    for (const [share, form] of [
      [0.34, "line"],
      [0.36, "open"],
    ] as const) {
      const height = Math.round(config.height + first.taken / (1 - share) - first.pane);
      const card = await openItem(page, { height, width: config.width }, seeded);
      const room = await footRoom(card);
      expect(
        Math.abs((room.pane - room.taken) / room.pane - share),
        `the seed leaves ${share * 100} % of the pane free`
      ).toBeLessThan(0.004);
      await expect(conversation(card), `${share * 100} % free`).toHaveAttribute(
        "data-foot-conversation",
        form
      );
    }
  });
}

const SHORT_SPEC = ["# Lease handover", "", `Step 1: ${WORDS}`, ""].join("\n");

type Opening = "approval" | "decision" | "decision's thread";

async function seedOpening(kind: Opening): Promise<Seeded> {
  if (kind === "approval") {
    await seedProject();
    const issue = await createIssue({ project: "FOOT", spec: SHORT_SPEC, title: "Lease handover" });
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { summary: "The mirror-first plan." }, agent)
    );
    await seedReplies(issue.key, ask.id, 3);
    return { card: "article[data-ask-card]", key: issue.key, row: ask.id };
  }
  if (kind === "decision's thread") {
    await setLiveSessions([THREAD_SESSION]);
    const seeded = await seedDecision(0);
    await answerAsk(seeded.row, { expected_edited_at: null, selected: ["One minute"] });
    for (let place = 1; place <= 2; place++) {
      await createComment("FOOT-1", { ask_id: seeded.row, body: replyText(place) }, asSession());
    }
    return { card: "article[data-ask-card]", row: replyRowId(seeded.row) };
  }
  const seeded = await seedDecision(0);
  await createComment("FOOT-1", { ask_id: seeded.row, body: ALICE_ASKS }, reader);
  for (let place = 1; place <= 5; place++) {
    const body = `${replyText(place)}\n\n${WORDS}\n\n${WORDS}`;
    await createComment("FOOT-1", { ask_id: seeded.row, body }, agent);
  }
  return seeded;
}

async function watchFootForms(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const forms: string[] = [];
    Reflect.set(window, "__footForms", forms);
    const watch = () => {
      const lines = document.querySelectorAll(
        '[data-testid="inbox-pane"] [data-held-foot] [data-foot-line]'
      );
      const line = lines[lines.length - 1];
      if (line !== undefined) {
        const form = line.getAttribute("aria-expanded") === "true" ? "open" : "line";
        if (forms.at(-1) !== form) forms.push(form);
      }
      requestAnimationFrame(watch);
    };
    requestAnimationFrame(watch);
  });
}

function footForms(page: Page): Promise<string> {
  return page.evaluate(() => {
    const forms: unknown = Reflect.get(window, "__footForms");
    return Array.isArray(forms) ? forms.join(" then ") : "no watch";
  });
}

async function itemSettles(page: Page, card: Locator, lastWords: RegExp): Promise<void> {
  await expect(card.getByText(lastWords).first(), "the item's last words drawn").toBeAttached();
  await inboxPane(page)
    .getByTestId("inbox-pane-scroller")
    .evaluate((column) => {
      const { promise, resolve } = Promise.withResolvers<void>();
      let last = -1;
      let held = 0;
      const watch = () => {
        const item = column.firstElementChild;
        const height = item instanceof HTMLElement ? item.offsetHeight : -1;
        const drawing = column.querySelector('[aria-busy="true"]') !== null;
        held = !drawing && height === last ? held + 1 : 0;
        last = height;
        if (held >= 30) resolve();
        else requestAnimationFrame(watch);
      };
      requestAnimationFrame(watch);
      return promise;
    });
}

for (const [kind, height, form] of [
  ["decision", 900, "line"],
  ["decision's thread", 900, "line"],
  ["approval", 900, "line"],
  ["approval", 1300, "open"],
] as const) {
  // SLOW(>=2s): one item seeded with its replies, then watched in every frame from its opening until it has drawn its last part.
  test(`replies at the foot at 1440 × ${height} px: a ${kind === "approval" ? "short approval" : kind}'s conversation keeps one form, ${form === "open" ? "open" : "folded"}, from its first frame until the item has drawn its last part`, async ({
    page,
  }) => {
    await watchFootForms(page);
    const seeded = await seedOpening(kind);
    const card = await openItem(page, { height, width: 1440 }, seeded);
    await itemSettles(page, card, kind === "approval" ? /^Step 1:/ : /^Step 60:/);
    expect(await footForms(page), "the forms the conversation took, frame by frame").toBe(form);
  });
}

// SLOW(>=2s): one long approval with two replies seeded, then its folded line read.
test("replies at the foot at 1440 px: the folded line names who wrote the newest reply and when, then its first words and the number of replies", async ({
  page,
}) => {
  const card = await openItem(page, WINDOWS[0] as Config, await seedApproval());
  await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "line");
  const parts = await line(card)
    .locator("[data-foot-line-text]")
    .evaluate((text) => [...text.children].map((part) => part.textContent?.trim() ?? ""));
  const [writer = "", when = "", words = ""] = parts;
  expect(writer, "who wrote the newest reply").not.toBe("");
  expect(writer, "the agent wrote it, not the reader").not.toBe("You");
  expect(when, "when the newest reply was written").toMatch(/^(just now|\d+[mhd])$/);
  expect(words, "the newest reply's first words").toContain(AGENT_ANSWERS.slice(0, 24));
  await expect(line(card).locator("[data-foot-line-count]")).toContainText("2");
});

// SLOW(>=2s): a long approval, a question and a thread seeded, then lines pressed, items switched and the page reloaded.
test("replies at the foot at 1440 px: the reader's own fold or unfold holds for that item when they come back to it, until the page reloads", async ({
  page,
}) => {
  const approval = await seedApproval();
  const question = await seedQuestion(2, false);
  const thread = await seedThread(2, false);
  const opened = async (seeded: Seeded): Promise<Locator> => {
    await selectRow(page, seeded.row);
    const card = inboxPane(page)
      .locator(seeded === thread ? seeded.card : `article[data-ask-card="${seeded.row}"]`)
      .first();
    await expect(card, "the open item").toBeVisible();
    await expect(line(card), "the line").toBeVisible();
    return card;
  };
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(INBOX);
  const pressed = new Map<string, "line" | "open">();
  for (const seeded of [question, approval]) {
    const card = await opened(seeded);
    const rule = await formByTheRule(card);
    await expect(conversation(card), "the form the rule gives").toHaveAttribute(
      "data-foot-conversation",
      rule
    );
    const chosen = rule === "open" ? "line" : "open";
    await line(card).click();
    await expect(conversation(card), "the reader's press").toHaveAttribute(
      "data-foot-conversation",
      chosen
    );
    pressed.set(seeded.row, chosen);
  }
  const other = await opened(thread);
  await expect(conversation(other), "another item follows the rule").toHaveAttribute(
    "data-foot-conversation",
    await formByTheRule(other)
  );
  for (const seeded of [question, approval]) {
    const card = await opened(seeded);
    await expect(conversation(card), "the item comes back as the reader left it").toHaveAttribute(
      "data-foot-conversation",
      pressed.get(seeded.row) ?? ""
    );
  }
  await page.reload();
  for (const seeded of [question, approval]) {
    const card = await opened(seeded);
    await expect(conversation(card), "after a reload the rule decides again").toHaveAttribute(
      "data-foot-conversation",
      await formByTheRule(card)
    );
  }
});

// SLOW(>=2s): a thread with two replies seeded, then its replies folded and a reply sent.
test("replies at the foot at 1440 px: a reply sent while the replies are folded opens them at that reply", async ({
  page,
}) => {
  const replies = await openItem(page, WINDOWS[0] as Config, await seedThread(2));
  if ((await conversation(replies).getAttribute("data-foot-conversation")) === "open") {
    await line(replies).click();
  }
  await expect(conversation(replies), "the replies folded").toHaveAttribute(
    "data-foot-conversation",
    "line"
  );
  const box = foot(replies).getByRole("textbox").first();
  await box.click();
  await page.keyboard.type("Sent while the replies are folded.");
  await page.keyboard.press("Control+Enter");
  await expect(box, "the reply is sent").toHaveValue("");
  await expect(conversation(replies), "the sent reply opens them").toHaveAttribute(
    "data-foot-conversation",
    "open"
  );
  await expect(
    conversation(replies).getByText("Sent while the replies are folded.")
  ).toBeInViewport();
});

// SLOW(>=2s): an answered question and a thread seeded, then a Reply held while the reader is on the thread.
test("replies at the foot at 1440 px: a reply that lands while the reader is on another item opens that item's folded replies at it when the reader comes back", async ({
  page,
}) => {
  const answered = await seedAnswered(2);
  const other = await seedThread(2, false);
  const card = await openItem(page, WINDOWS[0] as Config, answered);
  if ((await conversation(card).getAttribute("data-foot-conversation")) === "open") {
    await line(card).click();
  }
  await expect(conversation(card), "the replies folded").toHaveAttribute(
    "data-foot-conversation",
    "line"
  );
  const sent = "Sent while the reader reads another item.";
  const post = await holdFirstRequest(page, /\/comments$/, { method: "POST" });
  await answerBox(card).fill(sent);
  await foot(card).getByRole("button", { exact: true, name: "Reply" }).click();
  const held = await post.held;
  await selectRow(page, other.row);
  await expect(inboxPane(page).locator(other.card).first(), "the other item").toBeVisible();
  let landed = false;
  const readBack = page.waitForRequest(
    (request) => landed && request.method() === "GET" && inboxRead(new URL(request.url()))
  );
  const response = await held.fetch();
  await held.fulfill({ response });
  landed = true;
  expect(response.status(), "the server took the reply").toBe(201);
  await (await (await readBack).response())?.finished();
  await twoFrames(page);
  await selectRow(page, answered.row);
  const back = inboxPane(page).locator(answered.card).first();
  await expect(back, "the answered question again").toBeVisible();
  await expect(conversation(back), "the reply opened its replies").toHaveAttribute(
    "data-foot-conversation",
    "open"
  );
  await expect(
    conversation(back).getByText(sent),
    "the reply in the open replies"
  ).toBeInViewport();
});

// SLOW(>=2s): a question with one reply seeded, then a second posted while the reader types in its box.
test("replies at the foot at 1440 px under Oldest first: a reply that arrives while the reader types comes in below the few replies there and moves none of them, until the box lets go of the focus", async ({
  page,
}) => {
  const seeded = await seedQuestion(1);
  const card = await openItem(page, WINDOWS[0] as Config, seeded);
  await openFootConversation(foot(card));
  await twoFrames(page);
  const area = foot(card).locator("[data-foot-replies]");
  const first = area.getByText(/^Reply 1:/);
  const box = foot(card).getByRole("textbox").first();
  await box.click();
  await page.keyboard.type("The lease goes back at once");
  await twoFrames(page);
  expect((await drawnReplies(card)).spare, "the replies fit under the height cap").toBe(0);
  const before = { box: (await typedBox(box)).top, first: await topOf(first) };

  await createComment(seeded.key ?? "", { ask_id: seeded.row, body: replyText(2) }, agent);
  await expect(area.getByText(/^Reply 2:/), "the reply arrived").toBeAttached();
  await twoFrames(page);
  await twoFrames(page);
  expect(
    Math.abs((await topOf(first)) - before.first),
    "the first reply stays in place"
  ).toBeLessThanOrEqual(1);
  const typed = await typedBox(box);
  expect(typed.focused, "the box keeps the focus").toBe(true);
  expect(Math.abs(typed.top - before.box), "the box stays in place").toBeLessThanOrEqual(1);
  expect(
    (await drawnReplies(card)).spare,
    "the new reply waits below, inside the replies"
  ).toBeGreaterThan(0);

  await box.blur();
  await twoFrames(page);
  expect((await drawnReplies(card)).spare, "without the focus the replies take their height").toBe(
    0
  );
});

for (const config of WINDOWS) {
  for (const kind of ["question", "decision"] as const) {
    // SLOW(>=2s): one item with no reply seeded, then its foot read.
    test(`replies at the foot at ${config.width} px: a ${kind} with no reply has the box and its buttons at its foot, with no line`, async ({
      page,
    }) => {
      const card = await openItem(page, config, await seedKind(kind, 0));
      await expect(foot(card).getByRole("textbox").first(), "the box").toBeVisible();
      await expect(foot(card).locator("[data-foot-line]"), "no line").toHaveCount(0);
      await expect(foot(card).locator("[data-foot-conversation]"), "no replies").toHaveCount(0);
    });
  }
}

// SLOW(>=2s): one question with four replies seeded, then read in the Inbox drawer over its issue's page.
test("replies at the foot stay out of the Inbox drawer at 1440 px: a question's replies stand in its card, with the order control and the fold", async ({
  page,
}) => {
  const seeded = await seedQuestion(4);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${seeded.key}`);
  await openInboxDrawer(page);
  const card = drawer(page).locator(`article[data-ask-card="${seeded.row}"]`);
  await expect(card, "the question's card in the drawer").toBeVisible();
  await expect(drawer(page).locator("[data-held-foot]"), "no foot in the drawer").toHaveCount(0);
  await expect(card.getByText(/^Reply 4:/), "the newest reply in the card").toBeVisible();
  await expect(card.locator("[data-thread-order]"), "the order control").toBeVisible();
  await expect(card.getByText(/^Show \d+ earlier repl/), "the fold").toBeVisible();
});

async function seedCheckInThread(): Promise<{ key: string; thread: string }> {
  await seedProject();
  await setLiveSessions([THREAD_SESSION]);
  const issue = await createIssue({ project: "FOOT", title: "Calendar release" });
  const thread = await seedCommentThread(
    issue.key,
    "Can you prepare the release?",
    "The import works. I am checking recurring events."
  );
  await turnOnCheckIn("alice", issue.key, thread, THREAD_SESSION.session_id);
  return { key: issue.key, thread };
}

async function watchConversationForms(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const forms: string[] = [];
    Reflect.set(window, "__conversationForms", forms);
    const watch = () => {
      const all = document.querySelectorAll("[data-held-foot] [data-foot-conversation]");
      const form = all[all.length - 1]?.getAttribute("data-foot-conversation");
      if (form != null && form !== "waiting" && forms.at(-1) !== form) forms.push(form);
      requestAnimationFrame(watch);
    };
    requestAnimationFrame(watch);
  });
}

function conversationForms(page: Page): Promise<string> {
  return page.evaluate(() => {
    const forms: unknown = Reflect.get(window, "__conversationForms");
    return Array.isArray(forms) ? forms.join(" then ") : "no watch";
  });
}

for (const config of [WINDOWS[0], WINDOWS[2]] as Config[]) {
  // SLOW(>=2s): a thread with a check-in seeded, its check-in read held past the fold's decision, then its foot read folded and open and its menu opened.
  test(`replies at the foot at ${config.width} px: a thread's check-in stands in the foot under the conversation's line, in sight with the replies folded and open, and its menu opens there`, async ({
    page,
  }, info) => {
    const { key, thread } = await seedCheckInThread();
    await watchConversationForms(page);
    let release = () => {};
    const released = new Promise<void>((resolve) => {
      release = resolve;
    });
    await page.route(
      (url) => url.pathname === `/api/v2/issues/${key}` && url.search.includes("check_in"),
      async (route) => {
        await released;
        await route.continue();
      }
    );
    await page.setViewportSize({ height: config.height, width: config.width });
    await page.goto(INBOX);
    await selectRow(page, replyRowId(thread));
    const card = (config.width >= 1024 ? inboxPane(page) : readingView(page)).locator(
      `[data-inbox-thread-card="${thread}"]`
    );
    const foot = card.locator("[data-held-foot]").last();
    const control = foot.locator("[data-check-in-foot-line]");
    await expect(conversation(card)).toHaveAttribute("data-foot-conversation", /^(?:open|line)$/u);
    await twoFrames(page);
    const decided = await conversation(card).getAttribute("data-foot-conversation");
    const place = () =>
      card
        .locator("[data-inbox-thread-turn]")
        .first()
        .evaluate((turn) => Math.round(turn.getBoundingClientRect().top));
    const before = await place();
    await expect(control, "the check-in control while its read is held").toHaveCount(0);
    release();
    await expect(control, "the check-in control in the foot").toBeVisible();
    await twoFrames(page);
    expect(await place(), "the root's top after the check-in control came into the foot").toBe(
      before
    );
    await expect(conversation(card)).toHaveAttribute("data-foot-conversation", decided ?? "");
    expect(await conversationForms(page), "the conversation's forms, frame by frame").toBe(
      decided ?? ""
    );
    const forms = decided === "open" ? ["open", "line"] : ["line", "open"];
    for (const form of forms) {
      if ((await conversation(card).getAttribute("data-foot-conversation")) !== form) {
        await line(card).click();
        await expect(conversation(card)).toHaveAttribute("data-foot-conversation", form);
      }
      await twoFrames(page);
      const drawn = await boxOf(line(card), `the conversation's line, ${form}`);
      const standing = await boxOf(control, `the check-in control, ${form}`);
      const box = await boxOf(foot.locator("[data-held-foot-box]"), `the text box, ${form}`);
      expect(
        standing.top,
        `the check-in control stands under the line, ${form}`
      ).toBeGreaterThanOrEqual(drawn.bottom);
      expect(
        box.top,
        `the text box stands under the check-in control, ${form}`
      ).toBeGreaterThanOrEqual(standing.bottom);
      await expect(control, `the check-in control in sight, ${form}`).toBeInViewport({ ratio: 1 });
      await foot.screenshot({ path: info.outputPath(`check-in-foot-${config.width}-${form}.png`) });
    }
    const trigger = control.getByRole("button");
    await trigger.click();
    const menu = page.getByRole("menu", { exact: true, name: "Check-in" });
    await expect(menu).toBeInViewport();
    await expect(menu.getByRole("menuitem", { exact: true, name: "Turn off" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(menu).toHaveCount(0);
    await expect(trigger).toBeFocused();
    await expect(
      conversation(card),
      "the conversation after Escape in the check-in menu"
    ).toHaveAttribute("data-foot-conversation", forms.at(-1) ?? "");
  });
}
