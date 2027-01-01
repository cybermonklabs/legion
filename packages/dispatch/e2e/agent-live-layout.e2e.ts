/** @stack real the live agent composer displays the refusal from a Send press, and draws Stop for
 *  the running turn that the live relay carries. */
import { type FakeSession, setLiveSessions } from "./agents";
import {
  acceptAgentDelivery,
  createAgentMessage,
  publishAgentStreamFrame,
  uploadAgentPicture,
} from "./api";
import { LARGE_FONT, setDefaultFont } from "./default-font";
import { nextFrames } from "./frames";
import { frontLiveView } from "./live-views";
import { expectClearPresses, readPresses } from "./press-areas";
import { holdPosts } from "./sends";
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

async function publishRunningTurn(): Promise<void> {
  const replay = replayOf(HINT_ID);
  const running = { kind: "turn", running: true, seq: 5, stoppable: true, turnId: "turn-1", v: 1 };
  await setLiveSessions([session(HINT_ID, "Scribe")]);
  await publishAgentStreamFrame(
    HINT_ID,
    { ...replay, frames: [...replay.frames, running] },
    "replay"
  );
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
  await publishRunningTurn();
  const names = ["Attach file", "Send", "Stop"];

  const mouse = await asUser(browser, "alice");
  try {
    const page = await mouse.newPage();
    await page.goto(livePath(HINT_ID));
    const composer = frontLiveView(page).getByTestId("agent-composer");
    await expect(composer.getByRole("button", { exact: true, name: "Stop" })).toBeVisible();
    const field = composer.locator("textarea");
    const lineHeight = (await field.boundingBox())?.height ?? 0;
    for (const words of ["", "Read the notes.\nThen the plan.\nThen write."]) {
      await field.fill(words);
      const where = words === "" ? "beside one line" : "beside three lines";
      const box = await field.boundingBox();
      if (words !== "") expect(box?.height, where).toBeGreaterThan(lineHeight);
      for (const name of names) {
        const face = await composer.getByRole("button", { exact: true, name }).boundingBox();
        if (box === null || face === null) throw new Error(`"${name}" or the box is not drawn`);
        expect.soft(face.height, `the height of "${name}" ${where}`).toBe(28);
        expect
          .soft(face.y + face.height / 2, `the middle of "${name}" ${where}`)
          .toBeCloseTo(box.y + box.height - lineHeight / 2, 0);
      }
    }
  } finally {
    await mouse.close();
  }

  const touch = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await touch.newPage();
    await page.goto(livePath(HINT_ID));
    const composer = frontLiveView(page).getByTestId("agent-composer");
    await expect(composer.getByRole("button", { exact: true, name: "Stop" })).toBeVisible();
    for (const width of [390, 820, 1024, 1280]) {
      await page.setViewportSize({ height: 900, width });
      await nextFrames(page);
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

// SLOW(>=2s): a live view with a running turn and an upload held open, read at three widths with two
// fonts.
test("while a file uploads in a running turn, every button beside the message box stays inside it on a narrow phone, with large letters too", async ({
  browser,
}) => {
  await publishRunningTurn();
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    const upload = await holdPosts(page, `**/api/v1/agents/${HINT_ID}/artifacts`);
    try {
      await page.goto(livePath(HINT_ID));
      const composer = frontLiveView(page).getByTestId("agent-composer");
      const buttons = composer.getByRole("button");
      const field = composer.locator("textarea");
      await expect(composer.getByRole("button", { exact: true, name: "Stop" })).toBeVisible();
      await field.fill("Read the notes I attach.");
      await composer.locator('input[type="file"]').setInputFiles({
        buffer: Buffer.from("Notes for the designer.\n"),
        mimeType: "text/plain",
        name: "notes.txt",
      });
      await expect.poll(upload.posts).toBe(1);
      await expect(
        composer.getByRole("button", { exact: true, name: "Uploading file…" })
      ).toBeVisible();
      await field.blur();
      for (const font of [16, LARGE_FONT]) {
        await setDefaultFont(page, font);
        for (const width of [390, 360, 320]) {
          await page.setViewportSize({ height: 844, width });
          await nextFrames(page);
          const where = `at ${width} px with a font of ${font} px`;
          const room = await composer.boundingBox();
          if (room === null) throw new Error("the composer is not drawn");
          const outside = await buttons.evaluateAll(
            (all, right) =>
              all
                .map((button) => ({
                  name: button.getAttribute("aria-label") ?? button.textContent,
                  px: Math.round(button.getBoundingClientRect().right - right),
                }))
                .filter(({ px }) => px > 0),
            room.x + room.width
          );
          expect.soft(outside, `the buttons outside the composer ${where}`).toEqual([]);
          expect
            .soft((await field.boundingBox())?.width ?? 0, `the width of the box ${where}`)
            .toBeGreaterThanOrEqual(3 * font);
          await expectClearPresses(buttons, where);
        }
      }
    } finally {
      upload.release();
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a Send that its session took before it left the live list, drawn at two widths by touch.
test("Send again has words as large as the line it stands on, and by touch its press stays off the picture that ends the message", async ({
  browser,
}) => {
  const conversation = { id: `session:${HINT_ID}`, kind: "conversation", seq: 0, v: 1 };
  await setLiveSessions([session(HINT_ID, "Scribe")]);
  await publishAgentStreamFrame(HINT_ID, { ...replayOf(HINT_ID), conversation }, "replay");
  const slug = await uploadAgentPicture(HINT_ID, "fixed-page.png");
  const picture = `![The fixed page](dispatch://agent/${HINT_ID}/artifact/${slug})`;
  const stored = await createAgentMessage(
    HINT_ID,
    { body: `The page after the fix:\n\n${picture}`, delivery: "steer" },
    { login: "alice" }
  );
  await acceptAgentDelivery(stored.id, 1, { id: HINT_ID, kind: "session" });
  await setLiveSessions([]);
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    await page.goto(livePath(HINT_ID));
    const message = frontLiveView(page)
      .getByTestId("agent-thread")
      .locator("[data-message-id]")
      .filter({ hasText: "The page after the fix:" });
    const sendAgain = message.getByRole("button", { exact: true, name: "Send again" });
    await expect(sendAgain).toBeVisible();
    const shown = message.locator("[data-dispatch-picture]").getByRole("img");
    await expect(shown).toBeVisible();
    const letters = (node: Element) => getComputedStyle(node).fontSize;
    const beside = await sendAgain.locator("xpath=preceding-sibling::span").evaluate(letters);
    await expect.soft(sendAgain).toHaveCSS("font-size", beside);
    for (const width of [390, 1280]) {
      await page.setViewportSize({ height: 900, width });
      await nextFrames(page);
      const where = `at ${width} px`;
      const [read] = await readPresses(sendAgain);
      const face = await sendAgain.boundingBox();
      const above = await shown.boundingBox();
      if (read === undefined || face === null || above === null) {
        throw new Error("Send again or the picture is not drawn");
      }
      expect.soft(face.height, `the height of Send again ${where}`).toBe(width < 768 ? 36 : 28);
      expect.soft(read.press.height, `the press of Send again ${where}`).toBeGreaterThanOrEqual(44);
      expect.soft(read.faults, `what the press of Send again lies over ${where}`).toEqual([]);
      expect
        .soft(face.y + face.height / 2 - read.press.height / 2, `the top of the press ${where}`)
        .toBeGreaterThanOrEqual(Math.floor(above.y + above.height));
    }
  } finally {
    await context.close();
  }
});
