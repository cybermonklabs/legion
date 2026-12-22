/** @stack real Issues, the board and Inbox draw each list part's mark from the issues, asks and
 *  claims this file seeds through Dispatch */
import type { Ask, Comment, Issue } from "../web/src/api/types";
import { CONTROL } from "../web/src/components/control-names";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  getIssue,
  listMyReplies,
  mintAgentToken,
  patchIssue,
  resolveAsk,
} from "./api";
import { control, controlRow } from "./filters";
import { drawer, openDrawerRow } from "./inbox-drawer";
import {
  backToList,
  inboxList,
  inboxPane,
  readingView,
  readingViewOf,
  selectRow,
} from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { openInboxDrawer } from "./pick-writes";
import { hasReadingPane, isPhone } from "./reading-pane";
import { sessionIds } from "./session-ids";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * Each mark a view draws is found by the markers of its list part (`data-list-part`,
 * `data-list-form`) inside its scope, so a row reads the shared part and no look-alike of the
 * view's own. Every expected value comes from this file's seed, never from the page: a value read
 * off the page agrees with whatever the page draws. A named form is checked by its role, name and
 * description, a text-only form by its scoped `ariaSnapshot()`, a decorative form by its
 * exclusion from assistive technology, and an age as a native `<time>` with its `dateTime`.
 *
 * Every row runs at both widths (`@phone`): in `chromium` at 1440 px, and in `iphone` at its
 * phone. Where the two widths draw a form differently, the row says so beside the assertion and
 * names the source of that width's policy.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The width `chromium` reads the desktop forms at, past its own 1280 px default. */
const DESKTOP = { height: 900, width: 1440 } as const;

const DAY_MS = 24 * 60 * 60 * 1000;
/** How far past the newest seeded instant a row's page clock is installed: three days and an
 *  hour, so every seeded instant is in the days unit of each age form, which neither a few
 *  seconds between the seeds nor the row's own pace can move. */
const CLOCK_SPAN_MS = 3 * DAY_MS + 60 * 60 * 1000;
/** The long and short relative words (`@legion/contracts/elapsed-text`'s `long` and `narrow`
 *  styles) in the page's locale, en-US. */
const LONG_AGE = new Intl.RelativeTimeFormat("en-US", { numeric: "auto" });
const SHORT_AGE = new Intl.RelativeTimeFormat("en-US", { numeric: "always", style: "narrow" });

/** The words an age of `at` reads at the page clock `clock`: the relative forms round to whole
 *  days, and the compact one counts the whole days elapsed. */
function expectedAgeWords(at: string, clock: number, form: "compact" | "long" | "short"): string {
  const days = (clock - Date.parse(at)) / DAY_MS;
  if (form === "compact") return `${Math.floor(days)}d`;
  return (form === "long" ? LONG_AGE : SHORT_AGE).format(-Math.round(days), "day");
}

/** The two claim holders, each an agent session acting for alice: the holder's name a list draws
 *  is the session's title. */
const HOLDERS = {
  inherits: {
    capabilities: ["aside", "btw", "steer"],
    roles: [],
    session_id: sessionIds.observer,
    title: "Quartz builder",
  },
  own: {
    capabilities: ["aside", "btw", "steer"],
    roles: [],
    session_id: sessionIds.tester,
    title: "Lantern builder",
  },
} as const satisfies Record<string, FakeSession>;

/** The login every seeded agent token acts for, and the Inbox the rows read. */
const READER = "alice";

type Side = keyof typeof HOLDERS;
const SIDES: readonly Side[] = ["own", "inherits"];

/** The status each side's issue is seeded at, with the words a list draws for it. */
const STATUS = {
  inherits: { status: "todo", words: "Todo" },
  own: { status: "in_progress", words: "In progress" },
} as const satisfies Record<Side, { status: string; words: string }>;

/** Each side's labels, in the order the issue holds them. */
const LABELS = { inherits: ["gamma"], own: ["alpha", "beta"] } as const;

/** The board's full columns while its edges are hidden, in lifecycle order, with each status's
 *  words; Icebox and Done are rails then (`IssueBoard.tsx`'s `isCollapsed`). */
