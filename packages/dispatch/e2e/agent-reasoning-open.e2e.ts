/** A turn's reasoning in the live view of an Oh My Pi, a Claude Code and a Codex session: open
 *  with no press wherever a reader meets it, and folded only by the reader's own press, which
 *  holds while the page stays open.
 *  @stack real each row streams a session's turns to an open live view over the relay, rebuilds
 *  the view through a dropped subscription, reloads the page onto the session's replay and reads
 *  pages of earlier turns through the history route */
import { readFileSync } from "node:fs";
import {
  AGENT_STREAM_TRANSCRIPT_SEQ,
  type AgentStreamFrame,
  type AgentStreamPart,
} from "@legion/contracts";
import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  publishAgentStreamFrame,
  publishAgentStreamHistory,
  rebuildThroughResubscribe,
} from "./api";
import { frontLiveView } from "./live-views";
import { expect, type Locator, type Page, test } from "./test";

type MessageFrame = Extract<AgentStreamFrame, { kind: "message" }>;

/** A session of one runtime and four of its messages, in order: `prompt`, with no reasoning;
 *  `settled`, finished with its reasoning before the view first draws it; `next`, a later turn;
 *  and `after`, with no reasoning. `next.streaming` is the frame the host publishes while `next`'s
 *  reasoning streams; the Codex host has none, since it publishes each row finished
 *  (`packages/claude-envoy/src/codex/codex-agent-stream.ts`). */
interface ReasoningSession {
  readonly runtime: string;
  readonly session: FakeSession;
  readonly prompt: MessageFrame;
  readonly settled: MessageFrame;
  readonly next: { readonly done: MessageFrame; readonly streaming?: MessageFrame };
  readonly after: MessageFrame;
}

function sessionOf(runtime: string, id: string): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/${runtime.toLowerCase().replaceAll(" ", "-")}`,
    machine_id: "reasoning-host",
    roles: [],
    session_id: id,
    title: runtime,
  };
}

function messageFrame(
  seq: number,
  role: "assistant" | "user",
  id: string,
  at: number,
  parts: AgentStreamPart[],
  streaming = false
): MessageFrame {
  return { kind: "message", message: { at, id, parts, role, streaming }, seq, v: 1 };
}

// No recording of an Oh My Pi session with a reasoning part is in the repository, so its messages
// are written here as its host publishes them: it names a message by its role's letter and its
// time (`packages/pi-shared/src/agent-stream.ts`), and publishes an assistant turn again as it
// streams, then once settled.
const PI_AT = Date.parse("2026-12-16T10:00:00Z");
const PI: ReasoningSession = {
  after: messageFrame(5, "assistant", `a${PI_AT + 120_000}`, PI_AT + 120_000, [
    { text: "The migration ran cleanly.", type: "text" },
  ]),
  next: {
    done: messageFrame(4, "assistant", `a${PI_AT + 60_000}`, PI_AT + 60_000, [
      { text: "The new column defaults to null, so no backfill is needed.", type: "reasoning" },
      { text: "It needs no backfill.", type: "text" },
    ]),
    streaming: messageFrame(
      3,
      "assistant",
      `a${PI_AT + 60_000}`,
      PI_AT + 60_000,
      [{ text: "The new column defaults to null", type: "reasoning" }],
      true
    ),
  },
  prompt: messageFrame(1, "user", `u${PI_AT - 30_000}`, PI_AT - 30_000, [
    { text: "Is the migration safe to run?", type: "text" },
  ]),
  runtime: "Oh My Pi",
  session: sessionOf("Oh My Pi", "01a0e0c1-0000-7000-8000-0000000a0e01"),
  settled: messageFrame(2, "assistant", `a${PI_AT}`, PI_AT, [
    {
      text: "The migration only adds a column, so readers of the old schema still work.",
      type: "reasoning",
    },
    { text: "The migration is safe to run.", type: "text" },
  ]),
};

/** The frames claude-envoy's host published live for a recorded Claude Code turn of two steps,
 *  each with its thinking summarized (`packages/claude-envoy/tests/fixtures/`: the recording
 *  `claude-2.1.310-thinking-summaries.json` and its frames `claude/thinking-summaries.frames.json`,
 *  which `claude-thinking-frames.test.ts` there holds the host to). */
const CLAUDE_FRAMES: readonly AgentStreamFrame[] = (
  JSON.parse(
    readFileSync(
      new URL(
        "../../claude-envoy/tests/fixtures/claude/thinking-summaries.frames.json",
        import.meta.url
      ),
      "utf8"
    )
  ) as { live: AgentStreamFrame[] }
).live;

/** The last frame the host published of message `id`, while it streamed or once it was settled. */
function claudeMessage(id: string, streaming: boolean): MessageFrame {
  const frame = [...CLAUDE_FRAMES]
    .reverse()
    .find(
      (each) =>
        each.kind === "message" && each.message.id === id && each.message.streaming === streaming
    );
  if (frame?.kind !== "message") throw new Error(`the Claude Code frames hold no message ${id}`);
  return frame;
}

const CLAUDE_TURN = "a:a5d64e4b-408e-48cd-a811-75b0d12dbeab";
const CLAUDE_DONE = claudeMessage(`${CLAUDE_TURN}:1`, false);
const CLAUDE: ReasoningSession = {
  // The recorded turn ends with its second step, so a later step with no reasoning is written in
  // the host's form (`claudeStepStreamId`, `packages/claude-envoy/src/agent-stream-claude.ts`).
  after: messageFrame(
    CLAUDE_DONE.seq + 1,
    "assistant",
    `${CLAUDE_TURN}:2`,
    CLAUDE_DONE.message.at + 60_000,
    [{ text: "Nothing else to check.", type: "text" }]
  ),
  next: { done: CLAUDE_DONE, streaming: claudeMessage(`${CLAUDE_TURN}:1`, true) },
  prompt: claudeMessage("u:420061e5-7f5f-42c7-b5a3-b73bee642570", false),
  runtime: "Claude Code",
  session: sessionOf("Claude Code", "01a0e0c1-0000-7000-8000-0000000a0e02"),
  settled: claudeMessage(`${CLAUDE_TURN}:0`, false),
};

/** The frames a Codex host published for a rollout that holds one entry of each kind it reads,
 *  a reasoning summary among them (`packages/claude-envoy/tests/fixtures/codex/`: the rollout
 *  `rollout-kinds.jsonl` and its frames `conversation-kinds.frames.json`, which
 *  `codex-conversation-kinds.test.ts` there holds the host to). */
const CODEX_FRAMES: readonly AgentStreamFrame[] = JSON.parse(
  readFileSync(
    new URL(
      "../../claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json",
      import.meta.url
    ),
    "utf8"
  )
);

function codexMessage(id: string): MessageFrame {
  const frame = CODEX_FRAMES.find((each) => each.kind === "message" && each.message.id === id);
  if (frame?.kind !== "message") throw new Error(`the Codex frames hold no message ${id}`);
  return frame;
}

const CODEX: ReasoningSession = {
  after: codexMessage("image-error"),
  next: { done: codexMessage("final") },
  prompt: codexMessage("msg_18"),
  runtime: "Codex",
  session: sessionOf("Codex", "01a0e0c1-0000-7000-8000-0000000a0e03"),
  settled: codexMessage("reasoning-summary"),
};

function reasoningOf(frame: MessageFrame): string | undefined {
  const words = frame.message.parts.flatMap((part) =>
    part.type === "reasoning" ? [part.text] : []
  );
  return words.length === 0 ? undefined : words.join("\n");
}

function turnOf(view: Locator, frame: MessageFrame): Locator {
  return view.locator(`[data-message-id="${frame.message.id}"]`);
}

function reasoningIn(view: Locator, frame: MessageFrame): Locator {
  return turnOf(view, frame).getByTestId("agent-reasoning");
}

function toggleOf(view: Locator, frame: MessageFrame): Locator {
  return reasoningIn(view, frame).getByTestId("agent-reasoning-toggle");
}

/** How long each soft reading waits: a build that folds the parts fails every reading of every
 *  step, and at the expect timeout (15 s) a runtime's case would run out of its 300 s before its
 *  press readings report. */
const READING_MS = 5_000;

/** Holds each turn of `frames` that has reasoning to its reasoning drawn open, its words under
 *  its toggle, and holds the view to drawing no other reasoning part. Each part's own reading is a
 *  soft failure, so a build that folds a part fails every step it folds one at, not the first. */
async function expectOpen(
  view: Locator,
  frames: readonly MessageFrame[],
  when: string
): Promise<void> {
  const turns = frames.flatMap((frame) => {
    const words = reasoningOf(frame);
    return words === undefined ? [] : [{ frame, words }];
  });
  expect(turns.length, `${when}: the frames hold reasoning`).toBeGreaterThan(0);
  await expect(
    view.getByTestId("agent-reasoning"),
    `${when}: the view draws each reasoning part`
  ).toHaveCount(turns.length);
  for (const { frame, words } of turns) {
    const id = frame.message.id;
    await expect
      .soft(toggleOf(view, frame), `${when}: ${id}'s reasoning is open`)
      .toHaveAttribute("aria-expanded", "true", { timeout: READING_MS });
    // As laid out, so a part of several paragraphs reads with a break between them, as written.
    await expect
      .soft(
        reasoningIn(view, frame).locator(".dispatch-markdown"),
        `${when}: ${id}'s reasoning shows its words`
      )
      .toHaveText(words, { timeout: READING_MS, useInnerText: true });
  }
}

