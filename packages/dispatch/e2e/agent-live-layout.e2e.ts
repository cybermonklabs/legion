/** @stack real the live agent composer displays the refusal from a Send press. */
import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { FRONT_LIVE_VIEW, frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const ROW_ID = "01a0e812-0a06-7000-8000-000000000002";
const HINT_ID = "01a0e812-0a06-7000-8000-000000000003";

const MACHINE = "layout-host";

const LONG_DIR =
  "/workspaces/legion/packages/dispatch/web/src/features/agent-view/under-the-message-box/the-long-way-round";

function session(sessionID: string, title: string): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: LONG_DIR,
    last_seen: Date.now() - 5_000,
    machine_id: MACHINE,
    roles: [],
    session_id: sessionID,
    title,
  };
}

function replayOf(sessionID: string): Record<string, unknown> {
  return {
    frames: [
      {
        kind: "message",
        message: {
          at: 1_000,
          id: "m1",
          parts: [{ text: "Reading the release notes.", type: "text" }],
          role: "assistant",
          streaming: false,
        },
        seq: 1,
        v: 1,
      },
      {
        kind: "settings",
        model: "anthropic/model-a",
        models: ["anthropic/model-a", "anthropic/model-b"],
        reported: true,
        seq: 2,
        thinking: { level: "medium", levels: ["low", "medium", "high"] },
        v: 1,
      },
      {
        commands: [
          { description: "Switch the session's model", name: "model", source: "builtin" },
          { description: "Set the thinking level", name: "effort", source: "builtin" },
        ],
        kind: "commands",
        seq: 3,
        v: 1,
      },
      { contextWindow: 200_000, kind: "context", seq: 4, tokens: 68_000, v: 1 },
    ],
    session_id: sessionID,
    v: 1,
  };
}

function livePath(sessionID: string): string {
  return `/agents/${sessionID}/live`;
}

function footer(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-composer-footer");
}

interface Box {
  bottom: number;
  height: number;
  left: number;
  right: number;
  top: number;
}

async function boxOf(locator: Locator): Promise<Box> {
  await expect(locator).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error("the element is not laid out");
  return {
    bottom: Math.round(box.y + box.height),
    height: Math.round(box.height),
    left: Math.round(box.x),
    right: Math.round(box.x + box.width),
    top: Math.round(box.y),
  };
}

function clipped(locator: Locator): Promise<boolean> {
  return locator.evaluate((element) => element.scrollWidth > element.clientWidth + 1);
}

