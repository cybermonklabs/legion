/** @stack real the pane and the pills are drawn from the to-do frame a session publishes, which the
 *  live relay carries, a subagent's transcript is read through the history route, and only a laid-out
 *  page can lose the line a person reads as its width moves or another view takes its place */

import AxeBuilder from "@axe-core/playwright";

import {
  agentLink,
  expectPane,
  expectPaneWidths,
  liveAddress,
  openColumn,
  openFromAgents,
  seedWorkspaceAgents,
  pane as sidePane,
  visitAgents,
} from "./agent-workspace";
import { listedSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame, publishAgentStreamHistory } from "./api";
import { frontLiveView } from "./live-views";
import { faultsBesideOwnCorners, readPresses, TOUCH_PRESS } from "./press-areas";
import { expectRunsPast } from "./scroll-box-stops";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PARAGRAPHS = Array.from(
  { length: 60 },
  (_, index) =>
    `Paragraph ${index}. ${"The importer reads each file in turn and keeps its header row, so a column that moved still lands in the right field. ".repeat(3)}`
);

const PANE_JUST_FITS_PX = 1_323;
const LINE_PX = 20;
const CUT_ENTRY =
  "Write the parser for each of the formats that the old importer reads. Write the…";

interface Reading {
  readonly text: string;
  readonly top: number;
}

function middleParagraph(thread: Locator): Promise<Reading> {
  return thread.evaluate((box) => {
    const edge = box.getBoundingClientRect().top;
    const middle = edge + box.clientHeight / 2;
    const paragraph = [...box.querySelectorAll("p")].find(
      (each) => each.getBoundingClientRect().bottom > middle
    );
    if (paragraph === undefined) throw new Error("no paragraph is across the thread's middle");
    return {
      text: (paragraph.textContent ?? "").slice(0, 14),
      top: paragraph.getBoundingClientRect().top - edge,
    };
  });
}

function topOf(thread: Locator, text: string): Promise<number> {
  return thread.evaluate((box, start) => {
    const paragraph = [...box.querySelectorAll("p")].find((each) =>
      each.textContent?.startsWith(start)
    );
    if (paragraph === undefined) throw new Error(`no paragraph starts with ${start}`);
    return paragraph.getBoundingClientRect().top - box.getBoundingClientRect().top;
  }, text);
}

async function expectInPlace(thread: Locator, { text, top }: Reading, within = 1): Promise<void> {
  await expect.poll(async () => Math.abs((await topOf(thread, text)) - top)).toBeLessThan(within);
}

async function pressActivity(view: Locator, shown: boolean): Promise<void> {
  const thread = view.getByTestId("agent-thread");
  const reading = await middleParagraph(thread);
  await view.getByRole("button", { name: "Activity" }).click();
  await expect(view.getByRole("complementary", { name: "Activity" })).toHaveCount(shown ? 1 : 0);
  await expectInPlace(thread, reading);
}

function aboveEnd(thread: Locator, distance: number): Promise<number> {
  return thread.evaluate(
    (box, above) => box.scrollHeight - box.clientHeight - above - box.scrollTop,
    distance
  );
}