async function expectFolded(view: Locator, frame: MessageFrame, when: string): Promise<void> {
  await expect
    .soft(toggleOf(view, frame), `${when}: the reasoning is folded`)
    .toHaveAttribute("aria-expanded", "false", { timeout: READING_MS });
  await expect
    .soft(
      reasoningIn(view, frame).locator(".dispatch-markdown"),
      `${when}: its words are not drawn`
    )
    .toHaveCount(0, { timeout: READING_MS });
}

function replayOf(
  { session }: ReasoningSession,
  frames: readonly MessageFrame[],
  earlier?: string
): Record<string, unknown> {
  return { earlier, frames, session_id: session.session_id, v: 1 };
}

/** A turn that only a rebuilt view draws, so a reading after a reconnect waits for the rebuilt
 *  page rather than reading the one the reconnect replaces. */
function rebuiltTurn(subject: ReasoningSession, rebuild: number): MessageFrame {
  const { at, id } = subject.after.message;
  return messageFrame(
    subject.after.seq + rebuild,
    "assistant",
    `${id}-rebuilt-${rebuild}`,
    at + rebuild * 60_000,
    [{ text: `The view was rebuilt ${rebuild === 1 ? "once" : "twice"}.`, type: "text" }]
  );
}

/** Drops the view's subscription onto a replay of `frames` and of a turn only the rebuilt view
 *  draws, and waits until the rebuilt view draws that turn. */
async function reconnect(
  view: Locator,
  subject: ReasoningSession,
  frames: readonly MessageFrame[],
  rebuild: number,
  earlier?: string
): Promise<void> {
  const marker = rebuiltTurn(subject, rebuild);
  await rebuildThroughResubscribe(
    subject.session.session_id,
    replayOf(subject, [...frames, marker], earlier)
  );
  await expect(turnOf(view, marker)).toBeVisible();
}

/** Reloads the page onto a replay of `frames` whose host holds `page` before them, and presses
 *  "Load earlier turns" for it once `frames` are drawn. */
async function reloadWithEarlierPage(
  page: Page,
  subject: ReasoningSession,
  frames: readonly MessageFrame[],
  earlierPage: MessageFrame
): Promise<() => Promise<void>> {
  const id = subject.session.session_id;
  const cursor = `before ${frames[0].message.id}`;
  await publishAgentStreamHistory(id, cursor, [
    { ...earlierPage, seq: AGENT_STREAM_TRANSCRIPT_SEQ },
  ]);
  await publishAgentStreamFrame(id, replayOf(subject, frames, cursor), "replay");
  await page.reload();
  const view = frontLiveView(page);
  for (const frame of frames) await expect(turnOf(view, frame)).toBeVisible();
  await expect(turnOf(view, earlierPage)).toHaveCount(0);
  return async () => {
    await view.getByRole("button", { exact: true, name: "Load earlier turns" }).click();
    await expect(turnOf(view, earlierPage)).toBeVisible();
  };
}

