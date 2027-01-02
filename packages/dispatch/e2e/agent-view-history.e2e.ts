/** @stack real
 * Dispatch's live relay must end and rebuild the authenticated agent subscription. Its
 * history route must forward the fake host's pages and report when a cursor has no answer.
 */
import {
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  type AgentStreamConversationFrame,
  type AgentStreamFrame,
} from "@legion/contracts";
import { FIRST_SCREEN_BOUND_MS } from "../web/src/lib/timing-contract";
import { type FakeSession, getSentMessages, setLiveSessions } from "./agents";
import {
  disconnectLiveSockets,
  publishAgentStreamFrame,
  publishAgentStreamHistory,
  publishAgentStreamImagePiece,
  rebuildThroughResubscribe,
  rotateLiveSockets,
  setAgentStreamResponder,
} from "./api";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import { frontLiveView } from "./live-views";
import { expandedState } from "./settled";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const session: FakeSession = {
  capabilities: ["steer"],
  machine_id: "history-host",
  session_id: "01a0e0c1-0000-7000-8000-00000000a027",
  title: "History session",
};
const sessionId = session.session_id;

const phone = { height: 844, width: 390 };

function turn(index: number, text: string): Extract<AgentStreamFrame, { kind: "message" }> {
  return {
    kind: "message",
    message: {
      at: 1_000 + index * 100,
      id: `turn-${index}`,
      parts: [{ text, type: "text" }],
      role: "user",
      streaming: false,
    },
    seq: index + 2,
    v: 1,
  };
}

function earlierPage(from: number, to: number): AgentStreamFrame[] {
  return Array.from({ length: to - from }, (_, offset) => ({
    ...turn(
      from + offset,
      `Earlier turn ${from + offset}. ${"The session transcript records each step. ".repeat(5)}`
    ),
    seq: 1,
  }));
}

const toolCallId = "history-tool";
const checked: AgentStreamFrame = {
  kind: "message",
  message: {
    at: 2_700,
    id: "turn-17",
    parts: [{ argsText: "{}", toolCallId, toolName: "read", type: "tool-call" }],
    role: "assistant",
    streaming: false,
  },
  seq: 19,
  v: 1,
};
const result: AgentStreamFrame = {
  kind: "tool-result",
  result: {
    at: 2_750,
    isError: false,
    output: "The live tool result.",
    toolCallId,
    toolName: "read",
  },
  seq: 20,
  v: 1,
};

function offsetInThread(turn: Locator): Promise<number> {
  return turn.evaluate((element) => {
    const thread = element.closest('[data-testid="agent-thread"]');
    if (thread === null) throw new Error("turn is outside its transcript");
    return element.getBoundingClientRect().top - thread.getBoundingClientRect().top;
  });
}

