/** @stack real a project the API wrote decides which tab its old addresses open on */
import { createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("the rail offers no Pipeline or Delivery page, /pipeline is not found, and /delivery opens the Inbox", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.goto("/");
  await expect(page.getByRole("link", { name: /^Priorities/ })).toBeVisible();
  await expect(page.getByRole("link", { name: /^Pipeline/ })).toHaveCount(0);
  await expect(page.getByRole("link", { name: /^Delivery/ })).toHaveCount(0);

  await page.goto("/pipeline");
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();

  await page.goto("/delivery");
  await expect(page).toHaveURL("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await context.close();
});

test("a project offers no Pipeline or Delivery tab, and their old addresses open on Issues", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  for (const tab of ["pipeline", "delivery"]) {
    await page.goto(`/projects/CORE/${tab}`);
    await expect(page).toHaveURL(/\/projects\/CORE\/issues$/);
    await expect(page.getByRole("tab", { name: "Issues", selected: true })).toBeVisible();
    await expect(page.getByRole("tab", { name: "Pipeline" })).toHaveCount(0);
    await expect(page.getByRole("tab", { name: "Delivery" })).toHaveCount(0);
  }
  await context.close();
});