async function showReasoningOpen(page: Page, subject: ReasoningSession): Promise<void> {
  const { after, next, prompt, session, settled } = subject;
  const id = session.session_id;
  const turns = [settled, next.done];
  await setLiveSessions([session]);
  await publishAgentStreamFrame(id, replayOf(subject, []), "replay");
  await page.goto(`/agents/${id}/live`);
  const view = frontLiveView(page);
  // The empty replay has reached the view, so the view is subscribed and a live frame reaches it.
  await expect(view.getByTestId("agent-thread-empty")).toBeVisible();

  // (1) A turn finished before the view first drew it, arriving live.
  await publishAgentStreamFrame(id, { ...settled });
  await expectOpen(view, [settled], "live");
  await expect(toggleOf(view, settled)).toHaveText("Reasoning");

  // (2) A part the view watched stream stays open once its stream ends.
  if (next.streaming !== undefined) {
    await publishAgentStreamFrame(id, { ...next.streaming });
    await expect(toggleOf(view, next.streaming)).toHaveText("Thinking…");
    await expectOpen(view, [settled, next.streaming], "while it streams");
  }
  // (3) A later frame draws the thread again, and folds nothing.
  await publishAgentStreamFrame(id, { ...next.done });
  await expect(turnOf(view, next.done)).toBeVisible();
  if (next.streaming !== undefined) {
    await expect(toggleOf(view, next.done)).toHaveText(/^Thought for \d+ s$/);
  }
  await expectOpen(view, turns, "once the next turn is done");

  // (3) A dropped subscription rebuilds the view from the session's replay, and folds nothing.
  await reconnect(view, subject, turns, 1);
  await expectOpen(view, turns, "after a reconnect");

  // (1) In the earlier turns that "Load earlier turns" adds.
  const loadSettled = await reloadWithEarlierPage(page, subject, [next.done], settled);
  await loadSettled();
  await expectOpen(view, turns, "in a page of earlier turns");

  // (1) After a reload that reads the session's replay.
  const loadPrompt = await reloadWithEarlierPage(page, subject, turns, prompt);
  await expectOpen(view, turns, "after a reload");

  // (4) The reader's press folds it, and the fold holds while the page stays open: through a
  // later frame, a reconnect's replay and a page of earlier turns drawn above it. Their next press
  // opens it.
  await toggleOf(view, settled).click();
  await expectFolded(view, settled, "after a press");
  await publishAgentStreamFrame(id, { ...after });
  await expect(turnOf(view, after)).toBeVisible();
  await expectFolded(view, settled, "after a later frame");
  await reconnect(view, subject, [...turns, after], 2, `before ${settled.message.id}`);
  await expectFolded(view, settled, "after a reconnect");
  await loadPrompt();
  await expectFolded(view, settled, "after a page of earlier turns");
  await toggleOf(view, settled).click();
  await expectOpen(view, turns, "after a second press");
}

for (const subject of [PI, CLAUDE, CODEX]) {
  // SLOW(>=2s): live frames, two rebuilt subscriptions, three reloads, two pages of earlier turns
  // and two presses.
  test(`${subject.runtime}'s reasoning is open with no press live, after a reconnect, after a reload and in earlier turns, and only a press folds it`, async ({
    page,
  }) => {
    // A build that folds the parts fails each soft reading after `READING_MS`, every step's
    // readings in turn, which runs well past the suite's 60 s.
    test.setTimeout(300_000);
    await showReasoningOpen(page, subject);
  });
}

/** The reasoning of an answer of `openAnswers`, as a runtime writes it: a line, a blank line and
 *  a short list. */
function answerReasoning(firstLine: string): string {
  return `${firstLine}\n\n- it adds a column\n- old readers still work`;
}

/**
 * Opens a live view on `count` answers with reasoning, at the page's viewport: the turns far above
 * the newest screenful in their held form, those on it in full. Answers the view and each
 * answer's turn id with its reasoning, oldest first.
 */
async function openAnswers(
  page: Page,
  id: string,
  firstLine: (index: number) => string = (index) => `Step ${index} reads the migration.`,
  count = 40
): Promise<{ view: Locator; answers: { turn: string; words: string }[] }> {
  const at = Date.parse("2026-12-16T13:00:00Z");
  const answers = Array.from({ length: count }, (_, index) => ({
    turn: `a${at + index * 60_000}`,
    words: answerReasoning(firstLine(index)),
  }));
  const frames = answers.map(({ turn, words }, index) =>
    messageFrame(index + 1, "assistant", turn, at + index * 60_000, [
      { text: words, type: "reasoning" },
      { text: `Step ${index} is done.`, type: "text" },
    ])
  );
  await setLiveSessions([sessionOf("Oh My Pi", id)]);
  await publishAgentStreamFrame(id, { frames, session_id: id, v: 1 }, "replay");
  await page.goto(`/agents/${id}/live`);
  const view = frontLiveView(page);
  await expect(turnOf(view, frames[frames.length - 1])).toBeVisible();
  return { answers, view };
}

/** How many turns stand in their held form on the thread's screen. */
function heldOnScreen(thread: Locator): Promise<number> {
  return thread.evaluate((scroller) => {
    const box = scroller.getBoundingClientRect();
    return [...scroller.querySelectorAll("[data-turn-held]")].filter((turn) => {
      const { bottom, top } = turn.getBoundingClientRect();
      return bottom > box.top && top < box.bottom;
    }).length;
  });
}

/** Whether the band has settled around the thread's screen: no reasoning part on it is held,
 *  and every part of a turn more than five screens from it is, past the band's four. */
function bandSettled(thread: Locator): Promise<boolean> {
  return thread.evaluate((scroller) => {
    const box = scroller.getBoundingClientRect();
    return [...scroller.querySelectorAll('[data-testid="agent-reasoning"]')].every((part) => {
      const turn = part.closest("[data-message-id]")?.getBoundingClientRect();
      if (turn === undefined) return true;
      const held = part.querySelector("[data-markdown-held]") !== null;
      if (turn.bottom > box.top && turn.top < box.bottom) return !held;
      const far = Math.max(box.top - turn.bottom, turn.top - box.bottom) > 5 * box.height;
      return !far || held;
    });
  });
}

/**
 * Scrolls the thread from where it stands to the transcript's top, three quarters of its screen
 * at a time, each step once no turn on its screen is held, and back down to the newest turn: every
 * turn comes near the reader and is drawn in full, and the parts of those the reader leaves far
 * behind are held again in their held blocks, which it waits for, so a part it reads after is
 * not one the band is still to hold.
 */
