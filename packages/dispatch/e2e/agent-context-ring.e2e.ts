/** @stack real the ring is drawn from the context frames a session publishes, which the live relay
 *  carries, and a frame published after load must reach the open page */
import { type FakeSession, setLiveSessions } from "./agents";
import { dropAgentStreamViewers, publishAgentStreamFrame } from "./api";
import { modKey } from "./keyboard-palette";
import { frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * How full a session's context window is, drawn at the right edge of the message box (INFRA-812,
 * R3; the browser cases of the Verification document's k3,
 * dispatch://INFRA-812/artifact/verification-md).
 *
 * The figures are the session's own: one `context` frame carrying the tokens it holds and the
 * window it holds them in, and the share between them is the viewer's to draw. A session that
 * published no such frame, and one whose host reports a window of zero, have no share, and the
 * row under the message box draws nothing rather than a ring at nought percent — a figure the
 * session never gave. A host that stops reporting a window it reported before - a switch to a
 * model with none - says so with a `context-cleared` frame (INFRA-4325), and the ring it drew
 * goes with it.
 *
 * The frames are spelt here as the wire carries them, never imported from the SPA or the
 * contracts, so this file reads the same against the commit before the change and each row
 * fails there on its own assertion.
 */

/** The sessions these rows read, by id. Each is a UUID, which Dispatch's agent routes require,
 *  and each is this file's own: the relay's replay is process-global, so a session another spec
 *  seeded would carry that spec's frames into these rows. */
const RING_ID = "01a0e812-0003-7000-8000-000000000001";
const ZERO_ID = "01a0e812-0003-7000-8000-000000000002";
const SILENT_ID = "01a0e812-0003-7000-8000-000000000003";
const PHONE_ID = "01a0e812-0003-7000-8000-000000000004";
const CLEARED_ID = "01a0e812-0003-7000-8000-000000000005";
const UNDER_BAR_ID = "01a0e812-0003-7000-8000-000000000006";

/** A live session for a row to open. `last_seen` is taken when the row seeds, never at this
 *  module's scope, which a worker evaluates once and every later spec of that worker ages. */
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

/** The session's `context` frame: the two figures and nothing else. */
function contextFrame(seq: number, tokens: number, contextWindow: number): Record<string, unknown> {
  return { contextWindow, kind: "context", seq, tokens, v: 1 };
}

/** The session's `context-cleared` frame: it has no window to report any more, so the figures
 *  the last `context` frame gave are gone. */
function clearedFrame(seq: number): Record<string, unknown> {
  return { kind: "context-cleared", seq, v: 1 };
}

/** One settled turn, so the view opens on a conversation rather than on its empty line. Its time
 *  is its id as well, so a turn at another time is another turn rather than a later snapshot of
 *  this one. */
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

/** What the session answers the next viewer's replay request with. */
function replayOf(sessionID: string, frames: Record<string, unknown>[]): Record<string, unknown> {
  return { frames, session_id: sessionID, v: 1 };
}

function livePath(sessionID: string): string {
  return `/agents/${sessionID}/live`;
}

/** The ring in the row under the message box of the view the reader is looking at: a page-wide
 *  locator would also match the view lingering behind it. */
function contextRing(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-context-ring");
}

interface Edges {
  left: number;
  right: number;
}

/** One element's left and right edges on screen, rounded to whole pixels, once it shows. */
async function edgesOf(locator: Locator): Promise<Edges> {
  await expect(locator).toBeVisible();
  // The wait above drew the element, and a drawn element has a box, so the box is there.
  const box = await locator.boundingBox();
  expect(box).not.toBeNull();
  if (box === null) throw new Error("the element is not on the page");
  return { left: Math.round(box.x), right: Math.round(box.x + box.width) };
}

// R3. The share is the session's figures and nothing else: 68,000 tokens of a 200,000-token
// window is 34 percent, and the panel behind the ring says which two figures that share came
// from. A second frame moves both where they stand - the same page, no reload, and the panel
// still open in front of the reader.
// SLOW(>=2s): a live view opened on the session's replay, the panel opened, and a second frame
// waited on as it reaches the page the reader is already looking at.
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

    // At the right edge of the message box: past every fact in the row, and inside the box's
    // own right edge, which the question mark beside the ring shares.
    const box = await edgesOf(frontLiveView(page).getByTestId("agent-composer"));
    const facts = await edgesOf(frontLiveView(page).getByTestId("agent-composer-facts"));
    const drawn = await edgesOf(ring);
    expect(drawn.left).toBeGreaterThanOrEqual(facts.right);
    expect(drawn.right).toBeLessThanOrEqual(box.right);

    await ring.click();
    const panel = frontLiveView(page).getByTestId("agent-context-popover");
    await expect(panel).toContainText("68,000 of 200,000 tokens");
    await expect(panel).toContainText("34%");

    // The session fills more of the same window while the reader is looking at it.
    await publishAgentStreamFrame(RING_ID, contextFrame(3, 120_000, 200_000));
    await expect(ring).toContainText("60%");
    await expect(panel).toContainText("120,000 of 200,000 tokens");
    await expect(panel).toContainText("60%");
    expect(page.url()).toContain(livePath(RING_ID));
  } finally {
    await context.close();
  }
});

