/** @stack signed issue label picker with a faulted project labels response */
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("the label picker reports a malformed unauthorized response after one request", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const edited = await createIssue({ project: "CORE", title: "Editable issue" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    let refusedRequests = 0;
    await page.route("**/api/v2/projects/CORE/labels", async (route) => {
      expect(route.request().method()).toBe("GET");
      refusedRequests += 1;
      await route.fulfill({
        status: 401,
        json: {
          code: "UNAUTHORIZED",
          error: { toString: null },
          labels: ["must not be shown"],
        },
      });
    });
    await page.goto(`/issues/${edited.key}`);
    await page.getByRole("button", { name: "Edit labels" }).click();
    await expect(page.getByText("Could not load project labels.")).toBeVisible();
    await expect(page.getByRole("option", { name: "must not be shown" })).toHaveCount(0);
    expect(refusedRequests).toBe(1);
  } finally {
    await context.close();
  }
});