const FULL_COLUMNS = [
  ["triage", "Triage"],
  ["backlog", "Backlog"],
  ["todo", "Todo"],
  ["in_progress", "In progress"],
  ["testing", "Testing"],
  ["needs_review", "Needs review"],
  ["retro", "Retro"],
] as const;
const RAILS = [
  ["icebox", "Icebox"],
  ["done", "Done"],
] as const;

interface SeededThread {
  readonly root: Comment;
  readonly reply: Comment;
}

interface Seeded {
  readonly parent: Issue;
  readonly issues: Readonly<Record<Side, Issue>>;
  readonly asks: Readonly<Record<Side, Ask>>;
  readonly threads: Readonly<Record<Side, SeededThread>>;
  /** The page clock every age is read at. */
  readonly clock: number;
}

interface SeededRecord {
  readonly ask: Ask;
  readonly state: "answered" | "resolved";
  readonly urgency: "high" | "blocking";
}

/** One side's issue at its status, claimed by its holder session, with an open ask of urgency
 *  high that the holder asked and a thread the reader started that the reply session answered. */
async function seedSide(
  side: Side,
  key: string,
  token: string
): Promise<{ ask: Ask; thread: SeededThread }> {
  const holder = HOLDERS[side];
  await patchIssue(key, { status: STATUS[side].status });
  await claimIssue(key, {
    actor: { id: holder.session_id, kind: "session", origin: { session_title: holder.title } },
    as: "agent",
    token,
  });
  const ask = await createAsk(
    key,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: `Ship the ${side} work now?`,
      urgency: "high",
    },
    asSession(holder)
  );
  const root = await createComment(key, { body: `How far is the ${side} work?` });
  const reply = await createComment(
    key,
    { body: `The ${side} work is half done.`, reply_to: root.id },
    asSession()
  );
  return { ask, thread: { reply, root } };
}

/**
 * The matrix's seed, through the server's routes: PARENT at its own P0; OWN in progress at its
 * own P1 with labels alpha and beta; INHERITS, PARENT's child, at no priority of its own (so P0
 * from PARENT), to do, with label gamma; and each of OWN and INHERITS as `seedSide` leaves it.
 * The asks wait on the reader, whose token the holders act through. The issues are read back
 * once every write has landed, since each write moves `updated_at`.
 */
async function seedMatrix(): Promise<Seeded> {
  await setLiveSessions([HOLDERS.own, HOLDERS.inherits, THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ priority: 0, project: "CORE", title: "Harbor roadmap" });
  const own = await createIssue({
    labels: [...LABELS.own],
    priority: 1,
    project: "CORE",
    title: "Lantern rollout",
  });
  const inherits = await createIssue({
    labels: [...LABELS.inherits],
    parent: parent.key,
    project: "CORE",
    title: "Quartz migration",
  });
  const token = await mintAgentToken("list-parts", READER);
  const seededOwn = await seedSide("own", own.key, token);
  const seededInherits = await seedSide("inherits", inherits.key, token);
  const issues = { inherits: await getIssue(inherits.key), own: await getIssue(own.key) };
  const instants = [
    ...SIDES.flatMap((side) => [issues[side].created_at, issues[side].updated_at]),
    ...SIDES.flatMap((side) => issues[side].claim?.at ?? []),
    ...[seededOwn, seededInherits].flatMap(({ ask, thread }) => [
      ask.created_at,
      thread.reply.created_at,
    ]),
  ];
  return {
    asks: { inherits: seededInherits.ask, own: seededOwn.ask },
    clock: Math.max(...instants.map((at) => Date.parse(at))) + CLOCK_SPAN_MS,
    issues,
    parent: await getIssue(parent.key),
    threads: { inherits: seededInherits.thread, own: seededOwn.thread },
  };
}

/** Like `seedAskThread`, but with explicit urgency. Answering joins the reader to an answered
 *  ask's thread; a reader comment does so for a resolved one (`user_threads_comment`). The last
 *  session reply restores each completed ask's Reply row after the reader's own write. */
