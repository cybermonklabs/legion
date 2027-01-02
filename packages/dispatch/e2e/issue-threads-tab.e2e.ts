/** @stack real
 *  Which threads an issue holds, their order by last activity, where a comment's link lands and
 *  what a reply stores are the server's: its paged thread reads (`order=activity`, narrowed by
 *  `author` and `person`), the viewer's unread replies, its single reads of a comment and a
 *  message, and the comment a reply writes. */

import type { Browser, Locator, Page, Route, TestInfo } from "@playwright/test";
import { CONTROL } from "../web/src/components/control-names";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { type FirstLoadRecord, TIMING_MARK } from "../web/src/lib/timing-contract";
import { expectAgentNamed } from "./agent-name";
import {
  asLegionSession,
  type FakeSession,
  issueRoleToken,
  pollAgentListEvery,
  setLiveSessions,
} from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createMessage,
  createProject,
  declineAsk,
  deleteComment,
  getComment,
  getIssueEvents,
  getMyState,
  listAgents,
  listMyReplies,
  patchIssue,
  putIssueRoleHolders,
  putIssueState,
  replyToCommentDelivery,
  resolveAsk,
  resolveComment,
} from "./api";
import { apiPath } from "./api-path";
import { selectWords } from "./ask-card";
import { expectOnePlaceEach, settledParts, watchParts } from "./card-parts";
import { expectReadable } from "./contrast";
import { setDefaultFont } from "./default-font";
import { pressFaults } from "./design-audits";
import { readsBlocks } from "./document-reads";
import { threadCard } from "./editor";
import {
  control,
  controlRow,
  expectDisplayChosen,
  listTrigger,
  openDisplayMenu,
  openFilterPanel,
  pickDisplay,
  rowControls,
  shutDisplayMenu,
} from "./filters";
import { blankPlaces, withFontlessPage } from "./fontless";
import { nextFrames, settledScrollTop } from "./frames";
import { untilRoutesSeeRequests } from "./held-press";
import { drawer } from "./inbox-drawer";
import {
  firstWordPlace,
  openCardMore,
  openFootConversation,
  paneScroller,
  readingView,
} from "./inbox-pane";
import {
  asSession,
  OTHER_SESSION,
  replyRowId,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
import { expectView, threadsAt } from "./issue-views";
import { sql } from "./psql";
import { refPicker } from "./ref-picker";
import { rowGround, themeGround } from "./row-grounds";
import { sqlLiteral } from "./seed";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { touchDrag } from "./touch";
import {
  expectLoadSettled,
  expectNothingLater,
  expectQueriesSettled,
  watchLoad,
  watchTraffic,
} from "./traffic";
import { asUser } from "./users";

const ISSUE_TITLE = "Mirror catch-up after a restart";

const LONG_THREAD: readonly string[] = [
  "Which window does the mirror replay after a restart? This morning it read the whole ledger again, and the catch-up took about forty minutes.",
  "It replays from the last checkpoint it wrote, not from the start. The ledger read you saw is the checkpoint check itself: on start it walks back until it finds a checkpoint whose digest matches.\n\nThree things decide how far back that goes:\n\n- how often the mirror writes a checkpoint (every 500 entries today);\n- whether the last checkpoint finished before the restart;\n- whether the digest of that checkpoint still matches the ledger.\n\nThis morning the second one failed: the restart came during a checkpoint write, so the mirror fell back to the checkpoint before it.",
  "Can we make the checkpoint write atomic, so a restart never leaves half of one behind?",
  "Yes. The writer can write to a temporary name and rename it into place, since a rename on the same disk is atomic:\n\n`os.Rename(tmp, path)`\n\nIt also needs a sync of the directory after the rename, or a power loss can still lose the new name.",
  "Do it. What does that do to the catch-up time?",
  "On the restart from this morning the replay would have started 500 entries later instead of 1,000. I ran the same restart against a copy of the ledger with the change:\n\n1. stop the mirror during a checkpoint write;\n2. start it again;\n3. time the catch-up.\n\nIt took 19 minutes against 41 before. The graph of both runs: [catch-up time, before and after](https://example.com/mirror/catch-up.png).",
  "Good. Is 500 still the right interval, or should it be smaller now?",
  "A smaller interval costs write time: each checkpoint takes about two seconds. At 250 the mirror spends twice as long writing checkpoints, and a catch-up after a bad restart drops to about ten minutes. I would keep 500 until a restart like this one happens again.",
  "Keep 500, and put the interval in the mirror's configuration so we can change it without a release.",
  "Done in the same change: `checkpoint_interval` in the mirror's configuration, 500 by default. The release notes say what it does and that a smaller value costs write time.",
  "Thanks. Ship it after the nightly build is green.",
  "The nightly build is green and the change is out. The first checkpoint under the new writer finished in 2.1 seconds, and a test restart during a checkpoint write caught up from the checkpoint before it in 18 minutes.",
];

const LAST_TURN = LONG_THREAD[LONG_THREAD.length - 1] ?? "";

interface Seeded {
  readonly ask: string;
  readonly comment: string;
  readonly key: string;
  readonly long: string;
  readonly message: string;
  readonly reply: string;
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const [root = "", ...turns] = LONG_THREAD;
  const long = await createComment(issue.key, { body: root });
  for (const [index, body] of turns.entries()) {
    await createComment(
      issue.key,
      { body, reply_to: long.id },
      index % 2 === 0 ? asSession() : undefined
    );
  }
  const comment = await createComment(issue.key, {
    body: "Should the mirror keep its own clock, or read the ledger's time for each entry?",
  });
  const reply = await createComment(
    issue.key,
    {
      body: "Its own clock, one per mirror. The ledger's time is the writer's, and two writers can disagree by a few seconds.",
      reply_to: comment.id,
    },
    asSession()
  );
  const message = await createMessage(
    issue.key,
    { body: "The ledger copy for the restart test is rebuilt and matches the live digest." },
    asSession()
  );
  const ask = await createAsk(
    issue.key,
    { question: "Ship the atomic checkpoint writer today, after the nightly build?" },
    asSession()
  );
  return {
    ask: ask.id,
    comment: comment.id,
    key: issue.key,
    long: long.id,
    message: message.id,
    reply: reply.id,
  };
}

function threadsTab(page: Page): Locator {
  return page.getByRole("tablist", { name: "Issue detail" }).getByRole("tab", { name: "Threads" });
}

function list(page: Page): Locator {
  return page.getByRole("list", { name: "Threads" });
}

function rowKey(threadId: string, seeded?: { readonly ask: string }): string {
  return threadId === seeded?.ask ? threadId : replyRowId(threadId);
}

function row(page: Page, threadId: string, seeded?: { readonly ask: string }): Locator {
  return list(page).locator(`[data-inbox-row="${rowKey(threadId, seeded)}"]`);
}

function pane(page: Page): Locator {
  return page.locator("#issue-threads-panel [data-testid='inbox-pane']");
}

async function expectAt(page: Page, path: string): Promise<void> {
  await expect.poll(() => new URL(page.url()).pathname + new URL(page.url()).search).toBe(path);
}

interface Fit {
  readonly headingBottom: number;
  readonly paneBottom: number;
  readonly paneScrolls: boolean;
  readonly pageScrolls: boolean;
  readonly scrollY: number;
  readonly sideways: boolean;
  readonly tabBottom: number;
  readonly tabRight: number;
  readonly tabTop: number;
  readonly viewport: number;
  readonly viewportHeight: number;
}

async function fit(page: Page): Promise<Fit> {
  return page.evaluate(() => {
    const root = document.scrollingElement ?? document.documentElement;
    const main = document.getElementById("main-content");
    const shown = document.querySelector<HTMLElement>(
      "#issue-threads-panel [data-testid='inbox-pane']"
    );
    const scroller = shown?.querySelector<HTMLElement>("[data-testid='inbox-pane-scroller']");
    const replies = shown?.querySelector<HTMLElement>("[data-held-foot] [data-foot-replies]");
    const tab = document.querySelector<HTMLElement>("[data-issue-threads]");
    const heading = document.querySelector("h1")?.getBoundingClientRect();
    const box = tab?.getBoundingClientRect();
    return {
      headingBottom: heading?.bottom ?? Number.POSITIVE_INFINITY,
      paneBottom: shown === null ? Number.POSITIVE_INFINITY : shown.getBoundingClientRect().bottom,
      pageScrolls:
        root.scrollHeight > root.clientHeight + 1 ||
        (main !== null &&
          main.scrollHeight > main.clientHeight + 1 &&
          getComputedStyle(main).overflowY !== "visible"),
      paneScrolls: [scroller, replies].some(
        (part) => part !== null && part !== undefined && part.scrollHeight > part.clientHeight + 1
      ),
      scrollY: window.scrollY,
      sideways: root.scrollWidth > root.clientWidth + 1,
      tabBottom: box?.bottom ?? Number.POSITIVE_INFINITY,
      tabRight: box?.right ?? Number.POSITIVE_INFINITY,
      tabTop: box?.top ?? Number.NEGATIVE_INFINITY,
      viewport: window.innerWidth,
      viewportHeight: window.innerHeight,
    };
  });
}

async function picture(page: Page, testInfo: TestInfo, name: string): Promise<void> {
  await page.screenshot({ path: testInfo.outputPath(name) });
}

async function expectFillsWindow(page: Page, width: number): Promise<void> {
  await expect
    .poll(async () => {
      const opened = await fit(page);
      return Math.max(Math.abs(opened.tabTop), Math.abs(opened.tabBottom - opened.viewportHeight));
    }, `the open thread fills the window at ${width} px`)
    .toBeLessThanOrEqual(1);
}

async function rowTop(page: Page, threadId: string): Promise<number> {
  const box = await row(page, threadId).boundingBox();
  return Math.round(box?.y ?? Number.NaN);
}

// SLOW(>=2s): it seeds a thread of twelve turns and three other threads, and opens the tab at four widths.
test("the Threads tab lists every thread of the issue with the Inbox's rows, opens one beside the list, replies in it, lands a comment's link on its thread, and fits each width", async ({
  browser,
}, testInfo) => {
  const seeded = await seed();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });

    await page.goto(buildIssuePath({ key: seeded.key, kind: "conversation" }));
    await expectView(page, "Conversation");
    await expect(threadsTab(page)).toHaveCount(0);
    await page.goto(buildIssuePath({ key: seeded.key, kind: "threads" }));
    await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();

    await page.goto(`${buildIssuePath({ key: seeded.key, kind: "conversation" })}?threads=1`);
    await threadsTab(page).click();
    await expectAt(page, threadsAt(seeded.key));
    await expect(threadsTab(page)).toHaveAttribute("aria-selected", "true");
    for (const id of [seeded.ask, seeded.message, seeded.comment, seeded.long]) {
      await expect(row(page, id, seeded), `the row of thread ${id}`).toBeVisible();
    }
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(4);
    const order = await list(page)
      .locator("[data-inbox-row]")
      .evaluateAll((rows) => rows.map((element) => element.getAttribute("data-inbox-row")));
    expect(order).toEqual(
      [seeded.ask, seeded.message, seeded.comment, seeded.long].map((id) => rowKey(id, seeded))
    );
    await expect(list(page).locator("input[type='checkbox']")).toHaveCount(0);
    await expect(list(page).locator("[data-inbox-row-context]")).toHaveCount(0);
    await expect(list(page)).not.toContainText(ISSUE_TITLE);
    await expect(list(page).locator("[data-inbox-row-head] [data-copy-ref]")).toHaveCount(3);
    await expect(row(page, seeded.ask, seeded).locator("[data-inbox-row-head]")).toContainText(
      "Ship the atomic checkpoint writer today, after the nightly build?"
    );

    await row(page, seeded.comment).locator("time").first().click();
    await expectAt(page, threadsAt(seeded.key, seeded.comment));
    await expect(row(page, seeded.comment)).toHaveAttribute("data-inbox-selected", "true");
    await expect(pane(page).getByText(/^Its own clock, one per mirror\./)).toBeVisible();
    await expect(pane(page).getByText("Release bot").first()).toBeVisible();
    await expect(pane(page)).not.toContainText(`on ${seeded.key}`);
    const more = await openCardMore(pane(page));
    await expect(
      more.getByRole("menuitem", { exact: true, name: "Open page" }),
      "Open page in the thread's More menu"
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(more).toBeHidden();
    await expect(pane(page).getByRole("link", { name: new RegExp(ISSUE_TITLE) })).toHaveCount(0);
    const box = pane(page).getByRole("textbox", { name: "Reply" });
    await box.fill(
      "Then each mirror keeps its clock in its checkpoint, so a restart reads it back."
    );
    await pane(page).getByRole("button", { name: "Send" }).click();
    await expect(
      pane(page).getByText(
        "Then each mirror keeps its clock in its checkpoint, so a restart reads it back.",
        { exact: true }
      )
    ).toBeVisible();
    await expect
      .poll(async () =>
        ((await getComment(seeded.comment)).replies ?? []).map((written) => written.body)
      )
      .toContain("Then each mirror keeps its clock in its checkpoint, so a restart reads it back.");

    await page.goto(
      `${buildIssuePath({ id: seeded.reply, key: seeded.key, kind: "comment" })}?threads=1`
    );
    await expectAt(page, threadsAt(seeded.key, seeded.comment));
    await expect(pane(page).getByText(/^Its own clock, one per mirror\./)).toBeVisible();

    for (const width of [1440, 1024, 800, 390]) {
      const phone = width < 1024;
      await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
      await page.goto(threadsAt(seeded.key));
      await expect(list(page).locator("[data-inbox-row]")).toHaveCount(4);
      await picture(page, testInfo, `threads-${width}-list.png`);
      if (phone) {
        expect((await fit(page)).scrollY, `the list opens at the page's top at ${width} px`).toBe(
          0
        );
        await row(page, seeded.comment).locator("time").first().click();
        await expectAt(page, threadsAt(seeded.key, seeded.comment));
        await expect(pane(page).getByText(/^Its own clock, one per mirror\./)).toBeVisible();
        await expectFillsWindow(page, width);
        await expect(
          pane(page).getByTestId("inbox-pane-scroller"),
          `the open thread takes the focus at ${width} px`
        ).toBeFocused();
        await page.getByRole("button", { name: "Back to the issue's threads" }).click();
        await expectAt(page, threadsAt(seeded.key));
        await expect(
          row(page, seeded.comment),
          `the row takes the focus back at ${width} px`
        ).toBeFocused();
      }

      await page.goto(threadsAt(seeded.key, seeded.long));
      await expect(pane(page).getByText(LAST_TURN, { exact: true })).toBeVisible();
      if (phone) await expectFillsWindow(page, width);
      await openFootConversation(pane(page));
      await pane(page)
        .getByRole("button", { name: /^Show \d+ earlier replies$/ })
        .click();
      await expect(pane(page).getByText(/It took 19 minutes against 41 before\./)).toBeVisible();
      await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
        "data-issue-threads",
        width >= 1024 ? "columns" : "single"
      );
      if (phone) {
        await expect(list(page)).toHaveCount(0);
        await expect(
          page.getByRole("button", { name: "Back to the issue's threads" })
        ).toBeVisible();
        expect((await fit(page)).scrollY).toBeGreaterThan(0);
      } else {
        await expect(list(page)).toBeVisible();
      }
      await picture(page, testInfo, `threads-${width}-thread.png`);

      const placed = await fit(page);
      expect(placed.sideways, `sideways scroll at ${width} px`).toBe(false);
      expect(placed.paneScrolls, `the pane scrolls inside at ${width} px`).toBe(true);
      expect(placed.tabRight, `the tab's right edge at ${width} px`).toBeLessThanOrEqual(
        placed.viewport
      );
      expect(placed.paneBottom, `the pane's bottom edge at ${width} px`).toBeLessThanOrEqual(
        placed.viewportHeight + 1
      );
      if (phone) {
        expect(
          Math.abs(placed.tabTop),
          `the tab starts at the window's top at ${width} px`
        ).toBeLessThanOrEqual(1);
        expect(
          Math.abs(placed.tabBottom - placed.viewportHeight),
          `the tab ends at the window's bottom at ${width} px`
        ).toBeLessThanOrEqual(1);
        expect(
          placed.headingBottom,
          `the issue's header is one scroll up at ${width} px`
        ).toBeLessThanOrEqual(0);
      } else {
        expect(placed.pageScrolls, `the page scrolls at ${width} px`).toBe(false);
        expect(placed.scrollY, `the page's own scroll at ${width} px`).toBe(0);
      }

      for (const scroller of [
        pane(page).getByTestId("inbox-pane-scroller"),
        pane(page).locator("[data-held-foot] [data-foot-replies]"),
      ]) {
        if (!(await scroller.evaluate((part) => part.scrollHeight > part.clientHeight + 1))) {
          continue;
        }
        await scroller.evaluate((element) => {
          element.scrollTop = 0;
        });
        await scroller.hover();
        await page.mouse.wheel(0, 300);
        await expect
          .poll(() => scroller.evaluate((element) => element.scrollTop))
          .toBeGreaterThan(0);
        expect(
          (await fit(page)).scrollY,
          `the page stands while the pane scrolls at ${width} px`
        ).toBe(placed.scrollY);
      }
    }

    await page.mouse.wheel(0, -2000);
    await page.getByRole("button", { name: "Back to the issue's threads" }).click();
    await expectAt(page, threadsAt(seeded.key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(4);
  } finally {
    await alice.close();
  }
});

function unknownId(id: string): string {
  return `${id.slice(0, -1)}${id.endsWith("0") ? "1" : "0"}`;
}

function note(page: Page): Locator {
  return page.locator("[data-issue-threads-pane-note]");
}

// SLOW(>=2s): another page of the same reader moves the issue page to the outline and back.
test("another tab's switch of the issue page to the outline and back remounts the Threads tab at its open thread and leaves the focus out of its Reply", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const mine = await createComment(issue.key, { body: "Should the mirror keep its own clock?" });
  await createComment(
    issue.key,
    { body: "Its own clock, one per mirror.", reply_to: mine.id },
    asSession()
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(issue.key, mine.id));
    const reply = pane(page).getByRole("textbox", { name: "Reply" });
    await expect(reply).toBeVisible();
    await expect(reply).not.toBeFocused();
    await page.locator("#issue-threads-panel").evaluate((element) => {
      element.setAttribute("data-before-the-swap", "");
    });
    await page.evaluate(() => {
      document.addEventListener("focusin", (event) => {
        if (!(event.target instanceof Element)) return;
        if (event.target.closest("textarea, [contenteditable]") === null) return;
        const html = document.documentElement;
        html.dataset.focusedText = `${html.dataset.focusedText ?? ""}${event.target.getAttribute("aria-label") ?? event.target.tagName};`;
      });
    });

    const other = await alice.newPage();
    await other.goto(`/issues/${issue.key}/spec`);
    for (const choice of ["outline", "tabs"]) {
      await other.evaluate((value) => {
        window.localStorage.setItem("dispatch.issue.page:alice", value);
      }, choice);
      if (choice === "outline") {
        await expect(page.locator("#issue-threads-panel")).toHaveCount(0);
      }
    }
    await expect(reply).toBeVisible();
    await expect(
      page.locator("#issue-threads-panel[data-before-the-swap]"),
      "the Threads tab was not mounted again"
    ).toHaveCount(0);
    await nextFrames(page);
    await expect(reply).not.toBeFocused();
    expect(
      await page.evaluate(() => document.activeElement?.closest("textarea, [contenteditable]")),
      "the focus is in a text box"
    ).toBeNull();
    expect(
      await page.evaluate(() => document.documentElement.dataset.focusedText ?? ""),
      "the focus went into a text box after the swap"
    ).toBe("");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds two issues and opens six addresses, each a page load.
test("a thread's address opens only a thread of its issue: a reply's address opens its thread in its place, another issue's thread says where it is, an unknown one says it is not here, and a failed read says so", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const here = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const there = await createIssue({ project: "CORE", title: "Ledger digest at start" });
  const root = await createComment(here.key, {
    body: "Which clock does the mirror stamp its entries with?",
  });
  const reply = await createComment(
    here.key,
    { body: "Its own clock, one per mirror.", reply_to: root.id },
    asSession()
  );
  const message = await createMessage(
    here.key,
    { body: "The mirror's clock drifted by two seconds overnight." },
    asSession()
  );
  const answer = await createMessage(here.key, {
    body: "Two seconds is inside what the ledger allows.",
    in_reply_to: message.id,
  });
  const nested = await createMessage(
    here.key,
    { body: "Then the mirror needs no change.", in_reply_to: answer.id },
    asSession()
  );
  const elsewhere = await createComment(there.key, {
    body: "The digest check runs at every start.",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });

    await page.goto(threadsAt(here.key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(2);
    await expectAt(page, threadsAt(here.key, message.id));
    await page.goto(threadsAt(here.key, reply.id));
    await expectAt(page, threadsAt(here.key, root.id));
    await expect(pane(page).getByText("Its own clock, one per mirror.")).toBeVisible();
    await page.goBack();
    await expectAt(page, threadsAt(here.key, message.id));

    await page.goto(threadsAt(here.key, nested.id));
    await expectAt(page, threadsAt(here.key, message.id));
    await expect(pane(page).getByText("Then the mirror needs no change.")).toBeVisible();

    await page.goto(threadsAt(here.key, elsewhere.id));
    await expect(note(page)).toHaveText(`That thread is not on this issue. It is on ${there.key}.`);
    await expect(page.getByRole("textbox", { name: "Reply" })).toHaveCount(0);
    await note(page).getByRole("link", { name: there.key }).click();
    await expectAt(page, threadsAt(there.key, elsewhere.id));
    await expect(
      pane(page).getByText("The digest check runs at every start.").first()
    ).toBeVisible();

    await page.goto(threadsAt(here.key, unknownId(root.id)));
    await expect(note(page)).toHaveText("That thread is not on this issue.");

    const failing = unknownId(reply.id);
    await page.route(
      (url) => url.pathname.startsWith("/api/") && url.pathname.endsWith(`/${failing}`),
      (route) => route.fulfill({ json: { error: "unavailable" }, status: 503 })
    );
    await page.goto(threadsAt(here.key, failing));
    await expect(note(page)).toHaveText("Could not load this thread.");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 100 threads, two pages of the list.
test("after End lands on rows that were never drawn, a thread that arrives at the top leaves the rows on the screen in place", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const ids: string[] = [];
  for (let index = 1; index <= 100; index += 1) {
    const written = await createComment(issue.key, {
      body: `Mirror ${index} caught up after the restart.`,
    });
    ids.push(written.id);
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(issue.key));
    await showRows(page, 100);
    await list(page).focus();
    await page.keyboard.press("End");
    await nextFrames(page);
    const lastRow = ids[1] ?? "";
    const lastTop = await rowTop(page, lastRow);
    await createComment(issue.key, { body: "A new thread after the jump." });
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(101);
    await nextFrames(page);
    expect(await rowTop(page, lastRow), "the row on the screen stays in place").toBe(lastTop);
  } finally {
    await alice.close();
  }
});

async function showRows(page: Page, count: number): Promise<void> {
  const rows = list(page).locator("[data-inbox-row]");
  for (let drawn = 20; drawn < count; drawn += 20) {
    await expect(rows).toHaveCount(drawn);
    await list(page)
      .getByRole("button", { name: /^Show more/u })
      .click();
  }
  await expect(rows).toHaveCount(count);
}

async function seedMirrors(
  count: number
): Promise<{ readonly key: string; readonly newest: string[] }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const ids: string[] = [];
  for (let index = 1; index <= count; index += 1) {
    const written = await createComment(issue.key, {
      body: `Mirror ${index} caught up after the restart.`,
    });
    ids.push(written.id);
  }
  return { key: issue.key, newest: ids.reverse() };
}

async function seedMirrorsAndQuestion(): Promise<{
  readonly key: string;
  readonly threads: readonly { readonly id: string; readonly words: string }[];
}> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const threads: { readonly id: string; readonly words: string }[] = [];
  for (let index = 1; index <= 30; index += 1) {
    if (index === 21) {
      const words = `Replay mirror ${index} from its last checkpoint?`;
      const ask = await createAsk(issue.key, { question: words }, asSession());
      threads.unshift({ id: ask.id, words });
    } else {
      const words = `Mirror ${index} caught up after the restart.`;
      const written = await createComment(issue.key, { body: words });
      threads.unshift({ id: written.id, words });
    }
  }
  return { key: issue.key, threads };
}

