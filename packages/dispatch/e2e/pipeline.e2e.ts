/** @stack real project pages over a deployment with no telemetry store */
import { createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

// The Pipeline and Delivery numbers live under each project's page now, read from Dispatch's
// telemetry views. The e2e stack runs with no telemetry store, so each tab says so where its
// numbers would be; the tabs' unit tests draw the numbers.

test("the rail offers no Pipeline page, and /pipeline is not found", async ({ browser }) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.goto("/");
  await expect(page.getByRole("link", { name: /^Delivery/ })).toBeVisible();
  await expect(page.getByRole("link", { name: /^Pipeline/ })).toHaveCount(0);

  await page.goto("/pipeline");
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
  await context.close();
});

test("a project's Pipeline and Delivery tabs say telemetry is not configured", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.goto("/projects/CORE/issues");
  await page.getByRole("tab", { name: "Pipeline" }).click();
  await expect(page).toHaveURL(/\/projects\/CORE\/pipeline$/);
  await expect(page.getByRole("tab", { name: "Pipeline", selected: true })).toBeVisible();
  const pipeline = page.getByRole("tabpanel", { name: "Pipeline" });
  await expect(pipeline.getByText("telemetry not configured", { exact: true })).toBeVisible();
  await expect(pipeline.getByRole("table")).toHaveCount(0);

  await page.getByRole("tab", { name: "Delivery" }).click();
  await expect(page).toHaveURL(/\/projects\/CORE\/delivery$/);
  const delivery = page.getByRole("tabpanel", { name: "Delivery" });
  await expect(delivery.getByText("telemetry not configured", { exact: true })).toBeVisible();
  await expect(delivery.getByRole("table")).toHaveCount(0);
  await context.close();
});
