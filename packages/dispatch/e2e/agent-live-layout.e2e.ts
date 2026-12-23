/** @stack real the header's pin is written to Dispatch and read back from its stored state, and
 *  every row opens on a view the relay builds from the session's replay */
import { type FakeSession, setLiveSessions } from "./agents";
import { getAgentStates, publishAgentStreamFrame } from "./api";
import { FRONT_LIVE_VIEW, frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

/**
 * Where the live view puts the session's facts and its controls (INFRA-812, R6; the browser
 * cases of the Verification document's k10, dispatch://INFRA-812/artifact/verification-md).
 *
 * The header carries the way back, the session's name with its running mark, the live state and
 * the pin, and nothing else: no picker, no machine, no directory and no paragraph of prose. One
 * row under the message box carries the rest - what a message is delivered as, where the session
 * runs, what it runs on, its model, its thinking level and how full its window is - on one line
 * at 1440 pixels, with a long directory the one part that shortens. The line under the box says
 * nothing until a press is refused, and at a phone width the row's facts wrap as groups beside a
 * ring that keeps the box's right edge.
 *
 * The frames are spelt here as the wire carries them, never imported from the SPA or the
 * contracts, so the file runs unchanged against the commit before the change and each row fails
 * there on its own assertion.
 */

/** The sessions these rows read, by id. Each is a UUID, which Dispatch's agent routes require,
 *  and each is this file's own. */
const HEADER_ID = "01a0e812-0a06-7000-8000-000000000001";
const ROW_ID = "01a0e812-0a06-7000-8000-000000000002";
const HINT_ID = "01a0e812-0a06-7000-8000-000000000003";
const PHONE_ID = "01a0e812-0a06-7000-8000-000000000005";

const MACHINE = "layout-host";

/** A directory no row of this page can show whole: it is what the row shortens, and what the
 *  header must not carry at all. */
const LONG_DIR =
  "/workspaces/legion/packages/dispatch/web/src/features/agent-view/under-the-message-box/the-long-way-round";

/** A live session for a row to open. `last_seen` is taken when the row seeds, never at this
 *  module's scope, which a worker evaluates once and every later spec of that worker ages. */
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

/** Everything this file's sessions report before a reader opens them, as the wire carries it:
 *  one settled turn, the model and thinking level the two pickers switch, the session's own
 *  commands - without which those settings are text rather than pickers, since the switch is a
 *  command the session runs - and how full its window is, which is the ring in the row. */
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

/** The one row under the message box. */
function footer(page: Page): Locator {
  return frontLiveView(page).getByTestId("agent-composer-footer");
}

/** The facts of that row, which wrap as groups at a phone width: the ring sits beside them, not
 *  in them. */
function facts(page: Page): Locator {
  return footer(page).getByTestId("agent-composer-facts");
}

interface Box {
  bottom: number;
  height: number;
  left: number;
  right: number;
  top: number;
}

/** One element's box on screen, rounded to whole pixels, once it shows. */
async function boxOf(locator: Locator): Promise<Box> {
  await expect(locator).toBeVisible();
  // The wait above drew the element, and a drawn element has a box, so the box is there.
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

/** Whether the element's own text is cut to fit the width it was given. */
function clipped(locator: Locator): Promise<boolean> {
  return locator.evaluate((element) => element.scrollWidth > element.clientWidth + 1);
}

// R6. The header is the way back, who this is, whether the conversation is live, and the pin -
// and nothing else. What the header carried before the change is read for by name: a picker, the
// machine, the directory, and the paragraph of prose that stood under it. The pin is the
// person's, so the press is read back from Dispatch's own answer rather than from the control
// alone.
// SLOW(>=2s): a live view opened on the session's replay, then a pin and an unpin each waited on
// until Dispatch answers.
test("the live view's header holds the back link, the name, the live state and a pin, and nothing else", async ({
  browser,
}) => {
  await setLiveSessions([session(HEADER_ID, "Planner")]);
  await publishAgentStreamFrame(HEADER_ID, replayOf(HEADER_ID), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(HEADER_ID));
    const head = frontLiveView(page).getByTestId("agent-view-header");
    await expect(head).toBeVisible();

    await expect(head.getByRole("link", { name: "← Agents" })).toHaveAttribute("href", "/agents");
    await expect(head.getByRole("heading", { level: 1 })).toHaveText("Planner");
    // The name carries the session's running mark, as every surface draws it.
    await expect(head.locator("[data-agent-name]")).toHaveAttribute("data-agent-state", "running");
    await expect(head.getByRole("img", { exact: true, name: "Running" })).toBeVisible();
    // Whether the conversation itself is reaching the page.
    await expect(head).toContainText("Live");

    // What the header carried before this change, now under the message box: the row there holds
    // all three, and the header holds none of them.
    await expect(head.getByRole("combobox")).toHaveCount(0);
    await expect(head.getByTestId("agent-footer-machine")).toHaveCount(0);
    await expect(head.getByTestId("agent-footer-dir")).toHaveCount(0);
    await expect(head).not.toContainText(MACHINE);
    await expect(head).not.toContainText("/workspaces/legion");
    await expect(footer(page).getByTestId("agent-footer-machine")).toHaveText(MACHINE);

    // No paragraph of the page's own prose stands under the header: the only paragraphs this
    // page has left are a failure's and a switch's, neither of which is on screen at rest.
    await expect(frontLiveView(page).getByTestId("agent-conversation").locator("> p")).toHaveCount(
      0
    );

    // The pin pins and unpins, and what it wrote is the person's own state, not this page's.
    await head.getByRole("button", { exact: true, name: "Pin Planner" }).click();
    const unpin = head.getByRole("button", { exact: true, name: "Unpin Planner" });
    await expect(unpin).toHaveAttribute("aria-pressed", "true");
    await expect
      .poll(async () => (await getAgentStates())[HEADER_ID]?.pinned_at !== undefined)
      .toBe(true);
    await unpin.click();
    await expect(head.getByRole("button", { exact: true, name: "Pin Planner" })).toHaveAttribute(
      "aria-pressed",
      "false"
    );
    await expect.poll(async () => (await getAgentStates())[HEADER_ID]?.pinned_at).toBeUndefined();
  } finally {
    await context.close();
  }
});

// One row under the message box holds its parts, and at a laptop width it is one line:
// every part of it shares that line, and the directory - the one part that stretches - is what
// gives way when there is not room for all of it. The box has that width with the activity pane
// closed: open, the pane takes 320 px of the view beside the box as well as the transcript (the
// row after this one reads the row there). The width is set here for every project, so this row
// reads the same claim wherever it runs and carries no phone tag.
// SLOW(>=2s): a live view opened on the session's replay, then every part of the row measured
// on screen.
test("the row under the message box holds the facts and the controls on one line at 1440, shortening the directory first", async ({
  browser,
}) => {
  await setLiveSessions([session(ROW_ID, "Builder")]);
  await publishAgentStreamFrame(ROW_ID, replayOf(ROW_ID), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(livePath(ROW_ID));
    const row = footer(page);
    await expect(row).toBeVisible();
    await frontLiveView(page).getByRole("button", { name: "Close the activity pane" }).click();
    await expect(frontLiveView(page).getByTestId("agent-activity-pane")).toHaveCount(0);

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
    // The ring sits beside the facts, not inside them, so it keeps the box's right edge at every
    // width (the phone row below reads that).
    await expect(facts(page).getByTestId("agent-context-ring")).toHaveCount(0);

    // One line: every part overlaps every other vertically, so none of them wrapped under
    // another, and the row is no taller than its tallest part.
    const boxes = await Promise.all(Object.values(parts).map(boxOf));
    const top = Math.max(...boxes.map((box) => box.top));
    const bottom = Math.min(...boxes.map((box) => box.bottom));
    expect(bottom, `the row wrapped: ${JSON.stringify(boxes)}`).toBeGreaterThan(top);
    const rowBox = await boxOf(row);
    expect(rowBox.height).toBeLessThanOrEqual(Math.max(...boxes.map((box) => box.height)) + 2);

    // The directory is the one part that gives way: its text is cut to the width the rest of the
    // line left it, with the whole path one hover away, and nothing else on the row is cut.
    const dirText = parts.dir.locator("span").first();
    expect(await clipped(dirText)).toBe(true);
    await expect(dirText).toHaveAttribute("title", LONG_DIR);
    for (const part of [parts.machine, parts.delivery, parts.model, parts.thinking]) {
      expect(await clipped(part), `${await part.getAttribute("data-testid")} was cut`).toBe(false);
    }
  } finally {
    await context.close();
  }
});

// Beside the open activity pane the box is narrower than a laptop's, and the row may need two
// lines: the directory still gives way first, every other part keeps its whole words, and a part
// wraps only with the whole group it belongs to (the machine with its directory, the model with
// its thinking), never one of a group's parts alone.
// SLOW(>=2s): a live view opened on the session's replay, then every part of the row measured
// on screen beside the pane.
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

// R6. The line under the box is the Send control's own words and nothing else: empty while
// nobody has pressed anything, and the reason once a press was refused, which Send still names
// as its description for a reader who cannot see the line. How to send is no longer printed
// there: the help page explains it.
// SLOW(>=2s): a live view opened on the session's replay before the box is pressed and read.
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
    // `toBeVisible` passes for a 1 px line, so the height is the check that a reader sees it.
    expect((await hint.boundingBox())?.height ?? 0).toBeGreaterThan(8);

    // Typing takes the refusal away again, and the line goes back to saying nothing.
    await composer.locator("textarea").fill("status?");
    await expect(hint).toHaveText("");
  } finally {
    await context.close();
  }
});