// SLOW(>=2s): it seeds 45 threads, three pages of the list.
test("the Threads tab draws 20 threads at a time with a control that names no count while an older page is unread, and a press draws the next ones below without moving the rows on the screen", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(45);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(key));
    const rows = list(page).locator("[data-inbox-row]");
    await expect(rows).toHaveCount(20);
    const more = list(page).getByRole("button", { exact: true, name: "Show more" });
    await expect(more).toBeVisible();
    await more.scrollIntoViewIfNeeded();
    await nextFrames(page);
    const first = nth(newest, 0);
    const last = nth(newest, 19);
    const tops = [await rowTop(page, first), await rowTop(page, last)];
    await more.click();
    await expect(rows).toHaveCount(40);
    await nextFrames(page);
    expect([await rowTop(page, first), await rowTop(page, last)], "the drawn rows stay").toEqual(
      tops
    );
    await expect(row(page, nth(newest, 20))).toBeAttached();
    await list(page).getByRole("button", { exact: true, name: "Show more" }).click();
    await expect(rows).toHaveCount(45);
    await expect(list(page).locator("[data-issue-threads-more]")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 45 threads, three pages of the list.
test("the address of a thread past the first 20 rows opens that thread at once, with no press on Show more", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(45);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(key, nth(newest, 40)));
    await expect(
      pane(page).getByText("Mirror 5 caught up after the restart.").first()
    ).toBeVisible();
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
    await expect(list(page).getByRole("button", { exact: true, name: "Show more" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 23 threads and loads two addresses.
test("the address of a thread the daemon started, which the list never draws, and of a done ask past the first 20 rows opens that thread at once", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const question = "Keep the old checkpoint until the restart test ends?";
  const done = await createAsk(issue.key, { question }, asSession());
  await answerAsk(done.id, { expected_edited_at: null, selected: [], text: "Yes, keep it." });
  const sweep = "The nightly sweep reopened the mirror's checkpoint.";
  const daemon = await createComment(
    issue.key,
    { body: sweep },
    { actor: { id: "legion-daemon:CORE", kind: "session" }, as: "agent" }
  );
  for (let index = 1; index <= 21; index += 1) {
    await createComment(issue.key, { body: `Mirror ${index} caught up after the restart.` });
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const addresses = [
      { id: daemon.id, row: replyRowId(daemon.id), what: "the daemon's thread", words: sweep },
      { id: done.id, row: done.id, what: "the done ask", words: question },
    ];
    for (const { id, row: drawn, what, words } of addresses) {
      await page.goto(threadsAt(issue.key, id));
      await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
      await expect(
        list(page).locator(`[data-inbox-row="${drawn}"]`),
        `${what}: no row`
      ).toHaveCount(0);
      await expect
        .soft(pane(page).getByText(words).first(), `the address of ${what} opens it`)
        .toBeVisible();
    }
  } finally {
    await alice.close();
  }
});

const AFTER_LOAD_MS = 15_000;

const SHELL_POLL = "/api/v1/credential-requests";

const AGENT_POLL = "/api/v2/agents/states";

const ONE_THREAD_READS: readonly string[] = [
  "/api/v1/asks/:id",
  "/api/v1/comments/:id",
  "/api/v1/messages/:id",
];

// SLOW(>=2s): it seeds 21 threads and loads their Threads tab four times at two widths.
test("Show more of the Threads tab is the page's shared control, its last page gives the focus to the first new row, by key and by pointer, and on a phone its press area is its own; words selected in that row's open thread go into its reply box by Quote reply", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(21);
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1440 },
  });
  try {
    const page = await alice.newPage();
    const rows = list(page).locator("[data-inbox-row]");
    const more = list(page).locator("[data-issue-threads-more]");
    await page.goto(threadsAt(key));
    await expect(rows).toHaveCount(20);
    await expect
      .soft(more, "Show more is the control the page's other lists show")
      .toHaveAttribute("data-design-inline", "show-more");
    const firstNew = row(page, nth(newest, 20));
    for (const by of ["key", "pointer"] as const) {
      await page.goto(threadsAt(key));
      await expect(rows).toHaveCount(20);
      if (by === "pointer") {
        await more.click();
      } else {
        await more.focus();
        await page.keyboard.press("Enter");
      }
      await expect(more, `${by}: the last page takes Show more away`).toHaveCount(0);
      await expect(rows).toHaveCount(21);
      await expect.soft(firstNew, `${by}: the first new row has the focus`).toBeFocused();
    }

    await firstNew.click();
    const words = "caught up after the restart";
    await expect(pane(page).getByText(`Mirror 1 ${words}.`)).toBeVisible();
    await selectWords(pane(page).locator(".dispatch-markdown").first(), words);
    await page.locator('[data-selection-bar] [data-selection-action="Quote reply"]').click();
    await expect(pane(page).getByRole("textbox", { name: /^Reply/ })).toHaveValue(
      new RegExp(`^> ${words}\\n`)
    );

    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(threadsAt(key));
    await expect(rows).toHaveCount(20);
    expect(
      await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
      "SETUP: the window has a coarse pointer, so the press areas stand"
    ).toBe(true);
    expect(
      await pressFaults(more, "#issue-threads-panel :is(a[href], button, input)"),
      "Show more's press area on a phone"
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 21 threads and holds the read of their last page.
test("Threads' last page leaves the list beside the reading pane where the reader scrolled it while the page was held, and gives the focus to the first new row", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(21);
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  const held = Promise.withResolvers<void>();
  const asked = Promise.withResolvers<void>();
  try {
    const page = await alice.newPage();
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${key}/comments` && url.searchParams.has("before"),
      async (route) => {
        asked.resolve();
        await held.promise;
        await route.continue();
      }
    );
    await page.goto(threadsAt(key));
    const rows = list(page).locator("[data-inbox-row]");
    const more = list(page).locator("[data-issue-threads-more]");
    const scroller = page.locator("[data-issue-threads-scroller]");
    await expect(rows).toHaveCount(20);
    await more.scrollIntoViewIfNeeded();
    const end = await settledScrollTop(scroller);
    expect(end, "SETUP: the list scrolls in its own column").toBeGreaterThan(300);
    await more.focus();
    await page.keyboard.press("Enter");
    await asked.promise;
    await scroller.hover({ position: { x: 100, y: 100 } });
    await page.mouse.wheel(0, -end);
    await expect.poll(() => scroller.evaluate((box) => box.scrollTop)).toBe(0);
    expect(
      await more.evaluate((control) => {
        const box = control.closest("[data-issue-threads-scroller]")?.getBoundingClientRect();
        return box === undefined ? -1 : control.getBoundingClientRect().top - box.bottom;
      }),
      "SETUP: the reader's move takes Show more out of the list's view"
    ).toBeGreaterThan(0);
    const taken = await settledScrollTop(scroller);
    const pageAt = await page.evaluate(() => window.scrollY);
    held.resolve();
    await expect(more, "the last page takes Show more away").toHaveCount(0);
    await expect(rows).toHaveCount(21);
    expect(
      await settledScrollTop(scroller),
      "the last page leaves the list where the reader took it"
    ).toBe(taken);
    expect(
      await page.evaluate(() => window.scrollY),
      "the last page leaves the page where it was"
    ).toBe(pageAt);
    await expect(row(page, nth(newest, 20)), "the first new row has the focus").toBeFocused();
  } finally {
    held.resolve();
    await alice.close();
  }
});

// SLOW(>=2s): it seeds an issue with one live agent for each of two widths, then opens New thread twice on each.
test("New thread writes a comment to the agent the reader chooses: it opens that thread, the agent's reply comes back in it, and Close shuts New thread with Message picked, beside the list and on a phone", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const target = `session:${THREAD_SESSION.session_id}`;
  for (const [width, height, title] of [
    [1440, 900, ISSUE_TITLE],
    [390, 844, "Ledger checkpoint writer stalls on phones"],
  ] as const) {
    const issue = await createIssue({ project: "CORE", title });
    await createComment(issue.key, { body: "The mirror's clock setting needs a better name." });
    const alice = await asUser(browser, "alice", { viewport: { height, width } });
    try {
      const page = await alice.newPage();
      await page.goto(threadsAt(issue.key));
      await expect(list(page).locator("[data-inbox-row]")).toHaveCount(1);
      const newThread = page
        .locator("[data-issue-threads-head]")
        .getByRole("button", { exact: true, name: "New thread" });
      const composer = page.locator("[data-issue-threads-new]");
      const kind = (name: string) => composer.getByRole("button", { exact: true, name });

      await newThread.click();
      await expect(kind("Comment"), `${width} px: New thread opens on Comment`).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      await kind("Message").click();
      await composer.getByRole("button", { exact: true, name: "Close" }).click();
      await expect(composer, `${width} px: Close shuts New thread with Message picked`).toHaveCount(
        0
      );

      await newThread.click();
      await kind("Message").click();
      await composer
        .getByRole("listbox", { exact: true, name: "Agent" })
        .locator(`[data-thread-party="${target}"]`)
        .click();
      const words = `A new thread to the release bot at ${width} px.`;
      await composer.getByRole("textbox", { exact: true, name: "Message" }).fill(words);
      const stored = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/issues/${issue.key}/comments`
      );
      await composer.getByRole("button", { exact: true, name: "Send" }).click();
      const response = await stored;
      expect(response.status(), `${width} px: the comment is stored`).toBe(201);
      expect(response.request().postDataJSON(), `${width} px: what New thread sent`).toMatchObject({
        body: words,
        mentions: [{ target }],
      });
      const answer: unknown = await response.json();
      const id =
        typeof answer === "object" && answer !== null && "id" in answer ? String(answer.id) : "";
      await expect
        .poll(() => new URL(page.url()).pathname, {
          message: `${width} px: the new thread opens at its address`,
        })
        .toBe(buildIssuePath({ key: issue.key, kind: "threads", record: id }));
      await expect(pane(page).getByText(words)).toBeVisible();
      const replyWords = `On my way, at ${width} px.`;
      await createComment(issue.key, { body: replyWords, reply_to: id }, asSession());
      await expect(
        pane(page).getByText(replyWords),
        `${width} px: the agent's reply comes back in the thread`
      ).toBeVisible();
      await page.goto(threadsAt(issue.key));
      await expect(
        list(page).locator("[data-inbox-row]"),
        `${width} px: the list holds the comment and one row for the new thread`
      ).toHaveCount(2);
    } finally {
      await alice.close();
    }
  }
});

const CHOOSER_OTHERS = 120;

interface ChooserSeed {
  readonly key: string;
  readonly live: FakeSession;
  readonly newcomer: FakeSession;
  readonly others: readonly FakeSession[];
  readonly reviewer: FakeSession;
  readonly vacant: string;
}

function chooserSession(ordinal: number, title: string, roles: string[] = []): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/chooser-${ordinal}`,
    roles,
    session_id: `019b2c03-0000-7000-8000-${ordinal.toString(16).padStart(12, "0")}`,
    title,
  };
}

async function listChooserAgents(seed: ChooserSeed, again: boolean): Promise<void> {
  const now = Date.now();
  const count = seed.others.length;
  const listed = [
    { ...seed.live, last_seen: now - (again ? 500 : (count + 60) * 1_000) },
    ...seed.others.map((one, index) => ({
      ...one,
      last_seen: now - (again ? count - index : index + 1) * 1_000,
    })),
    ...(again
      ? [
          { ...seed.newcomer, last_seen: now - 1_000 },
          { ...seed.reviewer, last_seen: now - 1_000 },
        ]
      : []),
  ];
  await setLiveSessions(listed);
  const wanted = listed.map((one) => one.session_id).sort();
  await expect
    .poll(async () => (await listAgents()).map((one) => one.session_id).sort(), {
      message: "Dispatch lists the chooser's agents",
    })
    .toEqual(wanted);
}

async function seedChooser(): Promise<ChooserSeed> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "New thread chooses among the issue's agents",
  });
  const vacant = issueRoleToken(issue.key, "reviewer");
  const seed: ChooserSeed = {
    key: issue.key,
    live: chooserSession(1, "Writer of the issue"),
    newcomer: chooserSession(CHOOSER_OTHERS + 3, "Legion architect · ALPHA-0"),
    others: Array.from({ length: CHOOSER_OTHERS }, (_unused, index) =>
      chooserSession(index + 3, `Legion implementer · ALPHA-${index + 1}`, [
        issueRoleToken(`ALPHA-${index + 1}`, "implementer"),
      ])
    ),
    reviewer: chooserSession(2, "Reviewer of the issue", [vacant]),
    vacant,
  };
  await listChooserAgents(seed, false);
  const reviewer = seed.reviewer.session_id;
  await putIssueRoleHolders(issue.key, [{ role: "reviewer", session: reviewer }]);
  await createComment(
    issue.key,
    { body: "The review of the build is done." },
    asLegionSession(reviewer, "reviewer", issue.key)
  );
  await createMessage(issue.key, { body: "The build of the day passed." }, asSession(seed.live));
  return seed;
}

// SLOW(>=2s): it lists 123 live agents twice for each width and opens New thread at three widths.
test("New thread's chooser puts the issue's agents first and the 120 agents of another project after them, moves no row when the registry is read again, also when an agent of the issue comes online, chooses by press and by ArrowDown and Enter with its mark, reaches the message box with one Tab from its filter, and sends to the chosen agent @phone", async ({
  browser,
}, testInfo) => {
  const seed = await seedChooser();
  const live = `session:${seed.live.session_id}`;
  const vacant = `role:${seed.vacant}`;
  const newcomer = `session:${seed.newcomer.session_id}`;
  const reviewer = `session:${seed.reviewer.session_id}`;
  const others = seed.others.flatMap((one) => [
    `session:${one.session_id}`,
    ...(one.roles ?? []).map((role) => `role:${role}`),
  ]);
  const phone = testInfo.project.use.isMobile === true;
  const sizes = phone
    ? ([[390, 844]] as const)
    : ([
        [1440, 900],
        [1024, 768],
        [390, 844],
      ] as const);
  for (const [width, height] of sizes) {
    await listChooserAgents(seed, false);
    const alice = await asUser(browser, "alice", { viewport: { height, width } });
    try {
      await pollAgentListEvery(alice, 500);
      const page = await alice.newPage();
      await page.goto(threadsAt(seed.key));
      await expect(list(page).locator("[data-inbox-row]").first()).toBeVisible();
      const composer = page.locator("[data-issue-threads-new]");
      await page
        .locator("[data-issue-threads-head]")
        .getByRole("button", { exact: true, name: "New thread" })
        .click();
      await composer.getByRole("button", { exact: true, name: "Message" }).click();
      const chooser = composer.getByRole("listbox", { exact: true, name: "Agent" });
      const option = (target: string) => chooser.locator(`[data-thread-party="${target}"]`);
      const order = () =>
        chooser
          .getByRole("option")
          .evaluateAll((all) => all.map((one) => one.getAttribute("data-thread-party") ?? ""));

      await expect(chooser.getByRole("option")).toHaveCount(2 + others.length);
      const first = await order();
      expect(first.slice(0, 2), `${width} px: the issue's agents stand first`).toEqual([
        live,
        vacant,
      ]);
      expect(
        first.slice(2).sort(),
        `${width} px: every other agent the @ picker offers follows them`
      ).toEqual([...others].sort());
      await expect(
        composer
          .locator("[data-agent-choice]")
          .getByRole("listbox", { exact: true, name: "Agent" }),
        `${width} px: the shared recipient list draws the chooser`
      ).toHaveCount(1);

      const tops = () =>
        chooser
          .getByRole("option")
          .evaluateAll((all) =>
            Object.fromEntries(
              all.map((one) => [
                one.getAttribute("data-thread-party") ?? "",
                Math.round(one.getBoundingClientRect().top),
              ])
            )
          );
      const before = await tops();
      await listChooserAgents(seed, true);
      await expect(
        option(newcomer),
        `${width} px: the registry read again lists the new agent`
      ).toHaveCount(1);
      await expect(
        option(reviewer),
        `${width} px: the registry read again lists the issue's reviewer, now online`
      ).toHaveCount(1);
      if (width === 1440) {
        const after = await tops();
        expect(
          Object.fromEntries(first.map((target) => [target, after[target]])),
          `${width} px: the y of each row when the issue's reviewer comes online`
        ).toEqual(before);
      }
      expect(
        await order(),
        `${width} px: no row moves when the registry is read again, and the new agents stand last, the issue's reviewer first of them`
      ).toEqual([...first, reviewer, newcomer]);

      for (const target of [live, vacant]) {
        if (phone) await option(target).tap();
        else await option(target).click();
        await expect(option(target), `${width} px: a press chooses ${target}`).toHaveAttribute(
          "aria-selected",
          "true"
        );
        await expect(
          option(target).locator('svg[data-icon="check"]'),
          `${width} px: the chosen ${target} carries its mark`
        ).toBeVisible();
      }
      const filter = composer.getByRole("combobox", { exact: true, name: "Filter agents" });
      await filter.focus();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(
        option(live),
        `${width} px: ArrowDown and Enter choose the first row`
      ).toHaveAttribute("aria-selected", "true");
      await expect(option(vacant)).toHaveAttribute("aria-selected", "false");
      const box = composer.getByRole("textbox", { exact: true, name: "Message" });
      await filter.focus();
      await page.keyboard.press("Tab");
      await expect(
        box,
        `${width} px: one Tab from the filter reaches the message box`
      ).toBeFocused();

      const words = `A new thread to the issue's writer at ${width} px.`;
      await box.fill(words);
      const stored = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/issues/${seed.key}/comments`
      );
      await composer.getByRole("button", { exact: true, name: "Send" }).click();
      const response = await stored;
      expect(response.status(), `${width} px: the message is stored`).toBe(201);
      expect(response.request().postDataJSON(), `${width} px: whom it names`).toMatchObject({
        body: words,
        mentions: [{ target: live }],
      });
    } finally {
      await alice.close();
    }
  }
});

// SLOW(>=2s): it seeds 101 threads and an ask, and runs the page's clock until it starts no request, then 15 s more.
test("a first load of the Threads tab reads one page of each kind of thread, no older page, no list of every ask and no row's own thread but the one it opens, in at most 40 requests and 2 MB of JSON, and starts nothing later but the shell's poll and the poll of the asking agent's state, which the question the tab shows first names", async ({
  browser,
}, testInfo) => {
  const { key } = await seedMirrors(101);
  await setLiveSessions([THREAD_SESSION]);
  const ask = await createAsk(
    key,
    { question: "Keep the mirror's checkpoint interval at 500?" },
    asSession()
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const traffic = await watchLoad(page);
    const markEchoed = page
      .waitForRequest(
        (request) =>
          request.method() === "PUT" &&
          /^\/api\/v1\/me\/issues\/[^/]+\/state$/u.test(new URL(request.url()).pathname)
      )
      .then(() =>
        page.waitForResponse((response) => new URL(response.url()).pathname === "/api/v1/me/state")
      );
    const sizes: Promise<number>[] = [];
    page.on("response", (response) => {
      if (!(response.headers()["content-type"] ?? "").includes("application/json")) return;
      sizes.push(
        response.body().then(
          (body) => body.byteLength,
          () => 0
        )
      );
    });
    await expectNothingLater(page, traffic, async () => {
      await page.goto(threadsAt(key));
      await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
      await expect(
        pane(page)
          .getByText("Keep the mirror's checkpoint interval at 500?")
          .filter({ visible: true })
          .first(),
        "the tab shows the ask, its newest thread, first"
      ).toBeVisible();
      await expect(
        row(page, ask.id, { ask: ask.id }),
        "the ask is the newest thread"
      ).toBeVisible();
      await expect(
        list(page).getByRole("button", { exact: true, name: "Show more" })
      ).toBeVisible();
    });
    const bytes = (await Promise.all(sizes)).reduce((sum, size) => sum + size, 0);
    const routes = JSON.stringify(traffic.byRoute());
    testInfo.annotations.push({
      description: `${traffic.total()} requests under /api/, ${bytes} bytes of JSON: ${routes}`,
      type: "first load",
    });
    const threadReads = traffic.requests
      .map((sent) => new URL(sent.path, "http://dispatch"))
      .filter((url) => /^\/api\/v1\/issues\/[^/]+\/(asks|comments|messages)$/u.test(url.pathname));
    expect
      .soft(
        threadReads.filter((url) => url.searchParams.has("before")).map(String),
        "the first load reads no older page"
      )
      .toEqual([]);
    expect
      .soft(
        threadReads
          .filter((url) => url.pathname.endsWith("/asks") && url.searchParams.get("thread") !== "1")
          .map(String),
        "the first load reads no list of every ask"
      )
      .toEqual([]);
    expect
      .soft(
        traffic.requests
          .filter(
            (sent) =>
              ONE_THREAD_READS.includes(sent.route) &&
              new URL(sent.path, "http://dispatch").pathname !== `/api/v1/asks/${ask.id}`
          )
          .map((sent) => sent.path),
        "the first load reads no row's own thread but the ask it opens"
      )
      .toEqual([]);
    expect.soft(traffic.total(), `requests under /api/: ${routes}`).toBeLessThanOrEqual(40);
    expect.soft(bytes, "bytes of JSON").toBeLessThanOrEqual(2_000_000);
    await markEchoed;
    await expectQueriesSettled(page, traffic, async () => undefined);
    const loaded = traffic.total();
    await page.clock.runFor(AFTER_LOAD_MS);
    await expectQueriesSettled(page, traffic, async () => undefined);
    expect(
      traffic.requests
        .slice(loaded)
        .filter(
          (sent) =>
            sent.route !== SHELL_POLL &&
            !(sent.route === AGENT_POLL && sent.path.endsWith(`?id=${THREAD_SESSION.session_id}`))
        )
        .map((sent) => sent.path),
      `requests besides the shell's own poll started in the ${AFTER_LOAD_MS / 1000} s after the load went quiet`
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});

