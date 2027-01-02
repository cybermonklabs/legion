/** @stack real the Legion daemon on a project's tab Settings: naming a project's daemon, refusing an
 *  address that is not a daemon's, and removing it */
import { baseUrl, userHeaders } from "./api";
import { answerTo } from "./keyed-writes";
import { LEGION_PROJECT, seedLegionDaemon, seedLegionProject } from "./legion-seed";
import { settingsOf, settingValue, typeSetting } from "./project-settings";
import { expect, test } from "./test";
import { asUser } from "./users";

const DAEMON = "Legion daemon";
const DAEMON_URL = "http://legion.acme.internal:9731";
const daemonPath = `/api/v1/projects/${LEGION_PROJECT}/legion/daemon`;

test("the tab Settings of a project names its Legion daemon @legion", async ({ browser }) => {
  await seedLegionProject();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto(settingsOf(LEGION_PROJECT));
    await expect(settingValue(page, DAEMON)).toContainText("None");
    const saved = answerTo(page, "PUT", daemonPath);
    await typeSetting(page, DAEMON, `${DAEMON_URL}/`);
    expect((await saved).status()).toBe(200);

    await page.reload();
    await expect(settingValue(page, DAEMON)).toContainText(DAEMON_URL);
  } finally {
    await context.close();
  }
});

test("the tab Settings of a project refuses an address that is not a daemon's, as Dispatch does, and an empty one stops the reading @legion", async ({
  browser,
}) => {
  await seedLegionDaemon(DAEMON_URL);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const bad = `${DAEMON_URL}/legion/v1/state`;

  try {
    const refusal = await fetch(new URL(daemonPath, baseUrl), {
      body: JSON.stringify({ state_url: bad }),
      headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
      method: "PUT",
    });
    expect(refusal.status).toBe(400);
    expect(await refusal.json()).toMatchObject({ code: "LEGION_SETTING_INPUT" });

    const wrote: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PUT") wrote.push(new URL(request.url()).pathname);
    });
    await page.goto(settingsOf(LEGION_PROJECT));
    const shown = settingValue(page, DAEMON);
    await expect(shown).toContainText(DAEMON_URL);
    await typeSetting(page, DAEMON, bad);
    await expect(shown.getByRole("alert")).toHaveText(
      "Write an http or https address with a host and no path."
    );
    expect(wrote).not.toContain(daemonPath);

    const removed = answerTo(page, "DELETE", daemonPath);
    await typeSetting(page, DAEMON, "");
    expect((await removed).status()).toBeLessThan(300);
    await expect(shown).toContainText("None");
    await page.reload();
    await expect(shown).toContainText("None");
  } finally {
    await context.close();
  }
});
