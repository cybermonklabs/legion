/** @stack real a session's reply arrives while the reader is about to answer. */
import { createAsk, createComment, createIssue, createProject } from "./api";
import { frameAndTask } from "./focus";
import { inboxPane, paneScroller } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { expect, test } from "./test";

for (const width of [1280, 390]) {
  for (const position of ["top", "partway"] as const) {
    // SLOW(>=2s): seed an ask, wait for its live reply, and send the answer.
    test(`a new reply leaves Answer under the pointer ${width}px ${position} @firefox @webkit`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: position === "top" ? 900 : 550 });
      await createProject({ key: "STAY", name: "Stay" });
      const issue = await createIssue({ project: "STAY", title: "Release" });
      const ask = await createAsk(
        issue.key,
        { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
        asSession()
      );
      await createComment(issue.key, { ask_id: ask.id, body: "The mirror is ready." }, asSession());
      await page.goto(`/?item=${encodeURIComponent(ask.id)}&assignee=everyone`);
      const pane = inboxPane(page);
      const card = pane.locator(`[data-ask-card="${ask.id}"]`);
      await expect(card).toBeVisible();
      await card.getByRole("radio", { name: "Ship" }).check();
      const scroller = paneScroller(page);
      await scroller.evaluate((element, atTop) => {
        element.scrollTop = atTop
          ? 0
          : Math.max(1, element.scrollHeight - element.clientHeight - 10);
      }, position === "top");
      const scrollTop = await scroller.evaluate((element) => element.scrollTop);
      if (position === "top") expect(scrollTop).toBe(0);
      else expect(scrollTop).toBeGreaterThan(0);
      const answer = pane.getByRole("button", { name: "Answer", exact: true });
      await expect(answer).toBeInViewport();
      const strip = page.locator("[data-inbox-reading-bar]");
      if (width === 390 && position === "top") {
        await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
      }
      const focused = await page.evaluateHandle(() => document.activeElement);
      // The visible Answer must retain a box for the original pointer position.
      const before = await answer.boundingBox();
      if (before === null) throw new Error("Answer has no box before the reply");
      const posts: { selected?: string[] }[] = [];
      page.on("request", (request) => {
        if (
          request.method() === "POST" &&
          new URL(request.url()).pathname === `/api/v1/asks/${ask.id}/answer`
        ) {
          posts.push(request.postDataJSON() as { selected?: string[] });
        }
      });
      const reply = "The ledger is ready too.";
      await createComment(issue.key, { ask_id: ask.id, body: reply }, asSession());
      await expect(pane.getByText(reply)).toBeVisible();
      if (width === 390 && position === "top") {
        await frameAndTask(page);
        await expect(strip).not.toHaveAttribute("data-inbox-strip-hidden", "");
      }
      // The answer remains drawn until the reader presses the original position.
      const after = await answer.boundingBox();
      expect
        .soft(await focused.evaluate((element) => element === document.activeElement))
        .toBe(true);
      if (after === null) throw new Error("Answer has no box after the reply");
      const shift = after.y - before.y;
      console.log(
        `answer-shift width=${width} position=${position} before=${before.y} after=${after.y} shift=${shift}`
      );
      await page.mouse.click(before.x + before.width / 2, before.y + before.height / 2);
      await expect.soft
        .poll(
          () => {
            expect(posts.length, "one press must not send a second answer").toBeLessThanOrEqual(1);
            return posts.length;
          },
          { timeout: 3000 }
        )
        .toBe(1);
      await frameAndTask(page);
      expect.soft(posts).toHaveLength(1);
      expect.soft(posts[0]?.selected).toEqual(["Ship"]);
      expect(Math.abs(shift)).toBeLessThanOrEqual(1);
    });
  }
}

// SLOW(>=2s): seed the folded thread and open its earlier replies.
test("opening earlier replies leaves the reader at the fold @firefox @webkit", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await createProject({ key: "FOLD", name: "Fold" });
  const issue = await createIssue({ project: "FOLD", title: "Release" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
    asSession()
  );
  for (const body of [
    "First note.",
    "Second note.",
    "Third note.",
    "Fourth note.",
    "Fifth note.",
  ]) {
    await createComment(issue.key, { ask_id: ask.id, body }, asSession());
  }
  await page.goto(`/?item=${encodeURIComponent(ask.id)}&assignee=everyone`);
  const pane = inboxPane(page);
  const fold = pane.getByRole("button", { name: /earlier repl/ });
  await expect(fold).toBeVisible();
  const scroller = paneScroller(page);
  const before = await scroller.evaluate((element) => element.scrollTop);
  await fold.click();
  const first = pane.getByText("First note.");
  await expect(first).toBeVisible();
  await frameAndTask(page);
  const after = await scroller.evaluate((element) => element.scrollTop);
  const firstTop = await first.evaluate((element) => element.getBoundingClientRect().top);
  const portTop = await scroller.evaluate((element) => element.getBoundingClientRect().top);
  expect(
    Math.abs(after - before),
    "opening the fold does not scroll the column"
  ).toBeLessThanOrEqual(1);
  expect(firstTop, "the first earlier reply stays inside the column").toBeGreaterThanOrEqual(
    portTop
  );
});