// SLOW(>=2s): two page reads, each with a pixel check of the kept turns, and two smaller replays.
test("earlier turns load one page at a time and stay on screen after a smaller replay @phone", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([session]);
  const beforeReplay = "before replay + /";
  const beforePage = "before first page";
  await publishAgentStreamFrame(
    sessionId,
    {
      conversation: { id: "same chain", kind: "conversation", seq: 1, v: AGENT_STREAM_PROTOCOL },
      earlier: beforeReplay,
      frames: [turn(16, "First replayed turn."), checked, result],
      session_id: sessionId,
      v: 1,
    },
    "replay"
  );
  await publishAgentStreamHistory(
    sessionId,
    beforeReplay,
    [
      ...earlierPage(8, 16),
      { ...turn(16, "Transcript-only copy of the live turn."), seq: 1 },
      { ...result, result: { ...result.result, output: "Transcript-only tool result." }, seq: 1 },
    ],
    beforePage
  );
  await publishAgentStreamHistory(sessionId, beforePage, earlierPage(0, 9));

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    await page.goto(`/agents/${sessionId}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    const turns = thread.locator("[data-message-id]");
    const anchor = thread.locator('[data-message-id="turn-16"]');
    const load = thread.getByRole("button", { name: "Load earlier turns" });
    const line = thread.getByText("Earlier turns are available.");
    const jump = view.getByTestId("jump-to-latest");
    const tool = thread.getByTestId("agent-tool-call").getByTestId("agent-tool-header");
    await expect(line).toBeVisible();
    await expect(turns).toHaveCount(2);
    await tool.click();
    await expect(thread.getByTestId("agent-tool-result")).toHaveText("The live tool result.");
    await expect
      .poll(() => thread.evaluate((box) => box.scrollHeight === box.clientHeight))
      .toBe(true);
    const top = await offsetInThread(anchor);

    await load.click();
    await expect(turns).toHaveCount(10);
    await expect
      .poll(async () => Math.abs((await offsetInThread(anchor)) - top))
      .toBeLessThanOrEqual(1);
    await expect(anchor).toHaveText("First replayed turn.");
    await expect(jump).toHaveText("Jump to latest");

    await rebuildThroughResubscribe(sessionId, {
      conversation: { id: "same chain", kind: "conversation", seq: 1, v: AGENT_STREAM_PROTOCOL },
      earlier: "before smaller replay",
      frames: [checked, turn(18, "New while reconnecting.")],
      session_id: sessionId,
      v: 1,
    });
    await expect(thread.getByText("New while reconnecting.")).toBeVisible();
    await expect(turns).toHaveCount(11);
    await expect(thread.getByTestId("agent-history-gap")).toHaveCount(0);
    if ((await expandedState("the replayed tool call", tool)) === "shut") await tool.click();
    await expect(thread.getByTestId("agent-tool-result")).toHaveText("The live tool result.");
    await expect(anchor).toHaveText("First replayed turn.");

    await thread.evaluate((box) => box.scrollTo(0, 0));
    const secondAnchor = thread.locator('[data-message-id="turn-8"]');
    const secondTop = await offsetInThread(secondAnchor);
    await load.click();
    const orderedIds = Array.from({ length: 19 }, (_, index) => `turn-${index}`);
    await expect
      .poll(() =>
        turns.evaluateAll((elements) =>
          elements.map((element) => element.getAttribute("data-message-id"))
        )
      )
      .toEqual(orderedIds);
    await expect
      .poll(async () => Math.abs((await offsetInThread(secondAnchor)) - secondTop))
      .toBeLessThanOrEqual(1);
    await expect(load).toHaveCount(0);
    await expect(line).toHaveCount(0);

    await rebuildThroughResubscribe(sessionId, {
      earlier: "before even smaller replay",
      frames: [turn(18, "New while reconnecting."), turn(19, "New after reaching the start.")],
      session_id: sessionId,
      v: 1,
    });
    await expect(thread.getByText("New after reaching the start.")).toBeVisible();
    await expect(turns).toHaveCount(20);
    await expect(load).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two replays, a failed page read and its retry, each drawn before the next step.
test("a disjoint replay fills its gap and retries a failed page at that gap @phone", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([session]);
  const initial = "before original replay";
  const top = "before retained top";
  const bridge = "before disjoint replay";
  const retryCursor = "before part of the gap";
  const conversation = {
    id: "gap chain",
    kind: "conversation",
    seq: 1,
    v: AGENT_STREAM_PROTOCOL,
  } satisfies AgentStreamConversationFrame;
  await publishAgentStreamFrame(
    sessionId,
    {
      conversation,
      earlier: initial,
      frames: earlierPage(12, 16),
      session_id: sessionId,
      v: AGENT_STREAM_PROTOCOL,
    },
    "replay"
  );
  await publishAgentStreamHistory(sessionId, initial, earlierPage(8, 12), top);
  await publishAgentStreamHistory(sessionId, top, earlierPage(4, 8));
  await publishAgentStreamHistory(sessionId, bridge, earlierPage(20, 24), retryCursor);

  const context = await asUser(browser, "alice");
  const releaseFirstPage = Promise.withResolvers<void>();
  const releaseEarlier = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    const historyPath = `/api/v1/agents/${sessionId}/stream/history`;
    const requested: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      const before = url.searchParams.get("before");
      if (url.pathname === historyPath && before !== null) requested.push(before);
    });
    await page.route(
      (url) => url.pathname === historyPath && url.searchParams.get("before") === bridge,
      async (route) => {
        await releaseFirstPage.promise;
        await route.continue();
      }
    );
    await page.route(
      (url) => url.pathname === historyPath && url.searchParams.get("before") === initial,
      async (route) => {
        await releaseEarlier.promise;
        await route.continue();
      }
    );
    await page.goto(`/agents/${sessionId}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    const turns = thread.locator("[data-message-id]");
    const load = thread.getByRole("button", { name: "Load earlier turns" });
    await load.press("Enter");
    const loading = thread.getByRole("button", { name: "Loading earlier turns…" });
    await expect(loading).toBeDisabled();
    await expect(loading).toBeFocused();
    await page.keyboard.press("Enter");
    releaseEarlier.resolve();
    await expect(turns).toHaveCount(8);
    await expect(turns.first()).toHaveAttribute("data-message-id", "turn-8");
    await expect(load).toBeEnabled();
    await expect(load).toBeFocused();

    await rebuildThroughResubscribe(sessionId, {
      conversation,
      earlier: bridge,
      frames: earlierPage(24, 36),
      session_id: sessionId,
      v: AGENT_STREAM_PROTOCOL,
    });
    const gap = thread.getByTestId("agent-history-gap");
    await expect(gap.getByRole("button", { name: "Loading missing turns…" })).toBeDisabled();
    await expect.poll(() => requested).toEqual([initial, bridge]);
    await expect(turns).toHaveCount(20);
    await expect(
      thread.locator('[data-testid="agent-history-gap"] + [data-message-id="turn-24"]')
    ).toHaveCount(1);

    const anchor = thread.locator('[data-message-id="turn-24"]');
    await anchor.evaluate((element) => {
      const box = element.closest('[data-testid="agent-thread"]');
      if (box === null) throw new Error("turn is outside its transcript");
      box.scrollBy(0, element.getBoundingClientRect().top - box.getBoundingClientRect().top + 8);
    });
    await expect(view.getByTestId("jump-to-latest")).toBeVisible();
    await expect
      .poll(async () => Math.abs((await offsetInThread(anchor)) + 8))
      .toBeLessThanOrEqual(1);
    const position = await offsetInThread(anchor);
    releaseFirstPage.resolve();

    const retry = gap.getByRole("button", { name: "Retry missing turns" });
    await expect(retry).toBeEnabled();
    await expect(gap.getByRole("status")).toHaveText("Could not load missing turns.");
    await expect.poll(() => requested).toEqual([initial, bridge, retryCursor]);
    await expect(turns).toHaveCount(24);
    await expect(
      thread.locator('[data-testid="agent-history-gap"] + [data-message-id="turn-20"]')
    ).toHaveCount(1);
    await expect
      .poll(async () => Math.abs((await offsetInThread(anchor)) - position))
      .toBeLessThanOrEqual(1);
    await expect(load).toBeEnabled();

    const fresh = "before the disjoint replay after restart";
    await publishAgentStreamFrame(
      sessionId,
      {
        conversation,
        earlier: fresh,
        frames: earlierPage(24, 36),
        session_id: sessionId,
        v: AGENT_STREAM_PROTOCOL,
      },
      "replay"
    );
    await publishAgentStreamHistory(sessionId, fresh, earlierPage(15, 24));
    await retry.press("Enter");
    await expect(gap).toHaveCount(0);
    await expect(thread).toBeFocused();
    await expect
      .poll(() =>
        turns.evaluateAll((elements) =>
          elements.map((element) => element.getAttribute("data-message-id"))
        )
      )
      .toEqual(Array.from({ length: 28 }, (_, index) => `turn-${index + 8}`));
    await load.press("Enter");
    await expect(turns).toHaveCount(32);
    await expect(turns.first()).toHaveAttribute("data-message-id", "turn-4");
    await expect(load).toHaveCount(0);
    await expect(thread).toBeFocused();
    expect(requested).toEqual([initial, bridge, retryCursor, retryCursor, fresh, top]);
  } finally {
    releaseEarlier.resolve();
    releaseFirstPage.resolve();
    await context.close();
  }
});

