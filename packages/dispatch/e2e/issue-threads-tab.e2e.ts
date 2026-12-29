/** @stack real
 *  Which threads an issue holds, their order by last activity, where a comment's link lands and
 *  what a reply stores are the server's: its paged thread reads (`order=activity`), its single
 *  reads of a comment and a message, and the comment a reply writes. */

import type { Locator, Page, TestInfo } from "@playwright/test";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getComment,
} from "./api";
import { openCardMore } from "./inbox-pane";
import { asSession, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { expect, test } from "./test";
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

function row(page: Page, threadId: string): Locator {
  return list(page).locator(`[data-inbox-row="${replyRowId(threadId)}"]`);
}

function pane(page: Page): Locator {
  return page.locator("#issue-threads-panel [data-testid='inbox-pane']");
}

function threadsAt(key: string, record?: string): string {
  return `${buildIssuePath({ key, kind: "threads", record })}?threads=1`;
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
      paneScrolls:
        scroller !== null &&
        scroller !== undefined &&
        scroller.scrollHeight > scroller.clientHeight + 1,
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
    await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(threadsTab(page)).toHaveCount(0);
    await page.goto(buildIssuePath({ key: seeded.key, kind: "threads" }));
    await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();

    await page.goto(`${buildIssuePath({ key: seeded.key, kind: "conversation" })}?threads=1`);
    await threadsTab(page).click();
    await expectAt(page, threadsAt(seeded.key));
    await expect(threadsTab(page)).toHaveAttribute("aria-selected", "true");
    for (const id of [seeded.ask, seeded.message, seeded.comment, seeded.long]) {
      await expect(row(page, id), `the row of thread ${id}`).toBeVisible();
    }
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(4);
    const order = await list(page)
      .locator("[data-inbox-row]")
      .evaluateAll((rows) => rows.map((element) => element.getAttribute("data-inbox-row")));
    expect(order).toEqual(
      [seeded.ask, seeded.message, seeded.comment, seeded.long].map((id) => replyRowId(id))
    );
    await expect(list(page).locator("input[type='checkbox']")).toHaveCount(0);
    await expect(list(page).locator("[data-inbox-row-context]")).toHaveCount(0);
    await expect(list(page)).not.toContainText(ISSUE_TITLE);
    await expect(list(page).locator("[data-inbox-row-head] [data-copy-ref]")).toHaveCount(4);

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

      const scroller = pane(page).getByTestId("inbox-pane-scroller");
      await scroller.evaluate((element) => {
        element.scrollTop = 0;
      });
      await scroller.hover();
      await page.mouse.wheel(0, 300);
      await expect.poll(() => scroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);
      expect(
        (await fit(page)).scrollY,
        `the page stands while the pane scrolls at ${width} px`
      ).toBe(placed.scrollY);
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
    await page.goto(threadsAt(here.key, reply.id));
    await expectAt(page, threadsAt(here.key, root.id));
    await expect(pane(page).getByText("Its own clock, one per mirror.")).toBeVisible();
    await page.goBack();
    await expectAt(page, threadsAt(here.key));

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
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(50);
    const more = list(page).getByRole("button", { name: "Show more threads" });
    await expect(more).toBeVisible();
    await more.scrollIntoViewIfNeeded();
    const lastRow = ids[2] ?? "";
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
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(52);
    await expect(list(page).getByRole("alert")).toHaveCount(0);

    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(threadsAt(issue.key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(50);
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
