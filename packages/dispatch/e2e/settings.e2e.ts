/** @stack real the scopes of a token changed in Settings */
import { createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("Settings stays inside the viewport @phone", async ({ browser }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const width = testInfo.project.name === "chromium" ? 1280 : 390;
    if (testInfo.project.name === "chromium") {
      await page.setViewportSize({ height: 900, width });
    }
    await page.goto("/settings");
    await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Agent tokens" })).toBeVisible();

    const measured = await page.evaluate(() => ({
      client: document.documentElement.clientWidth,
      scroll: document.documentElement.scrollWidth,
    }));
    expect(measured.scroll).toBeLessThanOrEqual(measured.client);
  } finally {
    await alice.close();
  }
});

test("while a token's scope change is out, its other scope boxes look as boxes that cannot be pressed", async ({
  page,
}) => {
  const writes: string[] = [];
  const held = Promise.withResolvers<void>();
  await page.route("**/api/v2/me/agent-tokens/*", async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    writes.push(new URL(route.request().url()).pathname);
    await held.promise;
    return route.fallback();
  });
  await page.goto("/settings");
  await page.getByRole("button", { name: "New token" }).click();
  const newToken = page.getByRole("dialog", { name: "New token" });
  await newToken.getByLabel("Label", { exact: true }).fill("Scoped");
  await newToken.getByRole("button", { name: "Create token" }).click();
  await expect(newToken).toHaveCount(0);
  const editScoped = page.getByRole("button", { exact: true, name: "Edit Scoped" });
  const edit = page.getByRole("dialog", { name: "Edit Scoped" });
  await editScoped.click();
  const actAsYou = edit.getByRole("checkbox", { exact: true, name: "Act as you (Scoped)" });
  const approve = edit.getByRole("checkbox", {
    exact: true,
    name: "Approve and control credentials (Scoped)",
  });
  await expect(approve).toBeChecked();
  await expect(actAsYou).toBeChecked();
  await page.mouse.move(0, 0);
  const atRest = await actAsYou.screenshot();

  await approve.click();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect.poll(() => writes.length).toBe(1);
  await page.mouse.move(0, 0);
  await expect
    .poll(async () => (await actAsYou.screenshot()).equals(atRest), {
      message: "a scope box held by the change still looks as it does at rest",
    })
    .toBe(false);

  held.resolve();
  await expect(edit).toHaveCount(0);
  await editScoped.click();
  await expect(approve).not.toBeChecked();
  await page.mouse.move(0, 0);
  await expect
    .poll(async () => (await actAsYou.screenshot()).equals(atRest), {
      message: "the scope box does not look as it did at rest once the change is answered",
    })
    .toBe(true);
  await expect(actAsYou).toBeChecked();
  expect(writes).toHaveLength(1);
});