// SLOW(>=2s): a first turn live before any replay, a reconnect replay, a refused gap read and two page loads.
test("earlier turns load after reconnect when the view saw its first live turn before any replay @phone", async ({
  browser,
}, testInfo) => {
  const id = crypto.randomUUID();
  await setLiveSessions([{ ...session, session_id: id }]);
  await setAgentStreamResponder(id, true);
  const beforeFive = "before turn 5";
  const beforeThree = "before turn 3";
  const [t1, t2, t3, t4, t5, t6] = [
    "First turn of the session.",
    "Second turn of the session.",
    "First turn received live.",
    "Turn missed while disconnected.",
    "First turn replayed on reconnect.",
    "Latest turn replayed on reconnect.",
  ] as const;

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    await page.goto(`/agents/${id}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    const turns = thread.locator("[data-message-id]");
    await expect(view.getByTitle("Connection to the session's conversation: Live")).toBeVisible();
    await expect(thread.getByTestId("agent-thread-empty")).toHaveText(
      "Waiting for this session to answer. A busy session can be slow to answer. Its conversation appears here when it does."
    );
    await publishAgentStreamFrame(id, turn(3, t3));
    await expect(turns).toHaveText([t3]);

    const [automatic] = await Promise.all([
      page.waitForResponse((response) => {
        const url = new URL(response.url());
        return (
          url.pathname === `/api/v1/agents/${id}/stream/history` &&
          url.searchParams.get("before") === beforeFive
        );
      }),
      rebuildThroughResubscribe(id, {
        earlier: beforeFive,
        frames: [turn(5, t5), turn(6, t6)],
        session_id: id,
        v: AGENT_STREAM_PROTOCOL,
      }),
    ]);
    expect(automatic.status()).toBe(409);
    const gap = thread.getByTestId("agent-history-gap");
    await expect(
      gap.getByRole("button", { exact: true, name: "Retry missing turns" })
    ).toBeVisible();
    await expect(turns).toHaveText([t3, t5, t6]);
    const line = thread.getByText("Earlier turns are available.", { exact: true });
    const load = thread.getByRole("button", { exact: true, name: "Load earlier turns" });
    await expect(line).toBeVisible();
    await expect(load).toBeEnabled();

    await publishAgentStreamHistory(id, beforeFive, [turn(3, t3), turn(4, t4)], beforeThree);
    await publishAgentStreamHistory(id, beforeThree, [turn(1, t1), turn(2, t2)]);
    await thread.evaluate((box) => box.scrollTo(0, 0));
    await expect(load).toBeInViewport({ ratio: 1 });
    await load.click();
    await expect(turns).toHaveText([t3, t4, t5, t6]);
    await expect(gap).toHaveCount(0);
    await expect(line).toBeVisible();
    await expect(load).toBeEnabled();

    await load.click();
    await expect(turns).toHaveText([t1, t2, t3, t4, t5, t6]);
    await expect(gap).toHaveCount(0);
    await expect(line).toHaveCount(0);
    await expect(load).toHaveCount(0);
    await expect(
      thread.getByText("This session cannot send earlier turns.", { exact: true })
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a first turn live before any replay, a reconnect replay and a refused gap read.
test("Retry of missing turns that Dispatch then refuses goes, and the focus stays in the conversation @phone", async ({
  browser,
}, testInfo) => {
  const id = crypto.randomUUID();
  await setLiveSessions([{ ...session, session_id: id }]);
  await setAgentStreamResponder(id, true);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    await page.goto(`/agents/${id}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    await expect(view.getByTitle("Connection to the session's conversation: Live")).toBeVisible();
    await publishAgentStreamFrame(id, turn(3, "First turn received live."));
    await expect(thread.locator("[data-message-id]")).toHaveCount(1);
    await rebuildThroughResubscribe(id, {
      earlier: "before turn 5",
      frames: [turn(5, "First turn replayed."), turn(6, "Latest turn replayed.")],
      session_id: id,
      v: AGENT_STREAM_PROTOCOL,
    });
    const gap = thread.getByTestId("agent-history-gap");
    const retry = gap.getByRole("button", { exact: true, name: "Retry missing turns" });
    await expect(retry).toBeEnabled();

    await page.route(`**/api/v1/agents/${id}/stream/history?**`, (route) =>
      route.fulfill({ json: { code: "FORBIDDEN", error: "no" }, status: 403 })
    );
    await retry.focus();
    await page.keyboard.press("Enter");
    await expect(gap.getByRole("button")).toHaveCount(0);
    await expect(gap).toContainText("Could not load missing turns.");
    await expect
      .poll(() => view.evaluate((element) => element.contains(document.activeElement)))
      .toBe(true);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two page reads, a Send, and a branch notice that rebuilds the whole transcript.
test("a live branch notice replaces the transcript and its cursor without losing Send or draft @phone", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    sessionId,
    {
      conversation: { id: "abandoned", kind: "conversation", seq: 1, v: AGENT_STREAM_PROTOCOL },
      earlier: "old branch cursor",
      frames: [turn(16, "A streamed turn from the old branch."), checked, result],
      session_id: sessionId,
      v: AGENT_STREAM_PROTOCOL,
    },
    "replay"
  );
  await publishAgentStreamHistory(
    sessionId,
    "old branch cursor",
    earlierPage(8, 9),
    "old page cursor"
  );

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    await page.goto(`/agents/${sessionId}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    const load = thread.getByRole("button", { name: "Load earlier turns" });
    const oldTurn = thread.getByText("A streamed turn from the old branch.");
    const oldPage = thread.getByText(/^Earlier turn 8\./);
    await expect(oldTurn).toBeVisible();
    await load.click();
    await expect(oldPage).toBeVisible();
    const tool = thread.getByTestId("agent-tool-call").getByTestId("agent-tool-header");
    await tool.click();
    await expect(thread.getByTestId("agent-tool-result")).toHaveText("The live tool result.");

    const input = view.getByTestId("agent-composer").locator("textarea");
    const sent = thread.getByText("My stored Send.", { exact: true });
    await input.fill("My stored Send.");
    await view.getByRole("button", { name: "Send", exact: true }).click();
    await expect(sent).toBeVisible();
    await input.fill("An unsent draft.");
    await input.blur();

    const notice = {
      changed: true,
      id: "replacement",
      kind: "conversation",
      seq: 90,
      v: AGENT_STREAM_PROTOCOL,
    } satisfies AgentStreamConversationFrame;
    const tiedTurn = (index: number, tie: string) => {
      const frame = turn(index, `Equal-time turn ${index}.`);
      return {
        ...frame,
        message: { ...frame.message, at: 5_000, historyTie: `${tie.repeat(42)}A` },
        seq: notice.seq + index,
      };
    };
    await publishAgentStreamFrame(
      sessionId,
      {
        conversation: notice,
        earlier: "new branch cursor",
        frames: [tiedTurn(22, "a"), tiedTurn(21, "b")],
        session_id: sessionId,
        v: AGENT_STREAM_PROTOCOL,
      },
      "replay"
    );
    await publishAgentStreamHistory(sessionId, "new branch cursor", [
      tiedTurn(24, "A"),
      tiedTurn(20, "B"),
    ]);
    await publishAgentStreamFrame(sessionId, notice);
    await expect(thread.getByText("Equal-time turn 22.")).toBeVisible();
    await expect(oldTurn).toHaveCount(0);
    await expect(oldPage).toHaveCount(0);
    await expect(tool).toHaveCount(0);
    await expect(sent).toBeVisible();
    await expect(input).toHaveValue("An unsent draft.");

    await load.click();
    const turns = thread.locator('[data-message-id^="turn-"]');
    await expect
      .poll(() =>
        turns.evaluateAll((elements) =>
          elements.map((element) => element.getAttribute("data-message-id"))
        )
      )
      .toEqual(["turn-24", "turn-20", "turn-22", "turn-21"]);
    await expect(load).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the refused history probe, then a real Send read back from what the fake listener received.
test("a session without earlier turns support still accepts Send @phone", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    sessionId,
    { frames: [turn(16, "The older plugin can still replay.")], session_id: sessionId, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    await page.goto(`/agents/${sessionId}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    await expect(thread.getByText("This session cannot send earlier turns.")).toBeVisible();
    await expect(thread.getByText("The older plugin can still replay.")).toBeVisible();
    await expect(thread.getByRole("button", { name: "Load earlier turns" })).toHaveCount(0);
    await view.getByTestId("agent-composer").locator("textarea").fill("Read the current file.");
    await view.getByRole("button", { name: "Send", exact: true }).click();
    await expect
      .poll(async () => (await getSentMessages()).map((sent) => sent.message))
      .toContain("Read the current file.");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a page load whose check for earlier turns is held, read for its place twice.
test("the turns stay where they are when the check for earlier turns answers", async ({
  browser,
}) => {
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    sessionId,
    { frames: [checked], session_id: sessionId, v: AGENT_STREAM_PROTOCOL },
    "replay"
  );
  const answer = Promise.withResolvers<void>();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const historyPath = `/api/v1/agents/${sessionId}/stream/history`;
    let checks = 0;
    await page.route(
      (url) => url.pathname === historyPath,
      async (route) => {
        checks += 1;
        await answer.promise;
        await route.continue();
      }
    );
    await page.goto(`/agents/${sessionId}/live`);
    const thread = frontLiveView(page).getByTestId("agent-thread");
    const tool = thread.getByTestId("agent-tool-call");
    await expect(thread.getByText("Waiting to check for earlier turns.")).toBeVisible();
    await expect(tool).toBeVisible();
    await expect.poll(() => checks).toBe(1);
    const top = await offsetInThread(tool);

    answer.resolve();
    await expect(thread.getByText("This session cannot send earlier turns.")).toBeVisible();
    await expect(thread.getByText("Waiting to check for earlier turns.")).toHaveCount(0);
    expect(await offsetInThread(tool)).toBe(top);
  } finally {
    answer.resolve();
    await context.close();
  }
});

// SLOW(>=2s): a reconnect whose cursorless replay is drawn beside the kept turns, the reader's place held.
test("a cursorless reconnect marks an unavailable gap between retained and replayed turns @phone", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    sessionId,
    { frames: earlierPage(0, 16), session_id: sessionId, v: AGENT_STREAM_PROTOCOL },
    "replay"
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    await page.goto(`/agents/${sessionId}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    const turns = thread.locator("[data-message-id]");
    const anchor = thread.locator('[data-message-id="turn-3"]');
    await expect(turns).toHaveCount(16);
    await expect(thread.getByText("This session cannot send earlier turns.")).toBeVisible();
    await anchor.evaluate((element) => {
      const box = element.closest('[data-testid="agent-thread"]');
      if (box === null) throw new Error("turn is outside its transcript");
      box.scrollBy(0, element.getBoundingClientRect().top - box.getBoundingClientRect().top + 8);
    });
    await expect(view.getByTestId("jump-to-latest")).toBeVisible();
    const top = await offsetInThread(anchor);

    await rebuildThroughResubscribe(sessionId, {
      frames: [turn(24, "First turn after reconnect.")],
      session_id: sessionId,
      v: AGENT_STREAM_PROTOCOL,
    });
    const gap = thread.getByTestId("agent-history-gap");
    await expect(
      gap.getByText("This session cannot send earlier turns.", { exact: true })
    ).toBeVisible();
    await expect(gap.getByRole("button")).toHaveCount(0);
    await expect(turns).toHaveCount(17);
    await expect(
      thread.locator(
        '[data-message-id="turn-15"] + [data-testid="agent-history-gap"] + [data-message-id="turn-24"]'
      )
    ).toHaveText("First turn after reconnect.");
    await expect
      .poll(async () => Math.abs((await offsetInThread(anchor)) - top))
      .toBeLessThanOrEqual(1);
    await expect(view.getByTestId("jump-to-latest")).toHaveText("Jump to latest · 1 new");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a reconnect with an empty replay, then a live turn drawn after the gap line.
test("a cursorless reconnect with no replayed turns marks the gap before the first live turn @phone", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([session]);
  await publishAgentStreamFrame(
    sessionId,
    {
      frames: [turn(0, "First retained turn."), turn(1, "Last retained turn.")],
      session_id: sessionId,
      v: AGENT_STREAM_PROTOCOL,
    },
    "replay"
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    await page.goto(`/agents/${sessionId}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    const turns = thread.locator("[data-message-id]");
    await expect(turns).toHaveText(["First retained turn.", "Last retained turn."]);

    await rebuildThroughResubscribe(sessionId, {
      frames: [
        {
          contextWindow: 100_000,
          kind: "context",
          seq: 4,
          tokens: 34_000,
          v: AGENT_STREAM_PROTOCOL,
        },
      ],
      session_id: sessionId,
      v: AGENT_STREAM_PROTOCOL,
    });
    await expect(view.getByTestId("agent-context-ring")).toContainText("34%");
    await expect(turns).toHaveText(["First retained turn.", "Last retained turn."]);

    await publishAgentStreamFrame(sessionId, turn(8, "First live turn after reconnect."));
    const gap = thread.getByTestId("agent-history-gap");
    await expect(gap).toHaveCount(1);
    const status = gap.getByRole("status");
    await expect(status.getByText("Some turns may be missing.", { exact: true })).toBeVisible();
    await expect(
      status.getByText("This session cannot send earlier turns.", { exact: true })
    ).toBeVisible();
    await expect(gap.getByRole("button")).toHaveCount(0);
    await expect(turns).toHaveText([
      "First retained turn.",
      "Last retained turn.",
      "First live turn after reconnect.",
    ]);
    await expect(
      thread.locator(
        '[data-message-id="turn-1"] + [data-testid="agent-history-gap"] + [data-message-id="turn-8"]'
      )
    ).toHaveText("First live turn after reconnect.");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two failed inline reads at the reconnect gap, then the top page that closes it.
test("a top history page proves adjacency before the reconnect gap @phone", async ({
  browser,
}, testInfo) => {
  const id = crypto.randomUUID();
  const stale = "before turn 2 on old publisher";
  const beforeThree = "before turn 3";
  const beforeFour = "before turn 4";
  const t2 = turn(2, "Retained turn.");
  const t3 = turn(3, "Turn replayed after restart.");
  const t4 = turn(4, "Turn replayed after reconnect.");
  const replay = (earlier: string, frame: AgentStreamFrame) => ({
    earlier,
    frames: [frame],
    session_id: id,
    v: AGENT_STREAM_PROTOCOL,
  });
  await setLiveSessions([{ ...session, session_id: id }]);
  await publishAgentStreamFrame(id, replay(stale, t2), "replay");

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
    const historyPath = `/api/v1/agents/${id}/stream/history`;
    const cursorFrom = (rawUrl: string) => {
      const url = new URL(rawUrl);
      return url.pathname === historyPath ? url.searchParams.get("before") : null;
    };
    let topPageReady = false;
    await page.route(
      (url) => url.pathname === historyPath,
      async (route) => {
        const before = cursorFrom(route.request().url());
        if (before === beforeFour || (before === beforeThree && !topPageReady)) {
          await route.fulfill({ json: { error: "History temporarily unavailable" }, status: 503 });
        } else {
          await route.continue();
        }
      }
    );
    await page.goto(`/agents/${id}/live`);
    const thread = frontLiveView(page).getByTestId("agent-thread");
    const turns = thread.locator("[data-message-id]");
    const load = thread.getByRole("button", { exact: true, name: "Load earlier turns" });
    const gapBefore = (index: number) =>
      thread.locator(`[data-testid="agent-history-gap"]:has(+ [data-message-id="turn-${index}"])`);
    const retry = (index: number) =>
      gapBefore(index).getByRole("button", { exact: true, name: "Retry missing turns" });
    await expect(turns).toHaveText(["Retained turn."]);
    await expect(load).toBeEnabled();

    await publishAgentStreamFrame(id, replay(beforeThree, t3), "replay");
    const [expired, firstInline] = await Promise.all([
      page.waitForResponse((response) => cursorFrom(response.url()) === stale),
      page.waitForResponse((response) => cursorFrom(response.url()) === beforeThree),
      load.click(),
    ]);
    expect(expired.status()).toBe(409);
    expect(firstInline.status()).toBe(503);
    await expect(turns).toHaveText(["Retained turn.", "Turn replayed after restart."]);
    await expect(retry(3)).toBeEnabled();

    const [relocatedInline] = await Promise.all([
      page.waitForResponse((response) => cursorFrom(response.url()) === beforeFour),
      rebuildThroughResubscribe(id, replay(beforeFour, t4)),
    ]);
    expect(relocatedInline.status()).toBe(503);
    const orderedIds = ["turn-2", "turn-3", "turn-4"];
    const drawnIds = () =>
      turns.evaluateAll((rows) => rows.map((row) => row.getAttribute("data-message-id")));
    await expect.poll(drawnIds).toEqual(orderedIds);
    await expect(retry(3)).toBeEnabled();
    await expect(retry(4)).toBeEnabled();
    await expect(load).toBeEnabled();

    await publishAgentStreamHistory(
      id,
      beforeThree,
      [{ ...t2, seq: AGENT_STREAM_TRANSCRIPT_SEQ }],
      "before turn 2"
    );
    topPageReady = true;
    await thread.evaluate((box) => box.scrollTo(0, 0));
    const [topPage] = await Promise.all([
      page.waitForResponse((response) => new URL(response.url()).pathname === historyPath),
      load.click(),
    ]);
    expect(cursorFrom(topPage.url())).toBe(beforeThree);
    expect(topPage.status()).toBe(200);
    await expect(gapBefore(3)).toHaveCount(0);
    await expect.poll(drawnIds).toEqual(orderedIds);
  } finally {
    await context.close();
  }
});

const socketRebuilds = [
  { close: 4001, cut: rotateLiveSockets, name: "a rotation of the live socket" },
  { close: 1012, cut: disconnectLiveSockets, name: "a reconnect after the live socket is cut" },
] as const;

for (const rebuild of socketRebuilds) {
  // SLOW(>=2s): a real socket reconnect, the new replay and the kept turns' render must finish.
  test(`${rebuild.name} keeps every turn the view showed, in order, with no line between them @phone`, async ({
    browser,
  }, testInfo) => {
    const id = crypto.randomUUID();
    const conversation = {
      id: "socket chain",
      kind: "conversation",
      seq: 1,
      v: AGENT_STREAM_PROTOCOL,
    } satisfies AgentStreamConversationFrame;
    const text = (index: number) => `Turn ${index} of the session.`;
    const range = (from: number, to: number) =>
      Array.from({ length: to - from }, (_, offset) => from + offset);
    const turnsOf = (from: number, to: number) =>
      range(from, to).map((index) => turn(index, text(index)));
    const idsOf = (from: number, to: number) => range(from, to).map((index) => `turn-${index}`);
    await setLiveSessions([{ ...session, session_id: id }]);
    await publishAgentStreamFrame(
      id,
      { conversation, frames: turnsOf(0, 5), session_id: id, v: AGENT_STREAM_PROTOCOL },
      "replay"
    );

    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      if (testInfo.project.name === "iphone") await page.setViewportSize(phone);
      const closes: (number | undefined)[] = [];
      await page.routeWebSocket(isLiveSocketUrl, (route) =>
        connect(route, (code) => closes.push(code))
      );
      await page.goto(`/agents/${id}/live`);
      const thread = frontLiveView(page).getByTestId("agent-thread");
      const rows = thread.locator("[data-message-id]");
      const drawnIds = () =>
        rows.evaluateAll((elements) =>
          elements.map((element) => element.getAttribute("data-message-id"))
        );
      await expect.poll(drawnIds).toEqual(idsOf(0, 5));
      await publishAgentStreamFrame(id, turn(5, text(5)));
      await publishAgentStreamFrame(id, turn(6, text(6)));
      await expect.poll(drawnIds).toEqual(idsOf(0, 7));

      await publishAgentStreamFrame(
        id,
        {
          conversation,
          earlier: "before turn 3",
          frames: turnsOf(3, 8),
          session_id: id,
          v: AGENT_STREAM_PROTOCOL,
        },
        "replay"
      );
      await rebuild.cut();
      await expect.poll(() => closes).toEqual([rebuild.close]);
      await expect(thread.getByText(text(7), { exact: true })).toBeVisible();
      await expect.poll(drawnIds).toEqual(idsOf(0, 8));
      await expect(thread.getByTestId("agent-history-gap")).toHaveCount(0);
    } finally {
      await context.close();
    }
  });
}

test("a picture in a person's message shows from its pieces, read through the history route @phone", async ({
  browser,
}, testInfo) => {
  const id = crypto.randomUUID();
  await setLiveSessions([{ ...session, session_id: id }]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 180, width: 320 });
    await page.setContent(
      '<body style="margin:0;background:#1d4ed8;color:#fff;font:600 32px sans-serif;display:grid;place-items:center;height:100vh">Build 42 passed</body>'
    );
    const png = await page.screenshot({ scale: "css", type: "png" });
    const data = png.toString("base64");
    const cut = Math.floor(data.length / 8) * 4;
    await page.setViewportSize(
      testInfo.project.name === "iphone" ? phone : { height: 900, width: 1440 }
    );
    await publishAgentStreamImagePiece(id, "picture-1", data.slice(0, cut), "picture-2");
    await publishAgentStreamImagePiece(id, "picture-2", data.slice(cut));
    await publishAgentStreamFrame(
      id,
      {
        earlier: null,
        frames: [
          {
            kind: "message",
            message: {
              at: 1_000,
              id: "turn-picture",
              images: [{ bytes: png.length, cursor: "picture-1", mimeType: "image/png" }],
              parts: [
                { text: "The build page after the fix.", type: "text" },
                { text: "[image]", type: "text" },
              ],
              role: "user",
              streaming: false,
            },
            seq: 2,
            v: 1,
          },
        ],
        session_id: id,
        v: AGENT_STREAM_PROTOCOL,
      },
      "replay"
    );
    const pieces: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname === `/api/v1/agents/${id}/stream/history`) {
        pieces.push(url.searchParams.get("before") ?? "");
      }
    });

    await page.goto(`/agents/${id}/live`);
    const message = frontLiveView(page)
      .getByTestId("agent-thread")
      .locator('[data-message-id="turn-picture"]');
    const picture = message.getByRole("img", { name: /^PNG from the conversation, / });
    await expect(message).toContainText("The build page after the fix.");
    await expect(picture).toBeVisible();
    await expect
      .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth))
      .toBe(320);
    await expect(message).not.toContainText("[image]");
    expect(pieces).toEqual(["picture-1", "picture-2"]);
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await expect(picture).toBeVisible();
      await page.screenshot({
        path: testInfo.outputPath(`agent-picture-${testInfo.project.name}-${colorScheme}.png`),
      });
    }
    await page.emulateMedia({ colorScheme: "light" });
  } finally {
    await context.close();
  }
});

