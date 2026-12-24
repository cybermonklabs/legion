/** @stack real the Settings page's Legion daemon field: naming a project's daemon, refusing a state
 *  URL that is not a daemon's in the server's own words, and removing it */
import { baseUrl, userHeaders } from "./api";
import { listTrigger, pickFromList } from "./filters";
import { LEGION_PROJECT, seedLegionDaemon, seedLegionProject } from "./legion-seed";
import { expect, test } from "./test";
import { asUser } from "./users";

const DAEMON_URL = "http://legion.acme.internal:9731";

test("the Settings page names a project's Legion daemon @legion", async ({ browser }) => {
  await seedLegionProject();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/settings");
    await expect(page.getByRole("heading", { name: "Legion" })).toBeVisible();
    await page.getByLabel("Legion daemon state URL").fill(DAEMON_URL);
    await pickFromList(listTrigger(page, "Legion project"), new RegExp(`^${LEGION_PROJECT} · `));
    const saved = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith(`/api/v1/projects/${LEGION_PROJECT}/legion/daemon`)
    );
    await page.getByRole("button", { name: "Save Legion daemon" }).click();
    expect((await saved).status()).toBe(200);

    await page.reload();
    await expect(page.locator("[data-legion-daemons]")).toContainText(DAEMON_URL);
  } finally {
    await context.close();
  }
});

test("the Settings page refuses a state URL that is not a daemon's, and its Remove stops the reading @legion", async ({
  browser,
}) => {
  await seedLegionDaemon(DAEMON_URL);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const bad = `${DAEMON_URL}/legion/v1/state`;

  try {
    const refusal = await fetch(
      new URL(`/api/v1/projects/${LEGION_PROJECT}/legion/daemon`, baseUrl),
      {
        body: JSON.stringify({ state_url: bad }),
        headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
        method: "PUT",
      }
    );
    expect(refusal.status).toBe(400);
    const refused = (await refusal.json()) as { code: string; error: string };
    expect(refused.code).toBe("LEGION_SETTING_INPUT");

    await page.goto("/settings");
    const section = page.locator("[data-legion-daemons]");
    await expect(section).toContainText(DAEMON_URL);

    let wrote = false;
    page.on("request", (request) => {
      if (
        request.method() === "PUT" &&
        request.url().endsWith(`/api/v1/projects/${LEGION_PROJECT}/legion/daemon`)
      ) {
        wrote = true;
      }
    });
    await page.getByLabel("Legion daemon state URL").fill(bad);
    await pickFromList(listTrigger(page, "Legion project"), new RegExp(`^${LEGION_PROJECT} · `));
    await page.getByRole("button", { name: "Save Legion daemon" }).click();
    await expect(page.getByRole("alert")).toHaveText(refused.error);
    expect(wrote).toBe(false);
    await expect(section).toContainText(DAEMON_URL);

    const removed = page.waitForResponse(
      (response) =>
        response.request().method() === "DELETE" &&
        response.url().endsWith(`/api/v1/projects/${LEGION_PROJECT}/legion/daemon`)
    );
    await page
      .getByRole("button", { name: `Remove the Legion daemon of ${LEGION_PROJECT}` })
      .click();
    expect((await removed).status()).toBeLessThan(300);
    await expect(section.locator("[data-legion-daemons-empty]")).toBeVisible();
  } finally {
    await context.close();
  }
});
