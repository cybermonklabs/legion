/** @stack real
 * Ask tool frames come from a fixture, not an Oh My Pi host, and reach the browser through
 * the real Dispatch stream. Dispatch stores the chat reply and delivers it to the same
 * session through the listener fixture.
 */
import { AGENT_STREAM_LIMITS, type AgentStreamFrame, capAgentStreamText } from "@legion/contracts";

import { getSentMessages, listedSession, setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
import { expect, test } from "./test";

function questionFields(question: string): string {
  return `
    <p style="color: gray">Both plans can roll back. Compare cost &amp; time.</p>
    <fieldset><legend>${question}</legend>
      <label><input type="radio" name="plan" value="plan_a" aria-label="Ignored wrapping fallback">Canary &amp; monitor</label>
      <label><input type="radio" name="plan" value="plan_b"><img src="/native-preview.png" alt="Staged &lt;rollout&gt;"></label>
      <input type="radio" name="plan" value="plan_c" aria-label="Parallel &amp; check" title="Ignored title fallback">
      <input type="radio" name="plan" value="plan_d" title="Blue &amp; green">
      <input type="radio" id="manual-plan" name="plan" value="plan_e" aria-label="Ignored associated fallback">
      <label for="manual-plan">Manual rollout</label>
    </fieldset>
    <label>Review window<select name="review"><option value="window_0">Same day</option><option value="window_1">Next morning</option></select></label>
    <input type="hidden" name="key" value="terminal_only_value">
    <textarea name="notes">terminal_only_draft</textarea>
    <img src="/native-preview.png" alt="Terminal diagram">
  `;
}

function toolFrame(seq: number, id: string, argsText: string, streaming = false, toolName = "ask") {
  return {
    kind: "message",
    message: {
      at: 1_000,
      id,
      parts: [{ argsText, toolCallId: id, toolName, type: "tool-call" }],
      role: "assistant",
      streaming,
    },
    seq,
    v: 1,
  } satisfies AgentStreamFrame;
}

test("native questions appear before disclosure and take a chat reply", async ({ page }) => {
  const sessionId = "01a0e0c1-0000-7000-8000-00000000d335";
  const designer = listedSession(sessionId, "Designer");
  await setLiveSessions([
    { ...designer, capabilities: [...(designer.capabilities ?? []), "steer"] },
  ]);
  const question = "Which release plan should we use?";
  const html = `<form style="max-width: 40em">${questionFields(question)}</form>`;
  const argsText = JSON.stringify({ html }, null, 2);
  const clipped = capAgentStreamText(
    JSON.stringify({ html: html + "x".repeat(AGENT_STREAM_LIMITS.toolChars) }, null, 2),
    AGENT_STREAM_LIMITS.toolChars
  );
  await publishAgentStreamFrame(
    sessionId,
    {
      frames: [
        toolFrame(1, "replayed", argsText),
        toolFrame(2, "clipped", clipped),
        toolFrame(3, "other-tool", argsText, false, "read"),
      ],
      session_id: sessionId,
      v: 1,
    },
    "replay"
  );
  let imageRequests = 0;
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === "/native-preview.png") imageRequests += 1;
  });
  await page.goto(`/agents/${sessionId}/live`);

  const view = frontLiveView(page);
  const pending = view.getByTestId("agent-native-question");
  const words = pending.getByText(question);
  await expect(words).toBeVisible();
  await expect
    .poll(async () => (await words.innerText()).split("\n"))
    .toEqual([
      "Both plans can roll back. Compare cost & time.",
      question,
      "Canary & monitor",
      "Staged <rollout>",
      "Parallel & check",
      "Blue & green",
      "Manual rollout",
      "Review window",
      "Same day",
      "Next morning",
    ]);
  await expect(
    pending.getByText(
      "Reply in the message box with Delivery mode set to Send. " +
        "If this question stays here after your message is sent, the form is still open, " +
        "and the agent reads your message only once the form is answered or closed " +
        "where the session runs.",
      { exact: true }
    )
  ).toBeVisible();
  await expect(pending.locator("form, input, select, textarea, img")).toHaveCount(0);
  const tools = view.getByTestId("agent-tool-call");
  await expect(tools).toHaveCount(3);
  await expect(pending).toHaveCount(1);
  const replayed = view.locator('[data-message-id="replayed"]').getByTestId("agent-tool-call");
  const disclosure = replayed.getByRole("button");
  await expect(disclosure).toHaveAttribute("aria-expanded", "false");

  const mode = view.getByRole("combobox", { name: "Delivery mode" });
  await expect(mode).toHaveText("Send");
  await mode.click();
  await expect(
    page.getByRole("listbox", { name: "Delivery mode" }).getByRole("option", { selected: true })
  ).toHaveText("Send");
  await page.keyboard.press("Escape");
  const composer = view.getByTestId("agent-composer");
  const input = composer.locator("textarea");
  const reply = "Use Canary & monitor and review it the same day.";
  await input.fill(reply);
  await expect(composer.getByRole("button", { name: "Send", exact: true })).toBeEnabled();
  await input.press("Enter");
  await expect
    .poll(async () =>
      (await getSentMessages()).map((sent) => {
        const payload = JSON.parse(String(sent.payload)) as { delivery: { mode: string } };
        return { message: sent.message, mode: payload.delivery.mode, session: sent.target_session };
      })
    )
    .toEqual([{ message: reply, mode: "steer", session: sessionId }]);
  await expect(words).toBeVisible();

  // The harness supplies the result that the runtime emits when a Send interrupts the turn.
  await publishAgentStreamFrame(sessionId, {
    kind: "tool-result",
    result: {
      at: 2_000,
      isError: true,
      output: "Ask interrupted by message",
      toolCallId: "replayed",
      toolName: "ask",
    },
    seq: 4,
    v: 1,
  } satisfies AgentStreamFrame);
  await expect(pending).toHaveCount(0);
  await expect(disclosure).toHaveAttribute("aria-expanded", "false");
  await disclosure.click();
  await expect(replayed.getByTestId("agent-tool-result")).toHaveText("Ask interrupted by message");

  // Both streaming snapshots already contain enough text and fields to form a preview.
  const liveQuestion = "Which rollout plan should we use?";
  const openForm = `<form>${questionFields(liveQuestion)}`;
  const snapshots = [
    {
      id: "streamed-fragment",
      partial: `<fieldset><legend>${liveQuestion}</legend><label><input name="plan">Release plan</label>`,
      settled: questionFields(liveQuestion),
    },
    { id: "streamed-form", partial: `${openForm}<!-- </form> -->`, settled: openForm },
  ];
  for (const [index, { id, partial, settled }] of snapshots.entries()) {
    const seq = 5 + index * 2;
    const message = view.locator(`[data-message-id="${id}"]`);
    const tool = message.getByTestId("agent-tool-call");
    const preview = tool.getByTestId("agent-native-question");
    const button = tool.getByRole("button");
    await publishAgentStreamFrame(
      sessionId,
      toolFrame(seq, id, JSON.stringify({ html: partial }), true)
    );
    await expect(button).toHaveAttribute("aria-expanded", "false");
    await expect(preview).toHaveCount(0);

    await publishAgentStreamFrame(
      sessionId,
      toolFrame(seq + 1, id, JSON.stringify({ html: settled }))
    );
    await expect(preview.getByText(liveQuestion)).toBeVisible();
    await expect(button).toHaveAttribute("aria-expanded", "false");
  }
  expect(imageRequests).toBe(0);
});