const MEASURED_PICTURES = 20;
const PICTURE_SIDE = 366;

function noisePictures([count, side]: readonly [number, number]): string[] {
  return Array.from({ length: count }, () => {
    const canvas = document.createElement("canvas");
    canvas.width = side;
    canvas.height = side;
    const context = canvas.getContext("2d");
    if (context === null) throw new Error("No 2D canvas");
    const pixels = context.createImageData(side, side);
    for (let at = 0; at < pixels.data.length; at += 65_536) {
      crypto.getRandomValues(pixels.data.subarray(at, at + 65_536));
    }
    for (let at = 3; at < pixels.data.length; at += 4) pixels.data[at] = 255;
    context.putImageData(pixels, 0, 0);
    return canvas.toDataURL("image/png").slice("data:image/png;base64,".length);
  });
}

function recordPictureScreen(): void {
  const record: { textAt?: number; shownAt?: number } = {};
  Object.assign(window, { __pictureScreen: record });
  const observer = new MutationObserver(() => {
    if (document.querySelector('[data-message-id="measured-19"]') === null) return;
    record.textAt = performance.now();
    observer.disconnect();
  });
  observer.observe(document, { childList: true, subtree: true });
}

function picturesInViewShown(): boolean {
  const record = (window as unknown as { __pictureScreen: { shownAt?: number } }).__pictureScreen;
  const roots = [...document.querySelectorAll('[data-testid="agent-image"]')].filter((root) => {
    const box = root.getBoundingClientRect();
    return box.bottom > 0 && box.top < window.innerHeight;
  });
  const shown =
    roots.length > 0 &&
    roots.every((root) => {
      const image = root.querySelector("img");
      return image?.complete === true && image.naturalWidth > 0;
    });
  if (shown) record.shownAt ??= performance.now();
  return shown;
}

