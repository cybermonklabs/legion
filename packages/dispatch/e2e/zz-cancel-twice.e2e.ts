/** @stack real a double click on Cancel after a reason for changes was typed. */
import { createIssue, createProject, getAsk, requestApproval, withOpenedAsk } from "./api";
import { inboxPane, selectRow } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { expect, test } from "./test";

const WORDS = "The rollback step is missing.";

test.use({ hasTouch: true });

for (const [width, act] of [
  [1280, "click"],
  [390, "tap"],
] as const) {
  for (const part of [0.25, 0.5, 0.75]) {
    for (const gap of [0, 200]) {
      test(`cancel twice ${width} ${act} at ${part} after ${gap} ms`, async ({ page }) => {
        await page.setViewportSize({ width, height: 900 });
        await createProject({ default_assignee: "alice", key: "CNC", name: "Cancel" });
        const issue = await createIssue({
          assignee: "alice",
          force: true,
          project: "CNC",
          spec: "# Ledger\n\nThe ledger moves to the mirror clock.\n",
          title: "Ledger",
        });
        const { ask } = withOpenedAsk(
          await requestApproval(issue.primary_artifact_id, { summary: "Ready." }, asSession())
        );
        await page.goto("/");
        await selectRow(page, ask.id);
        const card = inboxPane(page).locator(`[data-ask-card="${ask.id}"]`);
        const scope = (await card.count()) > 0 ? card : page.locator(`[data-ask-card="${ask.id}"]`);
        await expect(scope.getByRole("button", { exact: true, name: "Approve" })).not.toHaveAttribute(
          "aria-disabled",
          "true"
        );
        await scope.getByRole("button", { exact: true, name: "Request changes" }).first().click();
        await scope.getByRole("textbox", { name: "Reason (required)" }).fill(WORDS);
        const cancel = scope.getByRole("button", { exact: true, name: "Cancel" });
        await cancel.scrollIntoViewIfNeeded();
        const box = await cancel.boundingBox();
        if (box === null) throw new Error("Cancel has no box");
        const x = box.x + box.width * part;
        const y = box.y + box.height / 2;
        const press = () =>
          act === "click" ? page.mouse.click(x, y) : page.touchscreen.tap(x, y);
        await press();
        await page.waitForTimeout(gap);
        const under = await page.evaluate(([px, py]) => {
          const at = document.elementFromPoint(px ?? 0, py ?? 0);
          return at?.closest("button")?.textContent ?? at?.tagName ?? "nothing";
        }, [x, y]);
        await press();
        await page.waitForTimeout(1_500);
        const read = await getAsk(ask.id);
        const replies = (read.replies ?? []).map(({ body }) => body);
        const reading = {
          act,
          case: "cancel-twice",
          gap,
          part,
          replies,
          state: read.ask.state,
          under,
          width,
        };
        console.log(`READING ${JSON.stringify(reading)}`);
      });
    }
  }
}