async function readThrough(view: Locator): Promise<void> {
  const thread = view.getByTestId("agent-thread");
  for (let top = Number.POSITIVE_INFINITY; top > 0; ) {
    top = await thread.evaluate((scroller) => {
      scroller.scrollTop -= scroller.clientHeight * 0.75;
      return scroller.scrollTop;
    });
    await expect.poll(() => heldOnScreen(thread)).toBe(0);
  }
  await thread.evaluate((scroller) => {
    scroller.scrollTop = scroller.scrollHeight;
  });
  await expect.poll(() => bandSettled(thread)).toBe(true);
}

/** The element the reasoning toggle of turn `turn` names (`aria-controls`): its words, held or
 *  formatted. */
async function wordsOf(view: Locator, turn: string): Promise<Locator> {
  const target = await view
    .locator(`[data-message-id="${turn}"] [data-testid="agent-reasoning-toggle"]`)
    .getAttribute("aria-controls");
  expect(target, `${turn}'s toggle names the element of its words`).not.toBeNull();
  return view.page().locator(`[id="${target}"]`);
}

/** The id of the oldest turn whose reasoning holds its words in a held block, and of the newest
 *  whose reasoning is formatted. */
async function heldAndFormatted(view: Locator): Promise<{ held: string; formatted: string }> {
  const turnHolding = (part: string) =>
    view.locator(`[data-message-id]:has([data-testid="agent-reasoning"] ${part})`);
  const held = turnHolding("[data-markdown-held]").first();
  const formatted = turnHolding(".dispatch-markdown:not([data-markdown-pending])").last();
  await expect(held).toBeAttached();
  await expect(formatted).toBeVisible();
  const ids = await Promise.all([
    held.getAttribute("data-message-id"),
    formatted.getAttribute("data-message-id"),
  ]);
  if (ids[0] === null || ids[1] === null) throw new Error("a turn has no id");
  return { formatted: ids[1], held: ids[0] };
}

// SLOW(>=2s): forty answers with reasoning, read through to the transcript's top and back.
test("a held part and a formatted part each hold their words in the element their toggle controls, at one size, line height and ink", async ({
  page,
}) => {
  const { answers, view } = await openAnswers(page, "01a0e0c1-0000-7000-8000-0000000a0e04");
  await readThrough(view);
  const turns = await heldAndFormatted(view);
  const wordsOfTurn = (turn: string) => answers.find((answer) => answer.turn === turn)?.words;
  const held = await wordsOf(view, turns.held);
  const formatted = await wordsOf(view, turns.formatted);
  // A held block is the element its toggle names, and holds the part's own text; a formatted
  // body draws the same words, formatted, inside it.
  await expect(held).toHaveAttribute("data-markdown-held", "true");
  expect(await held.evaluate((element) => element.textContent)).toBe(wordsOfTurn(turns.held));
  const formattedLines = wordsOfTurn(turns.formatted)?.split("\n") ?? [];
  expect(formattedLines).toHaveLength(4);
  for (const line of formattedLines.filter((each) => each !== "")) {
    await expect(formatted).toContainText(line.replace(/^- /, ""));
  }
  const type = (words: Locator) =>
    words.evaluate((element) => {
      const style = getComputedStyle(element);
      return { color: style.color, fontSize: style.fontSize, lineHeight: style.lineHeight };
    });
  expect(await type(held)).toEqual(await type(formatted.locator(".dispatch-markdown")));
});

// SLOW(>=2s): forty answers with reasoning, read through to the transcript's top and back.
test("a held block keeps its words' line breaks and clips them to its height, and only a held block's layout waits until it nears the screen", async ({
  page,
}) => {
  const { view } = await openAnswers(page, "01a0e0c1-0000-7000-8000-0000000a0e05");
  await readThrough(view);
  const turns = await heldAndFormatted(view);
  const held = await wordsOf(view, turns.held);
  const formatted = await wordsOf(view, turns.formatted);
  // Where each line of the held block's text starts on the page: a line break the block kept
  // puts the next line below the one before it.
  const lineTops = await held.evaluate((element) => {
    const text = element.firstChild;
    if (!(text instanceof Text)) throw new Error("the held block holds no text of its own");
    return ["Step", "- it adds", "- old readers"].map((start) => {
      const at = text.data.indexOf(start);
      const range = document.createRange();
      range.setStart(text, at);
      range.setEnd(text, at + 1);
      return range.getBoundingClientRect().top;
    });
  });
  expect(lineTops[1], "the list's first item starts a line of its own").toBeGreaterThan(
    lineTops[0]
  );
  expect(lineTops[2], "the list's second item starts a line of its own").toBeGreaterThan(
    lineTops[1]
  );
  expect(
    await held.evaluate((element) => getComputedStyle(element).overflowY),
    "the held block clips its words to its height"
  ).toBe("hidden");
  const layoutWaits = (words: Locator) =>
    words.evaluate((element) => getComputedStyle(element).contentVisibility);
  expect(await layoutWaits(held)).toBe("auto");
  expect(await layoutWaits(formatted.locator(".dispatch-markdown"))).toBe("visible");
});

/** Holds each load of the parse worker's chunk until the function it returns is called, so a
 *  body the worker is to parse shows its own text, pending, until then. A worker's own requests
 *  reach the context's routes, not the page's. */
async function holdParseWorker(page: Page): Promise<() => void> {
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  await page.context().route(/markdown-parse\.worker[^/]*\.js(\?.*)?$/, async (route) => {
    await held;
    await route.continue();
  });
  return release;
}