// R6. At a phone width the facts are wider than one line of the row, so they wrap as groups
// beside the ring, which keeps the box's right edge where a reader's thumb finds it. Nothing
// scrolls sideways: not the facts, not the page.
// SLOW(>=2s): a live view opened on the session's replay at a phone width, then the row's parts
// measured.
test("at a phone width the facts wrap beside a ring that keeps the right edge @phone @phone-only", async ({
  browser,
}) => {
  await setLiveSessions([session(PHONE_ID, "Pocket")]);
  await publishAgentStreamFrame(PHONE_ID, replayOf(PHONE_ID), "replay");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(livePath(PHONE_ID));
    const row = footer(page);
    await expect(row).toBeVisible();
    const wrapped = facts(page);
    const ring = row.getByTestId("agent-context-ring");

    // The facts take more than one line and are cut nowhere: none of them scrolls the row.
    expect(await clipped(wrapped)).toBe(false);
    // One line would be as tall as its tallest part, the delivery picker; the facts are taller.
    const delivery = await boxOf(row.getByTestId("agent-delivery-picker"));
    const factsBox = await boxOf(wrapped);
    expect(factsBox.height, "the facts wrapped onto a second line").toBeGreaterThan(
      delivery.height + 1
    );
    const rowBox = await boxOf(row);
    const drawn = await boxOf(ring);
    expect(drawn.right).toBeLessThanOrEqual(rowBox.right);
    expect(drawn.left).toBeGreaterThanOrEqual(factsBox.right);
    await assertPageFits(page);
  } finally {
    await context.close();
  }
});

