/** @stack real six hundred sessions come from the fake registry, and the one group the page counts
 *  all six hundred under, Idle, is their last_seen against the wall clock, which a recording
 *  freezes */
import {
  agentGroupToggle,
  agentRow,
  type FakeSession,
  openAgents,
  pollAgentListEvery,
  seedUnreadReply,
  setLiveSessions,
  shownAgentRows,
} from "./agents";
import { nextFrames } from "./frames";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const COUNT = 600;

const OVERSCAN = 16;

const SCROLL_TO = 4_000;

function sessionID(index: number): string {
  return `01a0e812-0c12-7000-8000-${String(index).padStart(12, "0")}`;
}

function title(index: number): string {
  return `Worker ${String(index).padStart(3, "0")}`;
}

function workers(first = 0): FakeSession[] {
  const seen = Date.now() - 5_000;
  return Array.from({ length: COUNT }, (_, index) => ({
    capabilities: ["aside", "btw"],
    dir: `/workspaces/worker-${index}`,
    last_seen: seen,
    machine_id: "window-host",
    roles: [],
    session_id: sessionID(index),
    title: title(index),
  })).slice(first);
}

interface WindowReading {
  above: number;
  below: number;
  drawn: number;
  firstRow: string | null;
  lastRow: string | null;
  listHeight: number;
  onScreen: number;
  pageHeight: number;
}

function readWindow(page: Page): Promise<WindowReading> {
  return page.evaluate(() => {
    const list = document.querySelector("[data-agents-list]");
    if (list === null) throw new Error("the agents list is not on the page");
    const items = [...list.querySelectorAll<HTMLElement>("[data-window-row]")];
    const boxes = items.map((item) => item.getBoundingClientRect());
    const rows = items.flatMap((item) => {
      const row = item.querySelector<HTMLElement>("[data-agent-row]");
      return row === null ? [] : [row.dataset.agentRow ?? ""];
    });
    const height = window.innerHeight;
    return {
      above: boxes.filter((box) => box.bottom <= 0).length,
      below: boxes.filter((box) => box.top >= height).length,
      drawn: items.length,
      firstRow: rows[0] ?? null,
      lastRow: rows.at(-1) ?? null,
      listHeight: Math.round(list.getBoundingClientRect().height),
      onScreen: boxes.filter((box) => box.bottom > 0 && box.top < height).length,
      pageHeight: document.documentElement.scrollHeight,
    };
  });
}

