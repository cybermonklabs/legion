/** @stack real the ring is drawn from the context frames a session publishes, which the live relay
 *  carries, and a frame published after load must reach the open page */
import { type FakeSession, setLiveSessions } from "./agents";
import { dropAgentStreamViewers, publishAgentStreamFrame } from "./api";
import { modKey } from "./keyboard-palette";
import { frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const RING_ID = "01a0e812-0003-7000-8000-000000000001";
const ZERO_ID = "01a0e812-0003-7000-8000-000000000002";
const SILENT_ID = "01a0e812-0003-7000-8000-000000000003";
const PHONE_ID = "01a0e812-0003-7000-8000-000000000004";
const CLEARED_ID = "01a0e812-0003-7000-8000-000000000005";
const UNDER_BAR_ID = "01a0e812-0003-7000-8000-000000000006";
const TOUCH_ID = "01a0e812-0003-7000-8000-000000000007";

function session(sessionID: string, title: string, dir = "/workspaces/context"): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir,
    last_seen: Date.now() - 5_000,
    machine_id: "context-host",
    roles: [],
    session_id: sessionID,
    title,
  };
}

function contextFrame(seq: number, tokens: number, contextWindow: number): Record<string, unknown> {
  return { contextWindow, kind: "context", seq, tokens, v: 1 };
}

function settingsFrame(seq: number): Record<string, unknown> {
  return {
    kind: "settings",
    model: "opus",
    models: ["opus"],
    reported: true,
    seq,
    thinking: { level: "high", levels: ["high"] },
    v: 1,
  };
}

function commandsFrame(seq: number): Record<string, unknown> {
  return {
    commands: ["model", "effort"].map((name) => ({ description: name, name, source: "builtin" })),
    kind: "commands",
    seq,
    v: 1,
  };
}

function clearedFrame(seq: number): Record<string, unknown> {
  return { kind: "context-cleared", seq, v: 1 };
}