/*
 * Where a reader stays as the thread changes width: the activity pane closed and opened, and a
 * window resize that takes the view across the width the pane needs (768 px). The block at the
 * reading line, a third of the way down the thread's scroller - a paragraph, a list item, a code
 * block or a held reasoning part, else the turn - keeps its top within one of its own lines of
 * where it stood, and a reader at the live end stays there. Every top is read against the
 * thread's own top, in painted frames, once it has stood still for three of them.
 */

const INSIDE_ID = "01a0e812-0a06-7000-8000-000000000006";
const BETWEEN_ID = "01a0e812-0a06-7000-8000-000000000007";
const LIVE_END_ID = "01a0e812-0a06-7000-8000-000000000008";
const SWITCH_ID = "01a0e812-0a06-7000-8000-000000000009";
const HELD_ID = "01a0e812-0a06-7000-8000-00000000000a";

/** The paragraphs of a turn's reasoning, each long enough that the column the closed pane leaves
 *  draws it on fewer lines, and each starting with words of its own that name it. */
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

/** The ids of one exchange's two turns: the person's question and the session's answer to it. */
interface Exchange {
  readonly answer: string;
  readonly question: string;
}

/** Publishes the session's replay of `count` exchanges, each a person's question and then the
 *  session's turn of reasoning and answer, as the wire carries them. */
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

/** Opens the live view at 1440 by 900 with the activity pane open beside the thread, once the
 *  newest turn is drawn in the fonts it is read in, with every reasoning part open. */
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

/** A block of turn `turn`: the one whose text starts with `text`, or the turn itself where `text`
 *  is null. Its words name it again in a thread the view has drawn anew. */
interface BlockName {
  readonly text: string | null;
  readonly turn: string;
}