function nth(ids: readonly string[], index: number): string {
  const id = ids[index];
  if (id === undefined) throw new Error(`no thread at ${index}`);
  return id;
}

declare global {
  interface Window {
    __threadsFocusedRows?: { readonly held: boolean; readonly row: string }[];
  }
}

// SLOW(>=2s): it seeds 50 threads and opens the tab three times at two widths.
test("every Threads row stays in the accessibility tree while it is held, a row opened by its address is drawn, and a row that holds the focus is drawn and keeps it far from the screen and after a phone's Back from a row opened in the list", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(50);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 600, width: 1440 });
    await page.goto(threadsAt(key));
    const rows = list(page).locator("[data-inbox-row]");
    await showRows(page, 50);
    await expect
      .poll(
        () => list(page).locator("[data-inbox-row-held]").count(),
        "rows held far from the screen"
      )
      .toBeGreaterThan(0);
    await expect(
      list(page).getByRole("listitem").and(rows),
      "the rows in the accessibility tree"
    ).toHaveCount(50);
    await row(page, nth(newest, 1)).scrollIntoViewIfNeeded();
    await nextFrames(page);
    const title = row(page, nth(newest, 1)).locator("a[href]").first();
    await title.focus();
    await page.keyboard.press("End");
    await expect(row(page, nth(newest, 2)), "a row beside it, far from the screen").toHaveAttribute(
      "data-inbox-row-held",
      ""
    );
    await expect(row(page, nth(newest, 1))).not.toHaveAttribute("data-inbox-row-held");
    await expect(title, "the focus stays on the row's title").toBeFocused();

    const far = nth(newest, 40);
    await page.goto(threadsAt(key, far));
    await showRows(page, 50);
    await expect(
      pane(page).getByText("Mirror 10 caught up after the restart.").first()
    ).toBeVisible();
    const current = list(page).locator('[aria-current="true"]');
    await expect(current).toHaveAttribute("data-inbox-row", rowKey(far));
    await expect(current, "the opened row is drawn").not.toHaveAttribute("data-inbox-row-held");
    await expect(list(page).getByRole("listitem").and(current)).toHaveCount(1);

    await page.setViewportSize({ height: 844, width: 390 });
    const opened = nth(newest, 45);
    await page.goto(threadsAt(key));
    await showRows(page, 50);
    await row(page, opened).scrollIntoViewIfNeeded();
    await row(page, opened).locator("time").first().click();
    await expect(
      pane(page).getByText("Mirror 5 caught up after the restart.").first()
    ).toBeVisible();
    await page.evaluate(() => {
      const seen: { held: boolean; row: string }[] = [];
      window.__threadsFocusedRows = seen;
      const frame = () => {
        const focused = document.activeElement?.closest("[data-inbox-row]");
        if (focused) {
          seen.push({
            held: focused.hasAttribute("data-inbox-row-held"),
            row: focused.getAttribute("data-inbox-row") ?? "",
          });
        }
        if (seen.length < 5) requestAnimationFrame(frame);
      };
      requestAnimationFrame(frame);
    });
    await page.getByRole("button", { name: "Back to the issue's threads" }).click();
    await expectAt(page, threadsAt(key));
    await expect(row(page, opened), "the row takes the focus back").toBeFocused();
    await expect.poll(() => page.evaluate(() => window.__threadsFocusedRows?.length ?? 0)).toBe(5);
    expect(
      await page.evaluate(() => window.__threadsFocusedRows?.filter((frame) => frame.held)),
      "frames whose focused row is held"
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});

async function rowsMoveAfterJump(page: Page, share: number): Promise<number> {
  return page.evaluate(async (part) => {
    const scroller = document.querySelector<HTMLElement>("[data-issue-threads-scroller]");
    if (scroller === null) return Number.NaN;
    scroller.scrollTop = part * (scroller.scrollHeight - scroller.clientHeight);
    let named: HTMLElement | undefined;
    let first = 0;
    let most = 0;
    for (let frame = 0; frame < 30; frame += 1) {
      await new Promise((drawn) => requestAnimationFrame(drawn));
      if (named === undefined) {
        const top = scroller.getBoundingClientRect().top;
        named = [...scroller.querySelectorAll<HTMLElement>("[data-inbox-row]")].find(
          (each) => each.getBoundingClientRect().top >= top
        );
        first = named?.getBoundingClientRect().top ?? Number.NaN;
        continue;
      }
      most = Math.max(most, Math.abs(named.getBoundingClientRect().top - first));
    }
    return Math.round(most);
  }, share);
}

// SLOW(>=2s): it seeds 50 threads.
test("with the browser's scroll anchoring off, a jump to the end or the middle of the Threads list onto rows never drawn leaves the rows on the screen in place", async ({
  browser,
}) => {
  const { key } = await seedMirrors(50);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(threadsAt(key));
    await showRows(page, 50);
    await page.addStyleTag({
      content:
        "[data-issue-threads-scroller], [data-issue-threads-scroller] * { overflow-anchor: none !important; }",
    });
    expect(await rowsMoveAfterJump(page, 1), "after the jump to the end").toBe(0);

    await page.goto(threadsAt(key));
    await showRows(page, 50);
    await page.addStyleTag({
      content:
        "[data-issue-threads-scroller], [data-issue-threads-scroller] * { overflow-anchor: none !important; }",
    });
    expect(await rowsMoveAfterJump(page, 0.45), "after the jump to the middle").toBe(0);
  } finally {
    await alice.close();
  }
});

async function endOfList(page: Page): Promise<{ readonly below: number; readonly top: number }> {
  return page.locator("[data-issue-threads-scroller]").evaluate(async (element) => {
    for (let frame = 0; frame < 30; frame += 1) {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      await drawn.promise;
    }
    return {
      below: Math.round(element.scrollHeight - element.clientHeight - element.scrollTop),
      top: Math.round(element.scrollTop),
    };
  });
}

