/** @stack real the server lists the seeded asks and threads, answers the reader's thread read once
 *  the row's route lets it through, and writes the live event of a session's new reply that makes
 *  the page read the reader's threads again */
import { CONTROL } from "../web/src/components/control-names";
import { setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { control, controlRow, rowControls } from "./filters";
import { nextFrames } from "./frames";
import { assigneeOptions, openAssigneeFilter } from "./inbox-filter";
import { inboxList, selectedRow, selectRow } from "./inbox-pane";
import { emptyState } from "./inbox-search";
import {
  agentRowId,
  asSession,
  COMPACT_VIEWPORT_WIDTH,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  sidebarInbox,
  THREAD_SESSION,
} from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { inboxRead } from "./pick-writes";
import { SPLIT_WIDTH } from "./reading-pane";
import { expectFocusKept, expectHandedOn, returnToTab } from "./refused-read";
import { answeredPost, refusePosts, WRITE_REFUSED } from "./sends";
import { expect, type Locator, type Page, test } from "./test";

const REFUSED_TEXT = "Could not load your replies.";
const ASKS_FAILED_TEXT = "Could not load the questions.";
const INBOX_REFUSED_TEXT = "Could not load your inbox.";
const OLD_THREADS_TEXT = "Could not load the questions. Showing the threads last loaded.";
const STALE_TEXT = "Could not refresh your inbox. Showing what was last loaded.";

const VIEWS = ["/", "/?type=reply", "/?type=agent", "/replies"] as const;
type View = (typeof VIEWS)[number];

interface Seeded {
  readonly asks: readonly string[];
  readonly agents: readonly string[];
  readonly replies: readonly string[];
  readonly thread: { readonly issueKey: string; readonly rootId: string };
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asks: string[] = [];
  for (const title of ["Lease handover", "Retry budget", "Quota ceiling"]) {
    const issue = await createIssue({ project: "CORE", title });
    const ask = await createAsk(
      issue.key,
      { question: `${title}: what is the rule?` },
      asSession()
    );
    asks.push(ask.id);
  }
  const audit = await createIssue({ project: "CORE", title: "Audit clock" });
  const auditRoot = await seedCommentThread(
    audit.key,
    "Please fix the flaky clock test.",
    "Done: the clock test is green."
  );
  const digest = await createIssue({ project: "CORE", title: "Weekly digest" });
  const digestRoot = await seedCommentThread(
    digest.key,
    "When does the digest go out?",
    "Mondays at nine."
  );
  const agents = [
    await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] }),
    await seedAgentThread({ body: "Is the mirror caught up?", replies: ["Caught up."] }),
  ];
  return {
    agents: agents.map(agentRowId),
    asks,
    replies: [auditRoot, digestRoot].map(replyRowId),
    thread: { issueKey: audit.key, rootId: auditRoot },
  };
}

function listedRows(view: View, seeded: Seeded): string[] {
  switch (view) {
    case "/":
      return [...seeded.asks, ...seeded.replies, ...seeded.agents].sort();
    case "/?type=agent":
    case "/?type=reply":
    case "/replies":
      return [...seeded.replies, ...seeded.agents].sort();
  }
}

const REFUSAL = {
  body: '{"code":"TEST_REFUSED","error":"test refusal"}',
  contentType: "application/json",
  status: 500,
} as const;

async function listState(page: Page, failureText = REFUSED_TEXT) {
  const list = inboxList(page);
  const [empty, refused, rows] = await Promise.all([
    emptyState(page).allInnerTexts(),
    (failureText === REFUSED_TEXT ? list : page)
      .getByRole("alert")
      .filter({ hasText: failureText })
      .isVisible(),
    drawnIds(list),
  ]);
  return { empty, refused, rows: rows.sort() };
}

