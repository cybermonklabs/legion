/** @stack real the Inbox's pane reads the server's approvals, decisions, questions and threads with
 *  their replies, and the reader's writes go to it */
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  dismissInbox,
  editArtifact,
  getInbox,
  markThreadRead,
  patchIssue,
  renameArtifact,
  requestApproval,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import { displayChoice, openDisplayMenu, shutDisplayMenu } from "./filters";
import { drawer } from "./inbox-drawer";
import { recordNumbers } from "./inbox-layout-widths";
import {
  DONE,
  expectUnreadFromTheFirst,
  inboxPane,
  openFootConversation,
  readingView,
  selectRow,
} from "./inbox-pane";
import { seedApprovalWithMarks } from "./inbox-pane-scroll";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { openInboxDrawer } from "./pick-writes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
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

for (const config of WINDOWS) {
  // SLOW(>=2s): one long approval seeded, then its request read at the top of the column.
  test(`at ${config.width} px an approval names its document on one line with its state: the name and version as the one link to it, and its age, and the document starts right under that line`, async ({
    page,
  }) => {
    const card = await openItem(page, config, await seedApproval());
    const documentLine = card.locator("[data-approval-document-line]");
    const link = documentLine.getByRole("link");
    await expect(link, "the line's link names the version").toHaveText(/ v1$/);
    await expect(documentLine.locator("time"), "the line's age").toBeVisible();
    const state = await boxOf(card.locator("[data-inbox-approval-state]"), "the request's state");
    const lineBox = await boxOf(documentLine, "the document line");
    expect(lineBox.top, "the line stands beside the state").toBeLessThan(state.bottom);
    expect(lineBox.bottom, "the line stands beside the state").toBeGreaterThan(state.top);
    const href = await link.getAttribute("href");
    expect(href, "the link opens the document").toBeTruthy();
    await expect(card.locator(`a[href="${href}"]`), "one link to the document").toHaveCount(1);
    await expect(
      card.getByRole("heading", { name: /^Version \d/ }),
      "no heading names the version again"
    ).toHaveCount(0);
    await expect(card.getByRole("combobox"), "one version needs no picker").toHaveCount(0);
    const first = await boxOf(
      card.locator("[data-ask-documents] h1").first(),
      "the document's first line"
    );
    expect(
      first.top - lineBox.bottom,
      "the document starts right under its line"
    ).toBeLessThanOrEqual(40);
  });
}

const LONG_NAME = `${"x".repeat(197)}.md`;

for (const { versions, ...config } of [
  ...WINDOWS.map((window) => ({ ...window, versions: 1 })),
  { height: 768, versions: 2, width: 1024 },
]) {
  // SLOW(>=2s): one approval of a document renamed to 200 characters seeded, then its line read at one width.
  test(`at ${config.width} px a document name of 200 characters is cut on the line of an approval's one document, with its ${versions === 1 ? "version" : "version picker"} in the card and nothing of the card scrolling sideways`, async ({
    page,
  }) => {
    await seedProject();
    const issue = await createIssue({ project: "FOOT", title: "Ledger cluster move" });
    const heading = "# How to check";
    const { artifact } = await createIssueArtifact(
      issue.key,
      { content: `${heading}\n\nCount the refused leases.\n`, name: "checks.md" },
      agent
    );
    if (versions === 2) {
      await editArtifact(
        artifact.id,
        {
          ops: [{ find: heading, op: "replace", with: `${heading}, second draft` }],
          summary: "A second draft",
        },
        agent
      );
    }
    await renameArtifact(artifact.id, { name: LONG_NAME }, agent);
    const { ask } = withOpenedAsk(
      await requestApproval(artifact.id, { summary: "The mirror-first plan." }, agent)
    );
    const card = await openItem(page, config, { card: "article[data-ask-card]", row: ask.id });
    const documentLine = card.locator("[data-approval-document-line]");
    const link = documentLine.getByRole("link");
    await expect(link, "the link's whole name").toHaveAccessibleName(
      versions === 1 ? `${LONG_NAME} v1` : LONG_NAME
    );
    const name = link.getByText(LONG_NAME, { exact: true });
    await expect(name, "the whole name in the tooltip").toHaveAttribute("title", LONG_NAME);
    expect(
      await name.evaluate((element) => element.scrollWidth > element.clientWidth),
      "the name is cut"
    ).toBe(true);
    const version =
      versions === 1
        ? link.getByText("v1", { exact: true })
        : documentLine.getByRole("combobox", { name: "Version 2" });
    await expect(version, "the version").toBeVisible();
    const frame = await card.boundingBox();
    const box = await version.boundingBox();
    if (frame === null || box === null) throw new Error("the card or the version is not drawn");
    expect(box.x, "the version inside the card").toBeGreaterThanOrEqual(frame.x);
    expect(box.x + box.width, "the version inside the card").toBeLessThanOrEqual(
      frame.x + frame.width
    );
    expect(
      await card.evaluate((element) =>
        [element, ...element.querySelectorAll("*")]
          .filter((one) => {
            const { overflowX } = getComputedStyle(one);
            const scrolls = overflowX === "auto" || overflowX === "scroll" || one === element;
            return scrolls && one.scrollWidth > one.clientWidth;
          })
          .map((one) => `${one.tagName} ${one.scrollWidth} > ${one.clientWidth}`)
      ),
      "what scrolls sideways"
    ).toEqual([]);
  });
}