function turnFrame(
  seq: number,
  text = "Reading the release notes.",
  at = 1_000
): Record<string, unknown> {
  return {
    kind: "message",
    message: {
      at,
      id: `a${at}`,
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

function replayOf(sessionID: string, frames: Record<string, unknown>[]): Record<string, unknown> {
  return { frames, session_id: sessionID, v: 1 };
}

function livePath(sessionID: string): string {
  return `/agents/${sessionID}/live`;
}

function contextRing(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-context-ring");
}

interface Edges {
  left: number;
  right: number;
}

async function edgesOf(locator: Locator): Promise<Edges> {
  await expect(locator).toBeVisible();
  const box = await locator.boundingBox();
  expect(box).not.toBeNull();
  if (box === null) throw new Error("the element is not on the page");
  return { left: Math.round(box.x), right: Math.round(box.x + box.width) };
}

// SLOW(>=2s): a live view opened on the session's replay, the panel opened, and a second frame
test("the context ring draws the session's share, and its panel the tokens and the window", async ({
  browser,
}) => {
  await setLiveSessions([session(RING_ID, "Ring")]);
  await publishAgentStreamFrame(
    RING_ID,
    replayOf(RING_ID, [turnFrame(1), contextFrame(2, 68_000, 200_000)]),
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(RING_ID));
    const ring = contextRing(page);
    await expect(ring).toBeVisible();
    await expect(ring).toContainText("34%");

    const box = await edgesOf(frontLiveView(page).getByTestId("agent-composer"));
    const facts = await edgesOf(frontLiveView(page).getByTestId("agent-composer-facts"));
    const drawn = await edgesOf(ring);
    expect(drawn.left).toBeGreaterThanOrEqual(facts.right);
    expect(drawn.right).toBeLessThanOrEqual(box.right);

    await ring.click();
    const panel = page.getByTestId("agent-context-popover");
    await expect(panel).toContainText("68,000 of 200,000 tokens");
    await expect(panel).toContainText("34%");

    await publishAgentStreamFrame(RING_ID, contextFrame(3, 120_000, 200_000));
    await expect(ring).toContainText("60%");
    await expect(panel).toContainText("120,000 of 200,000 tokens");
    await expect(panel).toContainText("60%");
    const under = await ring.boundingBox();
    const over = await panel.boundingBox();
    expect(
      (under?.y ?? 0) - ((over?.y ?? 0) + (over?.height ?? 0)),
      "the gap over the ring"
    ).toBeCloseTo(8, 0);
    expect((over?.x ?? 0) + (over?.width ?? 0), "the panel's right edge").toBeCloseTo(
      (under?.x ?? 0) + (under?.width ?? 0),
      0
    );
    await ring.click();
    await expect(panel, "a press on the ring left its panel open").toHaveCount(0);
    expect(page.url()).toContain(livePath(RING_ID));
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay
test("beside a touch screen the ring at the foot of the pane takes a press over 44 px of height", async ({
  browser,
}) => {
  await setLiveSessions([session(TOUCH_ID, "Touch")]);
  await publishAgentStreamFrame(
    TOUCH_ID,
    replayOf(TOUCH_ID, [
      settingsFrame(1),
      commandsFrame(2),
      turnFrame(3),
      contextFrame(4, 68_000, 200_000),
    ]),
    "replay"
  );
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1920 },
  });
  const page = await context.newPage();
  try {
    await page.goto(livePath(TOUCH_ID));
    await expect(contextRing(page)).toContainText("34%");
    await expect(frontLiveView(page).getByTestId("agent-thinking-picker")).toBeVisible();
    await expect(frontLiveView(page).getByTestId("agent-settings-notice")).toHaveCount(0);
    const pressed = await contextRing(page).evaluate((ring) => {
      const { height, left, top, width } = ring.getBoundingClientRect();
      const middle = top + height / 2;
      const takes = (y: number) =>
        ring.contains(document.elementFromPoint(left + width / 2, y)) ? 1 : 0;
      let above = 0;
      let below = 0;
      for (let by = 0.5; by < 30; by += 1) {
        above += takes(middle - by);
        below += takes(middle + by);
      }
      return { above, below };
    });
    expect(pressed.above, "px of the press area over the ring's middle").toBeGreaterThanOrEqual(22);
    expect(pressed.below, "px of the press area under it").toBeGreaterThanOrEqual(22);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two live views, each opened on its own session's replay and then waited on for a
test("a window of zero and a session that published no context frame draw no ring", async ({
  browser,
}) => {
  await setLiveSessions([session(ZERO_ID, "Zero"), session(SILENT_ID, "Silent")]);
  await publishAgentStreamFrame(
    ZERO_ID,
    replayOf(ZERO_ID, [turnFrame(1), contextFrame(2, 68_000, 0)]),
    "replay"
  );
  await publishAgentStreamFrame(SILENT_ID, replayOf(SILENT_ID, [turnFrame(1)]), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    for (const [sessionID, seq] of [
      [ZERO_ID, 3],
      [SILENT_ID, 2],
    ] as const) {
      await page.goto(livePath(sessionID));
      const footer = frontLiveView(page).getByTestId("agent-composer-footer");
      await expect(footer).toBeVisible();
      await expect(contextRing(page)).toHaveCount(0);
      await expect(footer).not.toContainText("%");

      await publishAgentStreamFrame(sessionID, contextFrame(seq, 68_000, 200_000));
      await expect(contextRing(page)).toContainText("34%");
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay, a live frame waited on, a rebuild
test("a cleared context window takes the ring away, live and after a rebuild from the replay", async ({
  browser,
}) => {
  await setLiveSessions([session(CLEARED_ID, "Cleared")]);
  await publishAgentStreamFrame(
    CLEARED_ID,
    replayOf(CLEARED_ID, [turnFrame(1), contextFrame(1, 8_192, 32_768)]),
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(CLEARED_ID));
    const footer = frontLiveView(page).getByTestId("agent-composer-footer");
    await expect(contextRing(page)).toContainText("25%");

    await publishAgentStreamFrame(CLEARED_ID, clearedFrame(2));
    await expect(contextRing(page)).toHaveCount(0);
    await expect(footer).not.toContainText("%");

    await publishAgentStreamFrame(
      CLEARED_ID,
      replayOf(CLEARED_ID, [
        turnFrame(1),
        contextFrame(1, 8_192, 32_768),
        clearedFrame(2),
        turnFrame(1, "Switched to a model with no window.", 2_000),
      ]),
      "replay"
    );
    await dropAgentStreamViewers(CLEARED_ID);
    await expect(
      frontLiveView(page).getByText("Switched to a model with no window.", { exact: true })
    ).toBeVisible();
    await expect(contextRing(page)).toHaveCount(0);
    await expect(footer).not.toContainText("%");

    await publishAgentStreamFrame(CLEARED_ID, contextFrame(3, 68_000, 200_000));
    await expect(contextRing(page)).toContainText("34%");
  } finally {
    await context.close();
  }
});
// SLOW(>=2s): a live view opened on the session's replay, the panel opened, a clearing frame
test("the search bar over the open panel of a ring with no reading gives the focus back to the row under the message box as it closes", async ({
  browser,
}) => {
  await setLiveSessions([session(UNDER_BAR_ID, "Under the bar")]);
  await publishAgentStreamFrame(
    UNDER_BAR_ID,
    replayOf(UNDER_BAR_ID, [turnFrame(1), contextFrame(1, 8_192, 32_768)]),
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(UNDER_BAR_ID));
    await contextRing(page).click();
    await expect(contextRing(page)).toHaveAttribute("aria-expanded", "true");
    await publishAgentStreamFrame(UNDER_BAR_ID, clearedFrame(2));
    await expect(frontLiveView(page).getByTestId("agent-context-share")).toHaveText("No reading");

    await page.keyboard.press(`${await modKey(page)}+k`);
    const bar = page.getByRole("dialog", { name: "Search" });
    await expect(bar).toBeVisible();
    await expect(contextRing(page)).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(bar).toHaveCount(0);
    const row = frontLiveView(page).getByTestId("agent-composer-footer");
    await expect(row).toBeFocused();
    await expect(row).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay at a phone width, then the row under
test("at a phone width the ring keeps the right edge of the box while the facts wrap @phone @phone-only", async ({
  browser,
}) => {
  const longDir = "/workspaces/a-directory-long-enough-to-run-off-a-phone-screen";
  await setLiveSessions([session(PHONE_ID, "Phone", longDir)]);
  await publishAgentStreamFrame(
    PHONE_ID,
    replayOf(PHONE_ID, [turnFrame(1), contextFrame(2, 68_000, 200_000)]),
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(PHONE_ID));
    const ring = contextRing(page);
    await expect(ring).toContainText("34%");

    const facts = frontLiveView(page).getByTestId("agent-composer-facts");
    const delivery = facts.getByTestId("agent-delivery-picker");
    const dir = facts.getByTestId("agent-footer-dir");
    await expect(dir).toBeVisible();
    const layout = await facts.evaluate((row) => {
      const box = row.getBoundingClientRect();
      const parts = [...row.querySelectorAll("[data-testid]")]
        .filter((part) => part.getClientRects().length > 0)
        .map((part) => part.getBoundingClientRect());
      return {
        clientWidth: row.clientWidth,
        inside: parts.every((part) => part.left >= box.left - 0.5 && part.right <= box.right + 0.5),
        scrollWidth: row.scrollWidth,
      };
    });
    expect(layout.scrollWidth).toBeLessThanOrEqual(layout.clientWidth + 1);
    expect(layout.inside).toBe(true);
    const [deliveryBox, factsBox] = [await delivery.boundingBox(), await facts.boundingBox()];
    expect(factsBox?.height ?? 0, "the facts wrapped onto a second line").toBeGreaterThan(
      (deliveryBox?.height ?? Number.POSITIVE_INFINITY) + 1
    );
    const dirText = dir.locator("span").first();
    await expect(dirText).toHaveAttribute("title", longDir);
    expect(await dirText.evaluate((text) => text.scrollWidth > text.clientWidth + 1)).toBe(true);
    expect(await dirText.evaluate((text) => getComputedStyle(text).textOverflow)).toBe("ellipsis");

    const box = await edgesOf(frontLiveView(page).getByTestId("agent-composer"));
    const drawn = await edgesOf(ring);
    expect(drawn.right).toBeLessThanOrEqual(box.right);
    expect(drawn.left).toBeGreaterThan(box.left + (box.right - box.left) / 2);
    expect(drawn.left).toBeGreaterThanOrEqual((await edgesOf(facts)).right);

    const widths = await page.evaluate(() => ({
      clientWidth: document.documentElement.clientWidth,
      scrollWidth: document.documentElement.scrollWidth,
    }));
    expect(widths.clientWidth).toBe(390);
    expect(widths.scrollWidth).toBe(widths.clientWidth);
  } finally {
    await context.close();
  }
});