// SLOW(>=2s): a live view opened on the session's replay, then every part of the row measured
test("beside the activity pane at 1440, the row under the message box shortens the directory first and wraps only whole groups", async ({
  browser,
}) => {
  await setLiveSessions([session(ROW_ID, "Builder")]);
  await publishAgentStreamFrame(ROW_ID, replayOf(ROW_ID), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(livePath(ROW_ID));
    await expect(frontLiveView(page).getByTestId("agent-activity-pane")).toBeVisible();
    const row = footer(page);
    const parts = {
      delivery: row.getByTestId("agent-delivery-picker"),
      dir: row.getByTestId("agent-footer-dir"),
      machine: row.getByTestId("agent-footer-machine"),
      model: row.getByTestId("agent-model-picker"),
      ring: row.getByTestId("agent-context-ring"),
      thinking: row.getByTestId("agent-thinking-picker"),
    };
    for (const part of Object.values(parts)) {
      await expect(part).toBeVisible();
    }

    const sameLine = (a: Box, b: Box) => Math.min(a.bottom, b.bottom) > Math.max(a.top, b.top);
    const [machine, dir, model, thinking] = await Promise.all(
      [parts.machine, parts.dir, parts.model, parts.thinking].map(boxOf)
    );
    expect(sameLine(machine, dir), "the machine and its directory split across lines").toBe(true);
    expect(sameLine(model, thinking), "the model and its thinking split across lines").toBe(true);

    const dirText = parts.dir.locator("span").first();
    expect(await clipped(dirText)).toBe(true);
    await expect(dirText).toHaveAttribute("title", LONG_DIR);
    for (const part of [parts.machine, parts.delivery, parts.model, parts.thinking]) {
      expect(await clipped(part), `${await part.getAttribute("data-testid")} was cut`).toBe(false);
    }
    const rowBox = await boxOf(row);
    const paneBox = await boxOf(frontLiveView(page).getByTestId("agent-activity-pane"));
    expect(rowBox.right, "the row runs under the pane").toBeLessThanOrEqual(paneBox.left);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on the session's replay before the box is pressed and read.
// If this test fails because it is brittle, delete it.
test("the line under the box reads nothing at rest and carries a refused press's reason", async ({
  browser,
}) => {
  await setLiveSessions([session(HINT_ID, "Scribe")]);
  await publishAgentStreamFrame(HINT_ID, replayOf(HINT_ID), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(HINT_ID));
    const composer = frontLiveView(page).getByTestId("agent-composer");
    const hint = composer.getByTestId("agent-composer-hint");
    const send = composer.getByRole("button", { exact: true, name: "Send" });
    await expect(send).toBeVisible();
    await expect(hint).toHaveText("");
    await expect(hint).not.toContainText("Enter");

    await send.click({ force: true });
    await expect(hint).toHaveText("Type a message first.");
    await expect(send).toHaveAccessibleDescription("Type a message first.");
    expect((await hint.boundingBox())?.height ?? 0).toBeGreaterThan(8);

    await composer.locator("textarea").fill("status?");
    await expect(hint).toHaveText("");
  } finally {
    await context.close();
  }
});
const INSIDE_ID = "01a0e812-0a06-7000-8000-000000000006";
const BETWEEN_ID = "01a0e812-0a06-7000-8000-000000000007";
const LIVE_END_ID = "01a0e812-0a06-7000-8000-000000000008";
const SWITCH_ID = "01a0e812-0a06-7000-8000-000000000009";
const HELD_ID = "01a0e812-0a06-7000-8000-00000000000a";

function reasoningOfTurn(turn: number): string[] {
  return Array.from(
    { length: 8 },
    (_, step) =>
      `Turn ${turn}, step ${step + 1}: the upload worker retried the batch after the gateway closed its socket, so I compare the backoff it waited with the timeout the client sets, and read the counters the run logged between the two attempts before I change either value.`
  );
}

function answerOfTurn(turn: number): string[] {
  return Array.from(
    { length: 3 },
    (_, part) =>
      `Turn ${turn}, answer ${part + 1}: raise the client's timeout above the longest backoff the worker waits, and keep the retry counter, which shows the gateway closing the socket rather than the upload running slow.`
  );
}

function questionOfTurn(turn: number): string {
  return `Question ${turn}: why did run ${turn} take longer than the run before it, and which of the two timeouts should change first?`;
}

interface Exchange {
  readonly answer: string;
  readonly question: string;
}

async function seedExchanges(sessionID: string, title: string, count: number): Promise<Exchange[]> {
  const at = Date.parse("2026-12-22T09:00:00Z");
  const exchanges = Array.from({ length: count }, (_, turn) => ({
    answer: `a${at + turn * 60_000 + 30_000}`,
    question: `u${at + turn * 60_000}`,
  }));
  const frames = exchanges.flatMap(({ answer, question }, turn) => [
    {
      kind: "message",
      message: {
        at: at + turn * 60_000,
        id: question,
        parts: [{ text: questionOfTurn(turn), type: "text" }],
        role: "user",
        streaming: false,
      },
      seq: 2 * turn + 1,
      v: 1,
    },
    {
      kind: "message",
      message: {
        at: at + turn * 60_000 + 30_000,
        id: answer,
        parts: [
          { text: reasoningOfTurn(turn).join("\n\n"), type: "reasoning" },
          { text: answerOfTurn(turn).join("\n\n"), type: "text" },
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 2 * turn + 2,
      v: 1,
    },
  ]);
  await setLiveSessions([session(sessionID, title)]);
  await publishAgentStreamFrame(sessionID, { frames, session_id: sessionID, v: 1 }, "replay");
  return exchanges;
}

async function openBesidePane(page: Page, sessionID: string, newest: string): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(livePath(sessionID));
  const view = frontLiveView(page);
  await expect(view.locator(`[data-message-id="${newest}"]`)).toBeVisible();
  await expect(view.getByTestId("agent-activity-pane")).toBeVisible();
  await page.evaluate(async () => {
    await document.fonts.ready;
  });
  for (const toggle of await view.getByTestId("agent-reasoning-toggle").all()) {
    if ((await toggle.getAttribute("aria-expanded")) !== "true") await toggle.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
  }
}

async function closePane(page: Page): Promise<void> {
  const view = frontLiveView(page);
  await view.getByRole("button", { exact: true, name: "Close the activity pane" }).click();
  await expect(view.getByTestId("agent-activity-pane")).toHaveCount(0);
}

async function openPane(page: Page): Promise<void> {
  const view = frontLiveView(page);
  await view.getByRole("button", { exact: true, name: "Open the activity pane" }).click();
  await expect(view.getByTestId("agent-activity-pane")).toBeVisible();
}

interface BlockName {
  readonly text: string | null;
  readonly turn: string;
}

interface BlockReading extends BlockName {
  readonly held: boolean;
  readonly height: number;
  readonly lineHeight: number;
  readonly top: number;
  readonly width: number;
}

function readBlock(page: Page, name: BlockName | null): Promise<BlockReading> {
  return page.evaluate(
    ([front, named]) => {
      const { promise, reject, resolve } = Promise.withResolvers<BlockReading>();
      const blocks = "p, li, pre, [data-markdown-held]";
      const read = (): BlockReading | null => {
        const thread = document.querySelector<HTMLElement>(`${front} [data-testid="agent-thread"]`);
        if (thread === null) return null;
        const box = thread.getBoundingClientRect();
        let turn: Element | null = null;
        let block: Element | null = null;
        if (named === null) {
          const x = box.left + box.width / 2;
          const line = box.top + thread.clientHeight / 3;
          for (let y = line; block === null && y < line + thread.clientHeight / 6; y += 4) {
            const at = document.elementFromPoint(x, y);
            turn = at?.closest("[data-message-id]") ?? null;
            if (at === null || turn === null || !thread.contains(turn)) continue;
            const inner = at.closest(blocks);
            block = inner !== null && turn.contains(inner) ? inner : turn;
          }
        } else {
          turn =
            [...thread.querySelectorAll("[data-message-id]")].find(
              (each) => each.getAttribute("data-message-id") === named.turn
            ) ?? null;
          const words = named.text;
          block =
            turn === null || words === null
              ? turn
              : ([...turn.querySelectorAll(blocks)].find((each) =>
                  (each.textContent ?? "").startsWith(words)
                ) ?? null);
        }
        if (turn === null || block === null) return null;
        const style = getComputedStyle(block);
        const lineHeight = Number.parseFloat(style.lineHeight);
        const rect = block.getBoundingClientRect();
        return {
          held: block.hasAttribute("data-markdown-held"),
          height: rect.height,
          lineHeight: Number.isNaN(lineHeight)
            ? Number.parseFloat(style.fontSize) * 1.2
            : lineHeight,
          text: block === turn ? null : (block.textContent ?? "").slice(0, 40),
          top: rect.top - box.top,
          turn: turn.getAttribute("data-message-id") ?? "",
          width: thread.clientWidth,
        };
      };
      let last = "";
      let still = 0;
      let frames = 0;
      const frame = () => {
        const now = read();
        const seen = now === null ? "" : `${now.turn}|${now.text}|${now.top.toFixed(1)}`;
        still = seen !== "" && seen === last ? still + 1 : 0;
        last = seen;
        frames += 1;
        if (now !== null && still >= 3) resolve(now);
        else if (frames >= 300) reject(new Error(`the block did not stand still: ${seen}`));
        else requestAnimationFrame(frame);
      };
      requestAnimationFrame(frame);
      return promise;
    },
    [FRONT_LIVE_VIEW, name] as const
  );
}

async function readAt(page: Page, name: BlockName, held = false): Promise<BlockReading> {
  const thread = frontLiveView(page).getByTestId("agent-thread");
  if (!held) {
    const turn = thread.locator(`[data-message-id="${name.turn}"]`);
    await turn.evaluate((element) => element.scrollIntoView({ block: "start" }));
    await expect(turn.locator("[data-markdown-pending]")).toHaveCount(0);
  }
  const found = await readBlock(page, name);
  await thread.evaluate((element, top) => {
    element.scrollTop += top - (element.clientHeight / 3 - 6);
  }, found.top);
  const reading = await readBlock(page, null);
  expect(reading.turn, "the turn the row scrolled to is at the reading line").toBe(name.turn);
  return reading;
}

function expectKept(before: BlockReading, after: BlockReading, when: string): void {
  expect
    .soft(
      Math.abs(after.top - before.top),
      `${when}: the block at the reading line stood ${before.top.toFixed(1)} px under the thread's top in a thread ${before.width} px wide, and stands ${after.top.toFixed(1)} px under it in one ${after.width} px wide; its line is ${before.lineHeight} px`
    )
    .toBeLessThanOrEqual(before.lineHeight);
}

function shortOfLiveEnd(page: Page): Promise<number> {
  return page.evaluate((front) => {
    const { promise, resolve } = Promise.withResolvers<number>();
    let last = Number.NaN;
    let still = 0;
    const frame = () => {
      const thread = document.querySelector<HTMLElement>(`${front} [data-testid="agent-thread"]`);
      const content = thread?.firstElementChild;
      const end =
        thread == null || content == null
          ? Number.NaN
          : content.getBoundingClientRect().height - thread.getBoundingClientRect().height;
      const short = thread == null ? Number.NaN : Math.max(0, end - thread.scrollTop);
      still = Math.abs(short - last) < 0.5 ? still + 1 : 0;
      last = short;
      if (still >= 3) resolve(short);
      else requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
    return promise;
  }, FRONT_LIVE_VIEW);
}

// SLOW(>=2s): a live view opened on a replay of nine long exchanges, then two presses, each read
test("closing and opening the activity pane keeps the reasoning paragraph at the reading line of a reader inside a turn where it stood @webkit", async ({
  browser,
}) => {
  const exchanges = await seedExchanges(INSIDE_ID, "Reader inside a turn", 9);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await openBesidePane(page, INSIDE_ID, exchanges[8].answer);
    const paragraph = reasoningOfTurn(4)[5];
    const before = await readAt(page, { text: paragraph, turn: exchanges[4].answer });
    expect(before.text, "the reasoning paragraph is at the reading line").toBe(
      paragraph.slice(0, 40)
    );
    await closePane(page);
    const closed = await readBlock(page, before);
    expect(closed.width, "closing the pane widened the thread").toBeGreaterThan(before.width + 200);
    expectKept(before, closed, "after the pane closed");
    await openPane(page);
    expectKept(before, await readBlock(page, before), "after the pane opened again");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on a replay of nine long exchanges, then two presses, each read
test("closing and opening the activity pane keeps the person's row at the reading line of a reader between turns where it stood @webkit", async ({
  browser,
}) => {
  const exchanges = await seedExchanges(BETWEEN_ID, "Reader between turns", 9);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await openBesidePane(page, BETWEEN_ID, exchanges[8].answer);
    const before = await readAt(page, { text: questionOfTurn(5), turn: exchanges[5].question });
    await closePane(page);
    const closed = await readBlock(page, before);
    expect(closed.width, "closing the pane widened the thread").toBeGreaterThan(before.width + 200);
    expectKept(before, closed, "after the pane closed");
    await openPane(page);
    expectKept(before, await readBlock(page, before), "after the pane opened again");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on a replay of nine long exchanges, then two presses, each read
test("closing and opening the activity pane keeps a reader at the live end there @webkit", async ({
  browser,
}) => {
  const exchanges = await seedExchanges(LIVE_END_ID, "Reader at the live end", 9);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await openBesidePane(page, LIVE_END_ID, exchanges[8].answer);
    const view = frontLiveView(page);
    expect(await shortOfLiveEnd(page), "the view opened at the live end").toBeLessThanOrEqual(1);
    await closePane(page);
    expect
      .soft(await shortOfLiveEnd(page), "px short of the live end after the pane closed")
      .toBeLessThanOrEqual(1);
    await expect.soft(view.getByTestId("jump-to-latest")).toHaveCount(0);
    await openPane(page);
    expect
      .soft(await shortOfLiveEnd(page), "px short of the live end after the pane opened again")
      .toBeLessThanOrEqual(1);
    await expect.soft(view.getByTestId("jump-to-latest")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on a replay of nine long exchanges, then two window resizes,
test("a window resize that takes the live view across 768 px keeps the reasoning paragraph at the reading line of a reader inside a turn where it stood @webkit", async ({
  browser,
}) => {
  const exchanges = await seedExchanges(SWITCH_ID, "Reader across the switch", 9);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await openBesidePane(page, SWITCH_ID, exchanges[8].answer);
    const view = frontLiveView(page);
    const paragraph = reasoningOfTurn(4)[5];
    const before = await readAt(page, { text: paragraph, turn: exchanges[4].answer });
    expect(before.text, "the reasoning paragraph is at the reading line").toBe(
      paragraph.slice(0, 40)
    );
    const viewWidth = await view
      .getByTestId("agent-conversation")
      .evaluate((element) => element.getBoundingClientRect().width);
    expect(viewWidth, "at 1440 the view is wide enough for the pane").toBeGreaterThanOrEqual(768);
    const narrow = 1440 - Math.ceil(viewWidth - 768) - 48;
    await page.setViewportSize({ height: 900, width: narrow });
    await expect(view.getByTestId("agent-activity-pane")).toHaveCount(0);
    expectKept(before, await readBlock(page, before), `with the window ${narrow} px wide`);
    await page.setViewportSize({ height: 900, width: 1440 });
    await expect(view.getByTestId("agent-activity-pane")).toBeVisible();
    expectKept(before, await readBlock(page, before), "with the window 1440 px wide again");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a live view opened on a replay of thirty long exchanges, a jump to a turn and back
test("closing and opening the activity pane keeps a held reasoning part at the reading line held, and where it stood @webkit", async ({
  browser,
}) => {
  const exchanges = await seedExchanges(HELD_ID, "Reader at a held part", 30);
  const context = await asUser(browser, "alice");
  await context.addInitScript(() => {
    const shown = window as Window & { __bandHeld?: boolean };
    const Observer = window.IntersectionObserver;
    window.IntersectionObserver = class extends Observer {
      constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
        super((entries, observer) => {
          if (shown.__bandHeld !== true) callback(entries, observer);
        }, options);
      }
    };
  });
  const page = await context.newPage();
  try {
    await openBesidePane(page, HELD_ID, exchanges[29].answer);
    const name = { text: reasoningOfTurn(5)[0], turn: exchanges[5].answer };
    const thread = frontLiveView(page).getByTestId("agent-thread");
    const turn = thread.locator(`[data-message-id="${name.turn}"]`);
    await turn.evaluate((element) => element.scrollIntoView({ block: "start" }));
    await expect(turn, "the turn on screen is drawn in full").not.toHaveAttribute("data-turn-held");
    await expect(turn.locator("[data-markdown-pending]")).toHaveCount(0);
    await thread.evaluate((element) => {
      element.scrollTop = element.scrollHeight;
    });
    await expect(
      turn.locator("[data-markdown-held]"),
      "the band holds the part far above the live end"
    ).toHaveCount(1);
    await expect(turn, "the turn stays full far from the reader").not.toHaveAttribute(
      "data-turn-held"
    );
    await page.evaluate(() => {
      (window as Window & { __bandHeld?: boolean }).__bandHeld = true;
    });
    const before = await readAt(page, name, true);
    expect(before.held, "the block at the reading line is the held part").toBe(true);
    await closePane(page);
    const closed = await readBlock(page, before);
    expect(closed.width, "closing the pane widened the thread").toBeGreaterThan(before.width + 200);
    expect.soft(closed.held, "the part is still held with the pane closed").toBe(true);
    expectKept(before, closed, "after the pane closed");
    await openPane(page);
    const opened = await readBlock(page, before);
    expect.soft(opened.held, "the part is still held with the pane open again").toBe(true);
    expect
      .soft(opened.height, "the held part is back at its height in the first column")
      .toBeCloseTo(before.height, 0);
    expectKept(before, opened, "after the pane opened again");
  } finally {
    await context.close();
  }
});