// R3. No ring at all where there is no share to draw: a host that reports a window of zero, and
// a session that has published no `context` frame. Each row then publishes a window the session
// really has, so the absence is read as the view's decision rather than as a view that draws no
// ring whatever it is told.
// SLOW(>=2s): two live views, each opened on its own session's replay and then waited on for a
// second frame to reach the open page.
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

      // The same view, the same page: a window above zero is a share, and the ring is drawn.
      await publishAgentStreamFrame(sessionID, contextFrame(seq, 68_000, 200_000));
      await expect(contextRing(page)).toContainText("34%");
    }
  } finally {
    await context.close();
  }
});

// R1 (INFRA-4325). A session that held a window and then has none - its host switched to a model
// that reports no window - sends `context-cleared`, and the ring goes: on the open page as the
// frame arrives, and again when the view rebuilds from a replay that holds the clearing after the
// reading. The rebuild's replay carries a turn the page has not shown yet, so the ring is read as
// absent only once the rebuilt transcript is on screen. A reading after that draws the ring again,
// so its absence is the view's decision rather than a view that has stopped drawing one.
// SLOW(>=2s): a live view opened on the session's replay, a live frame waited on, a rebuild
// through the page's resubscribe waited on, and a last frame waited on.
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

    // The session reports that it has no window now, while the reader is looking at it.
    await publishAgentStreamFrame(CLEARED_ID, clearedFrame(2));
    await expect(contextRing(page)).toHaveCount(0);
    await expect(footer).not.toContainText("%");

    // The page loses its subscription and rebuilds the whole transcript from the session's
    // replay, which holds the reading and, after it, the clearing.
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

    // A window the session really has, on the same page: the ring is drawn again.
    await publishAgentStreamFrame(CLEARED_ID, contextFrame(3, 68_000, 200_000));
    await expect(contextRing(page)).toContainText("34%");
  } finally {
    await context.close();
  }
});
// A ring with no reading is drawn only while its panel is open. The search bar opening over that
// panel closes it, and the ring goes with it, so the bar had no control to give the focus back to
// as it closed, and the focus fell to the page's body. It goes back to the row the ring stood in,
// which stays on screen and takes the focus: the ring's own place in the row holds nothing once
// the ring has gone, so a focus there would sit on nothing the reader can see.
// SLOW(>=2s): a live view opened on the session's replay, the panel opened, a clearing frame
// waited on, and the search bar opened and closed over it.
test("the search bar over the open panel of a ring with no reading gives the focus back to the ring's group as it closes", async ({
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
    // The row under the message box takes the focus, not the body, and it is on screen: it still
    // draws the delivery picker, where the ring's own place has no size left.
    const row = frontLiveView(page).getByTestId("agent-composer-footer");
    await expect(row).toBeFocused();
    await expect(row).toBeVisible();
  } finally {
    await context.close();
  }
});

// R3. At a phone width the facts under the message box wrap as groups and the ring does not
// move with them: it keeps the box's right edge, where a reader's thumb finds it, while the
// delivery mode, the machine and a long directory take the lines beside it. Nothing scrolls
// sideways: not the facts, not the page; the long directory shortens to an ellipsis inside its
// own line, with the whole path as its title.
// SLOW(>=2s): a live view opened on the session's replay at a phone width, then the row under
// the message box measured.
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
      // The parts the row draws: a group with nothing in it (the session's pickers, before it
      // reports them) draws no box, and a box at the page's corner says nothing about the row.
      const parts = [...row.querySelectorAll("[data-testid]")]
        .filter((part) => part.getClientRects().length > 0)
        .map((part) => part.getBoundingClientRect());
      return {
        clientWidth: row.clientWidth,
        inside: parts.every((part) => part.left >= box.left - 0.5 && part.right <= box.right + 0.5),
        scrollWidth: row.scrollWidth,
      };
    });
    // The facts hold more than one phone line, so they wrap rather than scroll, and every part
    // of them sits inside their own box.
    expect(layout.scrollWidth).toBeLessThanOrEqual(layout.clientWidth + 1);
    expect(layout.inside).toBe(true);
    // One line would be as tall as its tallest part, the delivery picker; the facts are taller.
    const [deliveryBox, factsBox] = [await delivery.boundingBox(), await facts.boundingBox()];
    expect(factsBox?.height ?? 0, "the facts wrapped onto a second line").toBeGreaterThan(
      (deliveryBox?.height ?? Number.POSITIVE_INFINITY) + 1
    );
    // The directory is cut to its line with an ellipsis, and its whole path is one hover away.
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
