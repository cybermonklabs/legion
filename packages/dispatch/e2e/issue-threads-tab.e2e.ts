/** @stack real
 *  Which threads an issue holds, their order by last activity, where a comment's link lands and
 *  what a reply stores are the server's: its paged thread reads (`order=activity`), its single
 *  reads of a comment and a message, and the comment a reply writes. */

import type { Locator, Page, TestInfo } from "@playwright/test";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getComment,
} from "./api";
import { replyRowId } from "./inbox-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-threads-agent", kind: "session" as const },
  as: "agent" as const,
};

const LONG_REPLIES = 40;

interface Seeded {
  readonly ask: string;
  readonly comment: string;
  readonly key: string;
  readonly long: string;
  readonly message: string;
  readonly reply: string;
}

async function seed(): Promise<Seeded> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Threads of one issue" });
  const long = await createComment(issue.key, { body: "Which window does the mirror replay?" });
  for (let index = 1; index <= LONG_REPLIES; index += 1) {
    await createComment(
      issue.key,
      {
        body: `Window note ${index}: the replay budget is three attempts per lease, and each attempt reads the whole ledger.`,
        reply_to: long.id,
      },
      agent
    );
  }
  const comment = await createComment(issue.key, { body: "Should the mirror keep a clock?" });
  const reply = await createComment(
    issue.key,
    { body: "Yes, one clock per mirror.", reply_to: comment.id },
    agent
  );
  const message = await createMessage(issue.key, { body: "The ledger is rebuilt." }, agent);
  const ask = await createAsk(issue.key, { question: "Ship the mirror today?" }, agent);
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
  readonly paneBottom: number;
  readonly paneScrolls: boolean;
  readonly pageScrolls: boolean;
  readonly sideways: boolean;
  readonly tabRight: number;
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
    const tab = document.getElementById("issue-threads-panel");
    return {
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
      sideways: root.scrollWidth > root.clientWidth + 1,
      tabRight: tab === null ? Number.POSITIVE_INFINITY : tab.getBoundingClientRect().right,
      viewport: window.innerWidth,
      viewportHeight: window.innerHeight,
    };
  });
}

async function picture(page: Page, testInfo: TestInfo, name: string): Promise<void> {
  await page.screenshot({ path: testInfo.outputPath(name) });
}

// SLOW(>=2s): it seeds a thread of 40 replies and four other threads, and opens the tab at four widths.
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

    await row(page, seeded.comment).locator("time").first().click();
    await expectAt(page, threadsAt(seeded.key, seeded.comment));
    await expect(row(page, seeded.comment)).toHaveAttribute("data-inbox-selected", "true");
    await expect(pane(page).getByText("Yes, one clock per mirror.", { exact: true })).toBeVisible();
    const box = pane(page).getByRole("textbox", { name: "Reply" });
    await box.fill("Then the clock moves with the lease.");
    await pane(page).getByRole("button", { name: "Send" }).click();
    await expect(
      pane(page).getByText("Then the clock moves with the lease.", { exact: true })
    ).toBeVisible();
    await expect
      .poll(async () =>
        ((await getComment(seeded.comment)).replies ?? []).map((written) => written.body)
      )
      .toContain("Then the clock moves with the lease.");

    await page.goto(
      `${buildIssuePath({ id: seeded.reply, key: seeded.key, kind: "comment" })}?threads=1`
    );
    await expectAt(page, threadsAt(seeded.key, seeded.comment));
    await expect(pane(page).getByText("Yes, one clock per mirror.", { exact: true })).toBeVisible();

    for (const width of [1440, 1024, 800, 390]) {
      await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
      await page.goto(threadsAt(seeded.key, seeded.long));
      const last = `Window note ${LONG_REPLIES}: the replay budget is three attempts per lease, and each attempt reads the whole ledger.`;
      await expect(pane(page).getByText(last, { exact: true })).toBeVisible();
      await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
        "data-issue-threads",
        width >= 1024 ? "columns" : "single"
      );
      if (width >= 1024) await expect(list(page)).toBeVisible();
      else {
        await expect(list(page)).toHaveCount(0);
        await expect(
          page.getByRole("button", { name: "Back to the issue's threads" })
        ).toBeVisible();
      }
      await picture(page, testInfo, `threads-${width}.png`);
      const scroller = pane(page).getByTestId("inbox-pane-scroller");
      await scroller.evaluate((element) => {
        element.scrollTop = 0;
      });
      await scroller.hover();
      await page.mouse.wheel(0, 600);
      await expect.poll(() => scroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);
      const measured = await fit(page);
      expect(measured, `the page at ${width} px`).toMatchObject({
        pageScrolls: false,
        paneScrolls: true,
        sideways: false,
      });
      expect(measured.tabRight, `the tab's right edge at ${width} px`).toBeLessThanOrEqual(
        measured.viewport
      );
      expect(measured.paneBottom, `the pane's bottom edge at ${width} px`).toBeLessThanOrEqual(
        measured.viewportHeight
      );
      expect(
        await page.evaluate(() => window.scrollY),
        `the page's own scroll at ${width} px`
      ).toBe(0);
    }

    await page.mouse.wheel(0, -2000);
    await page.getByRole("button", { name: "Back to the issue's threads" }).click();
    await expectAt(page, threadsAt(seeded.key));
    await expect(list(page).locator("[data-inbox-row]")).toHaveCount(4);
  } finally {
    await alice.close();
  }
});