for (const view of VIEWS) {
  // SLOW(>=2s): seeds three asks and four threads, then waits out the refused read's two retries
  test(`a refused thread read on ${view} says the replies could not load over its rows, and a later read draws them`, async ({
    page,
  }) => {
    const seeded = await seed();
    const rows = listedRows(view, seeded);
    let inboxReads = 0;
    try {
      await page.goto(view);
      await expect
        .poll(() => listState(page, STALE_TEXT))
        .toEqual({ empty: [], refused: false, rows });
      await page.route(inboxRead, async (route) => {
        inboxReads += 1;
        await route.fulfill(REFUSAL);
      });
      await createComment(
        seeded.thread.issueKey,
        { body: "The clock test stayed green overnight.", reply_to: seeded.thread.rootId },
        asSession()
      );
      await expect
        .poll(() => listState(page, STALE_TEXT), {
          message: `${view}: a refused thread read says so over its rows and draws no empty state`,
        })
        .toEqual({ empty: [], refused: true, rows });
      expect(inboxReads, "the refused thread reads").toBeGreaterThanOrEqual(3);

      await page.unrouteAll({ behavior: "ignoreErrors" });
      await createComment(
        seeded.thread.issueKey,
        { body: "The clock test also passed on the slow runner.", reply_to: seeded.thread.rootId },
        asSession()
      );
      await expect
        .poll(() => listState(page, STALE_TEXT), {
          message: `${view}: a thread read that answers takes the line away`,
        })
        .toEqual({ empty: [], refused: false, rows });
    } finally {
      await page.unrouteAll({ behavior: "ignoreErrors" });
    }
  });
}

// SLOW(>=2s): seeds three asks and four threads, waits out the refused read's two retries, and
test("a refused thread read keeps its line through a refused dismiss whose rollback lands while a read is out and a dismiss that cancels that read", async ({
  page,
}) => {
  const seeded = await seed();
  const [audit, digest] = seeded.replies;
  if (audit === undefined || digest === undefined) throw new Error("the seed wrote no Reply rows");
  const both = [audit, digest].sort();
  const held = Promise.withResolvers<void>();
  let holding = false;
  let inboxReads = 0;
  try {
    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    await holdReadMarks(page);
    await page.goto("/?type=reply&project=CORE");
    await expect.poll(() => listState(page)).toEqual({ empty: [], refused: false, rows: both });
    await page.route(inboxRead, async (route) => {
      inboxReads += 1;
      if (holding) await held.promise;
      await route.fulfill(REFUSAL).catch(() => undefined);
    });
    const refuseDismisses = await refusePosts(page, "**/api/v1/me/inbox/dismiss");

    await createComment(
      seeded.thread.issueKey,
      { body: "The clock test stayed green overnight.", reply_to: seeded.thread.rootId },
      asSession()
    );
    await expect
      .poll(() => listState(page, STALE_TEXT))
      .toEqual({
        empty: [],
        refused: true,
        rows: both,
      });
    expect(inboxReads, "the refused thread reads").toBeGreaterThanOrEqual(3);

    await selectRow(page, digest);
    const firstDismissSent = page.waitForRequest(
      (request) =>
        request.method() === "POST" &&
        new URL(request.url()).pathname === "/api/v1/me/inbox/dismiss"
    );
    await page.locator(`[data-inbox-dismiss="${digest}"]`).first().click();
    await page.mouse.move(0, 0);
    await firstDismissSent;
    await expect
      .poll(() => listState(page, STALE_TEXT))
      .toEqual({
        empty: [],
        refused: true,
        rows: [audit],
      });
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", audit);

    holding = true;
    const readsBefore = inboxReads;
    await createComment(
      seeded.thread.issueKey,
      { body: "The clock test also passed on the slow runner.", reply_to: seeded.thread.rootId },
      asSession()
    );
    await expect(
      page.getByText("The clock test also passed on the slow runner.").first()
    ).toBeVisible();

    const firstRefused = answeredPost(page, "/api/v1/me/inbox/dismiss", WRITE_REFUSED.status);
    refuseDismisses();
    await firstRefused;
    await expect(page.locator("[data-inbox-dismiss-refused]")).toContainText(WRITE_REFUSED.error);
    await expect.poll(() => inboxReads).toBeGreaterThan(readsBefore);
    await expect
      .poll(() => listState(page, STALE_TEXT))
      .toEqual({
        empty: [],
        refused: true,
        rows: both,
      });

    await selectRow(page, audit);
    const secondRefused = answeredPost(page, "/api/v1/me/inbox/dismiss", WRITE_REFUSED.status);
    await page.locator(`[data-inbox-dismiss="${audit}"]`).first().click();
    await page.mouse.move(0, 0);
    await secondRefused;
    await expect(page.locator("[data-inbox-dismiss-refused]")).toContainText(WRITE_REFUSED.error);
    await expect
      .poll(() => listState(page, STALE_TEXT), {
        message: "a read given up after a write by hand and a refused dismiss keep the line",
      })
      .toEqual({ empty: [], refused: true, rows: both });
  } finally {
    held.resolve();
    await page.unrouteAll({ behavior: "ignoreErrors" });
  }
});