for (const config of WINDOWS) {
  // SLOW(>=2s): an approved version, its edit and a second request seeded, then the line watched from its first drawing.
  test(`at ${config.width} px an approval whose earlier version was approved puts the version picker on the document's line, counts its changes with Next change on the change line, and the document's line keeps one height from its first drawing to the settled one`, async ({
    page,
  }) => {
    await page.addInitScript(() => {
      const heights: number[] = [];
      const watched = new WeakSet<Element>();
      const sizes = new ResizeObserver((entries) => {
        for (const entry of entries) {
          const height = Math.round(entry.target.getBoundingClientRect().height);
          if (height > 0) heights.push(height);
        }
        document.documentElement.dataset.documentLineHeights = heights.join(" ");
      });
      new MutationObserver(() => {
        for (const line of document.querySelectorAll("[data-approval-document-line]")) {
          if (watched.has(line)) continue;
          watched.add(line);
          sizes.observe(line);
        }
      }).observe(document, { childList: true, subtree: true });
    });
    const seed = await seedApprovalWithMarks();
    const card = await openItem(page, config, {
      card: "article[data-ask-card]",
      row: seed.approvalAskId,
    });
    const documentLine = card.locator("[data-approval-document-line]");
    const marking = card.locator("[data-approval-marking]");
    await expect(marking).toContainText(/^\S+ v2: 6 changes since v1, which .+ approved/);
    await expect(
      documentLine.getByRole("combobox", { name: "Version 2" }),
      "the version picker stands in the line"
    ).toBeVisible();
    await expect(card.getByRole("combobox"), "one version picker").toHaveCount(1);
    await expect(marking.getByRole("button", { exact: true, name: "Next change" })).toBeVisible();
    await expect(
      documentLine.locator("[data-approval-marking]"),
      "no count on the line"
    ).toHaveCount(0);
    await page.waitForLoadState("networkidle");
    await twoFrames(page);
    const heights = (await page.locator("html").getAttribute("data-document-line-heights")) ?? "";
    expect(heights, "the line was watched from its first drawing").not.toBe("");
    expect(
      [...new Set(heights.split(" "))],
      "one height while read, counted and settled"
    ).toHaveLength(1);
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

function answerBox(card: Locator): Locator {
  return foot(card).locator("[data-held-foot-box] textarea").first();
}

async function wholeLines(card: Locator): Promise<{ lines: number; scrolls: boolean }> {
  return answerBox(card).evaluate((field) => {
    const style = getComputedStyle(field);
    const lineHeight = Number.parseFloat(style.lineHeight);
    const text =
      field.clientHeight -
      Number.parseFloat(style.paddingTop) -
      Number.parseFloat(style.paddingBottom);
    return {
      lines: Math.round((text / lineHeight) * 100) / 100,
      scrolls: field.scrollHeight > field.clientHeight + 1,
    };
  });
}

for (const config of WINDOWS) {
  // SLOW(>=2s): one long approval seeded, then typed into, refused and sent at one width.
  test(`S2 and S5 at ${config.width} px: the approval's box starts one line high, grows to whole lines, names who it reaches in the send row while empty and above the box while it holds text, and its bottom does not move as the reader types, is refused or sends`, async ({
    page,
  }) => {
    const card = await openItem(page, config, await seedApproval());
    const box = answerBox(card);
    const touch = await page.evaluate(
      () => matchMedia("(width < 80rem) and (any-pointer: coarse)").matches
    );
    const head = foot(card).locator("[data-ask-box-head]");
    const reaches = foot(card).getByRole("button", { name: /^Reaches/ });
    const reachesInRow = foot(card)
      .locator("[data-ask-box-controls]")
      .getByRole("button", { name: /^Reaches/ });
    const reachesAbove = head.getByRole("button", { name: /^Reaches/ });
    const start = await boxOf(box, "the box");
    expect(Math.round(start.height), "an empty box is one 44 px row").toBe(44);
    await expect(reachesInRow, "an empty box names who it reaches in its send row").toBeVisible();
    await expect(reachesAbove, "an empty box names nobody above it").toHaveCount(0);

    await box.click();
    await page.keyboard.type("The rollback step names no owner.");
    await expect(reachesAbove, "a box with text names who it reaches above it").toBeVisible();
    await expect(reachesInRow, "a box with text leaves the send row to its buttons").toHaveCount(0);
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
    await expect(
      reachesInRow,
      "the emptied box names who it reaches in its send row"
    ).toBeVisible();
    await expect(reachesAbove, "the emptied box names nobody above it").toHaveCount(0);
    await foot(card).locator("[data-ask-request-changes]").click();
    await expect(head, "S5: the reason's label stands above the box").toContainText("Reason");
    expect(
      Math.abs((await boxOf(box, "the box")).bottom - start.bottom),
      "S5: asked for a reason"
    ).toBeLessThanOrEqual(1);
    const send = foot(card).getByRole("button", { name: "Send request for changes" });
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

async function expectOneSendLine(
  card: Locator,
  what: string,
  reachesAt: "send row" | "above the box" = "send row"
): Promise<void> {
  const row = await foot(card)
    .locator("[data-ask-box-controls]")
    .evaluate((line) => {
      const held = line.closest("[data-held-foot]");
      if (held === null) throw new Error("the send row is not in the foot");
      return {
        footSpills: held.scrollWidth > held.clientWidth,
        lineRight: line.getBoundingClientRect().right,
        parts: [...line.querySelectorAll<HTMLElement>("button")]
          .filter((one) => one.getClientRects().length > 0)
          .map((one) => {
            const box = one.getBoundingClientRect();
            return {
              decline: one.hasAttribute("data-ask-decline"),
              left: box.left,
              middle: box.top + box.height / 2,
              name: (one.getAttribute("aria-label") ?? one.textContent ?? "").trim(),
              reaches: one.hasAttribute("data-ask-reaches"),
              right: box.right,
            };
          }),
      };
    });
  const reaches = row.parts.find((part) => part.reaches);
  expect(
    reaches?.name ?? "",
    `${what}: Reaches names its count in the send row only when it stands there`
  ).toMatch(reachesAt === "send row" ? /^Reaches \d/ : /^$/);
  const first = reaches ?? row.parts[0];
  if (first === undefined) throw new Error(`${what}: the send row holds no button`);
  for (const part of row.parts) {
    expect(
      Math.abs(part.middle - first.middle),
      `${what}: ${part.name} on the line of ${first.name}`
    ).toBeLessThanOrEqual(1);
    expect(part.right, `${what}: ${part.name} inside the send row`).toBeLessThanOrEqual(
      row.lineRight + 0.5
    );
    if (reaches === undefined || part.reaches || part.decline) continue;
    expect(part.left, `${what}: Reaches left of ${part.name}`).toBeGreaterThanOrEqual(
      reaches.right - 0.5
    );
  }
  expect(row.footSpills, `${what}: the foot scrolls sideways`).toBe(false);
}

for (const config of WINDOWS) {
  // SLOW(>=2s): a question and an approval seeded, then each send row read at one width.
  test(`at ${config.width} px an empty box's send row holds Reaches at its left and every button on one line, for the question, the approval and its request for changes`, async ({
    page,
  }) => {
    const approval = await seedApproval();
    const question = await seedQuestion(2, false);
    await expectOneSendLine(await openItem(page, config, question), `${config.width} px question`);
    const card = await openItem(page, config, approval);
    await expectOneSendLine(card, `${config.width} px approval`);
    await foot(card).locator("[data-ask-request-changes]").click();
    await expect(
      foot(card).getByRole("button", { name: "Send request for changes" })
    ).toBeVisible();
    await expectOneSendLine(card, `${config.width} px request for changes`);
  });
}

const VERSION_HOLD = "You are reading version 1 of spec.md. This request is for version 2.";

for (const config of WINDOWS) {
  // SLOW(>=2s): an approval of two documents seeded with two versions of each, then the older one read.
  test(`at ${config.width} px with an older version picked, Approve is held with its reason above the box, and the send row stays on one line`, async ({
    page,
  }) => {
    await seedProject();
    const issue = await createIssue({
      project: "FOOT",
      spec: LONG_SPEC,
      title: "Ledger cluster move",
    });
    const checks = await createIssueArtifact(issue.key, {
      content: "# How to check\n\nCount the refused leases.\n",
      name: "verification.md",
    });
    for (const [artifact, find] of [
      [issue.primary_artifact_id, "# Ledger cluster move"],
      [checks.artifact.id, "# How to check"],
    ] as const) {
      await editArtifact(
        artifact,
        {
          ops: [{ find, op: "replace", with: `${find}, second draft` }],
          summary: "A second draft",
        },
        agent
      );
    }
    const { ask } = withOpenedAsk(
      await requestApproval(
        issue.primary_artifact_id,
        { include_verification: true, summary: "The mirror-first plan." },
        agent
      )
    );
    const card = await openItem(page, config, { card: "article[data-ask-card]", row: ask.id });
    const approve = foot(card).getByRole("button", { name: /^Approve/ });
    await expect(approve).toHaveText("Approve");
    await expect(approve).toBeEnabled();
    const versions = card.getByRole("combobox", { name: /^Version \d$/ });
    await versions.selectOption("1");
    await expect(card.getByRole("combobox", { name: "Version 1" })).toBeVisible();
    await expect(approve, "Approve is held").toHaveAttribute("aria-disabled", "true");
    await expect(
      foot(card).locator("[data-ask-box-head]"),
      "the hold's reason above the box"
    ).toContainText(VERSION_HOLD);
    await expectOneSendLine(card, `${config.width} px with version 1 picked`);

    await versions.selectOption("2");
    await expect(approve, "the request's version is read again").not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await expect(foot(card)).not.toContainText(VERSION_HOLD);
    await expectOneSendLine(card, `${config.width} px with version 2 picked again`);
  });
}

function headLine(card: Locator): Locator {
  return card.locator("[data-ask-card-head]:has(> [data-pane-head-line])");
}

async function blockUnderHead(card: Locator): Promise<{ text: string; top: number }> {
  const place = await scroller(card).evaluate((column) => {
    let block = column.querySelector("[data-test-place]");
    if (block === null) {
      const edge =
        column.querySelector("[data-pane-head-line]")?.getBoundingClientRect().bottom ??
        column.getBoundingClientRect().top;
      block =
        [...column.querySelectorAll("[data-ask-documents] :is(p, h2)")].find(
          (one) => one.getBoundingClientRect().top >= edge
        ) ?? null;
      block?.setAttribute("data-test-place", "");
    }
    return block === null
      ? null
      : { text: (block.textContent ?? "").slice(0, 60), top: block.getBoundingClientRect().top };
  });
  if (place === null) throw new Error("no line of the document under the head");
  return place;
}

async function expectPlace(card: Locator, place: { text: string; top: number }, what: string) {
  const now = await blockUnderHead(card);
  expect(now.text, `${what}: the same line`).toBe(place.text);
  expect(Math.abs(now.top - place.top), `${what}: to the pixel`).toBeLessThan(1);
}

for (const config of WINDOWS.slice(0, 2)) {
  // SLOW(>=2s): one long approval seeded, then its list hidden and shown in the middle of it.
  test(`at ${config.width} px the head's list button hides the list and its bar and shows them again, and the reader's line stays to the pixel`, async ({
    page,
  }) => {
    const card = await openItem(page, config, await seedApproval());
    await readToTheMiddle(page, card);
    const bar = page.locator("[data-inbox-list-bar]").locator("[data-inbox-head]");
    const row = page.locator("[data-inbox-row]").first();
    await expect(bar, "the list's bar").toBeVisible();
    await expect(row, "the list").toBeVisible();
    const narrow = (await scroller(card).boundingBox())?.width ?? 0;
    const place = await blockUnderHead(card);

    await headLine(card).getByRole("button", { exact: true, name: "Hide the list" }).click();
    await expect(bar, "the bar hides with the list").toBeHidden();
    await expect(row, "the list hides").toBeHidden();
    await twoFrames(page);
    expect(
      (await scroller(card).boundingBox())?.width ?? 0,
      "the item takes the list's width"
    ).toBeGreaterThan(narrow + 100);
    await expectPlace(card, place, "hiding the list");

    await headLine(card).getByRole("button", { exact: true, name: "Show the list" }).click();
    await expect(bar, "the bar comes back with the list").toBeVisible();
    await expect(row).toBeVisible();
    await twoFrames(page);
    await expectPlace(card, place, "showing the list");
  });
}

interface Edges {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

async function edgesOf(locator: Locator, what: string): Promise<Edges> {
  await expect(locator, what).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  return { bottom: box.y + box.height, left: box.x, right: box.x + box.width, top: box.y };
}

async function expectHeadOrder(
  card: Locator,
  buttons: readonly string[],
  what: string
): Promise<void> {
  const line = headLine(card);
  const edges = await edgesOf(line, `${what}: the head`);
  const parts: (readonly [string, Edges])[] = [
    ["the issue", await edgesOf(line.locator("[data-ask-head-issue]"), `${what}: the issue`)],
    ["More", await edgesOf(line.locator("[data-ask-more]"), `${what}: More`)],
  ];
  for (const name of buttons) {
    parts.push([name, await edgesOf(line.getByRole("button", { exact: true, name }), name)]);
  }
  const kind = await edgesOf(line.locator("[data-ask-kind]"), `${what}: the kind`);
  parts.push(["the kind", kind]);
  for (const [name, part] of parts) {
    expect(part.top, `${what}: ${name} on the head's line`).toBeGreaterThanOrEqual(edges.top - 1);
    expect(part.bottom, `${what}: ${name} on the head's line`).toBeLessThanOrEqual(
      edges.bottom + 1
    );
  }
  for (let at = 1; at < parts.length; at++) {
    const [beforeName, before] = parts[at - 1] ?? parts[0];
    const [name, part] = parts[at] ?? parts[0];
    expect(part.left, `${what}: ${name} after ${beforeName}`).toBeGreaterThanOrEqual(
      before.right - 0.5
    );
  }
  const pad = await line
    .locator("[data-pane-head-line] > div")
    .first()
    .evaluate((frame) => Number.parseFloat(getComputedStyle(frame).paddingRight) || 0);
  expect(Math.abs(edges.right - pad - kind.right), `${what}: the kind last`).toBeLessThanOrEqual(1);
}

async function expectOneLine(page: Page, card: Locator, what: string): Promise<void> {
  const finger = await page.evaluate(() => matchMedia("(pointer: coarse)").matches);
  await expect(card.locator("[data-pane-head-second]"), `${what}: no second line`).toHaveCount(0);
  const head = await boxOf(headLine(card), `${what}: the head`);
  expect(Math.round(head.height), `${what}: the head's one line`).toBe(finger ? 52 : 44);
  const off = await headLine(card).evaluate((root) => {
    const line = root.getBoundingClientRect();
    return [...root.querySelectorAll("a, button, [data-ask-kind]")]
      .filter((part) => part.checkVisibility())
      .map((part) => ({ box: part.getBoundingClientRect(), part }))
      .filter(
        ({ box }) => box.height > 0 && (box.top < line.top - 1 || box.bottom > line.bottom + 1)
      )
      .map(({ part }) => part.getAttribute("aria-label") ?? part.textContent?.trim() ?? "?");
  });
  expect(off, `${what}: the head's parts off its one line`).toEqual([]);
}

for (const width of [1024, 1280, 1440, 1920]) {
  // SLOW(>=2s): one question seeded, then its head read with the list shown, hidden and shown again.
  test(`at ${width} px the head is one line of one height with the list shown and hidden: the issue, the actions, the list button and last the kind, with Previous and Next ${width < 1280 ? "in the list's bar" : "nowhere"} while the list shows, and before the list button while it is hidden`, async ({
    page,
  }) => {
    const card = await openItem(page, { height: 900, width }, await seedQuestion(2));
    const next = page.getByRole("button", { exact: true, name: "Next item" });
    const previous = page.getByRole("button", { exact: true, name: "Previous item" });
    const bar = page.locator("[data-inbox-head]");
    const listShown = async (what: string) => {
      await expectHeadOrder(card, ["Hide the list"], what);
      await expectOneLine(page, card, what);
      for (const [name, step] of [
        ["Previous item", previous],
        ["Next item", next],
      ] as const) {
        await expect(step, `${what}: ${width < 1280 ? "one" : "no"} ${name}`).toHaveCount(
          width < 1280 ? 1 : 0
        );
        if (width < 1280) {
          await expect(
            bar.getByRole("button", { exact: true, name }),
            `${what}: ${name} in the list's bar`
          ).toBeVisible();
        }
      }
    };
    await listShown("the list shown");

    await headLine(card).getByRole("button", { exact: true, name: "Hide the list" }).click();
    await expectHeadOrder(card, ["Previous item", "Next item", "Show the list"], "the list hidden");
    await expectOneLine(page, card, "the list hidden");
    await expect(next, "the list hidden: one Next item").toHaveCount(1);
    await expect(previous, "the list hidden: one Previous item").toHaveCount(1);

    await headLine(card).getByRole("button", { exact: true, name: "Show the list" }).click();
    await listShown("the list shown again");
  });
}

// SLOW(>=2s): one long approval seeded, then read in its middle with the list shown and hidden.
test("at 1440 px the head's one line stays at the top of the pane with the issue, the actions, the list button and the kind, and Previous and Next too with the list hidden, while the item scrolls under it", async ({
  page,
}) => {
  const card = await openItem(page, WINDOWS[0] as Config, await seedApproval());
  for (const [what, buttons] of [
    ["the list shown", ["Hide the list"]],
    ["the list hidden", ["Previous item", "Next item", "Show the list"]],
  ] as const) {
    if (what === "the list hidden") {
      await headLine(card).getByRole("button", { exact: true, name: "Hide the list" }).click();
    }
    await readToTheMiddle(page, card);
    const column = await boxOf(scroller(card), `${what}: the column`);
    const line = await boxOf(headLine(card), `${what}: the head`);
    expect(Math.abs(line.top - column.top), `${what}: the head at the top`).toBeLessThan(1);
    expect(
      await scroller(card).evaluate((element) => element.scrollTop),
      `${what}: the item scrolled under the head`
    ).toBeGreaterThan(100);
    await expectHeadOrder(card, buttons, what);
    await expectOneLine(page, card, what);
  }
});

const SHARE_TITLE =
  "Move the ledger cluster to the mirror before the export window closes on Sunday, keep the old replicas readable for one week and hand every refused lease back at once";
const SHARE_WIDTHS = [1024, 1280, 1440, 1728, 1920] as const;
const SHARE_EDGES = [599, 601, 815, 817, 1023, 1025, 1151, 1153, 1159, 1161] as const;

interface ShareItem {
  readonly ask?: string;
  readonly card: string;
  readonly name: string;
  readonly path?: string;
  readonly row: string;
}

async function seedShares(): Promise<ShareItem[]> {
  await createProject({ key: "INFRA", name: "Infra" });
  await sql("UPDATE projects SET next_number = 10253 WHERE key = 'INFRA'");
  await setLiveSessions([THREAD_SESSION]);
  const issue = await createIssue({
    force: true,
    project: "INFRA",
    spec: LONG_SPEC,
    title: SHARE_TITLE,
  });
  expect(issue.key, "the issue's key").toBe("INFRA-10253");
  const later = await createIssue({
    force: true,
    project: "INFRA",
    spec: LONG_SPEC,
    title: SHARE_TITLE,
  });
  const done = await createIssue({
    force: true,
    project: "INFRA",
    spec: LONG_SPEC,
    title: SHARE_TITLE,
  });
  expect(done.key, "the third issue's key").toBe("INFRA-10255");
  for (const { key } of [issue, later, done]) await patchIssue(key, { priority: 1 });
  const request = async (artifact: string) =>
    withOpenedAsk(await requestApproval(artifact, { summary: "The mirror-first plan." }, agent))
      .ask;
  const approval = await request(issue.primary_artifact_id);
  const snoozed = await request(later.primary_artifact_id);
  const question = await createAsk(issue.key, { options: OPTIONS, question: QUESTION }, agent);
  const asked = await createAsk(issue.key, { question: "Hand the lease back?" }, agent);
  await createComment(issue.key, { ask_id: asked.id, body: ALICE_ASKS }, reader);
  await createComment(issue.key, { ask_id: asked.id, body: AGENT_ANSWERS }, agent);
  const thread = await seedCommentThread(issue.key, "How far back?", "One hour.");
  const answered = await seedAskThread(issue.key, "Ship the mirror tonight?", "Shipping it now.");
  const dismissed = await seedCommentThread(done.key, "Who holds the lease?", "The mirror.");
  const asks = [approval, snoozed, question, asked].map(({ id }) => sqlLiteral(id));
  await sql(`UPDATE asks SET urgency = 'blocking' WHERE id IN (${asks.join(", ")})`);
  await sql(
    `UPDATE issues SET assignee = '' WHERE key IN (${[issue, later, done].map(({ key }) => sqlLiteral(key)).join(", ")})`
  );
  await snoozeAsk(snoozed.id, "9999-12-31T00:00:00.000Z");
  const { dismissed: gone } = await dismissInbox({
    dismiss_through: new Date().toISOString(),
    issue: done.key,
  });
  expect(gone, "the dismissal takes INFRA-10255's one thread out of the Inbox").toBe(1);
  return [
    {
      ask: approval.id,
      card: `article[data-ask-card="${approval.id}"]`,
      name: "an approval",
      row: approval.id,
    },
    {
      card: `article[data-ask-card="${snoozed.id}"]`,
      name: "an approval snoozed until cleared",
      row: snoozed.id,
    },
    {
      ask: question.id,
      card: `article[data-ask-card="${question.id}"]`,
      name: "a question",
      row: question.id,
    },
    {
      ask: asked.id,
      card: `article[data-ask-card="${asked.id}"]`,
      name: "a question's thread",
      row: replyRowId(asked.id),
    },
    {
      card: `article[data-inbox-thread-card="${thread}"]`,
      name: "a comment thread",
      row: replyRowId(thread),
    },
    {
      card: `article[data-ask-card="${answered}"]`,
      name: "an answered question's thread",
      row: replyRowId(answered),
    },
    {
      card: `article[data-inbox-thread-card="${dismissed}"]`,
      name: "a dismissed thread in Done",
      path: `${DONE}&assignee=everyone`,
      row: replyRowId(dismissed),
    },
  ];
}

async function shareOf(head: Locator): Promise<{ head: number; share: number }> {
  const read = await head.evaluate((root) => ({
    head: root.getBoundingClientRect().width,
    issue: root.querySelector("[data-ask-head-issue]")?.getBoundingClientRect().width ?? 0,
  }));
  return { head: read.head, share: Math.round((read.issue / read.head) * 1000) / 1000 };
}

async function headOf(page: Page, card: Locator, width: number): Promise<number> {
  for (let tries = 0; tries < 4; tries++) {
    const { head } = await shareOf(headLine(card));
    if (Math.abs(head - width) < 0.5) return head;
    const viewport = page.viewportSize();
    if (viewport === null) throw new Error("the page has no viewport");
    await page.setViewportSize({ height: viewport.height, width: viewport.width + width - head });
    await twoFrames(page);
  }
  return (await shareOf(headLine(card))).head;
}

for (const pointer of ["mouse", "finger"] as const) {
  // SLOW(>=2s): five Blocking items on INFRA-10253 and INFRA-10254, an answered question's thread, and a dismissed thread on INFRA-10255 seeded, then each head read with one pointer at five widths with the list shown and hidden, and at 1 px on each side of 37.5, 51, 64, 72 and 72.5 rem, open and snoozed.
  test(`from 1024 to 1920 px, and 1 px on each side of the head's 37.5, 51, 64, 72 and 72.5 rem, the key and title of INFRA-10253 take at least 30 % of the pane's one-line head, with the list shown and its button drawn, and with the list hidden and Previous, Next and its button drawn, for an approval, a snoozed approval, a question, a question's thread, a comment thread, an answered question's thread and a dismissed thread in Done (INFRA-10255) with Move to Inbox, and for the first, third and fourth snoozed too, with a ${pointer}`, async ({
    browser,
  }, testInfo) => {
    const context = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
    try {
      const page = await context.newPage();
      const items = await seedShares();
      const shares: Record<string, number> = {};
      for (const width of SHARE_WIDTHS) {
        await page.setViewportSize({ height: 900, width });
        for (const item of items) {
          await page.goto(`${item.path ?? INBOX}&${new URLSearchParams({ item: item.row })}`);
          const card = inboxPane(page).locator(item.card).first();
          for (const list of ["shown", "hidden"] as const) {
            const what = `${item.name} at ${width} px, the list ${list}`;
            const head = headLine(card);
            await expect(
              head.getByRole("button", {
                exact: true,
                name: list === "shown" ? "Hide the list" : "Show the list",
              }),
              `${what}: the list button`
            ).toBeVisible();
            if (list === "hidden") {
              await expect(
                head.getByRole("button", { exact: true, name: "Next item" }),
                `${what}: Next`
              ).toBeVisible();
            }
            if (item.path !== undefined) {
              await expect(
                head.getByRole("button", { name: /^Move to Inbox/ }),
                `${what}: Move to Inbox`
              ).toBeVisible();
            }
            await twoFrames(page);
            await expectOneLine(page, card, what);
            const read = await shareOf(head);
            shares[`${width} px, list ${list}, ${item.name}, head ${Math.round(read.head)} px`] =
              read.share;
            if (list === "shown") {
              await head.getByRole("button", { exact: true, name: "Hide the list" }).click();
            }
          }
        }
      }
      const atTheEdges = async (shown: readonly ShareItem[], state: string) => {
        for (const item of shown) {
          await page.setViewportSize({ height: 900, width: 1440 });
          await page.goto(`${item.path ?? INBOX}&${new URLSearchParams({ item: item.row })}`);
          const card = inboxPane(page).locator(item.card).first();
          await expect(
            headLine(card).getByRole("button", { exact: true, name: "Hide the list" }),
            `${item.name}${state}: the list button`
          ).toBeVisible();
          for (const width of SHARE_EDGES) {
            const what = `${item.name}${state}, head ${width} px, the list shown`;
            expect(Math.round(await headOf(page, card, width)), `${what}: the head's width`).toBe(
              width
            );
            await expectOneLine(page, card, what);
            shares[`head ${width} px, list shown, ${item.name}${state}`] = (
              await shareOf(headLine(card))
            ).share;
          }
        }
      };
      await atTheEdges(items, "");
      const snoozable = items.filter((item) => item.ask !== undefined);
      for (const { ask } of snoozable) {
        if (ask !== undefined) await snoozeAsk(ask, "9999-12-31T00:00:00.000Z");
      }
      await atTheEdges(snoozable, ", snoozed until cleared");
      await recordNumbers(testInfo, shares, "title-share");
      for (const [at, share] of Object.entries(shares)) {
        expect
          .soft(share, `${at}: the key and title's share of the head`)
          .toBeGreaterThanOrEqual(0.3);
      }
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): an approval, a question and a thread seeded, then walked with keys and buttons.
test("S6 at 1440 px: j, k, ← and → and the head's Previous and Next walk the items, each item opens at its start with its line, box and buttons where the last one had them, a draft waits in its item, the arrows stay with a text field, and the focus stays in the pane with the list hidden", async ({
  page,
}) => {
  const approval = await seedApproval();
  const question = await seedQuestion(2, false);
  const thread = await seedThread(2, false);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(INBOX);
  await expect(page.locator("[data-inbox-row]"), "three items").toHaveCount(3);
  const rows = await page
    .locator("[data-inbox-row]")
    .evaluateAll((all) => all.map((one) => one.getAttribute("data-inbox-row") ?? ""));
  expect(rows, "three items").toHaveLength(3);
  const pane = inboxPane(page);
  const selected = () =>
    page.locator('[data-inbox-selected="true"]').first().getAttribute("data-inbox-row");
  const item = (row: string) =>
    pane.locator(
      row === thread.row ? "article[data-inbox-thread-card]" : `article[data-ask-card="${row}"]`
    );
  const place = async (row: string) => {
    await expect(item(row), "the pane shows the item").toBeVisible();
    await expect(foot(item(row)).getByRole("textbox").first()).toBeVisible();
    await expect(conversation(item(row)), "the foot has decided its form").toHaveAttribute(
      "data-foot-conversation",
      /^(open|line)$/
    );
    return item(row).evaluate((card) => {
      const held = [...card.querySelectorAll<HTMLElement>("[data-held-foot]")].at(-1);
      const box = held?.querySelector("[data-held-foot-box] textarea")?.getBoundingClientRect();
      const tops = [...(held?.querySelectorAll("[data-held-foot-box] button") ?? [])]
        .map((button) => button.getBoundingClientRect())
        .filter((one) => one.height > 0 && box !== undefined && one.top >= box.bottom)
        .map((one) => one.top);
      return {
        box: box?.bottom ?? Number.NaN,
        buttons: Math.min(...tops),
        draft: (held?.querySelector("textarea")?.value ?? "") !== "",
        line: held?.querySelector("[data-foot-line]")?.getBoundingClientRect().bottom ?? Number.NaN,
        top: card.querySelector("[data-inbox-pane-scroller]")?.scrollTop ?? Number.NaN,
      };
    });
  };
  const focused = () =>
    page.evaluate(() => {
      const at = document.activeElement;
      if (at === null || at === document.body) return "nothing";
      if (at.closest('[data-testid="inbox-pane"]') === null) return "outside the pane";
      return at.getAttribute("aria-label") ?? "in the pane";
    });
  await selectRow(page, rows[0] ?? "");
  const start = await place(rows[0] ?? "");
  const expectSame = async (row: string, what: string) => {
    const now = await place(row);
    expect(now.top, `${what}: the item opens at its start`).toBeLessThan(1);
    for (const part of now.draft
      ? (["box", "buttons"] as const)
      : (["line", "box", "buttons"] as const)) {
      expect(
        Math.abs(now[part] - start[part]),
        `${what}: the ${part} at ${now[part]}, first at ${start[part]}`
      ).toBeLessThanOrEqual(1);
    }
    if (row === approval.row) await readToTheMiddle(page, item(row));
  };
  if (rows[0] === approval.row) await readToTheMiddle(page, item(approval.row));
  for (const [key, at] of [
    ["j", 1],
    ["ArrowRight", 2],
    ["k", 1],
    ["ArrowLeft", 0],
  ] as const) {
    await page.keyboard.press(key);
    await expect.poll(selected, { message: key }).toBe(rows[at]);
    await expectSame(rows[at] ?? "", key);
  }

  const at = rows.indexOf(question.row);
  await selectRow(page, question.row);
  const draft = foot(item(question.row)).locator("textarea").first();
  await draft.click();
  await page.keyboard.type("A draft I will finish later.");
  await page.keyboard.press("ArrowLeft");
  await page.keyboard.press("ArrowRight");
  expect(await selected(), "the arrows move the caret in a text field").toBe(question.row);
  await draft.blur();
  const away = at === 0 ? ["ArrowRight", "ArrowLeft"] : ["ArrowLeft", "ArrowRight"];
  await page.keyboard.press(away[0] ?? "");
  await expect.poll(selected).not.toBe(question.row);
  await page.keyboard.press(away[1] ?? "");
  await expect.poll(selected).toBe(question.row);
  await expect(foot(item(question.row)).locator("textarea").first(), "the draft waits").toHaveValue(
    "A draft I will finish later."
  );

  await selectRow(page, rows[0] ?? "");
  await headLine(item(rows[0] ?? ""))
    .getByRole("button", { exact: true, name: "Hide the list" })
    .click();
  const previous = headLine(item(rows[0] ?? "")).getByRole("button", {
    exact: true,
    name: "Previous item",
  });
  await expect(previous, "the first item has no item before it").toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await expect(previous).toHaveAccessibleDescription("No item before this one");
  for (const step of [1, 2]) {
    await headLine(item(rows[step - 1] ?? ""))
      .getByRole("button", { exact: true, name: "Next item" })
      .click();
    await expect.poll(selected, { message: `Next to item ${step + 1}` }).toBe(rows[step]);
    await expectSame(rows[step] ?? "", `Next to item ${step + 1}, the list hidden`);
    await expect.poll(focused, { message: "the focus stays on Next" }).toBe("Next item");
  }
  const next = headLine(item(rows[2] ?? "")).getByRole("button", {
    exact: true,
    name: "Next item",
  });
  await expect(next).toHaveAttribute("aria-disabled", "true");
  await expect(next).toHaveAccessibleDescription("No item after this one");
  await expect(next, "the refused Next keeps its place in the tab order").toBeFocused();
  await headLine(item(rows[2] ?? ""))
    .getByRole("button", { exact: true, name: "Previous item" })
    .click();
  await expect.poll(selected).toBe(rows[1]);
  await expect.poll(focused, { message: "the focus stays on Previous" }).toBe("Previous item");
  await page.keyboard.press("j");
  await expect.poll(selected).toBe(rows[2]);
  await expectSame(rows[2] ?? "", "j with the list hidden");
  await expect
    .poll(focused, { message: "j keeps the focus in the pane" })
    .not.toMatch(/^(nothing|outside the pane)$/);
});

for (const width of [1024, 1440]) {
  // SLOW(>=2s): an approval request, a question and a comment thread seeded, then stepped with the list hidden.
  test(`at ${width} px with the list hidden Previous, Next and the list button stand at one place over a question, an approval request and a comment thread, stepped with the buttons and with j and k`, async ({
    page,
  }) => {
    const seeded = [await seedApproval(), await seedQuestion(2, false), await seedThread(2, false)];
    await page.setViewportSize({ height: 900, width });
    await page.goto(INBOX);
    await expect(page.locator("[data-inbox-row]"), "three items").toHaveCount(3);
    const rows = await page
      .locator("[data-inbox-row]")
      .evaluateAll((all) => all.map((one) => one.getAttribute("data-inbox-row") ?? ""));
    const pane = inboxPane(page);
    const item = (row: string) =>
      pane.locator(seeded.find((one) => one.row === row)?.card ?? "article").first();
    const selected = () =>
      page.locator('[data-inbox-selected="true"]').first().getAttribute("data-inbox-row");
    const places = async (row: string) => {
      const line = headLine(item(row));
      await expect(line.locator("[data-ask-kind]"), "the item's kind").toBeVisible();
      const read: number[] = [];
      for (const name of ["Previous item", "Next item", "Show the list"]) {
        const button = line.getByRole("button", { exact: true, name });
        await expect(button, name).toBeVisible();
        const box = await button.boundingBox();
        read.push(box?.x ?? Number.NaN, box?.y ?? Number.NaN);
      }
      return read;
    };
    await selectRow(page, rows[0] ?? "");
    await headLine(item(rows[0] ?? ""))
      .getByRole("button", { exact: true, name: "Hide the list" })
      .click();
    const first = await places(rows[0] ?? "");
    expect(
      first.every(Number.isFinite),
      "the first item draws Previous, Next and the list button"
    ).toBe(true);
    const kinds = new Set<string>();
    const expectSamePlace = async (row: string, what: string) => {
      kinds.add(
        (await headLine(item(row)).locator("[data-ask-kind]").getAttribute("data-ask-kind")) ?? ""
      );
      await expect
        .poll(
          async () =>
            Math.max(...(await places(row)).map((at, place) => Math.abs(at - (first[place] ?? 0)))),
          {
            message: `${what}: Previous, Next and the list button where the first item had them`,
          }
        )
        .toBeLessThanOrEqual(1);
    };
    await expectSamePlace(rows[0] ?? "", "the first item");
    for (const step of [1, 2]) {
      await headLine(item(rows[step - 1] ?? ""))
        .getByRole("button", { exact: true, name: "Next item" })
        .click();
      await expect.poll(selected, { message: `Next to item ${step + 1}` }).toBe(rows[step]);
      await expectSamePlace(rows[step] ?? "", `Next to item ${step + 1}`);
    }
    expect([...kinds].sort(), "a question, an approval request and a comment thread").toEqual([
      "approval",
      "comment",
      "question",
    ]);
    for (const [key, at] of [
      ["k", 1],
      ["k", 0],
      ["j", 1],
      ["j", 2],
    ] as const) {
      await page.keyboard.press(key);
      await expect.poll(selected, { message: key }).toBe(rows[at]);
      await expectSamePlace(rows[at] ?? "", `${key} to item ${at + 1}`);
    }
  });
}

const WIDE_CODE = `ledger move --mirror first ${"--window 60s --hand-back at-once ".repeat(12)}--end`;
const SHORT_CODE = "ledger move --check";

// SLOW(>=2s): a comment that holds a wide code block and a question seeded, then the keys pressed in the pane.
test("at 1440 px → and ← scroll a wide code block that Tab gave the focus and leave the item open, and from a code block that fits they step to the other item", async ({
  page,
}) => {
  await seedProject();
  await setLiveSessions([THREAD_SESSION]);
  const issue = await createIssue({ project: "FOOT", title: "Ledger cluster move" });
  const root = await createComment(issue.key, {
    body: ["The move runs this:", "", "```", WIDE_CODE, "```", "", "```", SHORT_CODE, "```"].join(
      "\n"
    ),
  });
  await createComment(issue.key, { body: replyText(2), reply_to: root.id }, asSession());
  await seedQuestion(2, false);
  const opened = replyRowId(root.id);
  const card = await openItem(page, WINDOWS[0] as Config, {
    card: "article[data-inbox-thread-card]",
    row: opened,
  });
  const selected = () =>
    page.locator('[data-inbox-selected="true"]').first().getAttribute("data-inbox-row");
  const wide = scroller(card).locator("pre", { hasText: WIDE_CODE.slice(0, 27) });
  await expect(wide, "the wide code block").toBeVisible();
  const room = await wide.evaluate((box) => box.scrollWidth - box.clientWidth);
  expect(room, "the code runs past its box").toBeGreaterThan(200);
  await scroller(card).focus();
  await expect(async () => {
    await page.keyboard.press("Tab");
    await expect(wide, "Tab reaches the wide code block").toBeFocused({ timeout: 50 });
  }).toPass({ intervals: [0] });

  const across = () => wide.evaluate((box) => box.scrollLeft);
  for (let press = 0; press < 3; press++) await page.keyboard.press("ArrowRight");
  await expect.poll(across, { message: "→ shows the hidden code" }).toBeGreaterThan(20);
  expect(await selected(), "→ leaves the item open").toBe(opened);
  for (let press = 0; press < 5; press++) await page.keyboard.press("ArrowLeft");
  await expect.poll(across, { message: "← brings the start back" }).toBe(0);
  expect(await selected(), "← leaves the item open").toBe(opened);

  const short = scroller(card).locator("pre", { hasText: SHORT_CODE });
  await short.evaluate((box) => {
    box.tabIndex = 0;
    box.focus();
  });
  await expect(short, "the code block that fits holds the focus").toBeFocused();
  const first = await page.locator("[data-inbox-row]").first().getAttribute("data-inbox-row");
  await page.keyboard.press(first === opened ? "ArrowRight" : "ArrowLeft");
  await expect.poll(selected, { message: "the key steps to the other item" }).not.toBe(opened);
});

const LATE_PICTURE = `<svg xmlns="http://www.w3.org/2000/svg" width="600" height="450" viewBox="0 0 600 450"><rect width="600" height="450" fill="#4a7a6a"/></svg>`;

interface LatePicture {
  readonly body: string;
  readonly load: () => void;
}

async function latePicture(page: Page, name: string): Promise<LatePicture> {
  const gate = Promise.withResolvers<void>();
  const address = `/api/v1/issues/FOOT-1/artifacts/${name}/versions/1`;
  await page.route(`**${address}`, async (route) => {
    await gate.promise;
    await route.fulfill({ body: LATE_PICTURE, contentType: "image/svg+xml" });
  });
  return { body: `![${name}](${address})`, load: gate.resolve };
}

async function newestReply(card: Locator): Promise<{ below: number; height: number; top: number }> {
  return foot(card)
    .locator("[data-foot-replies]")
    .evaluate((area) => {
      const newest = [...area.querySelectorAll("[data-reply], [data-inbox-thread-turn]")].at(-1);
      if (newest === undefined) throw new Error("the conversation has no reply");
      const room = area.getBoundingClientRect();
      const reply = newest.getBoundingClientRect();
      return {
        below: reply.bottom - room.bottom,
        height: reply.height,
        top: reply.top - room.top,
      };
    });
}

for (const kind of ["question", "thread"] as const) {
  // SLOW(>=2s): one item whose newest reply holds a picture seeded, the picture held until the conversation is drawn, then a reply sent.
  test(`at 1440 px a late picture in a ${kind}'s newest reply leaves the reply's end in view and the reader's own sent reply in its place, and moves nothing once the reader has scrolled`, async ({
    page,
  }) => {
    const seeded = await seedKind(kind, 0);
    const root = seeded.row.replace(/^reply:/, "");
    const say = (body: string) =>
      createComment(
        "FOOT-1",
        kind === "question" ? { ask_id: root, body } : { body, reply_to: root },
        asSession()
      );
    for (let place = 1; place <= 3; place++) await say(`${replyText(place)}\n\n${WORDS}`);
    const picture = await latePicture(page, "lease-map");
    const newest = await say(`${replyText(4)}\n\n${picture.body}\n\nThe map is above.`);
    if (kind === "thread") await markThreadRead(root, newest.created_at);

    const card = await openItem(page, WINDOWS[0] as Config, seeded);
    await openFootConversation(foot(card));
    await expect(conversation(card).getByText("The map is above.")).toBeVisible();
    await twoFrames(page);
    const before = await newestReply(card);
    expect(before.below, "the newest reply's end in view").toBeLessThanOrEqual(1);
    picture.load();
    await expect
      .poll(async () => (await newestReply(card)).height, {
        message: "the picture grows the reply",
      })
      .toBeGreaterThan(before.height + 100);
    await twoFrames(page);
    expect((await newestReply(card)).below, "its end stays in view").toBeLessThanOrEqual(1);

    const later = await latePicture(page, "ledger-map");
    const box = foot(card).getByRole("textbox").first();
    await box.click();
    await page.keyboard.type(`Mine: ${later.body}`);
    await page.keyboard.press("Control+Enter");
    await expect(box, "the reply is sent").toHaveValue("");
    await expect(conversation(card).getByText("Mine:")).toBeVisible();
    await twoFrames(page);
    const sent = await newestReply(card);
    expect(sent.below, "the reader's own reply in view").toBeLessThanOrEqual(1);
    later.load();
    await expect
      .poll(async () => (await newestReply(card)).height, {
        message: "the picture grows the reply",
      })
      .toBeGreaterThan(sent.height + 100);
    await twoFrames(page);
    const settled = await newestReply(card);
    expect(settled.top, "the reader's own reply starts in view").toBeGreaterThanOrEqual(-1);
    expect(
      Math.min(settled.below, settled.top - 12),
      "the reader's own reply whole, or from its start where it is taller than the room"
    ).toBeLessThanOrEqual(1);

    const last = await latePicture(page, "last-map");
    await say(`${replyText(6)}\n\n${last.body}`);
    await expect(conversation(card).getByText("Reply 6")).toBeVisible();
    await foot(card).locator("[data-foot-replies]").hover();
    await page.mouse.wheel(0, -120);
    const place = () =>
      foot(card)
        .locator("[data-foot-replies]")
        .evaluate((area) => area.scrollTop);
    await twoFrames(page);
    const scrolled = await place();
    const drawn = await newestReply(card);
    last.load();
    await expect
      .poll(async () => (await newestReply(card)).height, {
        message: "the picture grows the reply",
      })
      .toBeGreaterThan(drawn.height + 100);
    await twoFrames(page);
    expect(await place(), "the reader's own scroll stays").toBe(scrolled);
  });
}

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

function scrollReplies(card: Locator, place: number): Promise<void> {
  return foot(card)
    .locator("[data-foot-replies]")
    .evaluate((area, top) => {
      area.scrollTop = top;
    }, place);
}

type Conversed = "approval" | "thread";

async function seedTallReplies(
  kind: Conversed
): Promise<{ say: (body: string) => Promise<unknown>; seeded: Seeded }> {
  const seeded = await seedKind(kind, 0);
  const root = seeded.row.replace(/^reply:/, "");
  const say = (body: string) =>
    createComment(
      seeded.key ?? "",
      kind === "approval" ? { ask_id: root, body } : { body, reply_to: root },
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

for (const kind of ["approval", "thread"] as const) {
  // SLOW(>=2s): one item with six tall replies seeded, its order then changed twice in View while the conversation is open.
  test(`at 1440 px a change of Thread order in View turns the open conversation of ${kind === "approval" ? "an approval" : "a comment thread"} around at once and shows its newest reply`, async ({
    page,
  }) => {
    const { seeded } = await seedTallReplies(kind);
    const card = await openItem(page, WINDOWS[0] as Config, seeded);
    await openFootConversation(foot(card));
    await twoFrames(page);
    const opened = await drawnReplies(card);
    expect(labelled(opened), "Oldest first to begin with").toEqual(LABELS);

    for (const [order, expected] of [
      ["newest", [...LABELS].reverse()],
      ["oldest", LABELS],
    ] as const) {
      await scrollReplies(card, Math.round(opened.spare / 2));
      const menu = await openDisplayMenu(page);
      await displayChoice(menu, "Thread order", order).click();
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

for (const kind of ["approval", "decision", "question"] as const) {
  // SLOW(>=2s): one open ask seeded with the reader's reply and five tall answers after it, then read to its end.
  test(`at 1440 px an open ${kind}'s conversation opens at the first answer to the reader's own reply, marks each unread one until the newest has been in view for a second, and sends no read mark`, async ({
    page,
  }) => {
    const seeded = await seedKind(kind, 0);
    const say = (body: string, author: typeof agent | typeof reader) =>
      createComment("FOOT-1", { ask_id: seeded.row, body }, author);
    await say("Which window does the ledger use?", reader);
    for (let place = 1; place <= 5; place++) {
      await say(`${replyText(place)}\n\n${WORDS}\n\n${WORDS}`, agent);
    }
    const sent: string[] = [];
    page.on("request", (request) => {
      if (request.method() !== "GET" && /\/me\/(threads|marks)\b/.test(request.url())) {
        sent.push(`${request.method()} ${new URL(request.url()).pathname}`);
      }
    });

    const card = await openItem(page, WINDOWS[0] as Config, seeded);
    await openFootConversation(foot(card));
    await expectUnreadFromTheFirst(foot(card), 5, "Reply 1");

    const replies = foot(card).locator("[data-foot-replies]");
    await replies.hover();
    await page.mouse.wheel(0, 5_000);
    await expect(
      replies.locator("[data-reply-unread]"),
      "the replies are read once the newest has been in view"
    ).toHaveCount(0);
    await line(card).click();
    await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "line");
    await expect(line(card).locator("[data-foot-line-unread-mark]")).toHaveCount(0);
    expect(sent, "the open ask's thread is marked read by nobody").toEqual([]);
  });
}

const ARRIVES = "The mirror hands a refused lease back after 60 seconds, and the ledger logs it.";

// SLOW(>=2s): one long approval seeded and read in its middle, then a reply posted to it.
test("S4 at 1440 px: a reply that arrives while the approval is open changes its line in place with the unread mark, and the line, the box, Reply and the reader's line stay where they are", async ({
  page,
}) => {
  const seeded = await seedApproval();
  const card = await openItem(page, WINDOWS[0] as Config, seeded);
  await readToTheMiddle(page, card);
  await expect(conversation(card), "a long document leaves no room: one line").toHaveAttribute(
    "data-foot-conversation",
    "line"
  );
  await line(card).click();
  await expect(foot(card).getByText(AGENT_ANSWERS), "the read reply").toBeVisible();
  await expect(
    foot(card).locator("[data-reply-unread]"),
    "the reply is read once it has been in view for a second"
  ).toHaveCount(0);
  await line(card).click();
  await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "line");
  const mark = line(card).locator("[data-foot-line-unread-mark]");
  await expect(mark, "the conversation the reader has read carries no mark").toHaveCount(0);
  await expect(line(card).locator("[data-foot-line-count]")).toContainText("2");
  await expect(line(card)).toContainText(AGENT_ANSWERS.slice(0, 24));

  const send = foot(card).getByRole("button", { exact: true, name: "Reply" });
  const before = {
    box: await boxOf(answerBox(card), "the box"),
    line: await boxOf(line(card), "the line"),
    send: await boxOf(send, "Reply"),
  };
  const place = await readersLine(card);
  expect(place?.text, "a line of the document under the reader").toBeTruthy();
  const scrolled = await scroller(card).evaluate((column) => column.scrollTop);

  await createComment(seeded.key ?? "", { ask_id: seeded.row, body: ARRIVES }, agent);

  await expect(line(card), "the line names the reply that arrived").toContainText(
    ARRIVES.slice(0, 24)
  );
  await expect(mark, "the arriving reply marks the line unread").toHaveCount(1);
  await expect(line(card).locator("[data-foot-line-count]")).toContainText("3");
  await expect(conversation(card), "the conversation stays one line").toHaveAttribute(
    "data-foot-conversation",
    "line"
  );
  await twoFrames(page);
  expect(await readersLine(card), "the reader's line does not move").toEqual(place);
  expect(
    await scroller(card).evaluate((column) => column.scrollTop),
    "the document does not scroll"
  ).toBe(scrolled);
  expect((await boxOf(line(card), "the line")).top, "the line stays where it is").toBe(
    before.line.top
  );
  expect((await boxOf(answerBox(card), "the box")).bottom, "the box stays where it is").toBe(
    before.box.bottom
  );
  expect((await boxOf(send, "Reply")).top, "Reply stays where it is").toBe(before.send.top);
});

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
  ["approval", 1300, "open"],
] as const) {
  // SLOW(>=2s): one item seeded with its replies, then watched in every frame from its opening until it has drawn its last part.
  test(`replies at the foot at 1440 × ${height} px: a ${kind}'s conversation keeps one form, ${form === "open" ? "open" : "folded"}, from its first frame until the item has drawn its last part`, async ({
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

// SLOW(>=2s): a long approval, a question and a thread seeded, then lines pressed, items switched, the page reloaded and a reply sent.
test("replies at the foot at 1440 px: the reader's choice holds while another item opens and goes at a reload, and a reply sent while the replies are folded opens them at that reply", async ({
  page,
}) => {
  const approval = await seedApproval();
  const question = await seedQuestion(2, false);
  const thread = await seedThread(2, false);
  const card = await openItem(page, WINDOWS[0] as Config, approval);
  await expect(conversation(card), "a long approval opens folded").toHaveAttribute(
    "data-foot-conversation",
    "line"
  );
  await line(card).click();
  await expect(conversation(card)).toHaveAttribute("data-foot-conversation", "open");
  await selectRow(page, question.row);
  await expect(inboxPane(page).locator(question.card).first(), "another item").toBeVisible();
  await selectRow(page, approval.row);
  await expect(conversation(card), "the choice holds when the reader comes back").toHaveAttribute(
    "data-foot-conversation",
    "open"
  );
  await page.reload();
  const reloaded = await openItem(page, WINDOWS[0] as Config, approval);
  await expect(conversation(reloaded), "a reload forgets the choice").toHaveAttribute(
    "data-foot-conversation",
    "line"
  );

  const replies = await openItem(page, WINDOWS[0] as Config, thread);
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
