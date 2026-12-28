/** @stack real Replay a long event in the active agent view and tap the edge of its fold control. */
import { listedSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";

test.use({
  launchOptions: {
    args: [
      "--blink-settings=primaryPointerType=4,availablePointerTypes=6,primaryHoverType=2,availableHoverTypes=3",
    ],
  },
});

for (const phone of [false, true]) {
  const profile = phone ? "phone @phone @phone-only" : "desktop with touch";
  test(`the event fold control opens from the edge of its 44 px target on ${profile}`, async ({
    browserName,
    page,
  }) => {
    test.skip(browserName !== "chromium", "Chromium drives the two physical pointer profiles");
    await page.setViewportSize({ height: 900, width: phone ? 390 : 1024 });
    const sessionId = sessionIds.tester;
    await setLiveSessions([listedSession(sessionId, "Tester")]);
    const body = "One\nTwo\nThree\nFour\nFive\nSix\nEnd of event";
    await publishAgentStreamFrame(
      sessionId,
      {
        frames: [
          {
            kind: "message",
            message: {
              at: 1_000,
              id: "e:omp:fold",
              parts: [
                { text: "Runtime event:", type: "text" },
                { text: body, type: "text" },
              ],
              role: "user",
              streaming: false,
            },
            seq: 1,
            v: 1,
          },
        ],
        session_id: sessionId,
        v: 1,
      },
      "replay"
    );
    await page.goto(`/agents/${sessionId}/live`);
    const event = frontLiveView(page).getByTestId("agent-message-event");
    const toggle = event.getByRole("button", { name: "Show full event" });
    const shown = event.getByTestId("agent-event-body");
    await expect(toggle).toBeVisible();
    await expect(shown).not.toContainText("End of event");
    await toggle.scrollIntoViewIfNeeded();
    const target = await toggle.evaluate((button) => {
      const box = button.getBoundingClientRect();
      const x = box.x + box.width / 2;
      const y = box.y + box.height / 2;
      const missed = [];
      for (const dx of [-21, 0, 21]) {
        for (const dy of [-21, 0, 21]) {
          if (!button.contains(document.elementFromPoint(x + dx, y + dy))) missed.push([dx, dy]);
        }
      }
      return {
        coarse: matchMedia("(any-pointer: coarse)").matches,
        fine: matchMedia("(pointer: fine)").matches,
        height: box.height,
        missed,
        x,
        y,
      };
    });
    expect(target.coarse).toBe(true);
    expect(target.fine).toBe(!phone);
    expect(target.height).toBe(phone ? 36 : 28);
    expect(target.missed, "the 44 px event fold target").toEqual([]);
    const session = await page.context().newCDPSession(page);
    try {
      await session.send("Input.dispatchTouchEvent", {
        type: "touchStart",
        touchPoints: [{ x: target.x, y: target.y - 21 }],
      });
      await session.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    } finally {
      await session.detach();
    }
    await expect(shown).toContainText("End of event");
    await expect(event.getByRole("button", { name: "Hide full event" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );
  });
}