test("twenty pictures of about 400 KB show in the live view within its first-screen bound, fastest of three loads", async ({
  browser,
}, testInfo) => {
  const pictured = crypto.randomUUID();
  const plain = crypto.randomUUID();
  await setLiveSessions([
    { ...session, session_id: pictured },
    { ...session, session_id: plain },
  ]);
  const maker = await asUser(browser, "alice");
  const pictures = await (await maker.newPage()).evaluate(noisePictures, [
    MEASURED_PICTURES,
    PICTURE_SIDE,
  ] as const);
  await maker.close();
  const sizes = pictures.map((data) => Buffer.from(data, "base64").length);
  for (const [index, data] of pictures.entries()) {
    const cut = Math.floor(data.length / 8) * 4;
    await publishAgentStreamImagePiece(
      pictured,
      `measured-${index}-a`,
      data.slice(0, cut),
      `measured-${index}-b`
    );
    await publishAgentStreamImagePiece(pictured, `measured-${index}-b`, data.slice(cut));
  }
  const replay = (withPictures: boolean, id: string): Record<string, unknown> => ({
    earlier: null,
    frames: pictures.map((_, index) => ({
      kind: "message",
      message: {
        at: 1_000 + index * 100,
        id: `measured-${index}`,
        ...(withPictures && {
          images: [
            { bytes: sizes[index] ?? 0, cursor: `measured-${index}-a`, mimeType: "image/png" },
          ],
        }),
        parts: [
          { text: `Picture ${index + 1} of the run.`, type: "text" },
          { text: "[image]", type: "text" },
        ],
        role: "user",
        streaming: false,
      },
      seq: index + 2,
      v: 1,
    })),
    session_id: id,
    v: AGENT_STREAM_PROTOCOL,
  });
  await publishAgentStreamFrame(pictured, replay(true, pictured), "replay");
  await publishAgentStreamFrame(plain, replay(false, plain), "replay");

  const load = async (id: string, withPictures: boolean) => {
    const context = await asUser(browser, "alice");
    try {
      await context.addInitScript(recordPictureScreen);
      const page = await context.newPage();
      await page.setViewportSize({ height: 900, width: 1440 });
      const reads: string[] = [];
      page.on("request", (request) => {
        const url = new URL(request.url());
        if (url.pathname === `/api/v1/agents/${id}/stream/history`) {
          reads.push(url.searchParams.get("before") ?? "");
        }
      });
      await page.goto(`/agents/${id}/live`, { waitUntil: "commit" });
      await expect(
        frontLiveView(page).getByTestId("agent-thread").locator('[data-message-id="measured-19"]')
      ).toBeVisible();
      if (withPictures) {
        await page.waitForFunction(picturesInViewShown, undefined, { timeout: 15_000 });
        await page.waitForFunction(
          (count) =>
            [...document.querySelectorAll('[data-testid="agent-image"] img')].filter(
              (image) =>
                image instanceof HTMLImageElement && image.complete && image.naturalWidth > 0
            ).length === count,
          MEASURED_PICTURES,
          { timeout: 30_000 }
        );
      }
      const allAt = withPictures ? await page.evaluate(() => performance.now()) : undefined;
      const record = await page.evaluate(
        () =>
          (window as unknown as { __pictureScreen: { textAt?: number; shownAt?: number } })
            .__pictureScreen
      );
      if (withPictures) {
        await page.screenshot({ path: testInfo.outputPath("agent-pictures-measured.png") });
      }
      return { ...record, allAt, reads: reads.length };
    } finally {
      await context.close();
    }
  };

  type Sample = { textAt?: number; shownAt?: number; allAt?: number; reads: number };
  const samples: { plain: Sample; pictured: Sample }[] = [];
  for (let sample = 0; sample < 3; sample += 1) {
    samples.push({ pictured: await load(pictured, true), plain: await load(plain, false) });
  }
  const measured = JSON.stringify({ samples, sizes });
  console.log(`picture-screen ${measured}`);
  await testInfo.attach("picture-screen.json", {
    body: measured,
    contentType: "application/json",
  });
  for (const { pictured: shown } of samples) {
    expect(shown.reads).toBe(MEASURED_PICTURES * 2);
  }
  expect(
    Math.min(...samples.map((sample) => sample.pictured.shownAt ?? Number.POSITIVE_INFINITY)),
    measured
  ).toBeLessThanOrEqual(FIRST_SCREEN_BOUND_MS);
});