test("a reasoning body waiting for its parse keeps its words' line breaks", async ({ page }) => {
  const release = await holdParseWorker(page);
  const id = "01a0e0c1-0000-7000-8000-0000000a0e09";
  const at = Date.parse("2026-12-16T14:00:00Z");
  // Longer than the worker's threshold, so the worker parses it, in lines so short that only a
  // line break starts the next on a line of its own.
  const lines: string[] = [];
  while (lines.join("\n").length <= markdownWorkerThreshold) {
    lines.push(`Step ${lines.length} reads.`);
  }
  try {
    await setLiveSessions([sessionOf("Oh My Pi", id)]);
    await publishAgentStreamFrame(
      id,
      {
        frames: [
          messageFrame(1, "assistant", `a${at}`, at, [
            { text: lines.join("\n"), type: "reasoning" },
            { text: "The steps are read.", type: "text" },
          ]),
        ],
        session_id: id,
        v: 1,
      },
      "replay"
    );
    await page.goto(`/agents/${id}/live`);
    const pending = frontLiveView(page).locator(
      '[data-testid="agent-reasoning"] [data-markdown-source]:not([data-markdown-held])'
    );
    await expect(pending).toHaveAttribute("data-markdown-pending", "true");
    const read = await pending.evaluate((element) => {
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      const text = walker.nextNode();
      if (!(text instanceof Text)) throw new Error("the pending body holds no text");
      const tops = ["Step 0 ", "Step 1 ", "Step 2 "].map((start) => {
        const at = text.data.indexOf(start);
        if (at < 0) throw new Error(`the pending text holds no "${start}"`);
        const range = document.createRange();
        range.setStart(text, at);
        range.setEnd(text, at + 1);
        return range.getBoundingClientRect().top;
      });
      return { pending: element.hasAttribute("data-markdown-pending"), tops };
    });
    expect(read.pending, "the lines were read before the parse landed").toBe(true);
    expect(read.tops[1], "the second line starts a line of its own").toBeGreaterThan(read.tops[0]);
    expect(read.tops[2], "the third line starts a line of its own").toBeGreaterThan(read.tops[1]);
  } finally {
    release();
  }
});

/** Where turn `turn` sits against the thread's scroller, in screens of the scroller: its top below
 *  the scroller's bottom edge and its bottom above the scroller's top edge, each positive only
 *  where the turn is off the screen that way. */
function placeOf(thread: Locator, turn: string): Promise<{ above: number; below: number }> {
  return thread.evaluate((scroller, id) => {
    const box = scroller.getBoundingClientRect();
    const target = scroller.querySelector(`[data-message-id="${id}"]`)?.getBoundingClientRect();
    if (target === undefined) throw new Error(`no turn ${id}`);
    return {
      above: (box.top - target.bottom) / box.height,
      below: (target.top - box.bottom) / box.height,
    };
  }, turn);
}

/** Jumps the thread's scroller so that turn `turn` sits `screens` screens off its screen: below its
 *  bottom edge where positive, above its top edge where negative. A jump the reader did not
 *  scroll, as the browser's find makes. */
async function jumpTo(thread: Locator, turn: string, screens: number): Promise<void> {
  await thread.evaluate(
    (scroller, [id, away]) => {
      const box = scroller.getBoundingClientRect();
      const target = scroller.querySelector(`[data-message-id="${id}"]`)?.getBoundingClientRect();
      if (target === undefined) throw new Error(`no turn ${id}`);
      scroller.scrollTop +=
        away > 0
          ? target.top - box.bottom - away * box.height
          : target.bottom - box.top - away * box.height;
    },
    [turn, screens] as const
  );
}

// SLOW(>=2s): eighty answers with reasoning, read through, and a jump of the thread.
test("a held part whose turn comes within two screens of the thread's scroller, still off its screen, formats before the reader scrolls it on screen", async ({
  page,
}) => {
  const { view } = await openAnswers(page, "01a0e0c1-0000-7000-8000-0000000a0e0a", undefined, 80);
  const thread = view.getByTestId("agent-thread");
  await readThrough(view);
  const { held } = await heldAndFormatted(view);
  const words = await wordsOf(view, held);
  await expect(words).toHaveAttribute("data-markdown-held", "true");

  await jumpTo(thread, held, -1);
  await expect(words).not.toHaveAttribute("data-markdown-held", "true");
  const place = await placeOf(thread, held);
  expect(place.above, "the part formatted while its turn was off the screen").toBeGreaterThan(0);
});

// SLOW(>=2s): eighty answers with reasoning and two jumps of the thread.
test("a part whose turn the reader leaves three screens behind stays formatted, and is held again only once its turn is past the band four screens out", async ({
  page,
}) => {
  const { answers, view } = await openAnswers(
    page,
    "01a0e0c1-0000-7000-8000-0000000a0e0b",
    undefined,
    80
  );
  const thread = view.getByTestId("agent-thread");
  const newest = answers[answers.length - 1].turn;
  // A turn among the newest, which the view formats from its first draw, at least one and a half
  // screens above the newest, so that the newest is past the band while it is three screens out.
  const kept = await thread.evaluate(
    (scroller, ids) => {
      const top = (id: string) =>
        scroller.querySelector(`[data-message-id="${id}"]`)?.getBoundingClientRect().top ?? NaN;
      const newestTop = top(ids[ids.length - 1]);
      const height = scroller.getBoundingClientRect().height;
      return [...ids].reverse().find((id) => newestTop - top(id) >= 1.5 * height);
    },
    answers.slice(-20).map((answer) => answer.turn)
  );
  if (kept === undefined) throw new Error("no newest turn is far enough above the newest");
  const keptWords = await wordsOf(view, kept);
  const newestWords = await wordsOf(view, newest);
  await expect(keptWords).not.toHaveAttribute("data-markdown-held", "true");
  await expect(newestWords).not.toHaveAttribute("data-markdown-held", "true");

  await jumpTo(thread, kept, 3);
  // The newest turn, past the band, is held again: the band has read where the turns are.
  await expect(newestWords).toHaveAttribute("data-markdown-held", "true");
  const three = await placeOf(thread, kept);
  expect(three.below, "the kept turn is more than two screens out").toBeGreaterThan(2);
  expect(three.below, "the kept turn is less than four screens out").toBeLessThan(4);
  await expect(keptWords).not.toHaveAttribute("data-markdown-held", "true");

  await jumpTo(thread, kept, 5);
  await expect(keptWords).toHaveAttribute("data-markdown-held", "true");
  expect((await placeOf(thread, kept)).below, "the kept turn is past the band").toBeGreaterThan(4);
});