async function seedRecords(): Promise<{
  readonly clock: number;
  readonly records: readonly SeededRecord[];
}> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Completed rollout questions" });
  const records: SeededRecord[] = [];
  for (const urgency of ["high", "blocking"] as const) {
    for (const state of ["answered", "resolved"] as const) {
      const ask = await createAsk(
        issue.key,
        {
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: `Ship the ${urgency} work (${state})?`,
          urgency,
        },
        asSession()
      );
      if (state === "answered") {
        await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
      } else {
        await createComment(issue.key, { ask_id: ask.id, body: "Has this been decided?" });
        await resolveAsk(ask.id, { kind: "resolved", reason: "Decided in the rollout review." });
      }
      await createComment(
        issue.key,
        { ask_id: ask.id, body: `The ${urgency} ${state} decision is recorded.` },
        asSession()
      );
      expect((await getAsk(ask.id)).ask).toMatchObject({ state, urgency });
      records.push({ ask, state, urgency });
    }
  }
  const replies = await listMyReplies({ state: "inbox" }, { login: READER });
  expect(replies.rows).toEqual(
    expect.arrayContaining(
      records.map(({ ask }) => expect.objectContaining({ kind: "ask", thread_id: ask.id }))
    )
  );
  return {
    clock: Math.max(...records.map(({ ask }) => Date.parse(ask.created_at))) + CLOCK_SPAN_MS,
    records,
  };
}

/** A page of the reader's at its project's width - 1440 px in `chromium`, the `iphone` project's
 *  phone as it is - with its clock installed at `clock` where a row reads ages. */
async function readerPage(context: BrowserContext, clock?: number): Promise<Page> {
  const page = await context.newPage();
  if (clock !== undefined) await page.clock.install({ time: new Date(clock) });
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  return page;
}

/** The instant `at` as the page's locale writes it: the `title` a timestamp carries, which is its
 *  accessible description. */
function localeTime(page: Page, at: string): Promise<string> {
  return page.evaluate((instant) => new Date(instant).toLocaleString(), at);
}

/** The form `form` of the list part `part` inside `scope`, by the markers the part draws. */
function listForm(scope: Locator | Page, part: string, form: string): Locator {
  return scope.locator(`[data-list-part="${part}"][data-list-form="${form}"]`);
}

/** That `locator` exposes exactly `lines` to assistive technology: its scoped aria snapshot,
 *  read until it says that, which is also the one element the locator names. */
async function expectExposed(locator: Locator, lines: readonly string[]): Promise<void> {
  await expect.poll(() => locator.ariaSnapshot()).toBe(lines.join("\n"));
}

/** That `locator` is drawn and hidden from assistive technology, as a decorative form was. */
async function expectDecorative(locator: Locator): Promise<void> {
  await expect(locator).toBeVisible();
  await expect(locator).toHaveAttribute("aria-hidden", "true");
  await expectExposed(locator, [""]);
}

/** That `time` is a native `<time>` at `at`, exposing `words`, and described by its title, the
 *  instant in the page's locale, where `described`. */
async function expectAge(
  time: Locator,
  at: string,
  words: string,
  described: boolean
): Promise<void> {
  await expect(time).toHaveJSProperty("tagName", "TIME");
  await expect(time).toHaveJSProperty("dateTime", at);
  await expectExposed(time, [`- time: ${words}`]);
  await expect(time).toHaveAccessibleDescription(
    described ? await localeTime(time.page(), at) : ""
  );
}

/** The words an inherited priority is described by. */
function inheritedWords(seeded: Seeded): string {
  return `P0, from ${seeded.parent.key}`;
}

/** The priority control of `side`'s issue inside `scope`: its trigger a button named the issue
 *  and its level, described by where an inherited level comes from, and the source drawn beside
 *  it, a link to the issue it comes from, with the description's words exposed as text. */
async function expectPriorityControl(
  scope: Locator,
  seeded: Seeded,
  side: Side,
  form: "control" | "design" = "control"
): Promise<void> {
  const key = seeded.issues[side].key;
  const control = listForm(scope, "priority", form);
  const trigger = control.locator("[data-issue-priority]");
  await expect(trigger).toHaveRole("button");
  if (side === "own") {
    await expect(trigger).toHaveAccessibleName(`Priority of ${key} P1`);
    await expect(trigger).toHaveAccessibleDescription("");
    await expectExposed(control, [`- button "Priority of ${key} P1": P1`]);
    return;
  }
  await expect(trigger).toHaveAccessibleName(`Priority of ${key} P0`);
  await expect(trigger).toHaveAccessibleDescription(inheritedWords(seeded));
  await expectExposed(control, [
    `- button "Priority of ${key} P0": P0`,
    "- text: · from",
    `- link "${seeded.parent.key}":`,
    `  - /url: /issues/${seeded.parent.key}`,
    `- text: ${inheritedWords(seeded)}`,
  ]);
}