// SLOW(>=2s): seeds asks and threads, then reads a refusal, an outage and a held recovery.
test("inbox access: a refused read of the Inbox takes every row, the number and Retry away, a later read with no answer brings back Retry alone, and one Retry brings both halves back", async ({
  page,
}) => {
  const seeded = await seed();
  const rows = listedRows("/", seeded);
  let ending: "current" | "refused" | "unanswered" | "recovering" = "current";
  let reads = 0;
  const recovery = Promise.withResolvers<void>();
  await page.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
  await page.route(inboxRead, async (route) => {
    reads += 1;
    if (ending === "recovering") await recovery.promise;
    if (ending === "current" || ending === "recovering") {
      await route.fallback();
    } else {
      await route.fulfill({
        json: { code: "TEST_REFUSED", error: ending === "refused" ? "Not yours" : "Try later" },
        status: ending === "refused" ? 403 : 503,
      });
    }
  });
  try {
    await page.goto("/");
    await expect.poll(() => listState(page)).toEqual({ empty: [], refused: false, rows });
    await expect(sidebarInbox(page)).toHaveText(/\d/);
    const replyComes = (body: string) =>
      createComment(seeded.thread.issueKey, { body, reply_to: seeded.thread.rootId }, asSession());
    ending = "refused";
    await replyComes("Recheck access to this reply.");
    const failure = page.getByRole("alert").filter({ hasText: INBOX_REFUSED_TEXT });
    const retry = failure.getByRole("button", { name: "Retry", exact: true });
    const nothing = async (retries: 0 | 1) => {
      await expect(failure).toBeVisible();
      await expect(retry).toHaveCount(retries);
      await expect(page.locator("[data-inbox-row]")).toHaveCount(0);
      await expect(sidebarInbox(page)).toHaveText("Inbox");
    };
    await nothing(0);
    ending = "unanswered";
    await replyComes("Recheck it once more.");
    await nothing(1);
    const beforeOutage = reads;
    await retry.click();
    await expect
      .poll(() => reads, { message: "a retry of the outage's read is out" })
      .toBeGreaterThan(beforeOutage + 1);
    await nothing(1);
    await expect(page.getByText(STALE_TEXT, { exact: true })).toHaveCount(0);
    ending = "recovering";
    const beforeRecovery = reads;
    await retry.focus();
    await page.keyboard.press("Enter");
    const retrying = failure.getByRole("button", { name: "Retrying…", exact: true });
    await expect(retrying).toHaveAttribute("aria-disabled", "true");
    await expect(retrying).toBeFocused();
    await page.keyboard.press("Enter");
    await expect.poll(() => reads).toBe(beforeRecovery + 1);
    recovery.resolve();
    await expect.poll(() => listState(page)).toEqual({ empty: [], refused: false, rows });
    await expect(failure).toHaveCount(0);
    await expect(sidebarInbox(page)).toHaveText(/\d/);
    expect(reads, "one Retry reads both halves in one request").toBe(beforeRecovery + 1);
  } finally {
    recovery.resolve();
    await page.unrouteAll({ behavior: "ignoreErrors" });
  }
});

interface Pick {
  readonly seeded: Seeded;
  readonly search: Locator;
}

async function readyToPickBob(page: Page): Promise<Pick> {
  const seeded = await seed();
  await createIssue({ project: "CORE", title: "Another person's issue" }, { login: "bob" });
  await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
  await page.goto("/");
  await expect
    .poll(() => listState(page, ASKS_FAILED_TEXT))
    .toEqual({ empty: [], refused: false, rows: listedRows("/", seeded) });
  await openAssigneeFilter(page);
  return { search: page.getByRole("combobox", { name: "Search people" }), seeded };
}

async function pickTypedBob(page: Page, search: Locator): Promise<void> {
  await search.fill("bob");
  await expect(assigneeOptions(page).getByRole("option")).toHaveText(/bob/);
  await search.press("Enter");
}

const ofChoice = (url: URL): boolean => inboxRead(url) && url.searchParams.has("waiting_on");

