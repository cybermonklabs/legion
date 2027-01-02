/** @stack real Dispatch stores the question, and a real browser presses the line of its option in
 *  the Conversation of the one issue page. */

import { createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { ask } from "./tree-arrivals";
import { withAlice } from "./users";

// SLOW(>=2s): a load of the tree at each of two widths.
test("with a mouse an open question's option takes a press at the end of its line", async ({
  browser,
}) => {
  await createProject({ key: "OPTION", name: "Options" });
  const { key } = await createIssue({ project: "OPTION", title: "A question with two options" });
  const question = await ask(key, `dispatch://${key}`, "Does the list keep its pages?");
  await withAlice(browser, async (page) => {
    for (const { label, width } of [
      { label: "Yes", width: 1280 },
      { label: "No", width: 390 },
    ]) {
      const at = `at ${width} px`;
      await page.setViewportSize({ height: 800, width });
      await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
      const row = page.locator(`[data-tree-row="ask/${question}"]`);
      const option = row.getByRole("radio", { exact: true, name: label });
      await expect(option, `an option is picked ${at} before a press`).not.toBeChecked();
      const line = row
        .locator("label")
        .filter({ has: page.getByRole("radio", { exact: true, name: label }) });
      await line.scrollIntoViewIfNeeded();
      const box = await line.boundingBox();
      if (box === null) throw new Error("the option's line has no box");
      await page.mouse.click(box.x + box.width - 2, box.y + box.height / 2);
      await expect(option, `a press at the line's end ${at} picks nothing`).toBeChecked();
    }
  });
});
