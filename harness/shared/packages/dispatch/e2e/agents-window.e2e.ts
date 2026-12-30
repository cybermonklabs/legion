/** @stack real six hundred sessions come from the fake registry, and the one group the page counts
 *  all six hundred under, Idle, is their last_seen against the wall clock, which a recording
 *  freezes */
import {
  agentGroupToggle,
  agentRow,
  type FakeSession,
  openAgents,
  setLiveSessions,
  shownAgentRows,
} from "./agents";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const COUNT = 600;

const OVERSCAN = 12;

const SCROLL_TO = 4_000;

function sessionID(index: number): string {
  return `01a0e812-0c12-7000-8000-${String(index).padStart(12, "0")}`;
}

function title(index: number): string {
  return `Worker ${String(index).padStart(3, "0")}`;
}

function workers(): FakeSession[] {
  const seen = Date.now() - 5_000;
  return Array.from({ length: COUNT }, (_, index) => ({
    capabilities: ["aside", "btw"],
    dir: `/workspaces/worker-${index}`,
    last_seen: seen,
    machine_id: "window-host",
    roles: [],
    session_id: sessionID(index),
    title: title(index),
  }));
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
    const items = [...list.querySelectorAll<HTMLElement>("[data-row-key]")];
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
test("the page holds six hundred sessions and draws the screen's rows and twelve either side @phone", async ({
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