// SLOW(>=2s): it seeds fifteen threads and reads the list at four widths.
test("End and End after Home reach the end of the Threads list at once at every width, Jump to latest stands hidden in a wide list and adds nothing to its height, and the reader's own scroll after End stays @webkit @firefox", async ({
  browser,
}) => {
  const { key } = await seedMirrors(15);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const scroller = page.locator("[data-issue-threads-scroller]");
    const jumpTo = page.getByRole("button", { name: /^Jump to latest/u });
    const jumpBox = page.getByTestId("jump-to-latest");
    for (const [width, height] of [
      [390, 844],
      [800, 600],
      [1024, 600],
      [1440, 600],
    ] as const) {
      const wide = width >= 1024;
      await page.setViewportSize({ height, width });
      await page.goto(threadsAt(key));
      await expect(list(page).locator("[data-inbox-row]")).toHaveCount(15);
      const tall = await scroller.evaluate((box) => box.scrollHeight);
      if (wide) {
        await expect
          .soft(jumpBox, `${width} px: Jump to latest in the list at its top`)
          .toHaveCount(1);
        await expect(jumpTo, `${width} px: Jump to latest read out at the top`).toHaveCount(0);
        expect(
          await jumpBox.evaluateAll((buttons) =>
            buttons.some((button) => {
              button.focus();
              return document.activeElement === button;
            })
          ),
          `${width} px: the hidden Jump to latest takes the focus`
        ).toBe(false);
      }
      await list(page).evaluate((element) => element.focus({ preventScroll: true }));
      for (const press of ["the first End", "End after Home"]) {
        await page.keyboard.press("End");
        const landed = await scroller.evaluate((box) => Math.round(box.scrollTop));
        await expect(jumpTo, `${width} px, ${press}`).toBeInViewport({ ratio: 1 });
        const end = await endOfList(page);
        expect.soft(end.below, `${width} px, ${press}: px left below`).toBe(0);
        expect.soft(end.top, `${width} px, ${press}: the list's place after End`).toBe(landed);
        if (wide) {
          expect
            .soft(await scroller.evaluate((box) => box.scrollHeight), `${width} px: the height`)
            .toBe(tall);
        }
        await page.keyboard.press("Home");
        await expect(jumpTo).toHaveCount(0);
      }
      if (wide) {
        await scroller.evaluate((box) => {
          box.scrollTop = box.scrollHeight;
        });
        expect
          .soft((await endOfList(page)).below, `${width} px: px left below the scroll bar's end`)
          .toBe(0);
        await page.keyboard.press("Home");
        await expect(jumpTo).toHaveCount(0);
      }
      await page.keyboard.press("End");
      await expect(jumpTo).toBeInViewport({ ratio: 1 });
      await scroller.hover();
      const { top } = await endOfList(page);
      await page.mouse.wheel(0, -60);
      await expect.poll(async () => (await endOfList(page)).top).toBeLessThan(top);
      const moved = await endOfList(page);
      expect((await endOfList(page)).top, `${width} px: the reader's own place`).toBe(moved.top);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 52 threads, more than one page of the list.
test("on a phone Back returns to the list's place and to the row that was opened, or to the list when that row is not drawn, and a failed Show more says so beside the button", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const ids: string[] = [];
  for (let index = 1; index <= 52; index += 1) {
    const written = await createComment(issue.key, {
      body: `Mirror ${index} caught up after the restart.`,
    });
    ids.push(written.id);
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(issue.key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
    const more = list(page).getByRole("button", { exact: true, name: "Show more" });
    await expect(more).toBeVisible();
    await more.scrollIntoViewIfNeeded();
    await nextFrames(page);
    const lastRow = ids[32] ?? "";
    const lastTop = await rowTop(page, lastRow);
    const nextPage = (url: URL) =>
      url.pathname === `/api/v1/issues/${issue.key}/comments` && url.searchParams.has("before");
    await page.route(nextPage, (route) =>
      route.fulfill({ json: { error: "unavailable" }, status: 503 })
    );
    await more.click();
    await expect(list(page).getByRole("alert")).toHaveText("Could not load more threads.");
    await expect(more).toBeVisible();
    expect(await rowTop(page, lastRow), "the last row stands when Show more fails").toBe(lastTop);
    await page.unroute(nextPage);
    await more.click();
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(40);
    await expect(list(page).getByRole("button", { exact: true, name: "Show more" })).toBeVisible();
    await expect(list(page).getByRole("alert")).toHaveCount(0);

    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(threadsAt(issue.key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
    await page.evaluate(() => window.scrollTo({ top: 150 }));
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(150);
    const scroller = page.locator("[data-issue-threads-scroller]");
    const listTop = await scroller.evaluate((element) => {
      element.scrollTop = 900;
      return element.scrollTop;
    });
    expect(listTop, "the list scrolls inside the tab").toBeGreaterThan(0);
    const shown = await scroller.evaluate((element) => {
      const top = element.getBoundingClientRect().top;
      const first = [...element.querySelectorAll<HTMLElement>("[data-inbox-row]")].find(
        (each) => each.getBoundingClientRect().top >= top
      );
      return {
        id: first?.getAttribute("data-inbox-row") ?? "",
        top: Math.round(first?.getBoundingClientRect().top ?? Number.NaN),
      };
    });
    const opened = list(page).locator(`[data-inbox-row="${shown.id}"]`);
    await opened.locator("time").first().click();
    await expect(pane(page)).toBeVisible();
    await expectFillsWindow(page, 390);
    await page.getByRole("button", { name: "Back to the issue's threads" }).click();
    await expectAt(page, threadsAt(issue.key));
    await expect
      .poll(() => page.evaluate(() => window.scrollY), "the page's place after Back")
      .toBe(150);
    await expect
      .poll(() => scroller.evaluate((element) => element.scrollTop), "the list's place after Back")
      .toBe(listTop);
    expect(
      await opened.evaluate((element) => Math.round(element.getBoundingClientRect().top)),
      "the row's place after Back"
    ).toBe(shown.top);
    await expect(opened, "the row takes the focus back").toBeFocused();

    await page.goto(threadsAt(issue.key, ids[0]));
    await expect(
      pane(page).getByText("Mirror 1 caught up after the restart.").first()
    ).toBeVisible();
    await page.getByRole("button", { name: "Back to the issue's threads" }).click();
    await expectAt(page, threadsAt(issue.key));
    await expect(list(page), "the list takes the focus when the row is not drawn").toBeFocused();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads and waits for a live read while one is open on a phone.
test("on a phone Back shows the opened row where it stood, though a thread arrived at the top of the list while it was open", async ({
  browser,
}) => {
  const { key } = await seedMirrors(30);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(threadsAt(key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
    const scroller = page.locator("[data-issue-threads-scroller]");
    await scroller.evaluate((element) => {
      element.scrollTop = 900;
    });
    await nextFrames(page);
    const shown = await scroller.evaluate((element) => {
      const top = element.getBoundingClientRect().top;
      const first = [...element.querySelectorAll<HTMLElement>("[data-inbox-row]")].find(
        (each) => each.getBoundingClientRect().top >= top
      );
      return {
        id: first?.getAttribute("data-inbox-row") ?? "",
        top: Math.round(first?.getBoundingClientRect().top ?? Number.NaN),
      };
    });
    const opened = list(page).locator(`[data-inbox-row="${shown.id}"]`);
    await opened.locator("time").first().click();
    await expect(pane(page)).toBeVisible();
    await expect(list(page)).toHaveCount(0);

    const firstPage = (url: URL) =>
      url.pathname === `/api/v1/issues/${key}/comments` && !url.searchParams.has("before");
    const newest: string[] = [];
    page.on("response", async (response) => {
      if (!firstPage(new URL(response.url())) || response.status() !== 200) return;
      const answer = (await response.json()) as {
        readonly threads: readonly { readonly comment: { readonly id: string } }[];
      };
      newest.push(answer.threads[0]?.comment.id ?? "");
    });
    const arrived = await createComment(key, {
      body: "A thread that arrives while another is open.",
    });
    await expect
      .poll(() => newest.includes(arrived.id), "a read of the list after the new thread")
      .toBe(true);
    await nextFrames(page);

    await page.getByRole("button", { name: "Back to the issue's threads" }).click();
    await expectAt(page, threadsAt(key));
    await expect(list(page).locator(`[data-inbox-row="${replyRowId(arrived.id)}"]`)).toHaveCount(1);
    await expect(opened, "the row takes the focus back").toBeFocused();
    expect(
      await opened.evaluate((element) => Math.round(element.getBoundingClientRect().top)),
      "the opened row's place after Back"
    ).toBe(shown.top);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds two threads and opens one by its address twice, once scrolled by hand and reloaded, once from its row and again with Forward, and New thread twice on a phone.
test("on a phone the back arrow of a thread its address opened, also scrolled by hand and reloaded, of a thread Forward brought back, and of New thread, shows the list under the issue's title and the shell's header, as the list's own load does, or where New thread was pressed, and the focus it lands moves nothing @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const first = await createComment(issue.key, { body: "Mirror 1 caught up after the restart." });
  await createComment(issue.key, { body: "Mirror 2 caught up after the restart." });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const title = page.getByRole("heading", { level: 1, name: ISSUE_TITLE });
    const home = page.getByRole("link", { exact: true, name: "Dispatch" });
    const back = page.getByRole("button", { name: "Back to the issue's threads" });
    const rows = list(page).locator("[data-inbox-row]");
    const scrollY = () => page.evaluate(() => window.scrollY);

    const shut = async (opened: string) => {
      await expect(title, `${opened} covers the issue's title`).not.toBeInViewport();
      await back.click();
      await expectAt(page, threadsAt(issue.key));
      await expect(rows).toHaveCount(2);
      await expect.poll(scrollY, `the page's place after Back from ${opened}`).toBe(0);
      await expect(title, `the issue's title after Back from ${opened}`).toBeInViewport();
      await expect(home, `the shell's header after Back from ${opened}`).toBeInViewport();
    };

    await page.goto(threadsAt(issue.key, first.id));
    const words = pane(page).getByText("Mirror 1 caught up after the restart.").first();
    await expect(words).toBeVisible();
    await expectFillsWindow(page, 390);
    await shut("the thread its address opened");
    await expect(row(page, first.id), "the row of the thread takes the focus").toBeFocused();
    expect(await scrollY(), "the page's place once the row has the focus").toBe(0);

    await page.goto(threadsAt(issue.key, first.id));
    await expect(words).toBeVisible();
    await page.evaluate(() => window.scrollTo({ top: 300 }));
    await expect.poll(scrollY, "the page's place scrolled by hand under the open thread").toBe(300);
    await page.reload();
    await expect(words).toBeVisible();
    await shut("the thread its address opened, scrolled by hand and reloaded");
    await expect(
      row(page, first.id),
      "the row of the reloaded thread takes the focus"
    ).toBeFocused();
    expect(
      await scrollY(),
      "the page's place once the row of the reloaded thread has the focus"
    ).toBe(0);

    await row(page, first.id).locator("time").first().click();
    await expectAt(page, threadsAt(issue.key, first.id));
    await expect(words).toBeVisible();
    await shut("the thread its row opened");
    await page.goForward();
    await expectAt(page, threadsAt(issue.key, first.id));
    await expect(words).toBeVisible();
    await expectFillsWindow(page, 390);
    await shut("the thread Forward brought back");
    await expect(
      row(page, first.id),
      "the row of the thread Forward brought back takes the focus"
    ).toBeFocused();
    expect(await scrollY(), "the page's place once the row of Forward's thread has the focus").toBe(
      0
    );

    const newThread = page.getByRole("button", { exact: true, name: "New thread" });
    await newThread.click();
    await expect(page.getByRole("region", { exact: true, name: "New thread" })).toBeVisible();
    await shut("New thread");
    await expect(newThread, "New thread takes the focus back").toBeFocused();
    expect(await scrollY(), "the page's place once New thread has the focus").toBe(0);

    await page.evaluate(() => window.scrollTo({ top: 80 }));
    await expect.poll(scrollY, "the page's place scrolled by hand above the list").toBe(80);
    await newThread.click();
    await expect(page.getByRole("region", { exact: true, name: "New thread" })).toBeVisible();
    await expect(title, "New thread pressed at 80 covers the issue's title").not.toBeInViewport();
    await back.click();
    await expect(newThread, "New thread pressed at 80 takes the focus back").toBeFocused();
    await expect
      .poll(scrollY, "the page's place after Back from New thread pressed at 80")
      .toBe(80);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds three threads and six child issues and opens one thread twice on a phone, from its row and by its address.
test("on a phone a switch to Children, a tab that keeps no place of its own, while a thread is open leaves the page where the reader put it, for a thread a row opened and for one its address opened @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(3);
  for (let index = 1; index <= 6; index += 1) {
    await createIssue({ parent: key, project: "CORE", title: `Replay shard ${index}` });
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 640, width: 360 });
    const threadId = nth(newest, 0);
    const children = page
      .getByRole("tablist", { name: "Issue detail" })
      .getByRole("tab", { name: "Children" });
    const words = pane(page).getByText("Mirror 3 caught up after the restart.").first();
    const scrollY = () => page.evaluate(() => window.scrollY);
    const putThePageAt = async (top: number) => {
      await page.evaluate((at) => window.scrollTo({ top: at }), top);
      await expect.poll(scrollY, `the page's place scrolled by hand to ${top}`).toBe(top);
    };
    const switchTo = async (opened: string) => {
      await children.click();
      await expect(children).toHaveAttribute("aria-selected", "true");
      await nextFrames(page);
      expect(
        await page.evaluate(() => document.documentElement.scrollHeight - window.innerHeight),
        `the room Children leaves the page after ${opened}`
      ).toBeGreaterThanOrEqual(120);
      expect(await scrollY(), `the page's place after Children from ${opened}`).toBe(60);
    };

    await page.goto(threadsAt(key));
    await expect(row(page, threadId)).toBeVisible();
    await putThePageAt(120);
    await row(page, threadId).locator("time").first().click();
    await expectAt(page, threadsAt(key, threadId));
    await expect(words).toBeVisible();
    await putThePageAt(60);
    await switchTo("the thread a row opened");

    await page.goto(threadsAt(key, threadId));
    await expect(words).toBeVisible();
    await putThePageAt(60);
    await switchTo("the thread its address opened");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads and opens three by their address at two window shapes on a phone.
test("on a phone, upright or sideways, the back arrow of a thread its address opened shows the row that takes the focus, under the issue's title and the shell's header wherever both fit @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const ids: string[] = [];
  for (let index = 1; index <= 30; index += 1) {
    const written = await createComment(issue.key, {
      body: `Mirror ${index} caught up after the restart.`,
    });
    ids.push(written.id);
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const title = page.getByRole("heading", { level: 1, name: ISSUE_TITLE });
    const home = page.getByRole("link", { exact: true, name: "Dispatch" });
    const back = page.getByRole("button", { name: "Back to the issue's threads" });
    const inWindow = async (threadId: string) => {
      const at = await row(page, threadId).boundingBox();
      const height = page.viewportSize()?.height ?? 0;
      return at !== null && at.y >= -1 && at.y + at.height <= height + 1;
    };
    const shut = async (number: number) => {
      const threadId = ids[number - 1] ?? "";
      await page.goto(threadsAt(issue.key, threadId));
      await expect(
        pane(page).getByText(`Mirror ${number} caught up after the restart.`).first()
      ).toBeVisible();
      await back.click();
      await expectAt(page, threadsAt(issue.key));
      await expect(
        row(page, threadId),
        `the row of thread ${number} takes the focus`
      ).toBeFocused();
      await expect(row(page, threadId), `the row of thread ${number} after Back`).toBeInViewport();
      await expect
        .poll(() => inWindow(threadId), `the row of thread ${number} stands whole in the window`)
        .toBe(true);
    };

    await page.setViewportSize({ height: 390, width: 844 });
    await shut(30);

    await page.setViewportSize({ height: 844, width: 390 });
    await shut(21);
    await expect(title, "the issue's title over the 10th row").toBeInViewport();
    await expect(home, "the shell's header over the 10th row").toBeInViewport();
    await shut(15);
  } finally {
    await alice.close();
  }
});

async function underTheRow(page: Page, threadId: string): Promise<Record<string, string>> {
  return row(page, threadId).evaluate((element) => {
    const box = element.getBoundingClientRect();
    const spots = {
      "lower right": [box.right - 30, box.bottom - 12],
      middle: [box.left + box.width / 2, box.top + box.height / 2],
    } as const;
    return Object.fromEntries(
      Object.entries(spots).map(([name, [x, y]]) => {
        const hit = document.elementFromPoint(x, y);
        if (hit === null) return [name, "nothing"];
        if (element.contains(hit)) return [name, "the row"];
        return [name, hit.closest("a, button")?.textContent?.trim() ?? hit.tagName];
      })
    );
  });
}

// SLOW(>=2s): it seeds 30 threads and opens the 3rd and the 15th by their address on a phone.
test("on a phone, after the back arrow of a thread its address opened, Jump to latest covers no part of the thread's row, so a tap on the row's middle or near its lower right lands on the row @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(30);
  const alice = await asUser(browser, "alice", { hasTouch: true, isMobile: true });
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const back = page.getByRole("button", { name: "Back to the issue's threads" });
    for (const place of [3, 15]) {
      const threadId = nth(newest, place - 1);
      await page.goto(threadsAt(key, threadId));
      await expect(
        pane(page)
          .getByText(`Mirror ${31 - place} caught up after the restart.`)
          .first()
      ).toBeVisible();
      await back.click();
      await expectAt(page, threadsAt(key));
      await expect(row(page, threadId), `the row of thread ${place} takes the focus`).toBeFocused();
      await settledScrollTop(page.locator("[data-issue-threads-scroller]"));
      await settledScrollTop(page);
      await nextFrames(page);
      expect(
        await underTheRow(page, threadId),
        `what a tap on the row of thread ${place} hits`
      ).toEqual({ "lower right": "the row", middle: "the row" });
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads and opens the 15th from its row twice on a phone.
test("on a phone a row tapped while it stood whole above Jump to latest comes back where it stood, and the list with it, after the back arrow and after the browser's Back @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(30);
  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const scroller = page.locator("[data-issue-threads-scroller]");
    const threadId = nth(newest, 14);
    const place = async () => ({
      list: Math.round(await settledScrollTop(scroller)),
      page: Math.round(await settledScrollTop(page)),
      row: await rowTop(page, threadId),
    });
    for (const leave of ["the back arrow", "the browser's Back"] as const) {
      await page.goto(threadsAt(key));
      await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
      await page.evaluate(() => window.scrollTo({ top: 200 }));
      await scroller.evaluate((element, id) => {
        const opened = element.querySelector(`[data-inbox-row="${id}"]`);
        const top = opened?.getBoundingClientRect().top ?? element.getBoundingClientRect().top;
        element.scrollTop += top - element.getBoundingClientRect().top;
      }, replyRowId(threadId));
      await expect(page.getByTestId("jump-to-latest")).toBeVisible();
      const before = await place();
      const at = await row(page, threadId).boundingBox();
      const foot = await page.getByTestId("jump-to-latest").boundingBox();
      expect(
        at !== null && foot !== null && at.y >= 0 && at.y + at.height <= foot.y,
        `the 15th row stands whole above Jump to latest before the tap, at ${JSON.stringify(before)}`
      ).toBe(true);
      await row(page, threadId).locator("time").first().tap();
      await expectAt(page, threadsAt(key, threadId));
      await expect(pane(page)).toBeVisible();
      if (leave === "the back arrow") {
        await page.getByRole("button", { name: "Back to the issue's threads" }).tap();
      } else {
        await page.goBack();
      }
      await expectAt(page, threadsAt(key));
      await expect(row(page, threadId), `the row takes the focus after ${leave}`).toBeFocused();
      expect(await place(), `the 15th row, the list and the page after ${leave}`).toEqual(before);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads and opens the 3rd twice on a phone, by its address and from its row.
test("on a phone a second quick press on the back arrow's spot does nothing more: it opens neither the Inbox nor the Conversation tab that the first press brought under it @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(30);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const threadId = nth(newest, 2);
    const twice = async (opened: string) => {
      await expect(pane(page)).toBeVisible();
      const box = await page
        .getByRole("button", { name: "Back to the issue's threads" })
        .boundingBox();
      if (box === null) throw new Error(`no back arrow over ${opened}`);
      const x = box.x + box.width / 2;
      const y = box.y + box.height / 2;
      await page.mouse.click(x, y);
      await page.waitForTimeout(100);
      await page.mouse.click(x, y);
      await nextFrames(page);
      await page.waitForTimeout(500);
      const at = new URL(page.url());
      expect(at.pathname + at.search, `the page after two presses on the arrow of ${opened}`).toBe(
        threadsAt(key)
      );
      await expect(
        threadsTab(page),
        `the tab after two presses on the arrow of ${opened}`
      ).toHaveAttribute("aria-selected", "true");
      await expect(
        row(page, threadId),
        `the focus after two presses on the arrow of ${opened}`
      ).toBeFocused();
    };
    await page.goto(threadsAt(key, threadId));
    await twice("the thread its address opened");
    await row(page, threadId).locator("time").first().click();
    await expectAt(page, threadsAt(key, threadId));
    await twice("the thread its row opened");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads and opens the 3rd by its address twice on a phone with touch.
test("on a phone a finger's second quick tap 60 px from the back arrow's spot does nothing, where a mouse's second click there opens the Inbox beside the page @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(30);
  const alice = await asUser(browser, "alice", { hasTouch: true, isMobile: true });
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const threadId = nth(newest, 2);
    const twice = async (press: (x: number, y: number) => Promise<void>) => {
      await page.goto(threadsAt(key, threadId));
      await expect(pane(page)).toBeVisible();
      const box = await page
        .getByRole("button", { name: "Back to the issue's threads" })
        .boundingBox();
      if (box === null) throw new Error("no back arrow");
      const x = box.x + box.width / 2;
      const y = box.y + box.height / 2;
      await press(x, y);
      await page.waitForTimeout(100);
      await press(x + 60, y);
      await nextFrames(page);
      await page.waitForTimeout(500);
      await expectAt(page, threadsAt(key));
    };
    await twice((x, y) => page.mouse.click(x, y));
    await expect(drawer(page), "the Inbox after a mouse's second click").toBeVisible();
    await twice((x, y) => page.touchscreen.tap(x, y));
    await expect(drawer(page), "the Inbox after a finger's second tap").toBeHidden();
    await expect(row(page, threadId), "the focus after a finger's second tap").toBeFocused();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds three threads and opens the oldest by its address on a phone.
test("on a phone the back arrow of the last thread of a short list, opened by its address, leaves the page at its top with the issue's title, the shell's header and the whole row in view @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(3);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const threadId = nth(newest, 2);
    await page.goto(threadsAt(key, threadId));
    await expect(
      pane(page).getByText("Mirror 1 caught up after the restart.").first()
    ).toBeVisible();
    await page.getByRole("button", { name: "Back to the issue's threads" }).click();
    await expectAt(page, threadsAt(key));
    await expect(row(page, threadId), "the row of the 3rd thread takes the focus").toBeFocused();
    expect(await settledScrollTop(page), "the page's place after the back arrow").toBe(0);
    await expect(
      page.getByRole("heading", { level: 1, name: ISSUE_TITLE }),
      "the issue's title after the back arrow"
    ).toBeInViewport();
    await expect(
      page.getByRole("link", { exact: true, name: "Dispatch" }),
      "the shell's header after the back arrow"
    ).toBeInViewport();
    const at = await row(page, threadId).boundingBox();
    expect(
      at !== null && at.y >= 0 && at.y + at.height <= 844,
      "the row of the 3rd thread stands whole in the window"
    ).toBe(true);
  } finally {
    await alice.close();
  }
});

interface PlaceAfterBack {
  readonly bottom: number;
  readonly foot: number;
  readonly page: number;
  readonly top: number;
}

async function backFromAddress(
  page: Page,
  key: string,
  threadId: string,
  words: string
): Promise<PlaceAfterBack> {
  await page.goto(threadsAt(key, threadId));
  await expect(pane(page).getByText(words).first()).toBeVisible();
  await page.getByRole("button", { name: "Back to the issue's threads" }).click();
  await expectAt(page, threadsAt(key));
  await expect(row(page, threadId), "the row takes the focus").toBeFocused();
  await settledScrollTop(page.locator("[data-issue-threads-scroller]"));
  await settledScrollTop(page);
  await nextFrames(page);
  return row(page, threadId).evaluate((element) => {
    const at = element.getBoundingClientRect();
    const jump = document.querySelector('[data-testid="jump-to-latest"]');
    return {
      bottom: Math.round(at.bottom),
      foot: Math.round(jump === null ? window.innerHeight : jump.getBoundingClientRect().top),
      page: Math.round(window.scrollY),
      top: Math.round(at.top),
    };
  });
}

function standing(at: PlaceAfterBack): { readonly beyond: number; readonly whole: boolean } {
  const beyond = at.page > 0 ? at.foot - at.bottom : 0;
  return { beyond: Math.abs(beyond) <= 1 ? 0 : beyond, whole: at.top >= 0 && at.bottom <= at.foot };
}

const MIRROR_SIZES = [
  [390, 844],
  [360, 740],
  [412, 915],
] as const;

// SLOW(>=2s): it seeds 30 threads and three more and opens seven by their address at three phone sizes.
test("on a phone the back arrow of a thread its address opened near the end of the loaded list, or last in a short list, moves the page only as far as the row needs to stand whole above Jump to latest or the window's foot @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(30);
  const short = await createIssue({ project: "CORE", title: "A short list" });
  const shortIds: string[] = [];
  for (const index of [1, 2, 3]) {
    const written = await createComment(short.key, { body: `Short ${index} caught up.` });
    shortIds.push(written.id);
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [width, height] of MIRROR_SIZES) {
      await page.setViewportSize({ height, width });
      for (const place of [16, 18]) {
        const at = await backFromAddress(
          page,
          key,
          nth(newest, place - 1),
          `Mirror ${31 - place} caught up after the restart.`
        );
        expect(
          standing(at),
          `${width} by ${height}, row ${place} of 30: ${JSON.stringify(at)}`
        ).toEqual({ beyond: 0, whole: true });
      }
    }
    await page.setViewportSize({ height: 740, width: 360 });
    const at = await backFromAddress(page, short.key, nth(shortIds, 0), "Short 1 caught up.");
    expect(standing(at), `360 by 740, row 3 of 3: ${JSON.stringify(at)}`).toEqual({
      beyond: 0,
      whole: true,
    });
    await expect(
      page.getByRole("heading", { level: 1, name: "A short list" }),
      "the issue's title over row 3 of 3"
    ).toBeInViewport();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads and opens three by their address on a phone 360 by 740.
test("on a phone 360 by 740 the back arrow of a thread its address opened leaves no part of its row below the window @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(30);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 740, width: 360 });
    for (const place of [2, 15, 3]) {
      const at = await backFromAddress(
        page,
        key,
        nth(newest, place - 1),
        `Mirror ${31 - place} caught up after the restart.`
      );
      expect(
        { below: Math.max(0, at.bottom - 740), whole: standing(at).whole },
        `row ${place} of 30: ${JSON.stringify(at)}`
      ).toEqual({ below: 0, whole: true });
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads and opens six by their address at three phone sizes.
test("on a phone Jump to latest covers no part of the row the back arrow of a thread its address opened shows, the 14th and 15th rows and the last loaded one @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(30);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [width, height, place] of [
      [390, 844, 14],
      [412, 915, 14],
      [412, 915, 15],
      [390, 844, 20],
      [360, 740, 20],
      [412, 915, 20],
    ] as const) {
      await page.setViewportSize({ height, width });
      const threadId = nth(newest, place - 1);
      const at = await backFromAddress(
        page,
        key,
        threadId,
        `Mirror ${31 - place} caught up after the restart.`
      );
      expect(
        { taps: await underTheRow(page, threadId), whole: standing(at).whole },
        `${width} by ${height}, row ${place} of 30: ${JSON.stringify(at)}`
      ).toEqual({ taps: { "lower right": "the row", middle: "the row" }, whole: true });
    }
  } finally {
    await alice.close();
  }
});

async function inTheListsView(page: Page, threadId: string): Promise<string> {
  return row(page, threadId).evaluate((element) => {
    const at = element.getBoundingClientRect();
    const list = element.closest("[data-issue-threads-scroller]")?.getBoundingClientRect();
    const jump = document.querySelector('[data-testid="jump-to-latest"]')?.getBoundingClientRect();
    const client = document.documentElement.clientHeight;
    const top = Math.max(0, list?.top ?? 0);
    const bottom = Math.min(jump?.top ?? client, list?.bottom ?? client, client);
    const place = `row ${Math.round(at.top)} to ${Math.round(at.bottom)}, list's view ${Math.round(top)} to ${Math.round(bottom)}`;
    return at.top >= top - 0.5 && at.bottom <= bottom + 0.5 ? "whole" : place;
  });
}

// SLOW(>=2s): it seeds 30 threads, one a question, and opens three by their address at two phone sizes.
test("on a phone the back arrow of a thread its address opened leaves its row whole in the part of the list the window shows, below the list's head and above Jump to latest, at the iPhone 13's own window and held sideways @phone", async ({
  browser,
}) => {
  const { key, threads } = await seedMirrorsAndQuestion();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [width, height, place] of [
      [390, 664, 15],
      [390, 664, 16],
      [844, 390, 18],
    ] as const) {
      await page.setViewportSize({ height, width });
      const thread = threads[place - 1];
      if (thread === undefined) throw new Error(`no thread ${place}`);
      const at = await backFromAddress(page, key, thread.id, thread.words);
      expect(
        { seen: await inTheListsView(page, thread.id), taps: await underTheRow(page, thread.id) },
        `${width} by ${height}, row ${place} of 30: ${JSON.stringify(at)}`
      ).toEqual({ seen: "whole", taps: { "lower right": "the row", middle: "the row" } });
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads, one a question, opens the 12th from its row and steps three times.
test("on a phone the back arrow after three presses on Next leaves the row of the thread they led to whole above Jump to latest, also where the list has reached its end and the page moves @phone", async ({
  browser,
}) => {
  const { key, threads } = await seedMirrorsAndQuestion();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const [twelfth, fifteenth] = [threads[11], threads[14]];
    if (twelfth === undefined || fifteenth === undefined) throw new Error("no 12th or 15th thread");
    await page.goto(threadsAt(key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
    await page.locator("[data-issue-threads-scroller]").evaluate((element, id) => {
      const at = element.querySelector(`[data-inbox-row="${id}"]`)?.getBoundingClientRect();
      if (at !== undefined) element.scrollTop += at.top - element.getBoundingClientRect().top - 24;
    }, replyRowId(twelfth.id));
    await settledScrollTop(page.locator("[data-issue-threads-scroller]"));
    await expect(
      inTheListsView(page, twelfth.id),
      "the 12th row stands whole in the list before it is opened"
    ).resolves.toBe("whole");
    await row(page, twelfth.id).locator("time").first().click();
    await expectAt(page, threadsAt(key, twelfth.id));
    for (const thread of threads.slice(12, 15)) {
      await page.getByRole("button", { name: "Next item" }).click();
      await expectAt(page, threadsAt(key, thread.id));
      await expect(pane(page).getByText(thread.words).first()).toBeVisible();
    }
    await page.getByRole("button", { name: "Back to the issue's threads" }).click();
    await expectAt(page, threadsAt(key));
    await expect(row(page, fifteenth.id), "the 15th row takes the focus").toBeFocused();
    await settledScrollTop(page.locator("[data-issue-threads-scroller]"));
    await settledScrollTop(page);
    await nextFrames(page);
    expect(
      {
        seen: await inTheListsView(page, fifteenth.id),
        taps: await underTheRow(page, fifteenth.id),
      },
      `the 15th row at page ${Math.round(await settledScrollTop(page))}`
    ).toEqual({ seen: "whole", taps: { "lower right": "the row", middle: "the row" } });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds 30 threads, opens the 5th from its row on a phone and steps back four times.
test("on a phone the back arrow after four presses on Previous, from the 5th row of a list scrolled away from its top to its first row, leaves the page at its top, the first row whole and no Jump to latest @phone", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(30);
  const alice = await asUser(browser, "alice", { hasTouch: true, isMobile: true });
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 664, width: 390 });
    const scroller = page.locator("[data-issue-threads-scroller]");
    const jump = page.getByTestId("jump-to-latest");
    const [first, fifth] = [nth(newest, 0), nth(newest, 4)];
    await page.goto(threadsAt(key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
    await scroller.evaluate((element, id) => {
      const at = element.querySelector(`[data-inbox-row="${id}"]`)?.getBoundingClientRect();
      if (at !== undefined) element.scrollTop += at.top - element.getBoundingClientRect().top - 8;
    }, replyRowId(fifth));
    await expect(jump, "Jump to latest once the list is away from its top").toBeVisible();
    expect(await settledScrollTop(page), "the page's place before the tap").toBe(0);
    const spot = await row(page, fifth).evaluate((element) => {
      const at = element.getBoundingClientRect();
      const y = Math.min(at.bottom, document.documentElement.clientHeight) - 12;
      const hit = document.elementFromPoint(at.left + 24, y);
      return { onTheRow: hit !== null && element.contains(hit), x: at.left + 24, y };
    });
    expect(spot.onTheRow, `a tap at ${spot.x}, ${spot.y} lands on the 5th row`).toBe(true);
    await page.touchscreen.tap(spot.x, spot.y);
    await expectAt(page, threadsAt(key, fifth));
    for (const place of [4, 3, 2, 1]) {
      await page.getByRole("button", { name: "Previous item" }).tap();
      await expectAt(page, threadsAt(key, nth(newest, place - 1)));
    }
    await page.getByRole("button", { name: "Back to the issue's threads" }).tap();
    await expectAt(page, threadsAt(key));
    await expect(row(page, first), "the first row takes the focus").toBeFocused();
    const listAt = Math.round(await settledScrollTop(scroller));
    await settledScrollTop(page);
    await nextFrames(page);
    expect(
      {
        jump: await jump.count(),
        page: Math.round(await settledScrollTop(page)),
        seen: await inTheListsView(page, first),
      },
      `the first row after the back arrow, with the list at ${listAt}`
    ).toEqual({ jump: 0, page: 0, seen: "whole" });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds three threads and opens them at two widths.
test("as in the Inbox, at column width Escape from the open thread gives the focus to its row and Back leaves the threads opened beside the list, and below the split width Escape closes the thread onto its row", async ({
  browser,
}) => {
  const { key, newest } = await seedMirrors(3);
  const [third, second] = [nth(newest, 0), nth(newest, 1)];
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const conversation = `${buildIssuePath({ key, kind: "conversation" })}?threads=1`;
    await page.goto(conversation);
    await threadsTab(page).click();
    await expectAt(page, threadsAt(key));
    await row(page, second).locator("time").first().click();
    await expectAt(page, threadsAt(key, second));
    await row(page, third).locator("time").first().click();
    await expectAt(page, threadsAt(key, third));
    const scroller = pane(page).getByTestId("inbox-pane-scroller");
    await expect(scroller.getByText("Mirror 3 caught up after the restart.").first()).toBeVisible();

    await scroller.focus();
    await page.keyboard.press("Escape");
    await expect(row(page, third), "Escape gives the focus to the open thread's row").toBeFocused();
    await expectAt(page, threadsAt(key, third));
    await expect(scroller).toBeVisible();

    await page.goBack();
    await expectAt(page, conversation);
    await page.goForward();
    await expectAt(page, threadsAt(key, third));

    await page.setViewportSize({ height: 900, width: 800 });
    await page.goto(threadsAt(key));
    await row(page, second).locator("time").first().click();
    await expectAt(page, threadsAt(key, second));
    await expect(scroller).toBeFocused();
    await page.keyboard.press("Escape");
    await expectAt(page, threadsAt(key));
    await expect(row(page, second), "the closed thread's row takes the focus").toBeFocused();
  } finally {
    await alice.close();
  }
});

interface ViewSeed {
  readonly agents: string;
  readonly agentsComment: string;
  readonly asks: readonly string[];
  readonly blocking: string;
  readonly bobs: string;
  readonly key: string;
  readonly low: string;
  readonly mine: string;
  readonly note: string;
}

async function seedViews(): Promise<ViewSeed> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const note = await createComment(issue.key, {
    body: "The mirror's clock setting needs a better name.",
  });
  const agentsComment = await createComment(
    issue.key,
    { body: "The checkpoint writer is ready for review." },
    asSession()
  );
  await createComment(
    issue.key,
    { body: "Reviewed; it holds.", reply_to: agentsComment.id },
    asSession(OTHER_SESSION)
  );
  const mine = await createComment(issue.key, { body: "Should the mirror keep its own clock?" });
  await createComment(
    issue.key,
    { body: "Its own clock, one per mirror.", reply_to: mine.id },
    asSession()
  );
  await createComment(
    issue.key,
    { body: "And the checkpoint stores it.", reply_to: mine.id },
    asSession(OTHER_SESSION)
  );
  const daemon = {
    actor: { id: "legion-daemon:CORE", kind: "session" as const },
    as: "agent" as const,
  };
  const daemonComment = await createComment(
    issue.key,
    { body: "The nightly sweep reopened the mirror's checkpoint." },
    daemon
  );
  await createComment(issue.key, { body: "Why did it reopen?", reply_to: daemonComment.id });
  await createComment(
    issue.key,
    { body: "Its digest did not match.", reply_to: daemonComment.id },
    asSession()
  );
  const daemonMessage = await createMessage(
    issue.key,
    { body: "The nightly sweep found two stale checkpoints." },
    daemon
  );
  await createMessage(issue.key, {
    body: "Keep them until the restart test ends.",
    in_reply_to: daemonMessage.id,
  });
  const bobs = await createComment(
    issue.key,
    { body: "The retry budget for the mirror is too small." },
    { login: "bob" }
  );
  await resolveComment(bobs.id);
  const agents = await createMessage(
    issue.key,
    {
      body: "Which window does the replay read?",
      delivery: "aside",
      target: `session:${THREAD_SESSION.session_id}`,
    },
    asSession(OTHER_SESSION)
  );
  await createMessage(
    issue.key,
    { body: "From the last checkpoint.", in_reply_to: agents.id },
    asSession()
  );
  const blocking = await createAsk(
    issue.key,
    { question: "Ship the retry budget change today?", urgency: "blocking" },
    asSession()
  );
  const low = await createAsk(
    issue.key,
    { question: "Rename the clock setting before the release?", urgency: "low" },
    asSession()
  );
  await resolveAsk(low.id, { kind: "retracted", reason: "Superseded." }, asSession());
  return {
    agents: agents.id,
    agentsComment: agentsComment.id,
    asks: [blocking.id, low.id],
    blocking: blocking.id,
    bobs: bobs.id,
    key: issue.key,
    low: low.id,
    mine: mine.id,
    note: note.id,
  };
}

function viewKey(seeded: ViewSeed, id: string): string {
  return seeded.asks.includes(id) ? id : replyRowId(id);
}

function viewRow(page: Page, seeded: ViewSeed, id: string): Locator {
  return list(page).locator(`[data-inbox-row="${viewKey(seeded, id)}"]`);
}

async function expectRows(
  page: Page,
  seeded: ViewSeed,
  ids: readonly string[],
  what: string
): Promise<void> {
  await expect
    .poll(
      () =>
        list(page)
          .locator("[data-inbox-row]")
          .evaluateAll((rows) => rows.map((element) => element.getAttribute("data-inbox-row"))),
      `the rows under ${what}`
    )
    .toEqual(ids.map((id) => viewKey(seeded, id)));
}

function viewParam(page: Page, name: string): string | null {
  return new URL(page.url()).searchParams.get(name);
}

async function rowGaps(page: Page): Promise<number[]> {
  return list(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) =>
      rows
        .slice(1)
        .map((element, index) =>
          Math.round(
            element.getBoundingClientRect().top - (rows[index]?.getBoundingClientRect().bottom ?? 0)
          )
        )
    );
}

async function turnOrder(page: Page): Promise<string[]> {
  return pane(page)
    .locator("[data-inbox-thread-turn]")
    .evaluateAll((turns) =>
      turns.flatMap((turn) => {
        const text = turn.textContent ?? "";
        return ["Its own clock, one per mirror.", "And the checkpoint stores it."].filter((said) =>
          text.includes(said)
        );
      })
    );
}

// SLOW(>=2s): it seeds six threads and drives every control of the row, each change a read of the server.
test("the Threads tab narrows the issue's threads with the Inbox's controls, draws them 12 px apart, and keeps its view in the address across opening a thread, a reload and Back", async ({
  browser,
}, testInfo) => {
  const seeded = await seedViews();
  const every = [seeded.low, seeded.blocking, seeded.bobs, seeded.mine, seeded.note];
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(seeded.key));
    await expectRows(page, seeded, every, "All");
    expect(await rowGaps(page), "the space between rows").toEqual([12, 12, 12, 12]);
    await picture(page, testInfo, "threads-view-1440.png");

    const head = page.locator("[data-issue-threads-head]");
    const search = head.getByRole("searchbox", { name: "Search threads" });
    await search.fill("retry budget");
    await expectRows(page, seeded, [seeded.blocking, seeded.bobs], "the search");
    await expect.poll(() => viewParam(page, "q")).toBe("retry budget");
    await search.fill("no thread says this");
    await expect(page.locator("[data-issue-threads-empty]")).toHaveText(
      "Nothing matches this text"
    );
    await search.fill("");
    await expectRows(page, seeded, every, "All after the search");

    const sections = head.getByRole("group", { name: "Threads section" });
    await expect(sections.getByRole("button", { name: "Waiting on me 2" })).toBeVisible();
    await expect(
      page.getByRole("tab", { name: "Threads 2" }),
      "the Threads tab counts what Waiting on me counts"
    ).toBeVisible();
    await sections.getByRole("button", { exact: true, name: "Mine" }).click();
    await expectRows(page, seeded, [seeded.mine, seeded.note], "Mine");
    await sections.getByRole("button", { name: /^Waiting on me/ }).click();
    await expectRows(page, seeded, [seeded.blocking, seeded.mine], "Waiting on me");
    await sections.getByRole("button", { exact: true, name: "Agents" }).click();
    await expectRows(page, seeded, [seeded.agents, seeded.agentsComment], "Agents");
    await expect.poll(() => viewParam(page, "section")).toBe("agents");
    await sections.getByRole("button", { exact: true, name: "All" }).click();
    await expectRows(page, seeded, every, "All again");
    expect(viewParam(page, "section")).toBeNull();

    const panel = await openFilterPanel(page, head);
    await panel.getByRole("button", { name: "Filter by state" }).click();
    const states = page.getByRole("listbox", { name: "State options" });
    await states.getByRole("option", { name: /^Closed,/ }).click();
    await expectRows(page, seeded, [seeded.low, seeded.bobs], "State: Closed");
    await states.getByRole("option", { name: /^Closed,/ }).click();
    await states.getByRole("option", { name: /^Open,/ }).click();
    await expectRows(page, seeded, [seeded.blocking, seeded.mine, seeded.note], "State: Open");
    await states.getByRole("option", { name: /^Open,/ }).click();
    await expectRows(page, seeded, every, "no State");
    await page.keyboard.press("Escape");
    await expect(states).toHaveCount(0);
    await panel.getByRole("button", { name: "Filter by type" }).click();
    const types = page.getByRole("listbox", { name: "Type options" });
    await types.getByRole("option", { name: /^Question,/ }).click();
    await expectRows(page, seeded, [seeded.low, seeded.blocking], "Type: Question");
    await page.keyboard.press("Escape");
    await expect(types).toHaveCount(0);
    await panel.getByRole("button", { name: "Filter by urgency" }).click();
    const urgencies = page.getByRole("listbox", { name: "Urgency options" });
    await urgencies.getByRole("option", { name: /^Blocking,/ }).click();
    await expectRows(page, seeded, [seeded.blocking], "Type: Question and Urgency: Blocking");
    await page.keyboard.press("Escape");
    await expect(urgencies).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
    expect([viewParam(page, "type"), viewParam(page, "urgency")]).toEqual(["question", "blocking"]);
    await expect(head.getByRole("button", { exact: true, name: "Filter · 2" })).toBeVisible();
    const narrowed = await openFilterPanel(page, head);
    await expect(narrowed.getByRole("button", { name: "Filter by type" })).toHaveText(
      "TypeQuestion"
    );
    await narrowed.getByRole("button", { name: "Filter by urgency" }).click();
    await page
      .getByRole("listbox", { name: "Urgency options" })
      .getByRole("option", { name: /^Blocking,/ })
      .click();
    await expectRows(page, seeded, [seeded.low, seeded.blocking], "Type: Question alone");
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await expect(narrowed).toHaveCount(0);
    await head.getByRole("button", { name: "Clear filters" }).click();
    await expectRows(page, seeded, every, "All after Clear filters");

    let menu = await openDisplayMenu(page, "View", head);
    await pickDisplay(menu, "Sort by", "urgency");
    await expect
      .poll(async () =>
        (
          await list(page)
            .locator("[data-inbox-row]")
            .evaluateAll((rows) => rows.map((element) => element.getAttribute("data-inbox-row")))
        ).slice(0, 2)
      )
      .toEqual([seeded.blocking, seeded.low]);
    expect(viewParam(page, "sort")).toBe("urgency");
    await pickDisplay(menu, "Sort by", "newest");
    await expectRows(page, seeded, every, "Newest first");
    await shutDisplayMenu(page, head);

    await viewRow(page, seeded, seeded.mine).locator("time").first().click();
    await openFootConversation(pane(page));
    await expect(pane(page).getByText("And the checkpoint stores it.")).toBeVisible();
    expect(await turnOrder(page)).toEqual([
      "Its own clock, one per mirror.",
      "And the checkpoint stores it.",
    ]);
    menu = await openDisplayMenu(page, "View", head);
    await pickDisplay(menu, "Thread order", "newest");
    await expectDisplayChosen(menu, "Thread order", "newest");
    await shutDisplayMenu(page, head);
    await nextFrames(page);
    expect(await turnOrder(page), "the foot turns its replies around after Newest first").toEqual([
      "And the checkpoint stores it.",
      "Its own clock, one per mirror.",
    ]);

    await search.fill("clock");
    await sections.getByRole("button", { exact: true, name: "Mine" }).click();
    await expectRows(page, seeded, [seeded.mine, seeded.note], "Mine with clock");
    await viewRow(page, seeded, seeded.note).locator("time").first().click();
    await expect
      .poll(
        () => [
          new URL(page.url()).pathname,
          viewParam(page, "threads"),
          viewParam(page, "q"),
          viewParam(page, "section"),
        ],
        "the address of the opened thread"
      )
      .toEqual([
        buildIssuePath({ key: seeded.key, kind: "threads", record: seeded.note }),
        "1",
        "clock",
        "mine",
      ]);
    await expect(
      pane(page).getByText("The mirror's clock setting needs a better name.").first()
    ).toBeVisible();
    await page.reload();
    await expect(search).toHaveValue("clock");
    await expect(sections.getByRole("button", { exact: true, name: "Mine" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expectRows(page, seeded, [seeded.mine, seeded.note], "Mine with clock after a reload");

    for (const width of [800, 390]) {
      await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
      await page.goto(`${threadsAt(seeded.key)}&q=clock&section=mine`);
      await expectRows(page, seeded, [seeded.mine, seeded.note], `Mine with clock at ${width} px`);
      await picture(page, testInfo, `threads-view-${width}.png`);
      await viewRow(page, seeded, seeded.note).locator("time").first().click();
      await expect(
        pane(page).getByText("The mirror's clock setting needs a better name.").first()
      ).toBeVisible();
      await page.getByRole("button", { name: "Back to the issue's threads" }).click();
      await expect
        .poll(() => new URL(page.url()).pathname)
        .toBe(buildIssuePath({ key: seeded.key, kind: "threads" }));
      expect([viewParam(page, "q"), viewParam(page, "section")]).toEqual(["clock", "mine"]);
      await expectRows(
        page,
        seeded,
        [seeded.mine, seeded.note],
        `Mine with clock after Back at ${width} px`
      );
      for (const shown of await head.locator("button:visible, input:visible").all()) {
        await expect(shown, `a control of the row at ${width} px`).toBeInViewport({ ratio: 1 });
      }
      await expect(sections, `the row's own section switch at ${width} px`).toHaveCount(0);
      const filter = control(rowControls(head), CONTROL.panelTrigger);
      await expect(filter).toHaveAccessibleName("Filter · 1");
      const narrowPanel = await openFilterPanel(page, head);
      const panelSections = narrowPanel.getByRole("group", { name: "Threads section" });
      await panelSections.getByRole("button", { exact: true, name: "All" }).click();
      await expectRows(
        page,
        seeded,
        [seeded.low, seeded.mine, seeded.note],
        `All with clock from the Filter panel at ${width} px`
      );
      expect(viewParam(page, "section")).toBeNull();
      await page.keyboard.press("Escape");
      await expect(narrowPanel).toHaveCount(0);
      await expect(filter).toHaveAccessibleName("Filter");
    }
  } finally {
    await alice.close();
  }
});

async function barFaults(bar: Locator): Promise<string[]> {
  return bar.evaluate((row) => {
    const nameOf = (each: Element) =>
      each.getAttribute("aria-label") ?? each.textContent?.trim() ?? each.tagName;
    const shown = [...row.querySelectorAll("button, input")].filter(
      (each) => each.getClientRects().length > 0
    );
    const cut = shown.flatMap((each) =>
      [each, ...each.querySelectorAll("*")]
        .filter(
          (part) =>
            getComputedStyle(part).overflowX !== "visible" &&
            getComputedStyle(part).position !== "absolute" &&
            part.scrollWidth > part.clientWidth
        )
        .map(
          (part) =>
            `"${nameOf(each)}" shows ${part.clientWidth} px of ${part.scrollWidth} px of words`
        )
    );
    const over = shown.flatMap((one, index) =>
      shown.slice(index + 1).flatMap((two) => {
        const [a, b] = [one.getBoundingClientRect(), two.getBoundingClientRect()];
        const shared = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        return shared > 0.5 ? [`"${nameOf(one)}" and "${nameOf(two)}" share ${shared} px`] : [];
      })
    );
    return [...cut, ...over];
  });
}

// SLOW(>=2s): it seeds an issue and loads its Threads tab at three widths.
test("with the sidebar open, the Threads tab's bar counts one narrowing on a whole Filter clear of View at 1280, 1312 and 1408 px", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CHIP", name: "Chip" });
  const issue = await createIssue({ project: "CHIP", title: "A bar with room for no chip" });
  await createAsk(issue.key, { question: "Which window does the mirror replay?" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.addInitScript(() => localStorage.setItem("dispatch.shell.sidebar:alice", "shown"));
    const bar = controlRow(page.locator("[data-issue-threads-head]"));
    for (const width of [1280, 1312, 1408]) {
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/issues/${issue.key}/threads?threads=1&type=question`);
      await expect(bar.getByRole("button", { exact: true, name: "View" })).toBeVisible();
      await expect
        .soft(bar.getByRole("button", { exact: true, name: "Filter · 1" }), `Filter at ${width} px`)
        .toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await nextFrames(page);
      await picture(page, testInfo, `threads-bar-${width}.png`);
      expect.soft(await barFaults(bar), `the bar at ${width} px`).toEqual([]);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds an issue and loads its Threads tab at two widths with a 32 px font.
test("with a 32 px font the Threads tab's head keeps every control inside its box, over none of the others, at 1024 px and in an 832 px box", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  await createComment(issue.key, { body: "The mirror's clock setting needs a better name." });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await setDefaultFont(page, 32);
    const head = page.locator("[data-issue-threads-head]").first();
    const bar = controlRow(head);
    const widthOf = () => head.evaluate((box) => box.getBoundingClientRect().width);
    await page.setViewportSize({ height: 900, width: 1024 });
    await page.goto(threadsAt(issue.key));
    await expect(page.locator("[data-inbox-row]")).toHaveCount(1);
    const boxAt1024 = await widthOf();
    for (const width of [1024, Math.round(1024 - boxAt1024 + 832)]) {
      await page.setViewportSize({ height: 900, width });
      await expect(bar.getByRole("button", { exact: true, name: "New thread" })).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await nextFrames(page);
      const box = Math.round(await widthOf());
      const faults = await bar.evaluate((row) => {
        const edge = row.getBoundingClientRect();
        const shown = [...row.querySelectorAll("button, input")].filter(
          (each) => each.getClientRects().length > 0
        );
        const nameOf = (each: Element) =>
          each.getAttribute("aria-label") ?? each.textContent?.trim() ?? each.tagName;
        const out = shown.flatMap((each) => {
          const drawn = each.getBoundingClientRect();
          return drawn.left < edge.left - 0.5 || drawn.right > edge.right + 0.5
            ? [`"${nameOf(each)}" spans ${Math.round(drawn.left)} to ${Math.round(drawn.right)} px`]
            : [];
        });
        const over = shown.flatMap((one, index) =>
          shown.slice(index + 1).flatMap((two) => {
            const [a, b] = [one.getBoundingClientRect(), two.getBoundingClientRect()];
            const wide = Math.min(a.right, b.right) - Math.max(a.left, b.left);
            const high = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
            return wide > 0.5 && high > 0.5 ? [`"${nameOf(one)}" lies over "${nameOf(two)}"`] : [];
          })
        );
        return [...out, ...over];
      });
      expect(faults, `the Threads tab's head in a ${box} px box at ${width} px`).toEqual([]);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds twenty threads and loads their Threads tab.
test("by touch, a swipe on the list shuts More with View open in it, gives More the focus, and leaves the list where the swipe took it", async ({
  browser,
}) => {
  const { key } = await seedMirrors(20);
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 844, width: 390 },
  });
  try {
    const page = await alice.newPage();
    await page.goto(threadsAt(key));
    await showRows(page, 20);
    const view = await openDisplayMenu(page);
    const menu = page.getByRole("menu", { exact: true, name: "More" });
    await expect(menu).toBeVisible();
    const scroller = page.locator("[data-issue-threads-scroller]");
    const scrolled = () => scroller.evaluate((element) => element.scrollTop);
    expect(await scrolled(), "SETUP: the list starts at its top").toBe(0);

    const [list, more, shown] = await Promise.all([
      scroller.boundingBox(),
      menu.boundingBox(),
      view.boundingBox(),
    ]);
    if (list === null || more === null || shown === null) {
      throw new Error("SETUP: the list or an open menu has no box");
    }
    const clear = Math.max(more.y + more.height, shown.y + shown.height) + 16;
    const start = Math.min(830, list.y + list.height - 16);
    expect(start - clear, "SETUP: the list shows below the open menus").toBeGreaterThan(96);
    const x = list.x + list.width / 2;
    await touchDrag(page, { x, y: start }, { x, y: clear }, 0);
    await expect(menu).toHaveCount(0);
    await expect(view).toHaveCount(0);
    await expect(control(controlRow(page), CONTROL.moreMenu)).toBeFocused();
    expect(await settledValue("the list's place after the swipe", scrolled)).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

/** Swipes one finger `way` across the middle of the open thread, from one side to the other. */
async function swipeThread(page: Page, way: "left" | "right"): Promise<void> {
  const box = await paneScroller(page).boundingBox();
  if (box === null) throw new Error("the open thread has no box");
  const down = box.y + box.height / 2;
  const [near, far] = [box.x + 40, box.x + box.width - 40];
  const [from, to] = way === "left" ? [far, near] : [near, far];
  await touchDrag(page, { x: from, y: down }, { x: to, y: down }, 0);
}

// SLOW(>=2s): it seeds three threads and opens their Threads tab by touch in two windows.
test("in one column, a swipe across the open thread opens the thread beside it, as Previous and Next do, at 390 and 1000 px", async ({
  browser,
}) => {
  const { key } = await seedMirrors(3);
  for (const width of [390, 1000]) {
    const alice = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 844, width },
    });
    try {
      const page = await alice.newPage();
      await page.goto(threadsAt(key));
      const rows = list(page).locator("[data-inbox-row]");
      await expect(rows).toHaveCount(3);
      const [first = "", middle = "", last = ""] = await rows.evaluateAll((drawn) =>
        drawn.map((each) => each.getAttribute("data-inbox-row") ?? "")
      );
      const view = readingView(page);
      const opens = async (act: () => Promise<void>, id: string, what: string) => {
        await act();
        await expect(view, `${width} px: ${what}`).toHaveAttribute("data-inbox-reading-row", id);
      };
      await opens(
        () => rows.nth(1).locator("time").first().click(),
        middle,
        "a press on the middle row opens it in one column"
      );
      await opens(
        () => swipeThread(page, "left"),
        last,
        "a swipe to the left opens the next thread"
      );
      await opens(
        () => swipeThread(page, "right"),
        middle,
        "a swipe to the right opens the previous thread"
      );
      await opens(
        () => swipeThread(page, "right"),
        first,
        "a second swipe to the right opens the first thread"
      );
      await opens(
        () => page.getByRole("button", { exact: true, name: "Next item" }).click(),
        middle,
        "Next item opens the next thread"
      );
    } finally {
      await alice.close();
    }
  }
});

const IMPLEMENTER = {
  id: "e2e-threads-implementer",
  kind: "session" as const,
  origin: { session_title: "Implementer (e2e)" },
};

interface HandoffSeed {
  readonly agents: string;
  readonly first: string;
  readonly key: string;
  readonly note: string;
  readonly second: string;
}

async function seedHandoffs(): Promise<HandoffSeed> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const note = await createComment(issue.key, {
    body: "The mirror's clock setting needs a better name.",
  });
  const first = await createHandoff(
    issue.key,
    "implement",
    { phase: "implement", summary: "First pass of the checkpoint writer", verified: false },
    IMPLEMENTER
  );
  const agents = await createMessage(
    issue.key,
    {
      body: "Which window does the replay read?",
      delivery: "aside",
      target: `session:${THREAD_SESSION.session_id}`,
    },
    asSession(OTHER_SESSION)
  );
  await createMessage(
    issue.key,
    { body: "From the last checkpoint.", in_reply_to: agents.id },
    asSession()
  );
  const second = await createHandoff(
    issue.key,
    "implement",
    {
      phase: "implement",
      proof: [
        {
          claim: "a restart during a write catches up from the checkpoint before it",
          command: "bun run test",
        },
        { claim: "lint clean", command: "bunx biome check" },
      ],
      summary: "The checkpoint writer renames into place",
      verified: true,
    },
    IMPLEMENTER
  );
  return { agents: agents.id, first: first.id, key: issue.key, note: note.id, second: second.id };
}

function handoffKey(id: string): string {
  return `handoff:${id}`;
}

async function rowKeys(page: Page): Promise<(string | null)[]> {
  return list(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((element) => element.getAttribute("data-inbox-row")));
}

function openedHandoff(page: Page, id: string): Locator {
  return pane(page).locator(`[data-issue-threads-handoff="${id}"]`);
}

async function expectHandoffScrolls(page: Page, id: string, where: string): Promise<void> {
  const size = page.viewportSize();
  if (size === null) throw new Error("the page has no viewport to shorten");
  await page.setViewportSize({ ...size, height: 420 });
  const opened = openedHandoff(page, id);
  const scroller = pane(page).getByTestId("inbox-pane-scroller");
  await expect(scroller, `one scroller holds the handoff ${where}`).toHaveCount(1);
  await expect(scroller.locator(`[data-issue-threads-handoff="${id}"]`)).toHaveCount(1);
  const strip = page.locator("[data-inbox-reading-bar]");
  if ((await strip.count()) > 0) {
    const [bar, heading] = await Promise.all([
      strip.boundingBox(),
      opened.getByRole("heading").first().boundingBox(),
    ]);
    expect(
      heading?.y ?? 0,
      `the handoff's title stands under the strip ${where}`
    ).toBeGreaterThanOrEqual((bar?.y ?? 0) + (bar?.height ?? 0));
  }
  const last = opened.locator("[data-handoff-field]").last();
  await expect(last, `the last field starts below the fold ${where}`).not.toBeInViewport();
  await scroller.evaluate((box) => box.scrollTo({ behavior: "instant", top: box.scrollHeight }));
  await expect(last, `the last field scrolls into view ${where}`).toBeInViewport();
  await scroller.evaluate((box) => box.scrollTo({ behavior: "instant", top: 0 }));
  await page.setViewportSize(size);
}

async function expectRecord(page: Page, key: string, record: string | undefined): Promise<void> {
  await expect
    .poll(() => new URL(page.url()).pathname, `the address of ${record ?? "the list"}`)
    .toBe(buildIssuePath({ key, kind: "threads", record }));
  expect(viewParam(page, "section")).toBe("agents");
}

// SLOW(>=2s): it waits for a reply written after the load to reach the tab, then opens its thread.
test("the Threads tab counts a reply that waits on the reader as it arrives, and drops the count once the reader has read it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const mine = await createComment(issue.key, { body: "Should the mirror keep its own clock?" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(issue.key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(1);
    const tab = page.getByRole("tab", { name: /^Threads/u });
    await expect(tab).toHaveAccessibleName("Threads");

    await createComment(
      issue.key,
      { body: "Its own clock, one per mirror.", reply_to: mine.id },
      asSession()
    );
    await expect(tab).toHaveAccessibleName("Threads 1");

    await page.goto(threadsAt(issue.key, mine.id));
    await expect(page.getByText("Its own clock, one per mirror.")).toBeVisible();
    await expect(tab).toHaveAccessibleName("Threads");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds two handoffs and an agent thread, and opens a handoff at three widths.
test("Agents lists the issue's handoffs among its agent threads by time, opens one with its fields at its own address and steps through them, and counts a handoff as Closed", async ({
  browser,
}, testInfo) => {
  const seeded = await seedHandoffs();
  const agentKeys = [
    handoffKey(seeded.second),
    replyRowId(seeded.agents),
    handoffKey(seeded.first),
  ];
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(seeded.key));
    await expect.poll(() => rowKeys(page), "the rows under All").toEqual([replyRowId(seeded.note)]);

    const head = page.locator("[data-issue-threads-head]");
    const sections = head.getByRole("group", { name: "Threads section" });
    await sections.getByRole("button", { exact: true, name: "Agents" }).click();
    await expect.poll(() => rowKeys(page), "the rows under Agents").toEqual(agentKeys);
    const second = list(page).locator(`[data-inbox-row="${handoffKey(seeded.second)}"]`);
    await expect(second.getByRole("img", { name: "Handoff" })).toBeVisible();
    await second.getByRole("link", { name: "Implement handoff, version 2" }).click();
    await expectRecord(page, seeded.key, seeded.second);
    await expect(second).toHaveAttribute("data-inbox-selected", "true");
    const opened = openedHandoff(page, seeded.second);
    await expect(
      opened.getByRole("heading", { name: "Implement handoff, version 2" })
    ).toBeVisible();
    await expect(opened).toContainText("Implementer (e2e)");
    await expect(opened.locator("[data-handoff-field='summary']")).toContainText(
      "The checkpoint writer renames into place"
    );
    const proof = opened.locator("[data-handoff-field='proof']");
    await expect(proof).toHaveCount(2);
    await expect(proof.first()).toContainText(
      "a restart during a write catches up from the checkpoint before it"
    );
    await picture(page, testInfo, "threads-handoff-1440.png");
    expect((await fit(page)).sideways, "sideways scroll at 1440 px").toBe(false);
    await expectHandoffScrolls(page, seeded.second, "at 1440 px");

    await page.reload();
    await expect(
      opened.getByRole("heading", { name: "Implement handoff, version 2" })
    ).toBeVisible();
    await expect(second).toHaveAttribute("data-inbox-selected", "true");

    const panel = await openFilterPanel(page, head);
    await panel.getByRole("button", { name: "Filter by state" }).click();
    const states = page.getByRole("listbox", { name: "State options" });
    await states.getByRole("option", { name: /^Closed,/ }).click();
    await expect
      .poll(() => rowKeys(page), "the rows under Agents and State: Closed")
      .toEqual([handoffKey(seeded.second), handoffKey(seeded.first)]);
    await states.getByRole("option", { name: /^Closed,/ }).click();
    await states.getByRole("option", { name: /^Open,/ }).click();
    await expect
      .poll(() => rowKeys(page), "the rows under Agents and State: Open")
      .toEqual([replyRowId(seeded.agents)]);
    await states.getByRole("option", { name: /^Open,/ }).click();
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
    const search = head.getByRole("searchbox", { name: "Search threads" });
    await search.fill("version 1");
    await expect
      .poll(() => rowKeys(page), "the rows under Agents for version 1")
      .toEqual([handoffKey(seeded.first)]);
    await search.fill("");

    await page.goto(threadsAt(seeded.key, seeded.first));
    await expect(
      openedHandoff(page, seeded.first).getByRole("heading", {
        name: "Implement handoff, version 1",
      })
    ).toBeVisible();

    await page.goto(
      `${buildIssuePath({ handoffId: seeded.second, key: seeded.key, kind: "handoff" })}?threads=1`
    );
    await expectAt(page, threadsAt(seeded.key, seeded.second));
    await expect(
      opened.getByRole("heading", { name: "Implement handoff, version 2" })
    ).toBeVisible();

    for (const width of [800, 390]) {
      await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
      await page.goto(`${threadsAt(seeded.key)}&section=agents`);
      await expect
        .poll(() => rowKeys(page), `the rows under Agents at ${width} px`)
        .toEqual(agentKeys);
      if (width === 390) await expect(second).toContainText("Implementer (e2e) handed off");
      await second.locator("time").first().click();
      await expectRecord(page, seeded.key, seeded.second);
      await expect(
        opened.getByRole("heading", { name: "Implement handoff, version 2" })
      ).toBeVisible();
      await expect(page.locator("[data-inbox-reading-title] a")).toHaveAccessibleName(
        `${seeded.key} ${ISSUE_TITLE}`
      );
      await expectFillsWindow(page, width);
      expect((await fit(page)).sideways, `sideways scroll at ${width} px`).toBe(false);
      await picture(page, testInfo, `threads-handoff-${width}.png`);
      await expectHandoffScrolls(page, seeded.second, `at ${width} px`);

      await page.getByRole("button", { name: "Next item" }).click();
      await expectRecord(page, seeded.key, seeded.agents);
      await expect(pane(page).getByText("From the last checkpoint.")).toBeVisible();
      await page.getByRole("button", { name: "Next item" }).click();
      await expectRecord(page, seeded.key, seeded.first);
      await expect(
        openedHandoff(page, seeded.first).getByRole("heading", {
          name: "Implement handoff, version 1",
        })
      ).toBeVisible();
      await page.getByRole("button", { name: "Previous item" }).click();
      await expectRecord(page, seeded.key, seeded.agents);
      await page.getByRole("button", { name: "Back to the issue's threads" }).click();
      await expectRecord(page, seeded.key, undefined);
      await expect
        .poll(() => rowKeys(page), `the rows after Back at ${width} px`)
        .toEqual(agentKeys);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds two handoffs and an agent thread, and loads the tab in light and in dark.
test("a handoff's row in the Threads tab is grey under the mouse and light blue while it is open, and every word on both can be read", async ({
  browser,
}) => {
  const seeded = await seedHandoffs();
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await alice.newPage();
    const [open, pointed] = [seeded.first, seeded.second].map((id) =>
      list(page).locator(`[data-inbox-row="${handoffKey(id)}"]`)
    );
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await page.goto(`${threadsAt(seeded.key, seeded.first)}&section=agents`);
      await expect(open).toHaveAttribute("data-inbox-selected", "true");
      expect(await rowGround(open), `the open handoff in ${colorScheme}`).toBe(
        await themeGround(page, "--color-callout-info")
      );
      await expectReadable(open, `on the open handoff in ${colorScheme}`);
      await pointed.hover({ position: { x: 4, y: 4 } });
      expect(await rowGround(pointed), `the handoff under the mouse in ${colorScheme}`).toBe(
        await themeGround(page, "--color-surface-muted")
      );
      await expectReadable(pointed, `on the handoff under the mouse in ${colorScheme}`);
    }
  } finally {
    await alice.close();
  }
});

async function seedAgentThreads(count: number): Promise<{
  readonly key: string;
  readonly named: string;
  readonly newest: readonly string[];
  readonly person: string;
}> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const person = await createComment(issue.key, {
    body: "The mirror's clock setting needs a better name.",
  });
  await sql("insert into people (email) values ('dana@example.test')");
  const named = await createComment(
    issue.key,
    { body: "[@Dana](dispatch://person/dana@example.test), the replay reads the last checkpoint." },
    asSession()
  );
  const created: string[] = [];
  for (let index = 1; index <= count; index += 1) {
    if (index % 2 === 0) {
      const comment = await createComment(
        issue.key,
        { body: `Mirror ${index} caught up after the restart.` },
        asSession()
      );
      created.push(comment.id);
    } else {
      const message = await createMessage(
        issue.key,
        {
          body: `Which window does replay ${index} read?`,
          delivery: "aside",
          target: `session:${THREAD_SESSION.session_id}`,
        },
        asSession(OTHER_SESSION)
      );
      created.push(message.id);
    }
  }
  const daemon = {
    actor: { id: "legion-daemon:CORE", kind: "session" as const },
    as: "agent" as const,
  };
  for (let index = 1; index <= 21; index += 1) {
    await createComment(issue.key, { body: `The nightly sweep's notice ${index}.` }, daemon);
  }
  return {
    key: issue.key,
    named: named.id,
    newest: [...created].reverse(),
    person: person.id,
  };
}

async function expectAgentsListTheirThreads(
  browser: Browser,
  size: { readonly height: number; readonly width: number }
): Promise<void> {
  const seeded = await seedAgentThreads(43);
  const keys = seeded.newest.map(replyRowId);
  const at = `at ${size.width} px`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(size);
    await page.goto(`${threadsAt(seeded.key)}&section=agents`);
    await expect
      .poll(() => rowKeys(page), `the first 20 rows under Agents ${at}`)
      .toEqual(keys.slice(0, 20));
    const [newestToAgent, newestToNobody] = seeded.newest;
    for (const id of [newestToAgent, newestToNobody]) {
      if (id === undefined) throw new Error("the seed holds fewer than two threads");
      await expect(
        row(page, id).getByRole("img", { exact: true, name: "Unread" }),
        `the unread mark of ${id} ${at}`
      ).toBeVisible();
    }
    await list(page)
      .getByRole("button", { name: /^Show more/u })
      .click();
    await expect
      .poll(() => rowKeys(page), `the next 20 rows under Agents ${at}`)
      .toEqual(keys.slice(0, 40));
    await list(page)
      .getByRole("button", { name: /^Show more/u })
      .click();
    await expect.poll(() => rowKeys(page), `every row under Agents ${at}`).toEqual(keys);
    await expect(list(page).locator("[data-issue-threads-more]")).toHaveCount(0);

    const agentComments = (url: URL) =>
      url.pathname === `/api/v1/issues/${seeded.key}/comments` &&
      url.searchParams.get("person") === "none";
    await page.route(agentComments, (route) =>
      route.fulfill({ json: { code: "INTERNAL", error: "no answer" }, status: 500 })
    );
    await page.reload();
    const panel = page.locator("#issue-threads-panel");
    await expect(panel.getByText("Couldn't load some of this issue's threads.")).toBeVisible();
    await page.unroute(agentComments);
    await panel.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect
      .poll(() => rowKeys(page), `the newest 20 rows come back after Retry ${at}`)
      .toEqual(keys.slice(0, 20));
    await expect(panel.getByText("Couldn't load some of this issue's threads.")).toHaveCount(0);

    await page.goto(threadsAt(seeded.key));
    await expect
      .poll(
        () => rowKeys(page),
        `All holds the person's comment and the agent's comment that names a person, and no other agent's thread ${at}`
      )
      .toEqual([replyRowId(seeded.named), replyRowId(seeded.person)]);
  } finally {
    await alice.close();
  }
}

// SLOW(>=2s): it seeds 43 agent threads and 21 notices of the daemon, and reads every page of Agents.
test("Agents lists the agents' comments, those to another agent and those to nobody, 20 at a time with the unread mark and a Retry for a failed read, and All holds none of them, at 1440 px", async ({
  browser,
}) => {
  await expectAgentsListTheirThreads(browser, { height: 900, width: 1440 });
});

// SLOW(>=2s): it seeds 43 agent threads and 21 notices of the daemon, and reads every page of Agents.
test("Agents lists the agents' comments, those to another agent and those to nobody, 20 at a time with the unread mark and a Retry for a failed read, and All holds none of them, at 390 px", async ({
  browser,
}) => {
  await expectAgentsListTheirThreads(browser, { height: 844, width: 390 });
});

// SLOW(>=2s): it waits out the retries of a refused read, and the dwell that marks a thread read.
test("a reply that a thread's failed read leaves out is not marked read, and when a later reply reads the thread again the focus on the Retry goes to the first comment @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const root = await createComment(issue.key, { body: "Mirror 1 caught up after the restart." });
  const reply = (body: string) =>
    createComment(issue.key, { body, reply_to: root.id }, asSession());
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const marks: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PUT" && request.url().endsWith(`/me/threads/${root.id}/read`)) {
        marks.push(request.postDataJSON().read_through);
      }
    });
    await page.goto(threadsAt(issue.key, root.id));
    const first = pane(page).locator(`[data-inbox-thread-turn="${root.id}"]`);
    await expect(first).toBeVisible();

    const read = (url: URL) => url.pathname === `/api/v1/comments/${root.id}`;
    await page.route(read, (route) =>
      route.fulfill({ json: { error: "unavailable" }, status: 503 })
    );
    await untilRoutesSeeRequests(page);
    await reply("Mirror 2 is still behind.");
    const retry = pane(page).getByRole("button", {
      exact: true,
      name: "Retry loading this thread",
    });
    await expect(retry).toHaveText("Retry");
    await retry.focus();
    await expect(retry).toBeFocused();
    await page.waitForTimeout(DWELL_MS * 3);
    await expect(pane(page).getByText("Mirror 2 is still behind.")).toHaveCount(0);
    expect(marks, "nobody has seen the reply").toEqual([]);

    await page.unroute(read);
    const last = await reply("Mirror 2 caught up as well.");
    await expect(pane(page).getByText("Mirror 2 caught up as well.")).toBeVisible();
    await expect(retry).toHaveCount(0);
    await expect(first).toBeFocused();
    await expect.poll(() => marks).toEqual([last.created_at]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds a comment and an ask, and reads the tab at three widths.
test("a failed read of one kind of thread leaves the other threads in the list, with one line and one Retry, at each width", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const comment = await createComment(issue.key, {
    body: "Mirror 1 caught up after the restart.",
  });
  const ask = await createAsk(
    issue.key,
    { question: "Ship the atomic checkpoint writer today, after the nightly build?" },
    asSession()
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const comments = (url: URL) =>
      url.pathname === `/api/v1/issues/${issue.key}/comments` && !url.searchParams.has("before");
    await page.route(comments, (route) =>
      route.fulfill({ json: { error: "unavailable" }, status: 503 })
    );
    for (const [width, height] of [
      [1440, 900],
      [800, 900],
      [390, 844],
    ] as const) {
      await page.setViewportSize({ height, width });
      await page.goto(threadsAt(issue.key));
      const kept = page.locator("#issue-threads-panel");
      await expect(kept.getByText("Couldn't load some of this issue's threads.")).toBeVisible();
      await expect(kept.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(1);
      await expect(
        page.getByText("Couldn't load this issue's threads."),
        "the whole list does not fail"
      ).toHaveCount(0);
      await expect(row(page, ask.id, { ask: ask.id })).toBeVisible();
      await expect(row(page, comment.id)).toHaveCount(0);
      await picture(page, testInfo, `threads-part-failed-${width}.png`);
    }

    await page.unroute(comments);
    await page
      .locator("#issue-threads-panel")
      .getByRole("button", { exact: true, name: "Retry" })
      .click();
    await expect(row(page, comment.id)).toBeVisible();
    await expect(page.getByText("Couldn't load some of this issue's threads.")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds thirty threads and reads the tab at three widths.
test("away from the top of the list, Jump to latest counts the threads since the issue was read and takes the reader back to the newest, and the newest row on screen marks the issue read", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  for (let index = 1; index <= 30; index += 1) {
    await createComment(issue.key, { body: `Mirror ${index} caught up after the restart.` });
    if (index === 25) {
      const [read] = await getIssueEvents(issue.key, { limit: 1, order: "desc" });
      await putIssueState(issue.key, { last_read_seq: read?.seq ?? 0 });
    }
  }
  const [head] = await getIssueEvents(issue.key, { limit: 1, order: "desc" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const scroller = page.locator("[data-issue-threads-scroller]");
    const jumpTo = page.getByRole("button", { name: /^Jump to latest/u });
    for (const [width, height] of [
      [1440, 900],
      [800, 900],
      [390, 844],
    ] as const) {
      await page.setViewportSize({ height, width });
      const held: Route[] = [];
      const readMark = `**/api/v1/me/issues/${issue.key}/state`;
      if (width === 1440) await page.route(readMark, (route) => void held.push(route));
      await page.goto(threadsAt(issue.key));
      await expect(list(page).locator("[data-inbox-row]")).toHaveCount(20);
      await expect(jumpTo).toHaveCount(0);
      await scroller.evaluate((element) => {
        element.scrollTop = element.scrollHeight;
      });
      await expect(jumpTo).toHaveText(width === 1440 ? "Jump to latest · 5 new" : "Jump to latest");
      await expect(jumpTo).toBeInViewport({ ratio: 1 });
      await picture(page, testInfo, `threads-jump-${width}.png`);
      if (width === 1440) {
        await page.unroute(readMark);
        await Promise.all(held.map((route) => route.continue()));
      }
      await jumpTo.click();
      await expect.poll(() => scroller.evaluate((element) => element.scrollTop)).toBe(0);
      await expect(list(page).locator("[data-inbox-row]").first()).toBeFocused();
      await expect(jumpTo).toHaveCount(0);
      if (width === 1440) {
        await expect
          .poll(async () => (await getMyState("alice"))[issue.key]?.last_read_seq ?? 0, {
            message: "the issue is read through its newest event",
          })
          .toBe(head?.seq ?? -1);
      }
    }
  } finally {
    await alice.close();
  }
});

test("sorted by Type, the newest thread's row a pixel inside the list's lower edge marks nothing read, and marks the issue read once it is in view", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  for (let index = 1; index <= 30; index += 1) {
    await createAsk(
      issue.key,
      { question: `Replay mirror ${index} from its last checkpoint?`, urgency: "low" },
      asSession()
    );
  }
  const newest = await createComment(issue.key, { body: "Every mirror caught up." });
  const [head] = await getIssueEvents(issue.key, { limit: 1, order: "desc" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const marks: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PUT" && request.url().endsWith(`/me/issues/${issue.key}/state`)) {
        marks.push(request.postData() ?? "");
      }
    });
    await page.goto(`${threadsAt(issue.key)}&sort=type`);
    const rows = list(page).locator("[data-inbox-row]");
    await showRows(page, 31);
    const row = list(page).locator(`[data-inbox-row="${replyRowId(newest.id)}"]`);
    await expect(rows.last()).toHaveAttribute("data-inbox-row", replyRowId(newest.id));
    const scroller = page.locator("[data-issue-threads-scroller]");
    const inside = await row.evaluate((element) => {
      const box = element.closest<HTMLElement>("[data-issue-threads-scroller]");
      if (box === null) return Number.NaN;
      box.scrollTop +=
        element.getBoundingClientRect().top - (box.getBoundingClientRect().bottom - 1);
      return box.getBoundingClientRect().bottom - element.getBoundingClientRect().top;
    });
    expect(inside).toBe(1);
    await page.waitForTimeout(DWELL_MS * 3);
    expect(marks).toEqual([]);

    await scroller.evaluate((element) => {
      element.scrollTop = element.scrollHeight;
    });
    await expect(row).toBeInViewport({ ratio: 1 });
    await expect
      .poll(async () => (await getMyState("alice"))[issue.key]?.last_read_seq ?? 0, {
        message: "the issue is read through its newest event",
      })
      .toBe(head?.seq ?? -1);
    expect(marks).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds two threads of another person, opens one, waits out the dwell and reloads.
test("a thread the reader took no part in shows the issue's mark, opening it writes no personal Inbox row, read mark or dismissal version and keeps that mark, and the mark goes without a reload once the newest thread marks the issue read", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const theirs = await createComment(
    issue.key,
    { body: "Mirror two replays from its checkpoint." },
    { login: "bob" }
  );
  await createComment(
    issue.key,
    { body: "Its checkpoint is two minutes old.", reply_to: theirs.id },
    asSession()
  );
  const newer = await createComment(
    issue.key,
    { body: "Mirror three is current." },
    { login: "bob" }
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const writes: string[] = [];
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      if (request.method() !== "GET" && apiPath(pathname)?.startsWith("me/")) {
        writes.push(`${request.method()} ${pathname}`);
      }
    });
    const marked = row(page, theirs.id).locator('[aria-label="Unread"]');
    await page.goto(`${threadsAt(issue.key)}&q=${encodeURIComponent("Mirror two")}`);
    await expect(row(page, theirs.id), "All lists the thread").toHaveCount(1);
    await expect(marked, "the issue's mark on a thread the reader took no part in").toHaveCount(1);
    await expect(row(page, newer.id), "the search leaves the newest thread out").toHaveCount(0);
    await row(page, theirs.id).locator("time").first().click();
    await expect(pane(page).getByText("Its checkpoint is two minutes old.")).toBeVisible();
    await page.waitForTimeout(DWELL_MS * 3);

    expect(writes, "the reader's own writes while the thread is open").toEqual([]);
    expect(
      await sql(
        `select count(*) from user_threads where login = 'alice' and thread_id = ${sqlLiteral(theirs.id)}::uuid`
      ),
      "the reader's own row of the thread, with its read mark and dismissal version"
    ).toBe("0");
    const replies = await listMyReplies({ issue: issue.key }, { login: "alice" });
    expect((replies.rows ?? []).map((one) => one.thread_id)).not.toContain(theirs.id);
    expect((await getMyState("alice"))[issue.key]?.last_read_seq ?? 0).toBe(0);
    await expect(marked, "the mark stays once the thread is open").toHaveCount(1);
    await page.reload();
    await expect(marked, "the mark stays after a reload").toHaveCount(1);
    await page.getByRole("searchbox", { name: "Search threads" }).fill("");
    await expect(row(page, newer.id)).toHaveCount(1);
    await expect
      .poll(async () => (await getMyState("alice"))[issue.key]?.last_read_seq ?? 0, {
        message: "the newest thread on screen marks the issue read",
      })
      .toBeGreaterThan(0);
    await expect(row(page, theirs.id)).toHaveCount(1);
    await expect(
      marked,
      "the mark goes once the issue is read through its newest event"
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("behind ?threads=1 the shell reads the Threads tab as its issue's page: the sidebar marks the issue, Recents, the search bar and Create issue name the issue and its project, and like the Inbox it draws no margin", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "ALPHA", name: "Alpha" });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  await createComment(issue.key, { body: "The mirror caught up after the restart." });
  await putIssueState(issue.key, { pinned: true });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(issue.key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(1);
    await expect(
      page.locator('a[aria-current="page"]').filter({ hasText: issue.key }),
      "the sidebar marks the issue as the page"
    ).toHaveCount(1);
    await expect(
      page.getByTestId("margin-sheet"),
      "the shell draws a margin beside the Threads tab"
    ).toHaveCount(0);
    await picture(page, testInfo, "threads-shell-1440.png");

    const bar = page.getByRole("dialog", { name: "Search" });
    await page.keyboard.press("Control+k");
    await expect(
      bar.getByRole("group", { name: "Recent" }).getByRole("option", {
        name: new RegExp(`^${issue.key}(?:\\s|$)`),
      }),
      "the Threads tab adds its issue to Recents"
    ).toHaveCount(1);
    await expect(bar.getByTestId("search-scope")).toContainText(`Acting on ${issue.key}`);
    await page.keyboard.press("Escape");
    await expect(bar).toHaveCount(0);

    await page.locator("body").focus();
    await page.keyboard.press("c");
    const dialog = page.getByRole("dialog", { name: "Create issue" });
    await expect(dialog.getByRole("textbox", { name: "Title" })).toBeFocused();
    await expect(
      dialog.getByRole("button", { name: /^Project/u }),
      "Create issue picks the issue's project"
    ).toContainText("CORE");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three loads, each read after the page goes quiet.
test("a load of the Threads tab records its first screen from its first row, from its empty line, and on a phone from the opened thread", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const empty = await createIssue({ project: "CORE", title: "Nothing said yet" });
  const comment = await createComment(issue.key, {
    body: "The mirror caught up after the restart.",
  });
  const alice = await asUser(browser, "alice");
  try {
    for (const [what, width, height, path] of [
      ["the first row", 1440, 900, threadsAt(issue.key)],
      ["the empty line", 1440, 900, threadsAt(empty.key)],
      ["the opened thread", 390, 844, threadsAt(issue.key, comment.id)],
    ] as const) {
      const page = await alice.newPage();
      await page.setViewportSize({ height, width });
      await page.goto(path);
      const record = await page.waitForFunction(
        (name) => {
          const entries = performance.getEntriesByName(name, "mark") as PerformanceMark[];
          return entries.find(({ detail }) => detail?.view === "issue")?.detail;
        },
        TIMING_MARK.firstLoad,
        { timeout: 30_000 }
      );
      const load = (await record.jsonValue()) as FirstLoadRecord;
      expect(load.tab, what).toBe("threads");
      expect(
        { missing: load.first_screen_missing, readable: load.first_screen_readable },
        `the load records ${what} as its first screen`
      ).toEqual({ missing: false, readable: true });
      expect(load.first_screen_ms, what).not.toBeNull();
      await page.close();
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds a thread, resolves and reopens it, and writes a new thread, at two widths.
test("the open thread's pane resolves and reopens its comment, and New thread in the bar writes a thread that opens at its own address, at each width", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const comment = await createComment(issue.key, { body: "Mirror 1 caught up after the restart." });
  const resolved = async () => (await getComment(comment.id)).comment.resolved;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      await page.setViewportSize({ height, width });
      await page.goto(threadsAt(issue.key, comment.id));
      await pane(page).getByRole("button", { exact: true, name: "Resolve" }).click();
      await expect.poll(resolved, `Resolve resolves the comment at ${width} px`).toBe(true);
      await expect(pane(page).getByRole("button", { exact: true, name: "Resolve" })).toHaveCount(0);
      await picture(page, testInfo, `threads-resolved-${width}.png`);
      await pane(page).getByRole("button", { exact: true, name: "Reopen" }).click();
      await expect.poll(resolved, `Reopen reopens the comment at ${width} px`).toBe(false);
      await expect(pane(page).getByRole("button", { exact: true, name: "Resolve" })).toBeVisible();

      await page.goto(threadsAt(issue.key));
      const newThread = page.getByRole("button", { exact: true, name: "New thread" });
      const writing = page.getByRole("region", { exact: true, name: "New thread" });
      await newThread.click();
      await expect(writing).toBeVisible();
      if (width === 1440) {
        await row(page, comment.id).locator("time").first().click();
        await expectAt(page, threadsAt(issue.key, comment.id));
      } else {
        await expectFillsWindow(page, width);
        await page.getByRole("button", { name: "Back to the issue's threads" }).click();
      }
      await expect(
        writing,
        `choosing a thread or Back closes the new thread at ${width} px`
      ).toHaveCount(0);
      await newThread.click();
      await expect
        .poll(
          () =>
            writing
              .getByRole("heading", { exact: true, name: "New thread" })
              .evaluate((heading) => {
                const box = heading.getBoundingClientRect();
                const seen = document.elementFromPoint(box.left + 4, box.top + box.height / 2);
                return seen !== null && heading.contains(seen);
              }),
          `nothing covers the new thread's heading at ${width} px`
        )
        .toBe(true);
      const body = `Audit the mirror clocks at ${width} px.`;
      await writing.getByRole("textbox", { exact: true, name: "Comment" }).fill(body);
      await picture(page, testInfo, `threads-new-${width}.png`);
      await writing
        .getByRole("form", { name: "Comment composer" })
        .getByRole("button", { exact: true, name: "Send" })
        .click();
      await expect
        .poll(() => new URL(page.url()).pathname, `the new thread opens at ${width} px`)
        .toMatch(/\/threads\/[0-9a-f-]{36}$/);
      const written = new URL(page.url()).pathname.split("/").at(-1) ?? "";
      expect((await getComment(written)).comment.body).toBe(body);
      await expect(writing).toHaveCount(0);
      await expect(pane(page).locator("[data-inbox-thread-turn]").getByText(body)).toBeVisible();
      if (width === 1440) await expect(row(page, written)).toBeVisible();
      await picture(page, testInfo, `threads-new-sent-${width}.png`);
    }
  } finally {
    await alice.close();
  }
});

const ACT_LINE =
  "[data-inbox-turn-actions], [data-ask-head-controls], [data-issue-threads-handoff]";
const ACT_PARTS = {
  button: `:is(${ACT_LINE}) button`,
  line: "[data-inbox-thread-turn] > p, [data-ask-byline]",
  words: "[data-inbox-thread-turn] > p + div, [data-ask-question], [data-handoff-field]",
};

async function expectOnScreenOnce(act: Locator, what: string): Promise<void> {
  await expect(act, `${what} stands once`).toHaveCount(1);
  await expect
    .poll(
      () =>
        act.evaluate((button) => {
          const { bottom, height, left, right, top, width } = button.getBoundingClientRect();
          const seen = document.elementFromPoint(left + width / 2, top + height / 2);
          return {
            covered: seen === null || !button.contains(seen),
            inside: top >= 0 && left >= 0 && bottom <= innerHeight && right <= innerWidth,
          };
        }),
      `${what} is on the screen, with nothing over it`
    )
    .toEqual({ covered: false, inside: true });
}

async function actsAndWords(
  page: Page
): Promise<{ readonly acts: readonly number[]; readonly words: number }> {
  return pane(page).evaluate((shown, line) => {
    const acts = [
      ...shown.querySelectorAll(`:is(${line}) button:not([data-inbox-turn-refusal] *)`),
    ].map((button) =>
      Math.round(button.getBoundingClientRect().top + button.getBoundingClientRect().height / 2)
    );
    const words = shown.querySelector(
      "[data-inbox-thread-turn] > p + div, [data-ask-question], [data-handoff-field]"
    );
    return {
      acts: [...new Set(acts)].sort((a, b) => a - b),
      words: Math.round(words?.getBoundingClientRect().top ?? Number.NaN),
    };
  }, ACT_LINE);
}

// SLOW(>=2s): six items of one issue opened at two widths, each held until a second passes with nothing redrawn.
test("Pin, Resolve and New thread each stand once on the screen in the Threads tab, on one line that neither the read of the item nor a press of them moves, at 1440 and 390 px, where a question's Pin is in its More menu", async ({
  browser,
}, testInfo) => {
  const seeded = await seedHandoffs();
  const message = await createMessage(
    seeded.key,
    { body: "The ledger copy for the restart test is rebuilt." },
    asSession()
  );
  const ask = await createAsk(
    seeded.key,
    {
      options: Array.from({ length: 8 }, (_, index) => ({
        description: `The mirror replays window ${index + 1} of the ledger before it answers a read.`,
        label: `Replay window ${index + 1}`,
      })),
      question: "Which window should the mirror replay first after a restart during a write?",
    },
    asSession()
  );
  const suggested = await createIssue({
    project: "CORE",
    spec: "The mirror replays a quick window after each restart.",
    title: "Replay window",
  });
  const suggestion = await createComment(suggested.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "short" },
  });
  const items = [
    { acts: ["Pin", "Resolve"], key: seeded.key, name: "comment", record: seeded.note },
    { acts: ["Pin"], key: seeded.key, name: "message", record: message.id },
    { acts: ["Pin"], key: seeded.key, name: "ask", record: ask.id },
    { acts: ["Pin"], key: seeded.key, name: "handoff", record: seeded.second },
    {
      acts: ["Pin", "Accept suggestion", "Reject suggestion"],
      key: suggested.key,
      name: "suggestion",
      record: suggestion.id,
    },
  ];
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await watchParts(page, ACT_PARTS);
    const panel = page.locator("#issue-threads-panel");
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      await page.setViewportSize({ height, width });
      for (const item of items) {
        const at = `${item.name} at ${width} px`;
        await page.goto(`${threadsAt(item.key, item.record)}&section=all`);
        const inMenu =
          item.name === "ask" && (width === 390 || (await tightHead(pane(page), item.record)));
        const pin = (name: "Pin" | "Unpin") =>
          (inMenu ? page : pane(page)).getByRole(inMenu ? "menuitem" : "button", {
            exact: true,
            name,
          });
        const openMenu = async () => {
          if (inMenu) await pane(page).locator("[data-ask-more]").click();
        };
        await expect(inMenu ? pane(page).locator("[data-ask-more]") : pin("Pin")).toBeVisible();
        const drawn = await settledParts(page, at);
        await picture(page, testInfo, `threads-acts-${item.name}-${width}.png`);
        expectOnePlaceEach(drawn, at);
        for (const act of inMenu ? [] : item.acts) {
          await expectOnScreenOnce(
            panel.getByRole("button", { exact: true, name: act }),
            `${act} of the ${at}`
          );
        }
        if (inMenu)
          await expect(panel.getByRole("button", { exact: true, name: "Pin" })).toHaveCount(0);
        if (width === 1440) {
          await expectOnScreenOnce(
            panel.getByRole("button", { exact: true, name: "New thread" }),
            `New thread beside the ${at}`
          );
        }
        const still = await actsAndWords(page);
        await openMenu();
        await expectOnScreenOnce(pin("Pin"), `Pin of the ${at}`);
        await pin("Pin").click();
        await expect(pin("Pin")).toBeHidden();
        expect(await actsAndWords(page), `the ${at}, pinned`).toEqual(still);
        await openMenu();
        await expect(pin("Unpin")).toBeVisible();
        if (item.acts.includes("Resolve")) {
          await pane(page).getByRole("button", { exact: true, name: "Resolve" }).click();
          await expect(
            pane(page).getByRole("button", { exact: true, name: "Reopen" })
          ).toBeVisible();
          expect(await actsAndWords(page), `the ${at}, resolved`).toEqual(still);
          await pane(page).getByRole("button", { exact: true, name: "Reopen" }).click();
          await expect(
            pane(page).getByRole("button", { exact: true, name: "Resolve" })
          ).toBeVisible();
        }
        await pin("Unpin").click();
        await openMenu();
        await expect(pin("Pin")).toBeVisible();
      }
      await page.goto(threadsAt(seeded.key));
      await expect(list(page)).toBeVisible();
      await expectOnScreenOnce(
        panel.getByRole("button", { exact: true, name: "New thread" }),
        `New thread over the list at ${width} px`
      );
    }
  } finally {
    await alice.close();
  }
});

const SNOOZED_QUESTION = "Ship the atomic checkpoint writer today, after the nightly build?";

function snoozeIn(head: Locator): Locator {
  return head
    .getByRole("button", { name: /Snooze/ })
    .or(head.getByRole("combobox", { name: /Snooze/ }))
    .or(head.locator("[data-head-snooze-room], [data-inbox-snooze]"));
}

async function threadParts(page: Page): Promise<Record<string, readonly number[]>> {
  return pane(page).evaluate((shown) => {
    const head = shown.querySelector("[data-ask-card-head]");
    const card = head?.closest("article");
    if (head === null || card === null || card === undefined) {
      throw new Error("the thread drew no head in a card");
    }
    const drawn: Record<string, number[]> = {};
    const place = (key: string, part: Element) => {
      const box = part.getBoundingClientRect();
      let name = key;
      for (let seen = 2; name in drawn; seen++) name = `${key} ${seen}`;
      drawn[name] = [box.left, box.top, box.width, box.height].map(
        (side) => Math.round(side * 10) / 10
      );
    };
    place("the head", head);
    for (const part of card.querySelectorAll<HTMLElement>(
      'button, a[href], [role="combobox"], [role="textbox"], textarea, p, [data-card-issue-title], [data-ask-kind-word]'
    )) {
      const words = (part.getAttribute("aria-label") ?? part.textContent ?? "").trim();
      if (
        part.getClientRects().length === 0 ||
        /Snooze/.test(words) ||
        part.closest("[data-head-snooze-room], [data-inbox-snooze]") !== null
      ) {
        continue;
      }
      place(`${part.tagName.toLowerCase()} ${words.slice(0, 40)}`, part);
    }
    return drawn;
  });
}

function moved(
  from: Record<string, readonly number[]>,
  to: Record<string, readonly number[]>
): string[] {
  return Object.keys(from).filter(
    (part) =>
      to[part] === undefined ||
      from[part]?.some((at, side) => Math.abs(at - (to[part]?.[side] ?? at)) > 1)
  );
}

// SLOW(>=2s): a suggestion opened in its document at two widths, each with the read of the counts held.
test("the acts of a suggestion opened in its document in the Threads tab stand still when the counts beside the document's blocks arrive, at 1440 and 390 px", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The mirror replays a quick window after each restart.",
    title: "Replay window",
  });
  const suggestion = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "short" },
  });
  const alice = await asUser(browser, "alice");
  try {
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      const page = await alice.newPage();
      await page.setViewportSize({ height, width });
      const release = Promise.withResolvers<void>();
      await page.route(
        (url) => readsBlocks(url),
        async (route) => {
          await release.promise;
          await route.continue();
        }
      );
      await page.goto(threadsAt(issue.key, suggestion.id));
      const accept = pane(page).getByRole("button", { exact: true, name: "Accept suggestion" });
      const count = pane(page).getByRole("button", { name: "1 references on block" });
      await expect(accept).toBeVisible();
      await expect(count).toHaveCount(0);
      const before = await accept.boundingBox();
      release.resolve();
      await expect(count).toBeVisible();
      expect(await accept.boundingBox(), `Accept at ${width} px`).toEqual(before);
      await page.close();
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one ask that waits on the reader, its thread opened at two widths, the reader's Inbox read held once and refused once.
test("an ask's thread in the Threads tab draws no Snooze and keeps no room for it while the reader's Inbox list is unread or its read failed, and the Snooze its read brings moves nothing else in the head or the thread, at 1440 and 390 px", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  await sql(`UPDATE issues SET assignee = 'alice' WHERE key = ${sqlLiteral(issue.key)}`);
  const ask = await createAsk(issue.key, { question: SNOOZED_QUESTION }, asSession());
  const alice = await asUser(browser, "alice");
  try {
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      const drawn: Record<string, Record<string, readonly number[]>> = {};
      for (const read of ["held", "failed"] as const) {
        const at = `${width} px, the Inbox read ${read}`;
        const page = await alice.newPage();
        try {
          await page.setViewportSize({ height, width });
          const list = Promise.withResolvers<void>();
          const listReads: string[] = [];
          await page.route(
            (url) => url.pathname === "/api/v2/me/inbox" && !url.searchParams.has("shape"),
            async (route) => {
              listReads.push(route.request().url());
              if (read === "failed") {
                await route.fulfill({
                  json: { code: "OVERLOADED", error: "unavailable" },
                  status: 503,
                });
                return;
              }
              await list.promise;
              await route.fallback();
            }
          );
          const traffic = watchTraffic(page);
          await page.goto(threadsAt(issue.key, ask.id));
          const head = pane(page).locator("[data-ask-card-head]");
          await expect(pane(page).getByText(SNOOZED_QUESTION, { exact: true })).toBeVisible();
          await expect(
            head
              .locator("xpath=ancestor::article[1]")
              .getByRole("textbox", { exact: true, name: "Your answer" }),
            `${at}: the card's answer box`
          ).toBeVisible();
          await expect(head.locator("[data-ask-more]"), `${at}: the head's More`).toBeVisible();
          if (read === "held") {
            await expect
              .poll(() => listReads.length, { message: `${at}: the card's read of the list` })
              .toBe(1);
          } else {
            await expect
              .poll(() => listReads.length, {
                message: `${at}: the card's read of the list and its two retries`,
              })
              .toBe(3);
            await expectLoadSettled(traffic);
          }
          await expectAgentNamed(
            head.locator("xpath=ancestor::article[1]"),
            THREAD_SESSION.session_id,
            THREAD_SESSION.title,
            `${at}: the writer's name`
          );
          await expect(snoozeIn(head), `${at}: Snooze or room for it`).toHaveCount(0);
          drawn[read] = await threadParts(page);
          await picture(page, testInfo, `threads-snooze-${width}-${read}.png`);
          if (read === "held") {
            list.resolve();
            await expect(
              listTrigger(head, new RegExp(`^Snooze ${issue.key}\\b`)),
              `${at}: the Snooze the read brings`
            ).toBeVisible();
            await nextFrames(page);
            drawn.listed = await threadParts(page);
            await picture(page, testInfo, `threads-snooze-${width}-listed.png`);
          }
        } finally {
          await page.close();
        }
      }
      console.log(`the thread's parts at ${width} px`, JSON.stringify(drawn));
      const unread = drawn.held ?? {};
      expect(Object.keys(drawn.failed ?? {}), `${width} px: the parts, unread and failed`).toEqual(
        Object.keys(unread)
      );
      expect(
        moved(unread, drawn.failed ?? {}),
        `${width} px: what the unread list draws apart from the failed one: ${JSON.stringify(drawn)}`
      ).toEqual([]);
      expect(
        moved(unread, drawn.listed ?? {}),
        `${width} px: what moves more than 1 px when Snooze comes: ${JSON.stringify(drawn)}`
      ).toEqual([]);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one comment opened at two widths, its Resolve refused twice and then sent again.
test("a refused Resolve in the Threads tab says why under its line at 1440 and 390 px, moves nothing, leaves Resolve to the press, and goes with a Discard that gives the focus back to Resolve or a Retry that lands", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const reason =
    "this comment changed while it was open, so the write stands down until the reader reads it again";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      const comment = await createComment(issue.key, {
        body: `Mirror ${width} caught up after the restart, and its first checkpoint matched the ledger.`,
      });
      const resolve = `**/api/v1/comments/${comment.id}/resolve`;
      await page.route(resolve, (route) =>
        route.fulfill({ json: { code: "CONFLICT", error: reason }, status: 409 })
      );
      await page.setViewportSize({ height, width });
      await page.goto(threadsAt(issue.key, comment.id));
      const press = pane(page).getByRole("button", { exact: true, name: "Resolve" });
      await expect(press).toBeVisible();
      const still = await actsAndWords(page);
      await press.click();
      const note = pane(page).locator("[data-inbox-turn-refusal]");
      await expect(note.getByRole("alert")).toHaveText(reason);
      await picture(page, testInfo, `threads-refused-${width}.png`);
      expect(await actsAndWords(page), `the refusal moves nothing at ${width} px`).toEqual(still);
      const [box, card] = await Promise.all([
        note.boundingBox(),
        pane(page).locator("article").boundingBox(),
      ]);
      if (box === null || card === null) throw new Error("the refusal or its card is not drawn");
      expect(box.x, `the note starts inside the card at ${width} px`).toBeGreaterThanOrEqual(
        card.x
      );
      expect(box.x + box.width, `the note ends inside the card at ${width} px`).toBeLessThanOrEqual(
        card.x + card.width
      );
      await expectOnScreenOnce(press, `Resolve under its refusal at ${width} px`);

      const discard = note.getByRole("button", { exact: true, name: "Discard" });
      const retry = note.getByRole("button", { exact: true, name: "Retry resolving the thread" });
      await press.focus();
      await page.keyboard.press("Tab");
      await expect(retry, `Tab from Resolve reaches Retry at ${width} px`).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(discard, `the next Tab reaches Discard at ${width} px`).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(note).toHaveCount(0);
      await expect(press, `Discard gives the focus back to Resolve at ${width} px`).toBeFocused();
      await press.click();
      await expect(note.getByRole("alert")).toHaveText(reason);
      await page.unroute(resolve);
      await retry.click();
      await expect(pane(page).getByRole("button", { exact: true, name: "Reopen" })).toBeVisible();
      await expect(note).toHaveCount(0);
      expect((await getComment(comment.id)).comment.resolved).toBe(true);
    }
  } finally {
    await alice.close();
  }
});

test("a refused Resolve's reason of one unbroken word of 120 letters breaks inside the card at 390 px", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const comment = await createComment(issue.key, {
    body: "Mirror 390 caught up after the restart, and its first checkpoint matched the ledger.",
  });
  const reason = Array.from({ length: 120 }, (_, at) => "0123456789abcdef"[at % 16]).join("");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.route(`**/api/v1/comments/${comment.id}/resolve`, (route) =>
      route.fulfill({ json: { code: "CONFLICT", error: reason }, status: 409 })
    );
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(threadsAt(issue.key, comment.id));
    await pane(page).getByRole("button", { exact: true, name: "Resolve" }).click();
    const words = pane(page).locator("[data-inbox-turn-refusal]").getByRole("alert");
    await expect(words).toHaveText(reason);
    const card = await pane(page).locator("article").boundingBox();
    if (card === null) throw new Error("the card is not drawn");
    const ends = await words.evaluate((alert) => {
      const range = document.createRange();
      range.selectNodeContents(alert);
      return [...range.getClientRects()].map((rect) => rect.right);
    });
    expect(ends.length, "the reason's words are drawn").toBeGreaterThan(0);
    expect(
      Math.max(...ends),
      "no line of the reason ends past the card's right edge"
    ).toBeLessThanOrEqual(card.x + card.width);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it writes a thread to a live session and replies as the session, at two widths.
test("New thread names a live session with @, and the session's reply shows in that thread with no reload, at each width", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      await page.setViewportSize({ height, width });
      await page.goto(threadsAt(issue.key));
      await page.getByRole("button", { exact: true, name: "New thread" }).click();
      const writing = page.getByRole("region", { exact: true, name: "New thread" });
      const field = writing.getByRole("textbox", { exact: true, name: "Comment" });
      await field.pressSequentially("@Release");
      await refPicker(writing)
        .getByRole("option", { name: new RegExp(`^${THREAD_SESSION.title}\\b`, "u") })
        .first()
        .click();
      await field.press("End");
      await field.pressSequentially(` audit the mirror clocks at ${width} px.`);
      await writing
        .getByRole("form", { name: "Comment composer" })
        .getByRole("button", { exact: true, name: "Send" })
        .click();
      await expect
        .poll(() => new URL(page.url()).pathname, `the new thread opens at ${width} px`)
        .toMatch(/\/threads\/[0-9a-f-]{36}$/);
      const written = new URL(page.url()).pathname.split("/").at(-1) ?? "";
      expect(
        ((await getComment(written)).comment.mentions ?? []).map((mention) => mention.target),
        `the new thread names the session at ${width} px`
      ).toContain(`session:${THREAD_SESSION.session_id}`);
      await expect(pane(page)).toBeVisible();
      await page.evaluate(() => {
        document.documentElement.dataset.kept = "before the reply";
      });

      const answer = `The mirror clocks agree at ${width} px.`;
      await replyToCommentDelivery(written, { attempt: 1, body: answer }, sessionActor());
      await expect(
        pane(page).locator("[data-inbox-thread-turn]").getByText(answer),
        `the session's reply shows in the open thread at ${width} px`
      ).toBeVisible();
      expect(
        await page.evaluate(() => document.documentElement.dataset.kept),
        `the reply came with no reload at ${width} px`
      ).toBe("before the reply");
    }
  } finally {
    await alice.close();
  }
});

const PLAN_REFUSAL = "only the plan holder's current architect can write the plan";
const LOST_ACCEPT = "Accepted, but another edit removed the new text from the document.";

// SLOW(>=2s): it opens one issue in the Threads tab and the Conversation tab and sends three Accepts.
test("a suggestion opened in the Threads tab shows its replacement in its root turn when its document cannot be read, and a refused or lost Accept says what the Conversation tab says", async ({
  browser,
}) => {
  await createProject({ key: "SUGG", name: "Suggestions" });
  const issue = await createIssue({
    project: "SUGG",
    spec: "The quick brown fox",
    title: ISSUE_TITLE,
  });
  const first = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "swift" },
  });
  const second = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "red" },
  });
  const artifact = first.anchor?.artifact_id;
  if (artifact === undefined) throw new Error("the suggestion has no anchor");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const documentRead = new RegExp(`/api/v[12]/artifacts/${artifact}`, "u");
    await page.route(documentRead, (route) =>
      route.request().method() === "GET"
        ? route.fulfill({ json: { error: "not found" }, status: 404 })
        : route.continue()
    );
    const accept = "**/api/v1/comments/*/accept";
    await page.route(accept, (route) =>
      route.fulfill({ json: { code: "ROLE_HOLDER_FORBIDDEN", error: PLAN_REFUSAL }, status: 403 })
    );
    await page.goto(threadsAt(issue.key, first.id));
    const root = page.locator(`[data-inbox-thread-turn="${first.id}"]`);
    await expect(page.locator("[data-inbox-pane-fallback]")).toHaveCount(1);
    await expect(root.locator("del")).toHaveText("quick");
    await expect(root.locator("ins")).toHaveText("swift");
    await root.getByRole("button", { name: "Accept suggestion" }).click();
    await expect(root.getByRole("alert")).toHaveText(PLAN_REFUSAL);
    await page.unroute(documentRead);

    await page.goto(`/issues/${issue.key}/conversation`);
    const card = threadCard(page, first.id);
    await card.getByRole("button", { name: "Accept suggestion" }).click();
    await expect(card.getByText(PLAN_REFUSAL, { exact: true })).toBeVisible();

    await page.unroute(accept);
    await page.route(accept, async (route) => {
      const response = await route.fetch();
      await route.fulfill({ json: { ...(await response.json()), lost: true }, response });
    });
    await card.getByRole("button", { name: "Accept suggestion" }).click();
    await expect(card.getByText(LOST_ACCEPT, { exact: true })).toBeVisible();

    await page.goto(threadsAt(issue.key, second.id));
    const secondRoot = page.locator(`[data-inbox-thread-turn="${second.id}"]`);
    await secondRoot.getByRole("button", { name: "Accept suggestion" }).click();
    await expect(secondRoot.getByRole("alert")).toHaveText(LOST_ACCEPT);
    await expect(secondRoot.getByRole("button", { name: "Retry" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

async function tightHead(scope: Locator, askId: string): Promise<boolean> {
  const card = scope.locator(`article[data-ask-card="${askId}"]`).filter({ visible: true });
  await expect(card, "the ask's card, drawn once its thread is read").toHaveCount(1);
  const controls = card
    .locator("[data-ask-card-head] [data-ask-head-controls]")
    .filter({ visible: true });
  await expect(controls, "the ask's head").toHaveCount(1);
  return controls.evaluate((node) => {
    let box: Element | null = node;
    while (box !== null && !getComputedStyle(box).containerName.includes("askhead")) {
      box = box.parentElement;
    }
    if (box === null) throw new Error("the head stands in no askhead container");
    const style = getComputedStyle(box);
    const room =
      box.getBoundingClientRect().width -
      Number.parseFloat(style.paddingLeft) -
      Number.parseFloat(style.paddingRight);
    return room < 37 * 16;
  });
}

// SLOW(>=2s): six High asks seeded, one open and one in each settled state, each opened in its issue's Threads tab at 1440 and 390 px.
test("an ask's head names its urgency only while the ask is open: an answered, declined, retracted, withdrawn or resolved ask's head draws none at 1440 and 390 px, and its card keeps the urgency in its name", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const closing = await createIssue({ project: "CORE", title: "Retire the old ledger" });
  const ask = (key: string, question: string) =>
    createAsk(key, { question, urgency: "high" }, asSession());
  const open = await ask(issue.key, "Ship the atomic checkpoint writer today?");
  const answered = await ask(issue.key, "Keep the old writer for a week?");
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: "One week." });
  const declined = await ask(issue.key, "Who signs the release?");
  await declineAsk(declined.id, { note: "Ask the release owner." });
  const retracted = await ask(issue.key, "Is the mirror the ledger?");
  await resolveAsk(retracted.id, { kind: "retracted", reason: "Superseded." }, asSession());
  const resolved = await ask(issue.key, "Should the catch-up window close?");
  await resolveAsk(resolved.id, { kind: "resolved", reason: "Decided elsewhere." });
  const withdrawn = await ask(closing.key, "Replay the old ledger once more?");
  await patchIssue(closing.key, { status: "done" }, asSession());
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      await page.setViewportSize({ height, width });
      for (const [state, key, id] of [
        ["open", issue.key, open.id],
        ["answered", issue.key, answered.id],
        ["declined", issue.key, declined.id],
        ["retracted", issue.key, retracted.id],
        ["withdrawn", closing.key, withdrawn.id],
        ["resolved", issue.key, resolved.id],
      ] as const) {
        const at = `the ${state} ask at ${width} px`;
        await page.goto(`${threadsAt(key, id)}&section=all`);
        const card = pane(page).locator(`article[data-ask-card="${id}"]`).filter({ visible: true });
        const head = pane(page).locator("[data-ask-card-head]").filter({ visible: true }).first();
        if (state === "open") {
          await expect(head.locator("[data-ask-head-urgency]"), `${at}: its urgency`).toHaveText(
            "High"
          );
        } else if (state === "answered") {
          await expect(
            card.first().locator("[data-ask-result-headline]"),
            `${at}: its answer`
          ).toBeVisible();
          await expect(head.locator("[data-ask-state]"), `${at}: no end word`).toHaveCount(0);
          await expect(head.locator("[data-ask-head-urgency]"), `${at}: no urgency`).toHaveCount(0);
        } else {
          await expect(head.locator("[data-ask-state]"), `${at}: its state`).toBeVisible();
          await expect(head.locator("[data-ask-head-urgency]"), `${at}: no urgency`).toHaveCount(0);
        }
        await expect(card.first(), `${at}: the card's name`).toHaveAttribute(
          "aria-label",
          "Urgency: High"
        );
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it loads the Threads tab in a second Chromium launched with no font.
test("New thread in the Threads tab draws its sign in a browser that has no font installed", async ({
  baseURL,
  browserName,
  channel,
  headless,
  launchOptions,
  playwright,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  await createComment(issue.key, { body: "Mirror 1 caught up after the restart." });
  const launch = { baseURL, browserName, channel, headless, launchOptions, playwright };
  await withFontlessPage(launch, testInfo, { height: 900, width: 1440 }, async (page) => {
    await page.goto(threadsAt(issue.key));
    const newThread = page.getByRole("button", { exact: true, name: "New thread" });
    const wide = await blankPlaces([["New thread at 1440 px", newThread]]);
    await page.setViewportSize({ height: 844, width: 390 });
    const phone = await blankPlaces([["New thread at 390 px", newThread]]);
    expect(
      [...wide, ...phone],
      "the controls whose sign draws nothing without a system font"
    ).toEqual([]);
  });
});

// SLOW(>=2s): it opens the Threads tab four times and the Conversation tab twice.
test("Pin on a thread, an ask and a handoff in the Threads tab is the pin the Conversation tab shows, and Unpin there takes it out", async ({
  browser,
}) => {
  const seeded = await seedHandoffs();
  const question = "Ship the atomic checkpoint writer today, after the nightly build?";
  const ask = await createAsk(seeded.key, { question }, asSession());
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const panel = page.locator("#issue-threads-panel");
    const pinStored = () =>
      page.waitForResponse(
        (response) =>
          response.request().method() === "PUT" &&
          new URL(response.url()).pathname === `/api/v1/me/issues/${seeded.key}/state` &&
          (response.request().postDataJSON() as { dismissed?: unknown } | null)?.dismissed !==
            undefined
      );
    const pinIn = async (path: string, askId?: string) => {
      await page.goto(path);
      const stored = pinStored();
      if (askId !== undefined && (await tightHead(pane(page), askId))) {
        const more = pane(page).locator("[data-ask-more]");
        await more.click();
        await page.getByRole("menuitem", { exact: true, name: "Pin" }).click();
        expect((await stored).ok(), "the page did not store the pin").toBe(true);
        await more.click();
        await expect(page.getByRole("menuitem", { exact: true, name: "Unpin" })).toBeVisible();
        await page.keyboard.press("Escape");
        return;
      }
      await panel.getByRole("button", { exact: true, name: "Pin" }).click();
      expect((await stored).ok(), "the page did not store the pin").toBe(true);
      await expect(panel.getByRole("button", { exact: true, name: "Unpin" })).toBeVisible();
    };
    await pinIn(threadsAt(seeded.key, seeded.note));
    await pinIn(threadsAt(seeded.key, ask.id), ask.id);
    await pinIn(`${threadsAt(seeded.key, seeded.second)}&section=agents`);

    const pinned = async () => {
      await page.goto(`/issues/${seeded.key}/conversation`);
      const margin = page.getByTestId("margin-sheet");
      await margin.getByRole("tab", { exact: true, name: "Pinned" }).click();
      return margin.getByRole("article");
    };
    let cards = await pinned();
    await expect(
      page
        .locator(`[data-turn="handoff:${seeded.second}"]`)
        .getByRole("button", { exact: true, name: "Unpin" })
    ).toBeVisible();
    await expect(cards).toHaveCount(2);
    await expect(
      cards.filter({ hasText: "The mirror's clock setting needs a better name." })
    ).toHaveCount(1);
    await expect(cards.filter({ hasText: question })).toHaveCount(1);

    await page.goto(threadsAt(seeded.key, seeded.note));
    const unpinned = pinStored();
    await panel.getByRole("button", { exact: true, name: "Unpin" }).click();
    expect((await unpinned).ok(), "the page did not store the unpin").toBe(true);
    await expect(panel.getByRole("button", { exact: true, name: "Pin" })).toBeVisible();
    cards = await pinned();
    await expect(cards).toHaveCount(1);
    await expect(
      cards.filter({ hasText: "The mirror's clock setting needs a better name." })
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it opens two threads and comes back to the first after its comment is deleted.
test("a reply typed in a thread whose comment is then deleted is kept, says the comment was deleted, and Discard my draft drops it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const gone = await createComment(issue.key, {
    body: "The mirror's clock setting needs a better name.",
  });
  const other = await createComment(issue.key, { body: "The checkpoint interval stays at 500." });
  const kept = "Call it checkpoint_clock, since it names whose clock it is.";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(threadsAt(issue.key));
    await row(page, gone.id).click();
    await expectAt(page, threadsAt(issue.key, gone.id));
    await pane(page).getByRole("textbox", { name: "Reply" }).fill(kept);
    await row(page, other.id).click();
    await expectAt(page, threadsAt(issue.key, other.id));
    await deleteComment(gone.id);
    await page.goto(threadsAt(issue.key, gone.id));
    await expect(pane(page)).toContainText(
      "was deleted, so it takes no reply. Your reply is kept here"
    );
    await expect(pane(page).getByText(kept)).toBeVisible();
    await pane(page).getByRole("button", { name: "Discard my draft" }).click();
    await expect(pane(page).getByText(kept)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one thread read four times at two widths, two of the reads refused through the client's own retries.
test("a thread opened in the Threads tab draws its first line while its read is held, over the error and Retry when it is refused, and in the drawn conversation, at one place", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: ISSUE_TITLE });
  const line = "Which server should be restarted?";
  const root = await createComment(issue.key, {
    body: `${line}\n\n1. The primary, which holds the lease.\n2. The spare.`,
  });
  await createComment(issue.key, { body: "Restart the spare.", reply_to: root.id }, asSession());
  const alice = await asUser(browser, "alice");
  try {
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      const page = await alice.newPage();
      let answered = Promise.withResolvers<"refused" | "read">();
      await page.route(
        (url) => url.pathname === `/api/v1/comments/${root.id}`,
        async (route) =>
          (await answered.promise) === "refused"
            ? route.fulfill({ json: { code: "OVERLOADED", error: "unavailable" }, status: 503 })
            : route.fallback()
      );
      await page.setViewportSize({ height, width });
      await page.goto(threadsAt(issue.key, root.id));
      const shown = pane(page);
      const heading = shown.getByRole("heading", { level: 2 });
      await expect(shown.getByRole("status", { name: "Opening the thread" })).toBeVisible();
      await expect(heading, `${width} px, held`).toHaveText([line]);
      const held = await firstWordPlace(shown, line);

      answered.resolve("refused");
      const failure = shown.getByRole("alert").filter({ hasText: "Could not load this thread." });
      await expect(failure).toBeVisible({ timeout: 30_000 });
      await expect(heading, `${width} px, refused`).toHaveText([line]);
      expect(await firstWordPlace(shown, line), `${width} px, refused`).toEqual(held);

      answered = Promise.withResolvers();
      answered.resolve("read");
      await failure.getByRole("button", { name: "Retry" }).click();
      await expect(shown.getByText("Restart the spare.", { exact: true })).toBeVisible();
      await expect(failure).toHaveCount(0);
      await expect(heading, `${width} px, drawn`).toHaveText([line]);
      expect(await firstWordPlace(shown, line), `${width} px, drawn`).toEqual(held);
      await page.close();
    }
  } finally {
    await alice.close();
  }
});

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): one issue's threads seeded, then its comment thread opened in Threads.
  test(`replies at the foot of Threads at ${width} px: a comment thread's replies stand at the pane's foot directly above its box, with the line between, and none in the item`, async ({
    page,
  }) => {
    const seeded = await seed();
    await page.setViewportSize({ height: 900, width });
    await page.goto(threadsAt(seeded.key, seeded.comment));
    const foot = pane(page).locator("[data-held-foot]").last();
    const box = foot.getByRole("textbox").first();
    await expect(box, "the box in the foot").toBeVisible();
    await openFootConversation(pane(page));
    const reply = /^Its own clock, one per mirror\./;
    await expect(foot.getByText(reply), "the reply in the foot").toBeVisible();
    await expect(
      pane(page).getByTestId("inbox-pane-scroller").getByText(reply),
      "no reply in the item"
    ).toHaveCount(0);
    const edges = async (part: Locator, what: string) => {
      await expect(part, what).toBeVisible();
      const drawn = await part.boundingBox();
      if (drawn === null) throw new Error(`${what} is not drawn`);
      return { bottom: drawn.y + drawn.height, top: drawn.y };
    };
    const replies = await edges(foot.locator("[data-foot-replies]"), "the replies");
    const line = await edges(foot.locator("[data-foot-line]"), "the line");
    const field = await edges(box, "the box");
    expect(replies.bottom, "the replies over the line").toBeLessThanOrEqual(line.top + 1);
    expect(line.bottom, "the line over the box").toBeLessThanOrEqual(field.top + 1);
  });
}
