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
      .toHaveAttribute("aria-expanded", "true");
    await expect
      .soft(
        reasoningIn(view, frame).locator(".dispatch-markdown"),
        `${when}: ${id}'s reasoning shows its words`
      )
      .toHaveText(words);
  }
}

async function expectFolded(view: Locator, frame: MessageFrame, when: string): Promise<void> {
  await expect
    .soft(toggleOf(view, frame), `${when}: the reasoning is folded`)
    .toHaveAttribute("aria-expanded", "false");
  await expect
    .soft(
      reasoningIn(view, frame).locator(".dispatch-markdown"),
      `${when}: its words are not drawn`
    )
    .toHaveCount(0);
}

function replayOf(
  { session }: ReasoningSession,
  frames: readonly MessageFrame[],
  earlier?: string
): Record<string, unknown> {
  return { earlier, frames, session_id: session.session_id, v: 1 };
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
  if (next.streaming !== undefined) {
    await expect(toggleOf(view, next.done)).toHaveText(/^Thought for \d+ s$/);
  }
  await expectOpen(view, turns, "once the next turn is done");

  // (3) A dropped subscription rebuilds the view from the session's replay, and folds nothing.
  await rebuildThroughResubscribe(id, replayOf(subject, turns));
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
  await rebuildThroughResubscribe(
    id,
    replayOf(subject, [...turns, after], `before ${settled.message.id}`)
  );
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
    // A build that folds the parts fails each soft reading at the expect timeout (15 s), and
    // with every step's readings failing that runs well past the suite's 60 s.
    test.setTimeout(300_000);
    await showReasoningOpen(page, subject);
  });
}

// SLOW(>=2s): a live view of forty turns, opened once and read in place.
test("a held part and a formatted part each hold their words in the element their toggle controls, at one size, line height and ink", async ({
  page,
}) => {
  const id = "01a0e0c1-0000-7000-8000-0000000a0e04";
  const at = Date.parse("2026-12-16T13:00:00Z");
  // Forty answers with reasoning: those far above the newest screenful hold their words in a held
  // block, those on it in their formatted body.
  const frames = Array.from({ length: 40 }, (_, index) =>
    messageFrame(index + 1, "assistant", `a${at + index * 60_000}`, at + index * 60_000, [
      {
        text: `Step ${index} reads the migration.\n\n- it adds a column\n- old readers still work`,
        type: "reasoning",
      },
      { text: `Step ${index} is done.`, type: "text" },
    ])
  );
  await setLiveSessions([sessionOf("Oh My Pi", id)]);
  await publishAgentStreamFrame(id, { frames, session_id: id, v: 1 }, "replay");
  await page.goto(`/agents/${id}/live`);
  const view = frontLiveView(page);
  const held = view.locator('[data-testid="agent-reasoning"] [data-markdown-held]').first();
  const formatted = view
    .locator('[data-testid="agent-reasoning"] .dispatch-markdown:not([data-markdown-pending])')
    .last();
  await expect(held).toBeAttached();
  await expect(formatted).toBeVisible();
  for (const words of [held, formatted]) {
    const controls = await view
      .getByTestId("agent-reasoning")
      .filter({ has: words })
      .getByTestId("agent-reasoning-toggle")
      .getAttribute("aria-controls");
    expect(
      await words.evaluate(
        (element, target) => document.getElementById(target ?? "")?.contains(element) ?? false,
        controls
      )
    ).toBe(true);
  }
  const type = (words: Locator) =>
    words.evaluate((element) => {
      const style = getComputedStyle(element);
      return { color: style.color, fontSize: style.fontSize, lineHeight: style.lineHeight };
    });
  expect(await type(held)).toEqual(await type(formatted));
});
