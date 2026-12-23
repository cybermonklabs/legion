/** @stack real a subagent's page reads the parts session's replay and the child's transcript
 *  through the relay */
import {
  callOf,
  openParts,
  PARTS_SESSIONS,
  partsView,
  seedWithShell,
  widen,
} from "./agent-view-parts";
import { PARTS_SESSION_ID, TASK_CALL_ID } from "./agent-view-parts.frames";
import { setLiveSessions } from "./agents";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): a replay of about fifty calls drawn, a subagent's page opened twice and left.
test("a subagent's row opens its own read-only page over the transcript, and Escape or its way back returns to the row that opened it", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await widen(page);
    await openParts(page, conversation);
    const child = conversation.severalRunning.subagents.find((each) => each.id === "ChronicPerch");
    if (child === undefined) throw new Error("the fixture holds no ChronicPerch");
    const row = callOf(page, TASK_CALL_ID)
      .locator(`[data-subagent-id="${child.id}"]`)
      .getByRole("link");
    await row.click();

    const opened = partsView(page).getByTestId("agent-subagent-page");
    await expect(opened).toHaveAccessibleName(`Subagent ${child.title}`);
    await expect(opened.getByTestId("agent-subagent-crumbs")).toContainText(child.title);
    await expect(opened.getByTestId("agent-subagent-crumbs")).toContainText(child.agent ?? "");
    await expect(opened).toContainText("Report the date");
    await expect(opened.getByTestId("agent-subagent-transcript")).toContainText(
      "Thu Dec 18 08:47:01 UTC 2026"
    );
    await expect(partsView(page).getByTestId("agent-composer")).toBeHidden();
    await expect(partsView(page).getByTestId("agent-subagent-read-only")).toHaveText(
      `Read-only: ${child.title}'s own session`
    );
    await page.keyboard.press("Escape");
    await expect(opened).toHaveCount(0);
    await expect(row).toBeFocused();
    await expect(partsView(page).getByTestId("agent-composer")).toBeVisible();

    const pinned = partsView(page)
      .getByTestId("agent-activity-pane")
      .locator(`[data-subagent-id="${child.id}"]`)
      .getByRole("link");
    await pinned.click();
    await expect(opened).toBeVisible();
    await opened.getByTestId("agent-subagent-back").click();
    await expect(opened).toHaveCount(0);
    await expect(pinned).toBeFocused();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn at a phone's width, then a subagent's page.
test("on a phone a subagent page's way back names a long parent title whole and wraps it over two lines beside Back @phone-only", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const title =
    `Parts ${"of a session titled by the first line of a long prompt ".repeat(30)}`.trim();
  await setLiveSessions(
    PARTS_SESSIONS.map((session) =>
      session.session_id === PARTS_SESSION_ID ? { ...session, title } : session
    )
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    await callOf(page, TASK_CALL_ID)
      .locator('[data-subagent-id="ChronicPerch"]')
      .getByRole("link")
      .click();
    const opened = partsView(page).getByTestId("agent-subagent-page");
    const back = opened.getByTestId("agent-subagent-back");
    await expect(back).toHaveAccessibleName(`Back to ${title}`);
    const crumbs = opened.getByTestId("agent-subagent-crumbs");
    const parent = crumbs.getByTitle(title, { exact: true });
    await expect(parent).toContainText(title.slice(0, 20));
    expect(
      await parent.evaluate((name) =>
        Math.round(
          name.getBoundingClientRect().height / parseFloat(getComputedStyle(name).lineHeight)
        )
      ),
      "the lines the parent's name takes"
    ).toBe(2);
    const [backBox, nameBox] = await Promise.all([back.boundingBox(), parent.boundingBox()]);
    if (backBox === null || nameBox === null) throw new Error("Back or the name has no box");
    expect(nameBox.y, "the name's top under Back's top").toBeGreaterThanOrEqual(backBox.y);
    expect(nameBox.y, "the name's top over Back's bottom").toBeLessThan(backBox.y + backBox.height);
    expect(nameBox.x, "the name's start right of Back").toBeGreaterThanOrEqual(
      backBox.x + backBox.width
    );
    expect(
      await crumbs.evaluate((row) => row.scrollWidth - row.clientWidth),
      "the crumb row runs past its own width"
    ).toBeLessThanOrEqual(0);
  } finally {
    await context.close();
  }
});