interface BlockReading extends BlockName {
  /** Whether the block is a held reasoning part's. */
  readonly held: boolean;
  readonly height: number;
  /** The block's own computed line height: how far it may move. */
  readonly lineHeight: number;
  /** The block's top below the thread's top. */
  readonly top: number;
  /** The thread's width inside its scroller. */
  readonly width: number;
}

/** Reads the block at the thread's reading line, or the block `name` names wherever it stands, in
 *  painted frames until it has stood still for three of them. Each frame reads the thread the
 *  front view draws in it, so a scroller the view mounts again is read as well. */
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

/** Scrolls the thread, as jumps of the reader's own, so that the block `name` names stands a few
 *  pixels above the reading line, and reads the block at the reading line then. The band may hold
 *  the turn's reasoning far from where the view opened: unless the row reads a held part, a first
 *  jump brings the turn on screen and waits for its parts to format. */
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

/** Holds a block the reader was reading to the top it stood at, within one of its own lines. */
function expectKept(before: BlockReading, after: BlockReading, when: string): void {
  expect
    .soft(
      Math.abs(after.top - before.top),
      `${when}: the block at the reading line stood ${before.top.toFixed(1)} px under the thread's top in a thread ${before.width} px wide, and stands ${after.top.toFixed(1)} px under it in one ${after.width} px wide; its line is ${before.lineHeight} px`
    )
    .toBeLessThanOrEqual(before.lineHeight);
}

/** How far short of the live end the thread stands, read in painted frames until it has stood
 *  still for three of them: its transcript's height less the scroller's, less its scroll. */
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

// A reader inside a long turn: the paragraph of its reasoning at the reading line has paragraphs
// of the same turn above it, which the column the closed pane leaves (807 px where it was 471)
// draws on fewer lines, and the turn's top is above the thread's top.
// @webkit: the engine's layout of a width change and the frames its resize observations and
// scroll events arrive in, which decide whether the view's hold runs before the reader's line
// has moved.
// SLOW(>=2s): a live view opened on a replay of nine long exchanges, then two presses, each read
// until the thread stands still.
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

// A reader between two turns: the person's row at the reading line comes after a long turn of
// the session's whose top is above the thread's top, and which the wider column draws hundreds of
// pixels shorter.
// @webkit: the engine's layout of a width change and the frames its resize observations and
// scroll events arrive in, which decide whether the view's hold runs before the reader's line
// has moved.
// SLOW(>=2s): a live view opened on a replay of nine long exchanges, then two presses, each read
// until the thread stands still.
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

// A reader at the live end stays there however the thread's width changes: the hold that keeps a
// reader's line is for a reader away from the live end.
// @webkit: the engine's layout of a width change and the frames its resize observations and
// scroll events arrive in, which decide whether the view's hold runs before the reader's line
// has moved.
// SLOW(>=2s): a live view opened on a replay of nine long exchanges, then two presses, each read
// until the thread stands still.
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

// The window narrows until the view is below the 768 px the pane needs, and widens again. The
// thread changes width twice each way: with the window, and again a frame later, as the view
// takes the pane away or draws it back. The block is named by its words, so a scroller the
// switch mounts again is read as well.
// @webkit: the engine's layout of a width change and the frames its resize observations and
// scroll events arrive in, which decide whether the view's hold runs before the reader's line
// has moved.
// SLOW(>=2s): a live view opened on a replay of nine long exchanges, then two window resizes,
// each read until the thread stands still.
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

// The band holds a reasoning part far from the reader as a block of fixed height
// (`data-markdown-held`). A turn far from the live end opens in its held form, so the row first
// brings the turn on screen, where it is drawn in full and stays full, and goes back to the live
// end, where the band holds its part again at its drawn height. A jump puts the part at the
// reading line, and the band's reports are held from before the jump, as in the frames before it
// reports, so the part is still held as the pane closes and opens: the long turn above it draws
// shorter in the wider column, its own held block takes the height of the wider column's
// estimate, and it stays held, at its place, and back at its first height once the pane is open
// again.
// @webkit: the engine's layout of a width change and the frames its resize observations and
// scroll events arrive in, which decide whether the view's hold runs before the reader's line
// has moved.
// SLOW(>=2s): a live view opened on a replay of thirty long exchanges, a jump to a turn and back
// to the live end, then two presses, each read until the thread stands still.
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