// SLOW(>=2s): six hundred sessions seeded, one page load of them, then a scroll waited out
test("the page holds six hundred sessions and draws the screen's rows and sixteen either side @phone", async ({
  browser,
}) => {
  await setLiveSessions(workers());
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName(`Idle (${COUNT})`);
    await expect(agentRow(page, sessionID(0))).toBeVisible();

    const atTop = await readWindow(page);
    expect(atTop.drawn).toBeLessThan(COUNT / 4);
    expect(atTop.onScreen).toBeGreaterThan(2);
    await expect(agentRow(page, sessionID(COUNT - 1))).toHaveCount(0);
    const drawnHeight = atTop.onScreen * 40;
    expect(atTop.listHeight).toBeGreaterThan(COUNT * 30);
    expect(atTop.listHeight).toBeGreaterThan(drawnHeight * 4);
    expect(atTop.pageHeight).toBeGreaterThanOrEqual(atTop.listHeight);

    await page.evaluate((to) => window.scrollTo(0, to), SCROLL_TO);
    await expect.poll(async () => (await readWindow(page)).above).toBe(OVERSCAN);
    const scrolled = await readWindow(page);
    expect(scrolled.below).toBe(OVERSCAN);
    expect(scrolled.drawn).toBe(scrolled.above + scrolled.onScreen + scrolled.below);
    expect(scrolled.listHeight).toBeGreaterThanOrEqual(atTop.listHeight);
    expect(scrolled.listHeight).toBeLessThan(atTop.listHeight * 1.1);

    expect(scrolled.firstRow).not.toBe(atTop.firstRow);
    await expect(agentRow(page, sessionID(0))).toHaveCount(0);
    await expect(shownAgentRows(page).first()).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): six hundred sessions seeded, a row opened and typed in, then two scrolls waited
test("a draft survives a scroll that takes its row out of the window and back", async ({
  browser,
}) => {
  await setLiveSessions(workers());
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    const opened = agentRow(page, sessionID(1));
    await expect(opened).toBeVisible();
    await opened.getByRole("button", { exact: true, name: title(1) }).click();
    const composer = opened.getByRole("textbox", { name: "Comment" });
    await composer.fill("Half a message, left here.");
    await expect(composer).toHaveValue("Half a message, left here.");

    await page.evaluate((to) => window.scrollTo(0, to), SCROLL_TO);
    await expect(agentRow(page, sessionID(2))).toHaveCount(0);
    await expect(opened).toHaveCount(1);
    await expect(composer).toHaveValue("Half a message, left here.");

    await page.evaluate(() => window.scrollTo(0, 0));
    await expect(agentRow(page, sessionID(2))).toBeVisible();
    await expect(opened).toBeVisible();
    await expect(composer).toHaveValue("Half a message, left here.");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): six hundred sessions seeded, one page load, and a scroll to the end of the list
test("j reaches a session the window has not drawn", async ({ browser }) => {
  await setLiveSessions(workers());
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await openAgents(page);
    const first = agentRow(page, sessionID(0));
    await expect(first).toBeVisible();

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect(first).toHaveCount(0);
    await expect(agentRow(page, sessionID(COUNT - 1))).toBeVisible();

    await page.keyboard.press("j");
    await expect(first).toBeFocused();
    await expect(first).toBeInViewport();
    await expect(first.getByRole("button", { exact: true, name: title(0) })).toBeVisible();
  } finally {
    await context.close();
  }
});

async function topOf(item: Locator): Promise<number> {
  await nextFrames(item.page());
  return item.evaluate((node) => node.getBoundingClientRect().top);
}

async function expectInPlace(item: Locator, place: number, what: string): Promise<void> {
  expect(Math.abs((await topOf(item)) - place), what).toBeLessThanOrEqual(1);
}

// SLOW(>=2s): six hundred sessions seeded, a row opened, then live updates of the list waited out
test("the rows on the screen stay where they are while sessions come and go above them and a reply moves the row at the top to another group @webkit @firefox", async ({
  browser,
}) => {
  await setLiveSessions(workers(3));
  const context = await asUser(browser, "alice");
  await pollAgentListEvery(context, 500);
  const page = await context.newPage();
  try {
    await openAgents(page);
    const idle = agentGroupToggle(page, "idle");
    await expect(idle).toHaveAccessibleName(`Idle (${COUNT - 3})`);
    const opened = agentRow(page, sessionID(6));
    await opened.getByRole("button", { exact: true, name: title(6) }).click();
    await expect(opened.getByRole("textbox", { name: "Comment" })).toBeVisible();
    await opened.evaluate((row) => window.scrollBy(0, row.getBoundingClientRect().bottom - 60));
    const read = agentRow(page, sessionID(8));
    await expect(read).toBeInViewport();
    const place = await topOf(read);

    await setLiveSessions(workers());
    await expect(idle).toHaveAccessibleName(`Idle (${COUNT})`);
    await expectInPlace(read, place, "three sessions came above");
    await setLiveSessions(workers(3));
    await expect(idle).toHaveAccessibleName(`Idle (${COUNT - 3})`);
    await expectInPlace(read, place, "three sessions went above");

    const leaving = agentRow(page, sessionID(10));
    await leaving.evaluate((row) => window.scrollBy(0, row.getBoundingClientRect().top + 20));
    const next = agentRow(page, sessionID(12));
    const nextPlace = await topOf(next);
    await seedUnreadReply(sessionID(10));
    await expect(leaving).toHaveAttribute("data-agent-section", "needs-you");
    await expectInPlace(next, nextPlace, "the row at the top moved to Needs you");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): six hundred sessions seeded, then two live updates of the list waited out at its end
test("the last rows stay where they are while sessions go above a reader at the end of the list and near it @webkit @firefox", async ({
  browser,
}) => {
  await setLiveSessions(workers());
  const context = await asUser(browser, "alice");
  await pollAgentListEvery(context, 500);
  const page = await context.newPage();
  try {
    await openAgents(page);
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName(`Idle (${COUNT})`);
    const last = agentRow(page, sessionID(COUNT - 1));
    const lastItem = page.getByRole("listitem").filter({ has: last });
    const listed = async () => Number(await lastItem.getAttribute("aria-setsize"));
    let gone = 0;
    for (const short of [0, 100]) {
      const toEnd = () =>
        page.evaluate((by) => {
          const end = document.documentElement.scrollHeight - window.innerHeight - by;
          const moved = Math.abs(window.scrollY - end);
          window.scrollTo(0, end);
          return moved;
        }, short);
      await expect.poll(toEnd).toBeLessThanOrEqual(1);
      await expect(last).toBeInViewport();
      const place = await topOf(last);
      const before = await listed();
      gone += 3;
      await setLiveSessions(workers(gone));
      await expect.poll(listed).toBe(before - 3);
      await expectInPlace(last, place, `three sessions went above, ${short} px before the end`);
    }
  } finally {
    await context.close();
  }
});