/** The Inbox's priority tag of `side`'s issue inside `scope`: own, text alone; inherited, an
 *  image named and described by where its level comes from. */
async function expectPriorityTag(scope: Locator, seeded: Seeded, side: Side): Promise<void> {
  const tag = listForm(scope, "priority", "tag");
  if (side === "own") {
    await expect(tag).toHaveAccessibleName("");
    await expectExposed(tag, ["- text: P1"]);
    return;
  }
  await expect(tag).toHaveRole("img");
  await expect(tag).toHaveAccessibleName(inheritedWords(seeded));
  await expect(tag).toHaveAccessibleDescription(inheritedWords(seeded));
  await expectExposed(tag, [`- img "${inheritedWords(seeded)}": P0`]);
}

/** The claim chip of `side`'s issue inside `scope`, with the claim's age inside it: exposing the
 *  holder session by its title, live, acting for the reader, and the claim's age. Its `title`,
 *  which Chromium's tree gives the chip as its description and no name, says who holds it since
 *  when; Playwright's own name computation reads a `title` as a name, so the title is read as
 *  the attribute it is. */
async function expectHolderChip(scope: Locator, seeded: Seeded, side: Side): Promise<void> {
  const holder = HOLDERS[side];
  const claim = seeded.issues[side].claim;
  if (claim === null || claim === undefined) throw new Error(`${side} was seeded unclaimed`);
  const chip = listForm(scope, "holder", "chip");
  const words = expectedAgeWords(claim.at, seeded.clock, "long");
  await expect(chip).toHaveAttribute(
    "title",
    `Claimed by ${holder.title} (for ${READER}) · since ${await localeTime(chip.page(), claim.at)}. A claim marks who is implementing this issue, so two agents never take the same work.`
  );
  await expectExposed(chip, [
    "- text: Claimed by",
    '- img "Running"',
    `- link "${holder.title}":`,
    `  - /url: /agents/${holder.session_id}/live`,
    `- text: (for ${READER})`,
    `- time: ${words}`,
  ]);
  await expectAge(listForm(chip, "age", "relative"), claim.at, words, true);
}

/** The labels group of `side`'s issue inside `scope`: an unnamed `<div>` with no list role,
 *  exposing each label as text. */
async function expectLabelsGroup(scope: Locator, side: Side): Promise<void> {
  const group = listForm(scope, "labels", "group");
  await expect(group).toHaveJSProperty("tagName", "DIV");
  await expect(group).toHaveAccessibleName("");
  await expectExposed(group, [`- text: ${LABELS[side].join(" ")}`]);
}

/** The status pill inside `scope`: its words exposed as text, its dot hidden. */
async function expectStatusPill(scope: Locator, words: string): Promise<void> {
  const pill = listForm(scope, "status", "pill");
  await expectExposed(pill, [`- text: ${words}`]);
  await expectDecorative(pill.locator("> span").first());
}

/** A neutral frame with the High urgency word in its head, and no completed-record notch. */
async function expectAskCard(scope: Locator, seeded: Seeded, side: Side): Promise<Locator> {
  const card = scope.locator(`[data-ask-card="${seeded.asks[side].id}"]`);
  await expect(card).toBeVisible();
  await expect(card).toHaveRole("article");
  await expect(card).toHaveAccessibleName("Urgency: High");
  await expect(card).toHaveClass(/(^| )border-page-line( |$)/);
  await expect(card).toHaveCSS("border-left-width", "1px");
  await expect(card).not.toHaveAttribute("data-list-form", "accent");
  const head = card.locator("[data-ask-card-head]");
  const urgency = listForm(head, "urgency", "head");
  const exposed = head.getByRole("img", { exact: true, name: "Urgency: High" });
  await expect(urgency).toHaveCount(1);
  await expect(exposed).toHaveCount(1);
  await expect(urgency.and(exposed)).toBeVisible();
  await expect(urgency).toHaveText("High");
  await expect(urgency).toHaveClass(/(^| )text-page-ink( |$)/);
  await expect(listForm(card, "urgency", "notch")).toHaveCount(0);
  return card;
}

/** The shared card's byline dates the ask. Its record still draws the decorative notch, which
 *  crosses the card's top edge or moves into the phone reading strip. */