// SLOW(>=2s): a read through the transcript, two window widths, a scroll to the transcript's top
// and back down, and two more widths, each waiting for the held block to take its height.
test("a held block is the estimate's height at the column's width, and a part held again takes the height its body drew while the column keeps the width it drew at", async ({
  page,
}) => {
  const PHONE = { height: 844, width: 390 };
  const DESKTOP = { height: 800, width: 1280 };
  await page.setViewportSize(PHONE);
  // A first line that a phone's column wraps and a desktop pane's does not.
  const { answers, view } = await openAnswers(
    page,
    "01a0e0c1-0000-7000-8000-0000000a0e06",
    (index) => `Step ${index} reads the migration, which adds one column that old readers skip.`
  );
  // Every turn drawn in full at a third column width, so the oldest part's body drew at neither
  // the phone's width nor the desktop pane's.
  await page.setViewportSize({ height: 844, width: 600 });
  await readThrough(view);
  await page.setViewportSize(PHONE);
  const oldest = await wordsOf(view, answers[0].turn);
  const height = () => oldest.evaluate((element) => element.getBoundingClientRect().height);
  await expect(oldest).toHaveAttribute("data-markdown-held", "true");
  const phone = await height();
  await page.setViewportSize(DESKTOP);
  await expect.poll(height, { message: "the estimate at a wider column" }).toBeLessThan(phone);
  const estimate = await height();

  // The reader goes to the transcript's top, where the oldest part formats, and back down to the
  // newest turn, far enough that the band holds it again.
  const thread = view.getByTestId("agent-thread");
  await thread.evaluate((element) => {
    element.scrollTop = 0;
  });
  await expect(oldest).not.toHaveAttribute("data-markdown-held", "true");
  await expect(oldest.locator("[data-markdown-pending]")).toHaveCount(0);
  const drew = await height();
  expect(
    Math.abs(drew - estimate),
    "the formatted body is not the estimate's height"
  ).toBeGreaterThan(1);
  await thread.evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect(oldest).toHaveAttribute("data-markdown-held", "true");
  expect(await height()).toBeCloseTo(drew, 0);

  await page.setViewportSize(PHONE);
  await expect
    .poll(async () => Math.abs((await height()) - drew), {
      message: "the estimate at a phone's column",
    })
    .toBeGreaterThan(1);
  await page.setViewportSize(DESKTOP);
  await expect
    .poll(async () => Math.abs((await height()) - drew), {
      message: "back at the column it drew at",
    })
    .toBeLessThan(0.5);
});

/** A word no other part holds: letters only, so a formatted body keeps it whole. */
function partWord(index: number): string {
  return `quillon${String.fromCharCode(97 + (index % 26))}${String.fromCharCode(97 + Math.floor(index / 26))}zeta`;
}

/** About 1,900 characters of reasoning in the runtimes' form, holding the part's own word, and a
 *  fenced block where `fenced`. */
function findReasoning(index: number, fenced = false): string {
  const lines = [
    `Turn ${index}: the **${partWord(index)}** step is the one that grew, so I read its \`retryBackoffMs\` first.`,
    "",
    "- the query step is flat;",
    "- the packing step is flat.",
    "",
    ...(fenced ? ["```ts", `const backoff = retryBackoffMs * ${index};`, "```", ""] : []),
  ];
  for (let paragraph = 0; lines.join("\n").length < 1_800; paragraph++) {
    lines.push(
      `Run ${index + paragraph} spent ${200 + paragraph * 13} ms in the upload, and the retry counter rose by ${paragraph * 7 + 3}; nothing else changed between the runs.`,
      ""
    );
  }
  return lines.join("\n");
}

// SLOW(>=2s): a replay of 200 messages near the stream's byte limit read through, every part's
// words read and two finds.
test("every word of every open part is in the element its toggle controls, held or formatted, and the browser's find reaches a word only a held part holds @webkit", async ({
  page,
}) => {
  const id = "01a0e0c1-0000-7000-8000-0000000a0e07";
  const at = Date.parse("2026-12-22T10:00:00Z");
  const parts = Array.from({ length: 199 }, (_, index) => ({
    turn: `a-find-${index + 1}`,
    words: findReasoning(index + 1),
  }));
  const frames = [
    messageFrame(1, "user", "u-find-0", at, [
      { text: "Why did the runs slow down?", type: "text" },
    ]),
    ...parts.map(({ turn, words }, index) =>
      messageFrame(index + 2, "assistant", turn, at + (index + 1) * 20_000, [
        { text: words, type: "reasoning" },
        { text: `Turn ${index + 1}: raise the client timeout.`, type: "text" },
      ])
    ),
  ];
  await setLiveSessions([sessionOf("Oh My Pi", id)]);
  await publishAgentStreamFrame(id, { frames, session_id: id, v: 1 }, "replay");
  await page.goto(`/agents/${id}/live`);
  const view = frontLiveView(page);
  const newest = parts[parts.length - 1];
  await expect(view.locator(`[data-message-id="${newest.turn}"]`)).toBeVisible();
  await readThrough(view);
  await expect(view.getByTestId("agent-reasoning")).toHaveCount(parts.length);
  await expect(
    view.locator(`[data-message-id="${newest.turn}"] [data-markdown-pending]`)
  ).toHaveCount(0);
  const oldest = parts[0];
  await expect(
    view.locator(`[data-message-id="${oldest.turn}"] [data-markdown-held]`),
    "the oldest part is held far above the reader"
  ).toHaveCount(1);

  const missing = await page.evaluate((each) => {
    const absent: { turn: string; held: boolean; words: string[] }[] = [];
    for (const { turn, words } of each) {
      const toggle = document.querySelector(
        `[data-message-id="${turn}"] [data-testid="agent-reasoning-toggle"]`
      );
      const element = document.getElementById(toggle?.getAttribute("aria-controls") ?? "");
      const text = element?.textContent ?? "";
      const lost = [...new Set(words.split(/[^A-Za-z0-9]+/))].filter(
        (word) => word !== "" && !text.includes(word)
      );
      if (lost.length > 0) {
        absent.push({
          held: element?.hasAttribute("data-markdown-held") ?? false,
          turn,
          words: lost.slice(0, 5),
        });
      }
    }
    return absent;
  }, parts);
  expect(missing, "every word of every part is in the element its toggle names").toEqual([]);

  // The browser's find from the top of the document, as a reader's find in the page starts.
  const find = (word: string) =>
    page.evaluate((target) => {
      getSelection()?.removeAllRanges();
      const found = (window as Window & { find?: (text: string) => boolean }).find?.(target);
      const anchor = getSelection()?.anchorNode ?? null;
      const at = anchor instanceof Element ? anchor : (anchor?.parentElement ?? null);
      return {
        found: found === true,
        turn: at?.closest("[data-message-id]")?.getAttribute("data-message-id") ?? null,
      };
    }, word);
  expect(await find(partWord(1)), "find reaches the held oldest part's word").toEqual({
    found: true,
    turn: oldest.turn,
  });
  expect(await find(partWord(199)), "find reaches the newest part's word").toEqual({
    found: true,
    turn: newest.turn,
  });
});

