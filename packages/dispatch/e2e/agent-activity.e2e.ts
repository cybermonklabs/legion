/** @stack real the pane and the pills are drawn from the to-do frame a session publishes, which the
 *  live relay carries, and only a laid-out page can lose the line a person reads as its width moves */
import { setLiveSessions } from "./agents";
import { publishAgentStreamFrame } from "./api";
import { frontLiveView } from "./live-views";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const SESSION_ID = "01a0e812-0004-7000-8000-000000000001";
const PARAGRAPHS = Array.from(
  { length: 60 },
  (_, index) =>
    `Paragraph ${index}. ${"The importer reads each file in turn and keeps its header row, so a column that moved still lands in the right field. ".repeat(3)}`
);

/** The paragraph across the middle of the thread, and its top under the thread's own. */
function middleParagraph(thread: Locator): Promise<{ text: string; top: number }> {
  return thread.evaluate((box) => {
    const edge = box.getBoundingClientRect().top;
    const middle = edge + box.clientHeight / 2;
    const paragraph = [...box.querySelectorAll("p")].find(
      (each) => each.getBoundingClientRect().bottom > middle
    );
    if (paragraph === undefined) throw new Error("no paragraph is across the thread's middle");
    return {
      text: (paragraph.textContent ?? "").slice(0, 14),
      top: Math.round(paragraph.getBoundingClientRect().top - edge),
    };
  });
}

// SLOW(>=2s): a live view opened on a long turn, a frame waited on, and the pane closed and opened
test("the pane opens with the session's first to-do list, closes to a pill and opens again, and the paragraph being read stays in its place", async ({
  browser,
}) => {
  await setLiveSessions([
    {
      capabilities: ["aside", "btw", "steer"],
      dir: "/workspaces/activity",
      last_seen: Date.now() - 5_000,
      machine_id: "activity-host",
      roles: [],
      session_id: SESSION_ID,
      title: "Activity",
    },
  ]);
  const turn = {
    kind: "message",
    message: {
      at: 1_000,
      id: "a1000",
      parts: [{ text: PARAGRAPHS.join("\n\n"), type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
  await publishAgentStreamFrame(
    SESSION_ID,
    { frames: [turn], session_id: SESSION_ID, v: 1 },
    "replay"
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${SESSION_ID}/live`);
    const view = frontLiveView(page);
    const thread = view.getByTestId("agent-thread");
    await expect(view.getByText("Paragraph 59.")).toBeVisible();
    await thread.hover();
    await page.mouse.wheel(0, -4_000);
    await expect(view.getByText("Paragraph 59.")).not.toBeInViewport();
    await page.waitForTimeout(500);
    const reading = await middleParagraph(thread);

    await publishAgentStreamFrame(SESSION_ID, {
      entries: [
        { content: "Read the notes", status: "completed" },
        { content: "Write the parser", status: "in_progress" },
      ],
      kind: "plan",
      seq: 2,
      v: 1,
    });
    const pane = view.getByRole("complementary", { name: "Activity" });
    await expect(pane.getByTestId("agent-todo")).toHaveText([
      /^Write the parser/,
      /^Read the notes/,
    ]);
    await expect.poll(() => middleParagraph(thread)).toEqual(reading);

    const toggle = view.getByRole("button", { name: "Activity" });
    await toggle.click();
    await expect(pane).toHaveCount(0);
    await expect.poll(() => middleParagraph(thread)).toEqual(reading);
    await view.getByRole("button", { name: "1/2 done · Write the parser" }).click();
    const list = page.getByRole("dialog", { name: "To-do" });
    await expect(list.getByTestId("agent-todo")).toHaveCount(2);
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);

    await toggle.click();
    await expect(pane).toBeVisible();
    await expect.poll(() => middleParagraph(thread)).toEqual(reading);
  } finally {
    await context.close();
  }
});