async function expectRecordNotch(
  card: Locator,
  seeded: SeededRecord,
  clock: number,
  ageForm: "long" | "short",
  strip?: Locator
): Promise<void> {
  const record = card.locator(`[data-ask-record="${seeded.ask.id}"]`);
  await expect(record).toHaveCount(1);
  await expect(record).toBeVisible();
  await expect(record).toHaveRole("article");
  await expect(record).toContainText(seeded.ask.question);
  const header = record.locator("[data-ask-header]");
  await expect(header).toHaveAttribute("data-ask-state", seeded.state);
  await expect(header).toHaveAttribute("data-ask-urgency", seeded.urgency);
  // The record row now dates the answer. The byline still dates the original ask.
  await expectAskBylineAge(card, seeded.ask.created_at, clock, ageForm);
  const notch = listForm(strip ?? card, "urgency", "notch");
  await expect(notch).toHaveCount(1);
  await expect(notch).toHaveAttribute("data-ask-urgency-notch", "");
  await expect(notch).toHaveText(seeded.urgency === "blocking" ? "Blocking" : "High");
  await expectDecorative(notch);
  if (strip !== undefined) {
    await expect(listForm(card, "urgency", "notch")).toHaveCount(0);
  } else {
    await expect
      .poll(() =>
        notch.evaluate((mark) => {
          const frame = mark.closest("[data-ask-card]")?.getBoundingClientRect();
          const bounds = mark.getBoundingClientRect();
          return frame !== undefined && bounds.top < frame.top && bounds.bottom > frame.top;
        })
      )
      .toBe(true);
  }
}

/** The byline's age is the exact time the ask was asked. Its width chooses the relative words. */
async function expectAskBylineAge(
  card: Locator,
  at: string,
  clock: number,
  form: "long" | "short"
): Promise<void> {
  const time = listForm(card.locator("[data-ask-byline] [data-byline-time]"), "age", "relative");
  await expect(time).toBeVisible();
  await expectAge(time, at, expectedAgeWords(at, clock, form), true);
}

/** The project's Issues tab, with the Updated column shown through the columns menu beside
 *  Created, which is shown already. */
async function openIssuesTab(page: Page): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await page.getByRole("button", { exact: true, name: "Columns" }).click();
  await page
    .getByRole("dialog", { name: "Columns" })
    .getByRole("checkbox", { exact: true, name: "Updated" })
    .check();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("columnheader", { name: /^Updated/ })).toBeVisible();
  await expect(page.getByRole("columnheader", { name: /^Created(?! by)/ })).toBeVisible();
}

/** The project's board, from its own page's view switch. */
async function openBoard(page: Page): Promise<Locator> {
  await page.goto("/projects/CORE");
  await page.getByRole("button", { exact: true, name: "Board" }).click();
  const board = page.getByRole("region", { name: "Project board" });
  await expect(board).toBeVisible();
  return board;
}

/** The Inbox's list inside `scope`, the page or the drawer: the list frame. */
function inboxListFrame(scope: Locator | Page): Locator {
  return inboxList(scope).and(scope.locator('[data-list-part="list-frame"]'));
}

/** The Inbox drawer, opened over the Agents page as a reader opens it (`openInboxDrawer`). */
async function openDrawer(page: Page): Promise<Locator> {
  await page.goto("/agents");
  await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
  await openInboxDrawer(page);
  return drawer(page);
}

