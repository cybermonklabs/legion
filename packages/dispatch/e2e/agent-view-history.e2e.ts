import type { AgentStreamFrame } from "@legion/contracts";

import { type FakeSession, getSentMessages, setLiveSessions } from "./agents";
import {
  publishAgentStreamFrame,
  publishAgentStreamHistory,
  rebuildThroughResubscribe,
} from "./api";
import { frontLiveView } from "./live-views";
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

function turn(index: number, text: string): AgentStreamFrame {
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

// The phone case exercises the same prepend and scroll limit in a 390 px viewport.
test("earlier turns load one page at a time and stay on screen after a smaller replay @phone", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([session]);
  const beforeReplay = "before replay + /";
  const beforePage = "before first page";
  await publishAgentStreamFrame(
    sessionId,
    {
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
    const tool = thread.getByTestId("agent-tool-call").getByRole("button");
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

    // The next replay advertises a cursor at its newer boundary and omits the old tool result.
    // The next press must still use the cursor from the page we already read.
    await rebuildThroughResubscribe(sessionId, {
      earlier: "before smaller replay",
      frames: [checked, turn(18, "New while reconnecting.")],
      session_id: sessionId,
      v: 1,
    });
    await expect(thread.getByText("New while reconnecting.")).toBeVisible();
    await expect(turns).toHaveCount(11);
    if ((await tool.getAttribute("aria-expanded")) === "false") await tool.click();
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
      frames: [turn(19, "New after reaching the start.")],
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