/** `count` answers from the `from`th on, each with reasoning in the runtimes' form just under the
 *  parse worker's threshold, every tenth with a fenced block, and the answer's own line. */
function landingAnswers(
  from: number,
  count: number
): { answer: string; reasoning: string; turn: string }[] {
  return Array.from({ length: count }, (_, offset) => {
    const index = from + offset;
    return {
      answer: `Turn ${index}: raise the client timeout.`,
      reasoning: findReasoning(index, index % 10 === 0),
      turn: `a-land-${index}`,
    };
  });
}

/** What the page records of a page of earlier turns as it lands. */
interface Landing {
  /** The turn at the top of the thread's screen before the press, and its offset from the
   *  screen's top then. */
  readonly top: string;
  readonly before: number;
  /** One line of that turn's text. */
  readonly line: number;
  /** How far that turn stood from its offset at each frame since, while `sampling`. */
  readonly moves: number[];
  sampling: boolean;
  /** Whether the first change that put a turn of the page in the page put all of them there. */
  allAtOnce?: boolean;
  /** When the frame after that change began. */
  frameAt?: number;
  /** Each turn of the page's words as it landed, in the page's order. */
  texts?: string[];
}

declare global {
  interface Window {
    /** The landing of a page of earlier turns, as the page records it. */
    landing?: Landing;
  }
}

/** Whether no turn within two screens of the thread's screen, where turns come near the reader,
 *  is still held, and no body on its screen still waits for its formatting. */
function settledNear(thread: Locator): Promise<boolean> {
  return thread.evaluate((scroller) => {
    const box = scroller.getBoundingClientRect();
    const within = (element: Element, screens: number) => {
      const { bottom, top } = element.getBoundingClientRect();
      return bottom > box.top - screens * box.height && top < box.bottom + screens * box.height;
    };
    return (
      ![...scroller.querySelectorAll("[data-turn-held]")].some((turn) => within(turn, 2)) &&
      ![...scroller.querySelectorAll("[data-markdown-pending]")].some((body) => within(body, 0))
    );
  });
}

/** How many times the row lands the page, as c-reasoning-kept's other timed steps load theirs. */
const LOADS = 10;

/** One landing of a page of earlier turns: what the page recorded, the ms from the history
 *  read's `responseEnd` to the frame after the page landed, and the farthest the turn at the top
 *  of the screen stood from its place. */
type Landed = Landing & { readonly farthest: number; readonly landedIn: number };

/**
 * Loads the live view of session `id` afresh on its replay, takes the reader up to "Load earlier
 * turns" once the turns near them are drawn in full, presses it, and reads the page of `earlier`
 * turns, before `cursor`, landing: each frame until the turns near the reader are drawn in full.
 * `newest` is the replay's newest turn, which the view draws first.
 */