/** The Inbox row frame of the row `id` inside `scope`. */
function rowFrame(scope: Locator, id: string): Locator {
  return scope.locator(`[data-list-part="inbox-row-frame"][data-inbox-row="${id}"]`);
}

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the Issues tab.
test("Issues tab draws the status, priority, holder, labels and both ages of an own and an inherited row from the list parts @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await openIssuesTab(page);
    for (const side of SIDES) {
      const issue = seeded.issues[side];
      const row = page.locator(`[data-list-part="issue-row"][data-issue-row="${issue.key}"]`);
      await expectStatusPill(row, STATUS[side].words);
      await expectPriorityControl(row, seeded, side);
      await expectHolderChip(row, seeded, side);
      await expectLabelsGroup(row, side);
      // The row's ages in its columns' order: the claim's inside Claimed by, then Created and
      // Updated, which stand after it at both widths.
      const ages = listForm(row, "age", "relative");
      await expect(ages).toHaveCount(3);
      for (const [index, at] of [issue.created_at, issue.updated_at].entries()) {
        await expectAge(ages.nth(index + 1), at, expectedAgeWords(at, seeded.clock, "long"), true);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the whole board.
test("Board column heads draw each full column's status pill, its rings icon hidden, and the rails draw Icebox and Done @phone", async ({
  browser,
}) => {
  await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice);
    const board = await openBoard(page);
    await expect(board.getByTestId("board-column-header")).toHaveCount(FULL_COLUMNS.length);
    await expect(board.getByTestId("board-column-rail")).toHaveCount(RAILS.length);
    for (const [status, words] of FULL_COLUMNS) {
      await expectStatusPill(
        board.locator(`[data-board-column="${status}"] [data-testid="board-column-header"]`),
        words
      );
    }
    for (const [status, words] of RAILS) {
      await expectExposed(
        listForm(board.locator(`[data-board-column="${status}"]`), "status", "rail"),
        [`- text: ${words}`]
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the board's two cards.
test("Board cards draw own and inherited priority, the holder and the labels from the list parts @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const board = await openBoard(page);
    for (const side of SIDES) {
      const card = board.locator(
        `[data-list-part="issue-card"][data-board-card="${seeded.issues[side].key}"]`
      );
      await expectPriorityControl(card, seeded, side);
      await expectHolderChip(card, seeded, side);
      await expectLabelsGroup(card, side);
      // The card's one age is the claim's, inside the chip: the board draws no other.
      await expect(listForm(card, "age", "relative")).toHaveCount(1);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the Inbox page's list.
test("Inbox short ask rows draw the priority tag, the urgency badge and one compact native time @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await page.goto("/");
    const list = inboxListFrame(page);
    for (const side of SIDES) {
      const ask = seeded.asks[side];
      const row = rowFrame(list, ask.id);
      await expectPriorityTag(row, seeded, side);
      await expectExposed(listForm(row, "urgency", "badge"), ["- text: High"]);
      await expect(row.locator("time")).toHaveCount(1);
      await expectAge(
        listForm(row, "age", "compact"),
        ask.created_at,
        expectedAgeWords(ask.created_at, seeded.clock, "compact"),
        false
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads the Inbox page's list.
test("Inbox short thread rows draw the priority tag and one relative native time @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await page.goto("/");
    const list = inboxListFrame(page);
    for (const side of SIDES) {
      const { reply, root } = seeded.threads[side];
      const row = rowFrame(list, replyRowId(root.id));
      await expectPriorityTag(row, seeded, side);
      await expect(listForm(row, "urgency", "badge")).toHaveCount(0);
      // The row holds one `<time>`, the age form's, at the reply's instant.
      await expect(row.locator("time")).toHaveCount(1);
      await expectAge(
        listForm(row, "age", "relative"),
        reply.created_at,
        expectedAgeWords(reply.created_at, seeded.clock, "long"),
        true
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then opens the Inbox drawer.
test("Inbox drawer ask cards draw the priority and urgency in a neutral frame, and the byline age @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const inbox = await openDrawer(page);
    for (const side of SIDES) {
      const row = rowFrame(inboxListFrame(inbox), seeded.asks[side].id);
      await openDrawerRow(page, seeded.asks[side].id);
      await expect(listForm(row, "urgency", "badge")).toHaveCount(0);
      const card = await expectAskCard(row, seeded, side);
      await expectPriorityControl(card.locator("[data-ask-card-head]"), seeded, side, "design");
      // The drawer's byline is under 32rem at both widths, so it says the short form.
      await expectAskBylineAge(card, seeded.asks[side].created_at, seeded.clock, "short");
      await expect(row.locator("time")).toHaveCount(1);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then opens the Inbox drawer.
test("Inbox drawer thread cards draw the priority tag and the relative ages @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const inbox = await openDrawer(page);
    for (const side of SIDES) {
      const { reply, root } = seeded.threads[side];
      await openDrawerRow(page, replyRowId(root.id));
      const card = rowFrame(inboxListFrame(inbox), replyRowId(root.id)).locator(
        "[data-inbox-thread-card]"
      );
      await expectPriorityTag(card, seeded, side);
      // The card's head says when the reply came, and the thread under it dates each turn.
      const ages = listForm(card, "age", "relative");
      await expect(ages).toHaveCount(3);
      for (const [index, at] of [reply.created_at, root.created_at, reply.created_at].entries()) {
        await expectAge(ages.nth(index), at, expectedAgeWords(at, seeded.clock, "long"), true);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then opens each ask in the Inbox.
test("Inbox reading pane and phone reading view draw each ask's priority control, urgency and header age @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    const split = hasReadingPane(page);
    if (split) await page.setViewportSize({ ...DESKTOP, width: 1024 });
    await page.goto("/");
    for (const side of SIDES) {
      const id = seeded.asks[side].id;
      await selectRow(page, id);
      // The shared byline uses a short age in the narrow split pane and the phone view.
      const card = await expectAskCard(inboxPane(page), seeded, side);
      const at = seeded.asks[side].created_at;
      await expectAskBylineAge(card, at, seeded.clock, "short");
      if (split) {
        await page.setViewportSize({ ...DESKTOP, width: 1920 });
        await expectAskBylineAge(card, at, seeded.clock, "long");
        await page.setViewportSize({ ...DESKTOP, width: 1024 });
      } else {
        await expect(listForm(readingView(page), "urgency", "notch")).toHaveCount(0);
      }
      // The card head holds the priority control at both widths.
      await expectPriorityControl(card.locator("[data-ask-card-head]"), seeded, side, "design");
      await expect(listForm(inboxPane(page), "urgency", "badge")).toHaveCount(0);
      if (isPhone(page)) {
        await backToList(page);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds four completed ask threads, then reads their records in the Inbox drawer.
test("Inbox drawer completed high and blocking ask records draw decorative urgency notches above their frames @phone", async ({
  browser,
}) => {
  const seeded = await seedRecords();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await holdReadMarks(page);
    const inbox = await openDrawer(page);
    for (const record of seeded.records) {
      const row = rowFrame(inboxListFrame(inbox), replyRowId(record.ask.id));
      await expect(row).toHaveCount(1);
      await openDrawerRow(page, replyRowId(record.ask.id));
      await expectRecordNotch(
        row.locator(`[data-inbox-thread-card] [data-ask-card="${record.ask.id}"]`),
        record,
        seeded.clock,
        "short"
      );
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds four completed ask threads, then opens each in the Inbox pane or phone view.
test("Inbox reading pane and phone strip draw decorative urgency notches for completed high and blocking ask records @phone", async ({
  browser,
}) => {
  const seeded = await seedRecords();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice, seeded.clock);
    await holdReadMarks(page);
    await page.goto("/");
    for (const record of seeded.records) {
      const id = replyRowId(record.ask.id);
      await expect(rowFrame(inboxListFrame(page), id)).toHaveCount(1);
      await selectRow(page, id);
      const frame = inboxPane(page).locator(
        `[data-inbox-thread="${record.ask.id}"] [data-ask-card="${record.ask.id}"]`
      );
      // The portal belongs to this selected Reply row, not to another ask's card.
      const strip = isPhone(page)
        ? readingViewOf(page, id).locator("[data-inbox-reading-bar]")
        : undefined;
      if (strip !== undefined) await expect(strip).toBeVisible();
      // Even at the 1440 px desktop viewport, the reply card's byline is narrower than the
      // 32 rem container boundary in age.tsx. The open-ask case above covers the long form.
      const byline = frame.locator("[data-ask-byline]");
      await expect(byline).toBeVisible();
      const widthInRem = await byline.evaluate(
        (node) =>
          node.getBoundingClientRect().width /
          Number.parseFloat(getComputedStyle(document.documentElement).fontSize)
      );
      expect(widthInRem, "the completed reply's byline is below the long-age boundary").toBeLessThan(
        32
      );
      await expectRecordNotch(frame, record, seeded.clock, "short", strip);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds two claimed issues with asks and threads, then reads four views.
test("Every view marks its control row and its rows with their list parts @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice);
    const controls = controlRow(page).and(page.locator('[data-list-part="controls"]'));
    await openIssuesTab(page);
    await expect(controls).toHaveCount(1);
    await expect(
      control(page, CONTROL.dataTable).and(page.locator('[data-list-part="list-frame"]'))
    ).toHaveCount(1);
    for (const side of SIDES) {
      await expect(
        page.locator(`[data-list-part="issue-row"][data-issue-row="${seeded.issues[side].key}"]`)
      ).toHaveCount(1);
    }

    const board = await openBoard(page);
    await expect(controls).toHaveCount(1);
    for (const side of SIDES) {
      await expect(
        board.locator(`[data-list-part="issue-card"][data-board-card="${seeded.issues[side].key}"]`)
      ).toHaveCount(1);
    }

    await page.goto("/");
    const list = inboxListFrame(page);
    await expect(controls).toHaveCount(1);
    for (const side of SIDES) {
      await expect(rowFrame(list, seeded.asks[side].id)).toHaveCount(1);
      await expect(rowFrame(list, replyRowId(seeded.threads[side].root.id))).toHaveCount(1);
    }

    const inbox = await openDrawer(page);
    await expect(controlRow(inbox).and(inbox.locator('[data-list-part="controls"]'))).toHaveCount(
      1
    );
    const drawerList = inboxListFrame(inbox);
    for (const side of SIDES) {
      await expect(rowFrame(drawerList, seeded.asks[side].id)).toHaveCount(1);
      await expect(rowFrame(drawerList, replyRowId(seeded.threads[side].root.id))).toHaveCount(1);
    }
  } finally {
    await alice.close();
  }
});

/**
 * The drawer's hold and release: the drawer bands by priority and opens the reader's card in
 * its row, under one keyed list. The reader picks Ship in OWN's card and types an answer. While
 * the answer box has focus, another person moves OWN to P0. The row stays in P1 under the
 * reader's hand, with its draft, its pick and the focus. Once
 * the pointer and the focus have both left it, it joins P0 and keeps the original answer field,
 * the draft and the pick. Draft text and option picks survive remounts through the shared answer
 * store, so this row also checks the original field's continued connection. No scroll position
 * is promised after release.
 */
// SLOW(>=2s): seeds two claimed issues with asks and threads, then waits on a live priority change.
test("Inbox drawer holds an editing card and keeps its answer field mounted after release @phone", async ({
  browser,
}) => {
  const seeded = await seedMatrix();
  const alice = await asUser(browser, READER);
  try {
    const page = await readerPage(alice);
    const inbox = await openDrawer(page);
    const row = rowFrame(inboxListFrame(inbox), seeded.asks.own.id);
    // Both bands are drawn before the reader starts: P0 holds INHERITS' ask and thread, P1 OWN's.
    await expect(inbox.locator('[data-inbox-row][data-inbox-group="P0"]')).toHaveCount(2);
    await expect(inbox.locator('[data-inbox-row][data-inbox-group="P1"]')).toHaveCount(2);
    await expect(row).toHaveAttribute("data-inbox-group", "P1");
    await openDrawerRow(page, seeded.asks.own.id);

    const card = row.locator(`[data-ask-card="${seeded.asks.own.id}"]`);
    const ship = card.getByRole("radio", { exact: true, name: "Ship" });
    const answer = card.getByRole("textbox", { name: "Your answer" });
    await ship.check();
    await answer.click();
    await answer.fill("Ship after the audit");
    await expect(answer).toBeFocused();
    // Retain the settled field's original node to detect a remounted card.
    const originalAnswer = await answer.elementHandle();
    if (originalAnswer === null) {
      throw new Error("the editing card has no answer field");
    }

    await patchIssue(seeded.issues.own.key, { priority: 0 }, { login: "bob" });
    // The live update has reached the card: its priority control says P0.
    await expect(
      listForm(card.locator("[data-ask-card-head]"), "priority", "design").locator(
        "[data-issue-priority]"
      )
    ).toHaveAccessibleName(`Priority of ${seeded.issues.own.key} P0`);
    await expect(row).toHaveAttribute("data-inbox-group", "P1");
    await expect(answer).toHaveValue("Ship after the audit");
    await expect(ship).toBeChecked();
    await expect(answer).toBeFocused();
    expect(await originalAnswer.evaluate((node) => node.isConnected)).toBe(true);

    // The pointer leaves the row, then the focus does, onto the drawer's own Close.
    await page.mouse.move(0, 0);
    await inbox.getByRole("button", { exact: true, name: "Close" }).focus();
    await expect(row).toHaveAttribute("data-inbox-group", "P0");
    expect(await originalAnswer.evaluate((node) => node.isConnected)).toBe(true);
    await expect(answer).toHaveValue("Ship after the audit");
    await expect(ship).toBeChecked();
  } finally {
    await alice.close();
  }
});
