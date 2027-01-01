/** @stack real the live agent composer displays the refusal from a Send press, and draws Stop for
 *  the running turn that the live relay carries. */
import { type FakeSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
import { readPresses } from "./press-areas";
import { expect, test } from "./test";
import { asUser } from "./users";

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

function replayOf(sessionID: string): { frames: unknown[] } & Record<string, unknown> {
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

// SLOW(>=2s): two sign-ins, and a live view with a running turn drawn once with a mouse and at four
// widths by touch.
test("Attach file, Send and Stop stand in the middle of the box's last line, and by touch each takes a 44 px press that reaches over no neighbour", async ({
  browser,
}) => {
  const replay = replayOf(HINT_ID);
  const running = { kind: "turn", running: true, seq: 5, stoppable: true, turnId: "turn-1", v: 1 };
  await setLiveSessions([session(HINT_ID, "Scribe")]);
  await publishAgentStreamFrame(
    HINT_ID,
    { ...replay, frames: [...replay.frames, running] },
    "replay"
  );
  const names = ["Attach file", "Send", "Stop"];

  const mouse = await asUser(browser, "alice");
  try {
    const page = await mouse.newPage();
    await page.goto(livePath(HINT_ID));
    const composer = frontLiveView(page).getByTestId("agent-composer");
    await expect(composer.getByRole("button", { exact: true, name: "Stop" })).toBeVisible();
    const box = await composer.locator("textarea").boundingBox();
    for (const name of names) {
      const face = await composer.getByRole("button", { exact: true, name }).boundingBox();
      if (box === null || face === null) throw new Error(`"${name}" or the box is not drawn`);
      expect.soft(face.height, `the height of "${name}"`).toBe(28);
      expect
        .soft(face.y + face.height / 2, `the middle of "${name}"`)
        .toBeCloseTo(box.y + box.height / 2, 0);
    }
  } finally {
    await mouse.close();
  }

  const touch = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await touch.newPage();
    for (const width of [390, 820, 1024, 1280]) {
      await page.setViewportSize({ height: 900, width });
      await page.goto(livePath(HINT_ID));
      const composer = frontLiveView(page).getByTestId("agent-composer");
      await expect(composer.getByRole("button", { exact: true, name: "Stop" })).toBeVisible();
      const read = await readPresses(composer.getByRole("button"));
      expect(read.map(({ name }) => name)).toEqual(names);
      for (const { faults, name, press } of read) {
        const where = `"${name}" at ${width} px`;
        expect
          .soft(Math.min(press.height, press.width), `the press of ${where}`)
          .toBeGreaterThanOrEqual(44);
        expect.soft(faults, `what the press of ${where} lies over`).toEqual([]);
      }
    }
  } finally {
    await touch.close();
  }
});