for (const [which, reads] of [
  ["neither its own read nor the reader's gets an answer", inboxRead],
  ["its own read alone gets no answer", ofChoice],
] as const) {
  // SLOW(>=2s): seeds asks and threads, then waits out the retries of the new choice's read.
  test(`a pick in Assignee, where ${which}, keeps the filter, the focus in it and the threads, and taking the pick back shows the rows again`, async ({
    page,
  }) => {
    const { search, seeded } = await readyToPickBob(page);
    const threads = [...seeded.replies, ...seeded.agents].sort();
    await page.route(reads, (route) => route.fulfill(REFUSAL));
    await pickTypedBob(page, search);
    await expect
      .poll(() => listState(page, ASKS_FAILED_TEXT))
      .toEqual({ empty: [], refused: true, rows: threads });
    await expect(search).toBeFocused();
    await search.press("Enter");
    await expect
      .poll(() => listState(page, ASKS_FAILED_TEXT))
      .toEqual({ empty: [], refused: false, rows: listedRows("/", seeded) });
    await expect(search).toBeFocused();
  });
}

// SLOW(>=2s): seeds asks and threads, then holds, refuses and lets through the new choice's read.
test("a pick in Assignee whose read is refused hands the focus of the filter on to the error's place, and the rows of the choice come on the return to the tab", async ({
  page,
}) => {
  const { search, seeded } = await readyToPickBob(page);
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  let refuses = true;
  await page.route(ofChoice, async (route) => {
    if (!refuses) return route.fallback();
    await held;
    await route.fulfill({ ...REFUSAL, status: 403 });
  });
  try {
    await pickTypedBob(page, search);
    await nextFrames(page);
    await expect(search).toBeFocused();
    release();
    const failure = page.getByRole("alert").filter({ hasText: INBOX_REFUSED_TEXT });
    await expectHandedOn(failure);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(0);
    refuses = false;
    await returnToTab(page);
    await expect
      .poll(() => listState(page, INBOX_REFUSED_TEXT))
      .toEqual({ empty: [], refused: false, rows: listedRows("/", seeded) });
    await expectFocusKept(page);
  } finally {
    release();
  }
});

// SLOW(>=2s): seeds asks and threads, then waits out the retries of two reads.
test("where a pick in Assignee and the threads both get no answer, one line stands, and its Retry brings the questions and fresh threads", async ({
  page,
}) => {
  const { search, seeded } = await readyToPickBob(page);
  await page.route(inboxRead, (route) => route.fulfill(REFUSAL));
  await pickTypedBob(page, search);
  const failure = page.getByRole("alert").filter({ hasText: OLD_THREADS_TEXT });
  await expect(failure).toBeVisible();
  const retry = page.getByTestId("main-content").getByRole("button", { name: "Retry" });
  await expect(retry).toHaveCount(1);
  await page.unrouteAll({ behavior: "wait" });
  await search.press("Escape");
  await retry.focus();
  await page.keyboard.press("Enter");
  await expect
    .poll(() => listState(page, ASKS_FAILED_TEXT))
    .toEqual({ empty: [], refused: false, rows: listedRows("/", seeded) });
  await expect(retry).toHaveCount(0);
  await expect(page.locator("body")).not.toBeFocused();
});

interface ChoicePress {
  readonly control: (page: Page) => Locator;
  readonly failed?: string;
  readonly lands: (page: Page) => Locator;
  readonly name: string;
  readonly opens: string;
  readonly refused?: (page: Page) => Promise<void>;
  readonly width: number;
}

const SWITCH_IN_BAR_WIDTH = 1440;

const filterTrigger = (page: Page): Locator => control(rowControls(page), CONTROL.panelTrigger);
const sectionPart =
  (name: RegExp) =>
  (page: Page): Locator =>
    page.getByRole("group", { name: "Inbox section" }).getByRole("button", { name });

const BLOCKED_ON_YOU: ChoicePress = {
  control: sectionPart(/^Blocked on you/),
  lands: sectionPart(/^Blocked on you/),
  name: "Blocked on you",
  opens: "/?assignee=bob",
  width: SWITCH_IN_BAR_WIDTH,
};

const CHOICE_PRESSES: readonly ChoicePress[] = [
  {
    control: (page) => controlRow(page).getByRole("button", { exact: true, name: "Clear filters" }),
    lands: filterTrigger,
    name: "Clear filters in the bar",
    opens: "/?assignee=bob",
    refused: (page) => expect(page.getByTestId("main-content")).toBeFocused(),
    width: SPLIT_WIDTH,
  },
  {
    control: (page) => emptyState(page).getByRole("button", { name: "Clear filters" }),
    lands: inboxList,
    name: "Clear filters under the empty list",
    opens: "/?assignee=bob&project=NONE",
    width: SPLIT_WIDTH,
  },
  BLOCKED_ON_YOU,
];

