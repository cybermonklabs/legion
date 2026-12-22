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

// No recording of an Oh My Pi or a Claude Code session's frames is in the repository, so their
// messages are written here as each host publishes them: Oh My Pi names a message by its role's
// letter and its time (`packages/pi-shared/src/agent-stream.ts`), Claude Code names a step of an
// assistant turn `a:<turn>:<step>` and a person's turn `u:<uuid>` (`claudeStepStreamId` and
// `claudeRowStreamId`, `packages/claude-envoy/src/agent-stream-claude.ts`), and each publishes an
// assistant turn again as it streams, then once settled.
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

const CLAUDE_TURN = "a:5d0f6a51-2b7e-4d0e-9a3c-1f2e3d4c5b6a";
const CLAUDE_AT = Date.parse("2026-12-16T11:00:00Z");
const CLAUDE: ReasoningSession = {
  after: messageFrame(5, "assistant", `${CLAUDE_TURN}:2`, CLAUDE_AT + 120_000, [
    { text: "Nothing else to check.", type: "text" },
  ]),
  next: {
    done: messageFrame(4, "assistant", `${CLAUDE_TURN}:1`, CLAUDE_AT + 60_000, [
      { text: "Both reads agree, so the answer stands as it is.", type: "reasoning" },
      { text: "Both reads are done.", type: "text" },
    ]),
    streaming: messageFrame(
      3,
      "assistant",
      `${CLAUDE_TURN}:1`,
      CLAUDE_AT + 60_000,
      [{ text: "Both reads agree", type: "reasoning" }],
      true
    ),
  },
  prompt: messageFrame(1, "user", "u:7c1e2d3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f", CLAUDE_AT - 30_000, [
    { text: "Is 391 prime?", type: "text" },
  ]),
  runtime: "Claude Code",
  session: sessionOf("Claude Code", "01a0e0c1-0000-7000-8000-0000000a0e02"),
  settled: messageFrame(2, "assistant", `${CLAUDE_TURN}:0`, CLAUDE_AT, [
    { text: "Both files are read, and 391 = 17 × 23, so 391 is not prime.", type: "reasoning" },
    { text: "No, 391 is not prime.", type: "text" },
  ]),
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
    await expect
      .soft(
        reasoningIn(view, frame).locator(".dispatch-markdown"),
        `${when}: ${id}'s reasoning shows its words`
      )
      .toHaveText(words, { timeout: READING_MS });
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

/** The reasoning of answer `index` of `openFortyAnswers`, as a runtime writes it: a line, a blank
 *  line and a short list. */
function fortyAnswersReasoning(firstLine: string): string {
  return `${firstLine}\n\n- it adds a column\n- old readers still work`;
}

/**
 * Opens a live view on forty answers with reasoning, at the page's viewport: the parts far above
 * the newest screenful hold their words in a held block, those on it in their formatted body.
 * Answers the view and each answer's turn id with its reasoning, oldest first.
 */
async function openFortyAnswers(
  page: Page,
  id: string,
  firstLine: (index: number) => string = (index) => `Step ${index} reads the migration.`
): Promise<{ view: Locator; answers: { turn: string; words: string }[] }> {
  const at = Date.parse("2026-12-16T13:00:00Z");
  const answers = Array.from({ length: 40 }, (_, index) => ({
    turn: `a${at + index * 60_000}`,
    words: fortyAnswersReasoning(firstLine(index)),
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

test("a held part and a formatted part each hold their words in the element their toggle controls, at one size, line height and ink", async ({
  page,
}) => {
  const { answers, view } = await openFortyAnswers(page, "01a0e0c1-0000-7000-8000-0000000a0e04");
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

test("a held block keeps its words' line breaks, and only a held block's layout waits until it nears the screen", async ({
  page,
}) => {
  const { view } = await openFortyAnswers(page, "01a0e0c1-0000-7000-8000-0000000a0e05");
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
  const layoutWaits = (words: Locator) =>
    words.evaluate((element) => getComputedStyle(element).contentVisibility);
  expect(await layoutWaits(held)).toBe("auto");
  expect(await layoutWaits(formatted.locator(".dispatch-markdown"))).toBe("visible");
});

// SLOW(>=2s): two window widths, a scroll to the transcript's top and back down, and two more
// widths, each waiting for the held block to take its height.
test("a held block is the estimate's height at the column's width, and a part held again takes the height its body drew while the column keeps the width it drew at", async ({
  page,
}) => {
  const PHONE = { height: 844, width: 390 };
  const DESKTOP = { height: 800, width: 1280 };
  await page.setViewportSize(PHONE);
  // A first line that a phone's column wraps and a desktop pane's does not.
  const { answers, view } = await openFortyAnswers(
    page,
    "01a0e0c1-0000-7000-8000-0000000a0e06",
    (index) => `Step ${index} reads the migration, which adds one column that old readers skip.`
  );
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

/** About 1,900 characters of reasoning in the runtimes' form, holding the part's own word. */
function findReasoning(index: number): string {
  const lines = [
    `Turn ${index}: the **${partWord(index)}** step is the one that grew, so I read its \`retryBackoffMs\` first.`,
    "",
    "- the query step is flat;",
    "- the packing step is flat.",
    "",
  ];
  for (let paragraph = 0; lines.join("\n").length < 1_800; paragraph++) {
    lines.push(
      `Run ${index + paragraph} spent ${200 + paragraph * 13} ms in the upload, and the retry counter rose by ${paragraph * 7 + 3}; nothing else changed between the runs.`,
      ""
    );
  }
  return lines.join("\n");
}

// SLOW(>=2s): a replay of 200 messages near the stream's byte limit, every part's words read and
// three finds.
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

test("a body outside a reasoning part marked as showing its own text keeps the white-space the app's stylesheet gives it unmarked", async ({
  page,
}) => {
  const { view } = await openFortyAnswers(page, "01a0e0c1-0000-7000-8000-0000000a0e08");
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