async function landEarlierPage(
  page: Page,
  id: string,
  cursor: string,
  earlier: readonly { turn: string }[],
  newest: string
): Promise<Landed> {
  await page.goto(`/agents/${id}/live`);
  const view = frontLiveView(page);
  const thread = view.getByTestId("agent-thread");
  await expect(view.locator(`[data-message-id="${newest}"]`)).toBeVisible();
  await thread.evaluate((scroller) => {
    scroller.scrollTop = 0;
  });
  const load = view.getByRole("button", { exact: true, name: "Load earlier turns" });
  await expect(load).toBeVisible();
  await expect.poll(() => settledNear(thread)).toBe(true);
  await thread.evaluate(
    (scroller, ids) => {
      // The page's own reads before the press would leave no room for the history read's entry.
      performance.clearResourceTimings();
      performance.setResourceTimingBufferSize(1_000);
      const screenTop = () => scroller.getBoundingClientRect().top;
      const first = [...scroller.querySelectorAll("[data-message-id]")].find(
        (turn) => turn.getBoundingClientRect().bottom > screenTop() + 1
      );
      if (first === undefined) throw new Error("no turn is on the thread's screen");
      const top = first.getAttribute("data-message-id") ?? "";
      const offset = () =>
        (scroller.querySelector(`[data-message-id="${top}"]`)?.getBoundingClientRect().top ??
          Number.NaN) - screenTop();
      const landing: Landing = {
        before: offset(),
        line: Number.parseFloat(getComputedStyle(first).lineHeight),
        moves: [],
        sampling: true,
        top,
      };
      const watch = new MutationObserver(() => {
        const drawn = new Map(
          [...scroller.querySelectorAll("[data-message-id]")].map((turn) => [
            turn.getAttribute("data-message-id"),
            turn,
          ])
        );
        const landed = ids.filter((each) => drawn.has(each));
        if (landed.length === 0) return;
        watch.disconnect();
        landing.allAtOnce = landed.length === ids.length;
        landing.texts = ids.map((each) => drawn.get(each)?.textContent ?? "");
        requestAnimationFrame(() => {
          landing.frameAt = performance.now();
        });
      });
      watch.observe(scroller, { childList: true, subtree: true });
      const sample = () => {
        landing.moves.push(offset() - landing.before);
        if (landing.sampling) requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
      window.landing = landing;
    },
    earlier.map(({ turn }) => turn)
  );
  await load.click();
  await expect.poll(() => page.evaluate(() => window.landing?.frameAt !== undefined)).toBe(true);
  // Formatting reaches the turns near the reader within 2.5 s; soft, so the page's reading is
  // kept where it does not.
  await expect
    .configure({ soft: true })
    .poll(() => settledNear(thread), { timeout: 2_500 })
    .toBe(true);
  const reading = await page.evaluate((before) => {
    const landing = window.landing;
    if (landing === undefined) throw new Error("the page records no landing");
    landing.sampling = false;
    const read = performance
      .getEntriesByType("resource")
      .filter((entry) => {
        const url = new URL(entry.name);
        return (
          url.pathname.endsWith("/stream/history") && url.searchParams.get("before") === before
        );
      })
      .at(-1) as PerformanceResourceTiming | undefined;
    return { ...landing, responseEnd: read?.responseEnd };
  }, cursor);
  if (reading.responseEnd === undefined || reading.frameAt === undefined) {
    throw new Error("the history read or the page's landing went unrecorded");
  }
  return {
    ...reading,
    farthest: Math.max(...reading.moves.map((move) => Math.abs(move))),
    landedIn: reading.frameAt - reading.responseEnd,
  };
}

// SLOW(>=2s): a replay of 200 messages and a page of 200 more near the stream's byte limit, the
// page loaded and landed ten times, each landing read frame by frame until its near turns are
// drawn in full, and a find.
test("a page of 200 earlier turns lands in one frame, the ninth smallest of ten loads within 200 ms of its read in Chromium, each turn holding all its words, the turn at the top of the screen keeps its place within a line as the page lands and its near turns are drawn in full, and the browser's find reaches a word only a held turn holds @webkit", async ({
  browserName,
  page,
}) => {
  test.setTimeout(300_000);
  const id = "01a0e0c1-0000-7000-8000-0000000a0e0c";
  const at = Date.parse("2026-12-22T12:00:00Z");
  const earlier = landingAnswers(1, 200);
  const replayed = landingAnswers(201, 200);
  for (const { reasoning } of [...earlier, ...replayed]) {
    expect(reasoning.length).toBeLessThan(markdownWorkerThreshold);
  }
  const frameOf = ({ answer, reasoning, turn }: (typeof earlier)[number], index: number) =>
    messageFrame(index + 1, "assistant", turn, at + index * 20_000, [
      { text: reasoning, type: "reasoning" },
      { text: answer, type: "text" },
    ]);
  const cursor = `before ${replayed[0].turn}`;
  await setLiveSessions([sessionOf("Oh My Pi", id)]);
  await publishAgentStreamHistory(
    id,
    cursor,
    earlier.map((answer, index) => ({
      ...frameOf(answer, index),
      seq: AGENT_STREAM_TRANSCRIPT_SEQ,
    }))
  );
  await publishAgentStreamFrame(
    id,
    {
      earlier: cursor,
      frames: replayed.map((answer, index) => frameOf(answer, 200 + index)),
      session_id: id,
      v: 1,
    },
    "replay"
  );
  const view = frontLiveView(page);
  const readings: Landed[] = [];
  for (let load = 0; load < LOADS; load++) {
    const landed = await landEarlierPage(page, id, cursor, earlier, replayed[199].turn);
    console.log(
      `c-reasoning-kept (6) load ${load + 1}: ${JSON.stringify({ ...landed, texts: undefined, moves: undefined })}`
    );
    readings.push(landed);
  }
  const times = readings.map(({ landedIn }) => landedIn).sort((left, right) => left - right);
  await test.info().attach("c-reasoning-kept (6)", {
    body: JSON.stringify({ ninthSmallest: times[8], times }, null, 2),
    contentType: "application/json",
  });

  const words = (text: string) => [...new Set(text.split(/[^A-Za-z0-9]+/))].filter(Boolean);
  for (const [load, reading] of readings.entries()) {
    expect(reading.allAtOnce, `load ${load + 1}: every turn of the page lands in one change`).toBe(
      true
    );
    const missing = earlier.flatMap(({ answer, reasoning, turn }, index) => {
      const text = reading.texts?.[index] ?? "";
      const lost = words(`${reasoning}\n${answer}`).filter((word) => !text.includes(word));
      return lost.length === 0 ? [] : [{ lost: lost.slice(0, 5), turn }];
    });
    expect(missing, `load ${load + 1}: each turn of the page holds all its words`).toEqual([]);
    expect(
      reading.farthest,
      `load ${load + 1}: px the top turn moved, against one line`
    ).toBeLessThanOrEqual(reading.line);
  }
  // The bound is c-reasoning-kept (6)'s, read in one browser; WebKit's times are attached for
  // the record. Soft, so a slow load still leaves the place, the replay and the find checked.
  if (browserName === "chromium") {
    expect
      .soft(
        times[8],
        "the ninth smallest of the loads' ms from the history read's responseEnd to the page's frame"
      )
      .toBeLessThanOrEqual(200);
  }
  for (const { turn } of replayed) {
    await expect(view.locator(`[data-message-id="${turn}"]`)).toHaveCount(1);
  }

  // The browser's find from the top of the document, as a reader's find in the page starts.
  const found = await page.evaluate((word) => {
    getSelection()?.removeAllRanges();
    const hit = (window as Window & { find?: (text: string) => boolean }).find?.(word);
    const anchor = getSelection()?.anchorNode ?? null;
    const turn = (anchor instanceof Element ? anchor : anchor?.parentElement)?.closest(
      "[data-message-id]"
    );
    return {
      found: hit === true,
      held: turn?.hasAttribute("data-turn-held") ?? false,
      turn: turn?.getAttribute("data-message-id") ?? null,
    };
  }, partWord(1));
  expect(found, "find reaches the word of a turn still held").toEqual({
    found: true,
    held: true,
    turn: earlier[0].turn,
  });
});

test("a body outside a reasoning part marked as showing its own text keeps the white-space the app's stylesheet gives it unmarked", async ({
  page,
}) => {
  const { view } = await openAnswers(page, "01a0e0c1-0000-7000-8000-0000000a0e08");
  await expect(view.getByText("Step 39 is done.")).toBeVisible();
  const spaces = await page.evaluate(() => {
    const answer = [...document.querySelectorAll<HTMLElement>(".dispatch-markdown")]
      .filter((element) => element.closest('[data-testid="agent-reasoning"]') === null)
      .pop();
    if (answer === undefined) throw new Error("no answer body is drawn");
    const body = (marked: boolean) => {
      const element = answer.cloneNode(false) as HTMLElement;
      element.removeAttribute("id");
      if (marked) element.setAttribute("data-markdown-source", "true");
      element.textContent = "one\ntwo";
      answer.after(element);
      const space = getComputedStyle(element).whiteSpace;
      element.remove();
      return space;
    };
    return { marked: body(true), unmarked: body(false) };
  });
  expect(spaces.marked).toBe(spaces.unmarked);
  expect(spaces.marked).not.toBe("pre-wrap");
});