async function holdInboxReads(page: Page, status: number | undefined): Promise<() => void> {
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  await page.route(inboxRead, async (route) => {
    await held;
    await (status === undefined ? route.fallback() : route.fulfill({ ...REFUSAL, status }));
  });
  return release;
}

async function pressForAnotherChoice(page: Page, press: ChoicePress): Promise<void> {
  await press.control(page).focus();
  await page.keyboard.press("Enter");
  await nextFrames(page);
  await expect(press.lands(page), `${press.name}, while the read is out`).toBeFocused();
}

const ALL: ChoicePress = {
  control: sectionPart(/^All$/),
  failed: INBOX_REFUSED_TEXT,
  lands: sectionPart(/^All$/),
  name: "All, over a remembered assignee",
  opens: "/?section=needs-you",
  width: SWITCH_IN_BAR_WIDTH,
};

const ALL_THREADS: ChoicePress = {
  ...ALL,
  failed: REFUSED_TEXT,
  name: "All, over no remembered assignee",
};

for (const press of [...CHOICE_PRESSES, ALL, ALL_THREADS]) {
  // SLOW(>=2s): seeds asks and threads, loads the page three times and waits out a read's retries.
  test(`the Inbox press ${press.name}, which starts a read, keeps the focus with an answer and with none, and hands it on to the error's place at a refusal`, async ({
    page,
  }) => {
    const { search } = await readyToPickBob(page);
    if (press === ALL) {
      await pickTypedBob(page, search);
      await search.fill("alice");
      await expect(assigneeOptions(page).getByRole("option")).toHaveText(/alice/);
      await search.press("Enter");
      await expect.poll(() => new URL(page.url()).searchParams.getAll("assignee")).toEqual(["bob"]);
    }
    await page.setViewportSize({ height: 900, width: press.width });
    for (const status of [undefined, 500, 403]) {
      await page.goto(press.opens);
      await expect(press.control(page)).toBeVisible();
      const release = await holdInboxReads(page, status);
      try {
        await pressForAnotherChoice(page, press);
        release();
        if (status === 403) {
          const failure = page.getByRole("alert").filter({ hasText: INBOX_REFUSED_TEXT });
          await expect(failure).toBeVisible();
          await nextFrames(page);
          await (press.refused?.(page) ?? expectHandedOn(failure));
          continue;
        }
        const failed = page
          .getByRole("alert")
          .filter({ hasText: press.failed ?? ASKS_FAILED_TEXT });
        if (status === undefined) await expect(inboxList(page).getByRole("status")).toHaveCount(0);
        else await expect(failed).toBeVisible();
        await nextFrames(page);
        await expect(press.lands(page), `${press.name}, once the read ended`).toBeFocused();
      } finally {
        release();
        await page.unrouteAll({ behavior: "ignoreErrors" });
      }
    }
  });
}

for (const press of CHOICE_PRESSES.filter(({ opens }) => opens === "/?assignee=bob")) {
  // SLOW(>=2s): seeds asks and threads, then waits out the retries of two choices' reads.
  test(`after an Inbox opened on a choice whose read gets no answer, ${press.name} keeps the frame and the threads while the next choice's read is out, and once it fails too`, async ({
    page,
  }) => {
    const seeded = await seed();
    const threads = [...seeded.replies, ...seeded.agents].sort();
    await createIssue({ project: "CORE", title: "Another person's issue" }, { login: "bob" });
    await page.setViewportSize({ height: 900, width: press.width });
    await page.route(ofChoice, (route) => route.fulfill(REFUSAL));
    await page.goto(press.opens);
    await expect
      .poll(() => listState(page, ASKS_FAILED_TEXT))
      .toEqual({ empty: [], refused: true, rows: [] });
    const release = await holdInboxReads(page, 500);
    try {
      await pressForAnotherChoice(page, press);
      const drawn = press === BLOCKED_ON_YOU ? [] : threads;
      await expect(
        inboxList(page).getByRole("status", { name: "Loading your inbox" })
      ).toBeVisible();
      await expect(filterTrigger(page)).toBeVisible();
      expect((await drawnIds(inboxList(page))).sort()).toEqual(drawn);
      release();
      await expect
        .poll(() => listState(page, ASKS_FAILED_TEXT))
        .toEqual({ empty: [], refused: true, rows: drawn });
      await expect(filterTrigger(page)).toBeVisible();
      await expect(press.lands(page), `${press.name}, once the read failed`).toBeFocused();
    } finally {
      release();
      await page.unrouteAll({ behavior: "ignoreErrors" });
    }
  });
}
