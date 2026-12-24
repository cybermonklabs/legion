/** @stack real the close commits a label write and the row waits for the server's answer to reach
 *  the header before it reads focus again */
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("Escape after picking a label leaves focus on the labels trigger", async ({ browser }) => {
  await createProject({ key: "SCR", name: "Scratch" });
  const issue = await createIssue({ project: "SCR", title: "Labels focus row", labels: ["bug"] });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}`);
    const labels = page.getByTestId("issue-labels");
    await expect(labels.getByText("bug", { exact: true })).toBeVisible();
    const trigger = page.getByRole("button", { name: "Edit labels" });
    await trigger.click();
    await page.getByRole("option", { name: "bug" }).click();
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
    await expect(labels.getByText("bug", { exact: true })).toHaveCount(0);
    await expect(trigger).toBeFocused();
  } finally {
    await context.close();
  }
});
