/** @stack real the pane and the pills are drawn from the to-do frame a session publishes, which the
 *  live relay carries, and only a laid-out page can lose the line a person reads as its width moves */

import {
  agentLink,
  expectPane,
  liveAddress,
  openColumn,
  openFromAgents,
  seedWorkspaceAgents,
  pane as sidePane,
  visitAgents,
} from "./agent-workspace";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PARAGRAPHS = Array.from(
  { length: 60 },
  (_, index) =>
    `Paragraph ${index}. ${"The importer reads each file in turn and keeps its header row, so a column that moved still lands in the right field. ".repeat(3)}`
);

const PANE_JUST_FITS_PX = 1_403;
const LINE_PX = 20;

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

async function publishPlan(sessionId: string): Promise<void> {
  await publishAgentStreamFrame(sessionId, {
    entries: [
      { content: "Read the notes", status: "completed" },
      { content: "Write the parser", status: "in_progress" },
    ],
    kind: "plan",
    seq: 2,
    v: 1,
  });
}

async function expectLongTurn(view: Locator): Promise<void> {
  await expect(view.getByText("Paragraph 59.")).toBeVisible();
}

async function readFromTheMiddle(page: Page, view: Locator): Promise<void> {
  await expectLongTurn(view);
  const last = view.getByText("Paragraph 59.");
  const thread = view.getByTestId("agent-thread");
  await thread.hover();
  await page.mouse.wheel(0, await thread.evaluate((box) => -box.scrollTop / 2));
  await expect(last).not.toBeInViewport();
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

    const toggle = view.getByRole("button", { name: "Activity" });
    await toggle.click();
    await expect(pane).toHaveCount(0);
    await expectInPlace(thread, reading);
    await view.getByRole("button", { name: "1/2 done · Write the parser" }).click();
    const list = page.getByRole("dialog", { name: "To-do" });
    await expect(list.getByTestId("agent-todo")).toHaveCount(2);
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);

    await toggle.click();
    await expect(pane).toBeVisible();
    await expectInPlace(thread, reading);

    await thread.hover();
    await page.mouse.wheel(0, await aboveEnd(thread, 900));
    await page.waitForTimeout(500);
    const nearEnd = await middleParagraph(thread);
    await toggle.click();
    await expect(pane).toHaveCount(0);
    await expectInPlace(thread, nearEnd);
    await toggle.click();
    await expect(pane).toBeVisible();
    await expectInPlace(thread, nearEnd);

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