async function publishLongTurn(sessionId: string): Promise<void> {
  const turn = {
    kind: "message",
    message: {
      at: 1_000,
      id: "a1000",
      parts: [{ text: PARAGRAPHS.join("\n\n"), type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
  await publishAgentStreamFrame(
    sessionId,
    { frames: [turn], session_id: sessionId, v: 1 },
    "replay"
  );
}

async function publishPlan(
  sessionId: string,
  current = "Write the parser",
  seq = 2
): Promise<void> {
  await publishAgentStreamFrame(sessionId, {
    entries: [
      { content: "Read the notes", status: "completed" },
      { content: current, status: "in_progress" },
    ],
    kind: "plan",
    seq,
    v: 1,
  });
}

async function expectLongTurn(view: Locator): Promise<void> {
  await expect(view.getByText("Paragraph 59.")).toBeVisible();
}

async function widthOf(page: Page, box: Locator, wanted: number): Promise<void> {
  const width = () => box.evaluate((drawn) => drawn.getBoundingClientRect().width);
  await expect(async () => {
    const { height, width: windowWidth } = page.viewportSize() ?? { height: 900, width: 1_440 };
    await page.setViewportSize({ height, width: windowWidth + wanted - (await width()) });
    await expect.poll(width, { timeout: 2_000 }).toBe(wanted);
  }).toPass({ timeout: 15_000 });
}

async function readFromTheMiddle(page: Page, view: Locator): Promise<void> {
  await expectLongTurn(view);
  const last = view.getByText("Paragraph 59.");
  const thread = view.getByTestId("agent-thread");
  await thread.hover();
  await page.mouse.wheel(0, await thread.evaluate((box) => -box.scrollTop / 2));
  await expect(last).not.toBeInViewport();
  await page.waitForTimeout(500);
  await page.mouse.wheel(
    0,
    await thread.evaluate((box) => {
      const middle = box.getBoundingClientRect().top + box.clientHeight / 2;
      const paragraph = [...box.querySelectorAll("p")]
        .map((each) => each.getBoundingClientRect())
        .find(({ bottom }) => bottom > middle);
      if (paragraph === undefined) throw new Error("no paragraph is across the thread's middle");
      return paragraph.top + paragraph.height / 2 - middle;
    })
  );
  await page.waitForTimeout(500);
}

async function readAcrossAGap(page: Page, view: Locator): Promise<void> {
  await readFromTheMiddle(page, view);
  const thread = view.getByTestId("agent-thread");
  const fromMiddle = () =>
    thread.evaluate((box) => {
      const middle = box.getBoundingClientRect().top + box.clientHeight / 2;
      const paragraphs = [...box.querySelectorAll("p")];
      const below = paragraphs.findIndex((each) => each.getBoundingClientRect().top > middle);
      const [above, next] = paragraphs.slice(below - 1, below + 1);
      if (above === undefined || next === undefined) throw new Error("no gap is below the middle");
      const gap = (above.getBoundingClientRect().bottom + next.getBoundingClientRect().top) / 2;
      return gap - middle;
    });
  await page.mouse.wheel(0, await fromMiddle());
  await page.waitForTimeout(500);
  expect(Math.abs(await fromMiddle())).toBeLessThan(2);
}

const LONG_TITLE = "Move the importer to the new parser, and test it on the sample files";
const HALF_ACTIVITY_BUTTON_PX = 30;

function headerSpace(header: Locator): Promise<{ readonly rows: number; readonly short: number }> {
  return header.evaluate((row) => {
    const parts = [...row.children].map((part) => part.getBoundingClientRect());
    const controls = row.lastElementChild;
    const [first] = parts;
    const last = parts.at(-1);
    if (controls === null || first === undefined || last === undefined) {
      throw new Error("the header draws nothing");
    }
    const gap = (box: Element) => Number.parseFloat(getComputedStyle(box).columnGap);
    const button = controls.querySelector('[data-testid="agent-activity-toggle"]');
    const activity = button === null ? 0 : button.getBoundingClientRect().width + gap(controls);
    const all = parts.reduce((sum, { width }) => sum + width, gap(row) * (parts.length - 1));
    return {
      rows: last.top >= first.bottom ? 2 : 1,
      short: all - activity - row.getBoundingClientRect().width,
    };
  });
}

interface LongTurn {
  readonly agentId: string;
  readonly page: Page;
  readonly thread: Locator;
  readonly view: Locator;
}

async function onALongTurn(
  browser: Browser,
  read: (turn: LongTurn) => Promise<void>,
  title?: string
): Promise<void> {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  if (title !== undefined) {
    await setLiveSessions([{ ...listedSession(agent.id, agent.name), title }]);
  }
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1_440 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    await read({ agentId: agent.id, page, thread: view.getByTestId("agent-thread"), view });
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): a live view opened on a long turn, a frame waited on, and the pane closed and opened
test("the pane opens with the session's first to-do list, closes to a pill and opens again, and the paragraph being read stays in its place", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1_440 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    await readFromTheMiddle(page, view);
    const reading = await middleParagraph(thread);

    await publishPlan(agent.id);
    const pane = view.getByRole("complementary", { name: "Activity" });
    await expect(pane.getByTestId("agent-todo")).toHaveText([
      /^Write the parser/,
      /^Read the notes/,
    ]);
    await expectInPlace(thread, reading);

    await pressActivity(view, false);
    await view.getByRole("button", { name: "1/2 done · Write the parser" }).click();
    const list = page.getByRole("dialog", { name: "To-do" });
    await expect(list.getByTestId("agent-todo")).toHaveCount(2);
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);

    await pressActivity(view, true);

    await thread.hover();
    await page.mouse.wheel(0, await aboveEnd(thread, 900));
    await page.waitForTimeout(500);
    await pressActivity(view, false);
    await pressActivity(view, true);

    await page.setViewportSize({ height: 900, width: PANE_JUST_FITS_PX });
    await page.waitForTimeout(500);
    await expect(pane).toBeVisible();
    const beforeLeaving = await middleParagraph(thread);
    await page.setViewportSize({ height: 900, width: PANE_JUST_FITS_PX - 4 });
    await expect(pane).toHaveCount(0);
    await expectInPlace(thread, beforeLeaving, LINE_PX);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on a long turn, scrolled three times, and a frame waited on
test("the pane that opens with the session's first to-do list, while the reader's middle is in a gap, keeps the paragraph below the gap in its place", async ({
  browser,
}) => {
  await onALongTurn(browser, async ({ agentId, page, thread, view }) => {
    await readAcrossAGap(page, view);
    const reading = await middleParagraph(thread);

    await publishPlan(agentId);
    await expect(view.getByRole("complementary", { name: "Activity" })).toBeVisible();
    await expectInPlace(thread, reading);
  });
});

// SLOW(>=2s): a live view opened on a long turn, scrolled twice, and a frame waited on
test("the Activity button that comes with the first to-do list takes room the header kept for it, so the thread does not move down", async ({
  browser,
}) => {
  await onALongTurn(
    browser,
    async ({ agentId, page, thread, view }) => {
      const header = view.getByTestId("agent-view-header");
      await expect(header).toContainText(LONG_TITLE);
      await expect(header).toContainText("Connection: Live");
      await expect(header.getByTestId("agent-list-loading")).toHaveCount(0);
      await page.setViewportSize({
        height: 900,
        width: Math.ceil(1_440 + (await headerSpace(header)).short + HALF_ACTIVITY_BUTTON_PX),
      });
      await readFromTheMiddle(page, view);
      const activity = view.getByRole("button", { name: "Activity" });
      await expect(activity).toHaveCount(0);
      const reading = await middleParagraph(thread);
      const top = (await thread.boundingBox())?.y;

      await publishPlan(agentId);
      await expect(activity).toBeVisible();
      await expect(view.getByRole("complementary", { name: "Activity" })).toBeVisible();
      const space = await headerSpace(header);
      expect(space.short, "the header must fit one row without the button").toBeLessThan(0);
      expect(space.rows, "the header must need two rows with the button").toBe(2);
      await expectInPlace(thread, reading);
      expect((await thread.boundingBox())?.y).toBe(top);
    },
    LONG_TITLE
  );
});

// SLOW(>=2s): a live view opened on a long turn, scrolled twice, and a frame waited on
test("the pane that opens behind the search dialog keeps the paragraph being read in its place", async ({
  browser,
}) => {
  await onALongTurn(browser, async ({ agentId, page, thread, view }) => {
    await readFromTheMiddle(page, view);
    const reading = await middleParagraph(thread);
    await page.keyboard.press("Control+k");
    const search = page.getByRole("dialog", { name: "Search" });
    await expect(search).toBeVisible();

    await publishPlan(agentId);
    await expect(view.getByTestId("agent-activity-pane")).toBeVisible();
    await expect(search).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(search).toHaveCount(0);
    await expectInPlace(thread, reading);
  });
});

// SLOW(>=2s): two live views opened side by side, each on a long turn, and the panes closed
test("Activity pressed in one of two views closes the pane in both, and each keeps the paragraph being read in its place", async ({
  browser,
}) => {
  const [left, right] = await seedWorkspaceAgents(2);
  if (left === undefined || right === undefined) throw new Error("two agents were not seeded");
  for (const { id } of [left, right]) await publishLongTurn(id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 2_600 });
    await page.goto(liveAddress(left, right));
    const views = (["left", "right"] as const).map((side) => sidePane(page, side));
    const readings: { reading: Reading; view: Locator }[] = [];
    for (const [index, view] of views.entries()) {
      await readFromTheMiddle(page, view);
      await publishPlan(index === 0 ? left.id : right.id);
      await expect(view.getByRole("complementary", { name: "Activity" })).toBeVisible();
      await readAcrossAGap(page, view);
      readings.push({ reading: await middleParagraph(view.getByTestId("agent-thread")), view });
    }
    await views[0]?.getByRole("button", { name: "Activity" }).click();
    for (const { reading, view } of readings) {
      await expect(view.getByRole("complementary", { name: "Activity" })).toHaveCount(0);
      await expectInPlace(view.getByTestId("agent-thread"), reading);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two live views opened in turn, the pane closed in one and the other opened again
test("a view that was in the background when the pane closed comes back with the paragraph being read in its place", async ({
  browser,
}) => {
  const [first, second] = await seedWorkspaceAgents(2);
  if (first === undefined || second === undefined) throw new Error("two agents were not seeded");
  for (const { id } of [first, second]) {
    await publishLongTurn(id);
  }
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1_440 });
    await page.goto(liveAddress(first));
    const view = frontLiveView(page);
    const pane = view.getByRole("complementary", { name: "Activity" });
    await expectLongTurn(view);
    await publishPlan(first.id);
    await expect(pane).toBeVisible();
    await readAcrossAGap(page, view);
    const reading = await middleParagraph(view.getByTestId("agent-thread"));

    await visitAgents(page);
    await openFromAgents(page, second);
    await expectPane(view, second);
    await expectLongTurn(view);
    await publishPlan(second.id);
    await expect(pane).toBeVisible();
    await view.getByRole("button", { name: "Activity" }).click();
    await expect(pane).toHaveCount(0);

    await agentLink(openColumn(page), first).click();
    await expectPane(view, first);
    await expect(pane).toHaveCount(0);
    await expectInPlace(view.getByTestId("agent-thread"), reading);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened, two frames waited on, and the window resized three times
test("from 768 px the two pills keep one row and a long to-do is cut at a word, the pill is named by what it draws, and below it the to-do pill shows the count alone", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1_440 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    await expectLongTurn(view);
    const entry = "Write the parser for each of the formats that the old importer reads. ".repeat(
      3
    );
    await publishPlan(agent.id, entry.trim());
    await publishAgentStreamFrame(agent.id, {
      kind: "subagents",
      seq: 3,
      subagents: [
        { id: "A", state: "running", title: "Write the tests" },
        { id: "B", state: "completed", title: "List the files" },
      ],
      v: 1,
    });
    await expect(view.getByTestId("agent-subagent").first()).toBeVisible();
    await view.getByRole("button", { name: "Activity" }).click();

    const pills = view.getByTestId("agent-activity-pills");
    const todo = pills.getByRole("button", { name: /^1\/2 done/ });
    const subagents = pills.getByRole("button", { name: "2 subagents · 1 running", exact: true });
    const boxes = async () => {
      const [row, first, second] = await Promise.all(
        [pills, todo, subagents].map((each) => each.boundingBox())
      );
      if (row == null || first == null || second == null) throw new Error("a pill is not drawn");
      return { first, row, second };
    };

    await widthOf(page, pills, 1_400);
    const drawn = (await todo.innerText()).replace(/\s+/gu, " ").trim();
    await expect(todo, "the pill's name leaves out words the pill draws").toHaveAccessibleName(
      drawn
    );
    expect(drawn, "the pill does not draw the to-do cut at a word within 80 characters").toBe(
      `1/2 done · ${CUT_ENTRY}`
    );

    await widthOf(page, pills, 768);
    await expect(todo).toHaveText(`1/2 done · ${CUT_ENTRY}`, { useInnerText: true });
    await expect(todo).toHaveAccessibleName(`1/2 done · ${CUT_ENTRY}`);
    const wide = await boxes();
    expect(wide.second.y).toBe(wide.first.y);
    expect(wide.second.x + wide.second.width).toBeLessThanOrEqual(wide.row.x + wide.row.width);
    expect(wide.row.height).toBe(wide.first.height);

    await widthOf(page, pills, 767);
    await expect(todo).toHaveText("1/2 done", { useInnerText: true });
    await expect(todo).toHaveAccessibleName("1/2 done");
    const narrow = await boxes();
    expect(narrow.first.width).toBeLessThan(wide.first.width / 2);
    expect(narrow.second.y).toBe(narrow.first.y);
    expect(wide.second.width).toBe(narrow.second.width);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two live views opened side by side on a long turn, and two frames waited on
test("two pills that wrap in a narrow pane of a wide touch screen each keep a 44 px press", async ({
  browser,
}) => {
  const [left, right] = await seedWorkspaceAgents(2);
  if (left === undefined || right === undefined) throw new Error("two agents were not seeded");
  for (const { id } of [left, right]) await publishLongTurn(id);
  const context = await asUser(browser, "alice", { hasTouch: true });
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1_360 });
    await page.goto(liveAddress(left, right));
    await expectPaneWidths(page, 391.5, 391.5);
    const view = sidePane(page, "left");
    await expectLongTurn(view);
    await publishAgentStreamFrame(left.id, {
      entries: Array.from({ length: 16 }, (_, index) => ({
        content: `Step ${index}`,
        status: index < 12 ? "completed" : "pending",
      })),
      kind: "plan",
      seq: 2,
      v: 1,
    });
    await publishAgentStreamFrame(left.id, {
      kind: "subagents",
      seq: 3,
      subagents: Array.from({ length: 12 }, (_, index) => ({
        id: `S${index}`,
        state: index < 3 ? "running" : "completed",
        title: `Part ${index}`,
      })),
      v: 1,
    });
    const pills = view.getByTestId("agent-activity-pills");
    const todo = pills.getByRole("button", { name: /^12\/16 done/ });
    const subagents = pills.getByRole("button", { name: "12 subagents · 3 running", exact: true });
    await expect(todo).toBeVisible();
    await expect(subagents).toBeVisible();
    const [first, second] = [await todo.boundingBox(), await subagents.boundingBox()];
    expect(second?.y ?? 0, "the pills wrap").toBeGreaterThan(first?.y ?? 0);
    const missed = await pills.getByRole("button").evaluateAll((buttons) =>
      buttons.flatMap((button) => {
        const box = button.getBoundingClientRect();
        const middle = box.y + box.height / 2;
        return [-21, 0, 21]
          .filter(
            (from) =>
              !button.contains(document.elementFromPoint(box.x + box.width / 2, middle + from))
          )
          .map((from) => `${button.textContent}, ${from} px from its middle`);
      })
    );
    expect(missed, "each pill takes a press 21 px above and below its middle").toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on a phone's touch screen and a frame waited on
test("on a phone a touch outside an open to-do sheet closes it, and a touch on the message box then leaves the focus in the box for the next letter @webkit", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice", { hasTouch: true });
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    await expectLongTurn(view);
    await publishPlan(agent.id);
    const pill = view
      .getByTestId("agent-activity-pills")
      .getByRole("button", { name: /^1\/2 done/ });
    await expect(pill).toBeVisible();
    const box = view.getByTestId("agent-composer").locator("textarea");
    const edges = await box.boundingBox();
    const above = await view.getByTestId("agent-thread").boundingBox();
    if (edges === null || above === null) throw new Error("the thread or message box is not drawn");
    await pill.tap();
    const list = page.getByRole("dialog", { name: "To-do" });
    await expect(list.getByTestId("agent-todo")).toHaveCount(2);
    await page.touchscreen.tap(above.x + above.width / 2, above.y + 20);
    await expect(list).toHaveCount(0);
    await page.evaluate(() => {
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      return frames.promise;
    });
    await page.touchscreen.tap(edges.x + edges.width / 2, edges.y + edges.height / 2);
    await expect(box).toBeFocused();
    await page.keyboard.type("q");
    await expect(box, "the letter typed after the touch").toHaveValue("q");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on a phone, a frame waited on, and an axe scan of the open list
test("on a phone a to-do list taller than the screen opens in a list that Tab comes back to and the keys then scroll", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice", { hasTouch: true });
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    await expectLongTurn(view);
    await publishAgentStreamFrame(agent.id, {
      entries: Array.from({ length: 40 }, (_, index) => ({
        content: `Step ${index}`,
        status: index === 0 ? "in_progress" : "pending",
      })),
      kind: "plan",
      seq: 2,
      v: 1,
    });
    const pill = view
      .getByTestId("agent-activity-pills")
      .getByRole("button", { name: /^0\/40 done/ });
    await pill.click();
    const list = page.getByRole("dialog", { name: "To-do" });
    await expectRunsPast(list, "the open to-do list on a 390 by 844 phone", { axis: "y" });
    await expect(list, "the open list does not take the focus").toBeFocused();

    const scan = await new AxeBuilder({ page })
      .include('[role="dialog"]')
      .withRules(["scrollable-region-focusable"])
      .analyze();
    expect(
      scan.violations.flatMap((violation) => violation.nodes.map((node) => node.target.join(" "))),
      "axe finds that the keyboard cannot reach the open list"
    ).toEqual([]);
    await page.keyboard.press("Shift+Tab");
    await expect(pill, "Shift+Tab from the open list does not reach its pill").toBeFocused();
    await page.keyboard.press("Tab");
    await expect(
      list.getByRole("button", { name: "Close To-do" }),
      "Tab from the pill does not come back to the open list's ×"
    ).toBeFocused();
    const scrolled = () => list.evaluate((box) => box.scrollTop);
    expect(await scrolled(), "the open list starts scrolled").toBe(0);
    await page.keyboard.press("PageDown");
    await expect
      .poll(scrolled, { message: "PageDown does not scroll the open list" })
      .toBeGreaterThan(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on a phone, a frame waited on, and the keys pressed in the open list
test("on a phone Tab from the subagents pill goes into an open list that holds the Finished button, and the keys scroll it", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice", { hasTouch: true });
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    await expectLongTurn(view);
    await publishAgentStreamFrame(agent.id, {
      kind: "subagents",
      seq: 2,
      subagents: Array.from({ length: 30 }, (_, index) => ({
        id: `S${index}`,
        state: index < 28 ? "running" : "completed",
        title: `Part ${index}`,
      })),
      v: 1,
    });
    const pill = view
      .getByTestId("agent-activity-pills")
      .getByRole("button", { exact: true, name: "30 subagents · 28 running" });
    await pill.click();
    const list = page.getByRole("dialog", { name: "Subagents" });
    await expect(list.getByRole("button", { name: /^Finished 2/ })).toBeVisible();
    await expectRunsPast(list, "the open subagents list on a 390 by 844 phone", { axis: "y" });
    await expect(list).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(pill, "Shift+Tab from the open list does not reach its pill").toBeFocused();
    await page.keyboard.press("Tab");
    await expect(
      list.getByRole("button", { name: "Close Subagents" }),
      "Tab from the pill does not go into the open list, to its ×"
    ).toBeFocused();
    const scrolled = () => list.evaluate((box) => box.scrollTop);
    const end = await list.evaluate((box) => box.scrollHeight - box.clientHeight);
    await list.evaluate((box) => {
      box.dataset["scrollEnded"] = "no";
      box.addEventListener("scrollend", () => {
        if (box.scrollTop >= box.scrollHeight - box.clientHeight - 1) {
          box.dataset["scrollEnded"] = "yes";
        }
      });
    });
    await page.keyboard.press("End");
    await expect
      .poll(scrolled, { message: "End does not scroll the open list to its end" })
      .toBeGreaterThanOrEqual(end - 1);
    await expect(
      list,
      "the scroll to the end of the open list has not ended, so a key pressed now can be lost in it"
    ).toHaveAttribute("data-scroll-ended", "yes");
    await page.keyboard.press("Home");
    await expect
      .poll(scrolled, { message: "Home does not scroll the open list to its top" })
      .toBe(0);
  } finally {
    await context.close();
  }
});

interface Edges {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly top: number;
  readonly width: number;
}

function edgesOf(box: Locator): Promise<Edges> {
  return box.evaluate((drawn) => {
    const { bottom, height, left, top, width } = drawn.getBoundingClientRect();
    return { bottom, height, left, top, width };
  });
}

// SLOW(>=2s): a live view opened at two widths, a frame waited on, and a list opened at each
test("below 768 px of the view's width a pill opens its list in a sheet along the view's bottom and whole width, at most 70% of its height, and at 800 px in a popover above the pill", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    await expectLongTurn(view);
    await publishAgentStreamFrame(agent.id, {
      entries: Array.from({ length: 40 }, (_, index) => ({
        content: `Step ${index}`,
        status: index === 0 ? "in_progress" : "pending",
      })),
      kind: "plan",
      seq: 2,
      v: 1,
    });
    const conversation = view.getByTestId("agent-conversation");
    const pill = view
      .getByTestId("agent-activity-pills")
      .getByRole("button", { name: /^0\/40 done/ });
    await pill.click();
    const sheet = page.getByRole("dialog", { name: "To-do" });
    await expect(sheet).toBeFocused();
    const outer = await edgesOf(conversation);
    const drawn = await edgesOf(sheet);
    expect(
      Math.abs(drawn.left - outer.left),
      "the sheet starts at the view's left edge"
    ).toBeLessThan(1);
    expect(Math.abs(drawn.width - outer.width), "the sheet spans the view's width").toBeLessThan(1);
    expect(
      Math.abs(drawn.bottom - outer.bottom),
      "the sheet rests on the view's bottom"
    ).toBeLessThan(1);
    expect(drawn.height, "the sheet takes at most 70% of the view's height").toBeLessThanOrEqual(
      outer.height * 0.7 + 1
    );
    await expectRunsPast(sheet, "the open to-do sheet in a 390 px view", { axis: "y" });
    expect(
      await sheet.evaluate((box) => getComputedStyle(box).borderBottomLeftRadius),
      "the sheet's bottom corners are round, as it stands inside the view's padding"
    ).not.toBe("0px");
    const close = sheet.getByRole("button", { name: "Close To-do" });
    await sheet.evaluate((box) => {
      box.scrollTop = box.scrollHeight;
    });
    await expect
      .poll(async () => (await edgesOf(close)).top - (await edgesOf(sheet)).top, {
        message: "the sheet's × stays at its top while the list scrolls to its end",
      })
      .toBeGreaterThanOrEqual(0);
    await expect(close).toBeInViewport();
    await close.click();
    await expect(sheet).toHaveCount(0);
    await expect(pill).toBeFocused();

    await page.setViewportSize({ height: 844, width: 1_440 });
    await widthOf(page, conversation, 800);
    await view.getByRole("button", { name: "Activity" }).click();
    await pill.click();
    const popover = page.getByRole("dialog", { name: "To-do" });
    await expect(popover).toBeFocused();
    await expect(popover.getByRole("button", { name: "Close To-do" })).toHaveCount(0);
    const above = await edgesOf(popover);
    expect(above.bottom, "the popover is above its pill").toBeLessThanOrEqual(
      (await edgesOf(pill)).top
    );
    expect(above.width, "the popover is narrower than the view").toBeLessThan(
      (await edgesOf(conversation)).width / 2
    );
    await page.keyboard.press("Escape");
    await expect(popover).toHaveCount(0);
    await expect(pill).toBeFocused();
  } finally {
    await context.close();
  }
});

const CHILD_CURSOR = "child.AAAAAAAAAAAAAAAAAAAAAA";
const LONG_SESSION = "The importer that reads each file in turn and keeps its header row";
const LONG_CHILD_TITLE = "Map every route the relay passes a history page through, with its checks";
const LONG_AGENT = "reviewer-with-a-long-agent-name";

async function outside(view: Locator, box: Locator): Promise<string[]> {
  const inner = await box.elementHandle();
  return view.evaluate((edge, inner) => {
    const { left, right } = edge.getBoundingClientRect();
    return [inner, ...inner.querySelectorAll("*")].flatMap((each) => {
      const drawn = each.getBoundingClientRect();
      return drawn.width > 0 && (drawn.left < left - 0.5 || drawn.right > right + 0.5)
        ? [`${each.tagName.toLowerCase()} "${each.textContent?.slice(0, 30) ?? ""}"`]
        : [];
    });
  }, inner);
}

function childSaid(id: string, role: "assistant" | "user", text: string, at: number) {
  return {
    kind: "message" as const,
    message: { at, id, parts: [{ text, type: "text" as const }], role, streaming: false },
    seq: 1,
    v: 1 as const,
  };
}

async function publishScout(
  sessionId: string,
  { agent = "task", ended = false, long = false, title = "Map the relay" } = {}
): Promise<void> {
  const started = Date.now() - 60_000;
  await publishAgentStreamFrame(sessionId, {
    kind: "subagents",
    seq: 3,
    subagents: [
      {
        agent,
        id: "Scout",
        startedAt: started,
        title,
        transcriptCursor: CHILD_CURSOR,
        ...(ended
          ? { endedAt: started + 60_000, state: "completed" as const }
          : { state: "running" as const }),
      },
    ],
    v: 1,
  });
  await publishAgentStreamHistory(sessionId, CHILD_CURSOR, [
    childSaid("u-child", "user", "Map the relay", 2_000),
    childSaid("a-child", "assistant", "The relay passes pages through.", 3_000),
    ...(long ? [childSaid("a-child-long", "assistant", PARAGRAPHS.join("\n\n"), 4_000)] : []),
  ]);
}

async function stillScrolled(thread: Locator): Promise<void> {
  let last = Number.NaN;
  await expect
    .poll(async () => {
      const now = await thread.evaluate((box) => box.scrollTop);
      const same = now === last;
      last = now;
      return same;
    })
    .toBe(true);
}

async function openScout(view: Locator, from: Locator, title = "Map the relay"): Promise<Locator> {
  await from.getByRole("button", { name: title }).click();
  const child = view.getByRole("region", { name: `Transcript of ${title}` });
  await expect(child.getByText("The relay passes pages through.")).toBeVisible();
  await expect(view.getByTestId("agent-read-only")).toContainText(
    `Read-only: ${title}'s own conversation`
  );
  await expect(view.getByTestId("agent-thread")).toBeHidden();
  await expect(view.getByRole("textbox")).toHaveCount(0);
  return child;
}

// SLOW(>=2s): a live view opened on a long turn and a subagent's transcript opened and left four ways
test("a subagent's transcript opens from its row in the pane, and Back, Escape, the browser's Back, and Back after the pane closed each return to the paragraph being read, and closing the pane keeps the subagent's own", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1_440 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    await expectLongTurn(view);
    await publishScout(agent.id, { long: true });
    const pane = view.getByRole("complementary", { name: "Activity" });
    await expect(pane.getByTestId("agent-subagent")).toHaveCount(1);
    await readAcrossAGap(page, view);
    const reading = await middleParagraph(thread);

    const child = await openScout(view, pane);
    await expect(child.getByTestId("agent-subagent-bar")).toContainText("task · running");
    await expect(view.getByTestId("agent-read-only")).toContainText("Esc goes back");
    await child.getByRole("button", { name: /^Back to / }).click();
    await expect(child).toHaveCount(0);
    await expect(view.getByRole("textbox")).toBeVisible();
    await expectInPlace(thread, reading);

    await openScout(view, pane);
    await page.keyboard.press("Escape");
    await expect(child).toHaveCount(0);
    await expectInPlace(thread, reading);

    await openScout(view, pane);
    await page.goBack();
    await expect(child).toHaveCount(0);
    await expect(page).toHaveURL(new RegExp(`/agents/${agent.id}/live`));
    await expectInPlace(thread, reading);

    await openScout(view, pane);
    const childThread = child.getByTestId("agent-subagent-thread");
    await childThread.hover();
    await page.mouse.wheel(0, await childThread.evaluate((box) => -box.scrollTop / 2));
    await expect(child.getByText("Paragraph 59.")).not.toBeInViewport();
    await stillScrolled(childThread);
    const childReading = await middleParagraph(childThread);
    await view.getByTestId("agent-activity-toggle").click();
    await expect(pane).toHaveCount(0);
    await expectInPlace(childThread, childReading);
    await child.getByRole("button", { name: /^Back to / }).click();
    await expect(child).toHaveCount(0);
    await expectInPlace(thread, reading);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened at 390 px on a long turn and a subagent's transcript opened from its pill
test("at 390 px a subagent's transcript opens from the Subagents list and Back returns to the paragraph being read", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await setLiveSessions([listedSession(agent.id, LONG_SESSION)]);
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    await expectLongTurn(view);
    await publishScout(agent.id, { agent: LONG_AGENT, title: LONG_CHILD_TITLE });
    const pill = view.getByRole("button", { name: "1 subagent · 1 running", exact: true });
    await expect(pill).toBeVisible();
    await readAcrossAGap(page, view);
    const reading = await middleParagraph(thread);

    await pill.click();
    const child = await openScout(
      view,
      page.getByRole("dialog", { name: "Subagents" }),
      LONG_CHILD_TITLE
    );
    await expect(view.getByTestId("agent-read-only")).not.toContainText("Esc");
    expect(await outside(view, child.getByTestId("agent-subagent-bar")), "the bar").toEqual([]);
    expect(await outside(view, view.getByTestId("agent-read-only")), "the read-only line").toEqual(
      []
    );
    expect(
      await child
        .getByTestId("agent-subagent-thread")
        .evaluate((box) => box.scrollWidth - box.clientWidth),
      "the transcript scrolls sideways by"
    ).toBe(0);
    await publishAgentStreamFrame(agent.id, { kind: "subagents", seq: 4, subagents: [], v: 1 });
    await expect(child.getByTestId("agent-subagent-bar")).toContainText(
      "No longer in the agent's list"
    );
    expect(
      await outside(view, child.getByTestId("agent-subagent-bar")),
      "the bar, unlisted"
    ).toEqual([]);
    await child.getByRole("button", { name: /^Back to / }).click();
    await expect(child).toHaveCount(0);
    await expectInPlace(thread, reading);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened at 390 px, the only subagent dropped from the list, and its transcript opened
test("at 390 px a Subagents list open when the only subagent leaves keeps its row as a button, and the transcript opened from it says that it left", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(liveAddress(agent));
    const view = frontLiveView(page);
    await expectLongTurn(view);
    await publishScout(agent.id, { ended: true });
    const pills = view.getByTestId("agent-activity-pills");
    await pills.getByRole("button", { name: "1 subagent · 0 running", exact: true }).click();
    const list = page.getByRole("dialog", { name: "Subagents" });
    await expect(list.getByTestId("agent-subagent")).toHaveCount(1);

    await publishAgentStreamFrame(agent.id, { kind: "subagents", seq: 4, subagents: [], v: 1 });
    await publishAgentStreamFrame(agent.id, {
      entries: [{ content: "Read the relay's tests", status: "in_progress" }],
      kind: "plan",
      seq: 5,
      v: 1,
    });
    await expect(pills, "the plan frame that follows the empty list").toContainText("0/1 done");
    await expect(list.getByTestId("agent-subagent"), "kept rows").toHaveCount(1);
    await expect(list.getByRole("button", { name: "Map the relay" }), "buttons").toHaveCount(1);

    const child = await openScout(view, list);
    await expect(child.getByTestId("agent-subagent-bar")).toContainText(
      "task · done 1m · No longer in the agent's list"
    );
    await child.getByRole("button", { name: /^Back to / }).click();
    await expect(child).toHaveCount(0);
    await expect(view.getByRole("textbox")).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a sign-in on a touch screen and a live view opened on a long turn at two widths
test("by touch each subagent with a transcript takes a 44 px press over its whole row that meets no other row, in the pane and in the list a pill opens", async ({
  browser,
}) => {
  const [agent] = await seedWorkspaceAgents(1);
  if (agent === undefined) throw new Error("no agent was seeded");
  await publishLongTurn(agent.id);
  const startedAt = Date.now() - 60_000;
  const subagents = ["Map the relay", "Read its tests", "Write the page"].map((title, index) => ({
    ...(index === 1 ? { activity: "Reading relay_test.go" } : {}),
    agent: "task",
    id: `child-${index}`,
    startedAt,
    state: "running" as const,
    title,
    transcriptCursor: `cursor-${index}`,
  }));
  const context = await asUser(browser, "alice", { hasTouch: true });
  const page = await context.newPage();
  try {
    for (const width of [1_440, 390]) {
      await page.setViewportSize({ height: 900, width });
      await page.goto(liveAddress(agent));
      const view = frontLiveView(page);
      await expectLongTurn(view);
      await publishAgentStreamFrame(agent.id, { kind: "subagents", seq: 3, subagents, v: 1 });
      if (width === 390) {
        await view.getByRole("button", { name: "3 subagents · 3 running", exact: true }).tap();
      }
      const list =
        width === 390
          ? page.getByRole("dialog", { name: "Subagents" })
          : view.getByRole("complementary", { name: "Activity" });
      const rows = list.getByTestId("agent-subagent").getByRole("button");
      await expect(rows).toHaveCount(3);
      for (const read of await readPresses(rows, { least: TOUCH_PRESS })) {
        const where = `"${read.name}" at ${width} px`;
        expect.soft(read.free.height, `the free press of ${where}`).toBeGreaterThanOrEqual(43);
        expect.soft(read.face.width, `the width of ${where}`).toBeGreaterThan(200);
        expect
          .soft(faultsBesideOwnCorners(read), `what the press of ${where} lies over`)
          .toEqual([]);
      }
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two live views opened side by side, each on a long turn, and a transcript opened in one
test("a subagent's transcript opened in one of two views leaves the other view as it was, and its own view comes back to the paragraph being read", async ({
  browser,
}) => {
  const [left, right] = await seedWorkspaceAgents(2);
  if (left === undefined || right === undefined) throw new Error("two agents were not seeded");
  for (const { id } of [left, right]) await publishLongTurn(id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 2_600 });
    await page.goto(liveAddress(left, right));
    const views = (["left", "right"] as const).map((side) => sidePane(page, side));
    for (const view of views) await expectLongTurn(view);
    for (const { id } of [left, right]) await publishScout(id);
    const readings: Reading[] = [];
    for (const view of views) {
      await expect(view.getByRole("complementary", { name: "Activity" })).toBeVisible();
      await readAcrossAGap(page, view);
      readings.push(await middleParagraph(view.getByTestId("agent-thread")));
    }
    const [first, second] = views;
    const [firstReading, secondReading] = readings;
    if (first === undefined || second === undefined) throw new Error("two views are not drawn");
    if (firstReading === undefined || secondReading === undefined) {
      throw new Error("two readings were not taken");
    }

    const child = await openScout(first, first.getByRole("complementary", { name: "Activity" }));
    await expect(second.getByRole("region", { name: /^Transcript of/ })).toHaveCount(0);
    await expect(second.getByRole("textbox")).toBeVisible();
    await expectInPlace(second.getByTestId("agent-thread"), secondReading);

    await child.getByRole("button", { name: /^Back to / }).click();
    await expect(child).toHaveCount(0);
    await expectInPlace(first.getByTestId("agent-thread"), firstReading);
    await expectInPlace(second.getByTestId("agent-thread"), secondReading);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two live views opened side by side, each on a long turn, and four frames waited on
test("with two views side by side, a new current to-do and a finished subagent are each said once in the live region of their own view, with the session's name first", async ({
  browser,
}) => {
  const [left, right] = await seedWorkspaceAgents(2);
  if (left === undefined || right === undefined) throw new Error("two agents were not seeded");
  for (const { id } of [left, right]) await publishLongTurn(id);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 2_600 });
    await page.goto(liveAddress(left, right));
    const [first, second] = (["left", "right"] as const).map((side) => sidePane(page, side));
    if (first === undefined || second === undefined) throw new Error("two views are not drawn");
    for (const view of [first, second]) await expectLongTurn(view);
    const name = await first.getByRole("heading", { level: 1 }).innerText();
    const region = first.getByRole("status").and(first.getByTestId("agent-live-announcer"));
    const other = second.getByTestId("agent-live-announcer");

    await publishPlan(left.id);
    await publishScout(left.id);
    const pane = first.getByRole("complementary", { name: "Activity" });
    await expect(pane.getByTestId("agent-todo")).toHaveCount(2);
    await expect(pane.getByRole("button", { name: "Map the relay" })).toBeVisible();
    await expect(region, "the session's first lists are not said").toHaveText("");

    await publishPlan(left.id, "Write the importer", 4);
    await expect(region).toHaveText(`${name}: Current to-do: Write the importer.`);
    await publishAgentStreamFrame(left.id, {
      kind: "subagents",
      seq: 5,
      subagents: [{ id: "Scout", state: "completed", title: "Map the relay" }],
      v: 1,
    });
    await expect(region).toHaveText(`${name}: Subagent Map the relay: done.`);
    await expect(region).toHaveAttribute("aria-live", "polite");
    await expect(other, "the other view says nothing").toHaveText("");
  } finally {
    await context.close();
  }
});
