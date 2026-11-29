// The Settings page's Legion daemon field (dispatch://INFRA-1077). No dashboard page draws a
// daemon's board, so the one Legion surface a browser drives is the Settings section where a
// project's daemon is named, listed, refused a bad URL, and removed.
// Every spec is tagged `@legion`, so `--grep @legion` runs this file's work and nothing else.
//
// A project's daemon is named by `PUT /api/v1/projects/{key}/legion/daemon` and removed by its
// DELETE, both deployment-scoped; the route stores a base URL and never calls the host, so these
// specs need no daemon to be reachable.
import type { Locator, Page } from "@playwright/test";
import { NETWORK_ERROR_MESSAGE, REQUEST_DEADLINE_MS } from "../web/src/api/client";
import { baseUrl, userHeaders } from "./api";
import { listTrigger, pickFromList } from "./filters";
import { pendingWrites } from "./keyed-writes";
import { LEGION_PROJECT, seedLegionDaemon, seedLegionProject } from "./legion-seed";
import { expect, test } from "./test";
import { asUser } from "./users";

const DAEMON_URL = "http://legion.acme.internal:9731";

/** What the section says when the read of a project after a write of its daemon has not settled,
 *  before why (`LegionDaemonsSection`, web/src/features/settings/LegionDaemonsSection.tsx). */
const DAEMON_NOT_LOADED = `Couldn't load ${LEGION_PROJECT}'s Legion daemon.`;

/** Routes this page's `method` of the project's daemon so that it reaches Dispatch and lands,
 *  with the browser offline before the page has its answer: the read of the project the answer
 *  starts is one the browser cannot send. The answer waits for `land`, so the write is out until
 *  the row lets it land; `sent` counts the writes the page made. */
async function landOffline(
  page: Page,
  method: "DELETE" | "PUT"
): Promise<{ land: () => void; sent: () => number }> {
  const context = page.context();
  const landed = Promise.withResolvers<void>();
  let sent = 0;
  await page.route(`**/api/v1/projects/${LEGION_PROJECT}/legion/daemon`, async (route) => {
    if (route.request().method() !== method) return route.fallback();
    sent += 1;
    const response = await route.fetch();
    await context.setOffline(true);
    await page.waitForFunction(() => !navigator.onLine);
    await landed.promise;
    await route.fulfill({ response });
  });
  return { land: landed.resolve, sent: () => sent };
}

/** Runs the page's clock past the read bound, the request deadline from the write's answer
 *  (`REQUEST_DEADLINE_MS`, web/src/api/client.ts). TanStack's notifyManager batches its delivery
 *  on a zero-delay page timer, which the last millisecond runs. */
async function runPastReadBound(page: Page): Promise<void> {
  await page.clock.fastForward(REQUEST_DEADLINE_MS);
  await page.clock.runFor(1);
}

/** Reads `line`, the section's line that says why the read of the project has not settled, as
 *  `reason` with its Retry pressable, then presses Retry with the browser still offline: the line
 *  stays, its Retry held and keeping the focus, while the read it makes again is out, and the next
 *  jump past the bound lets Retry go again, the line saying `reason` still. */
async function retryOffline(page: Page, line: Locator, reason: string): Promise<void> {
  await expect(line.locator("p")).toHaveText(reason);
  const retry = line.getByRole("button", { name: "Retry" });
  await expect(retry).not.toHaveAttribute("aria-disabled");
  await retry.click();
  await expect(retry).toHaveAttribute("aria-disabled", "true");
  await expect(retry).toBeFocused();
  await expect(line.locator("p")).toHaveText(reason);
  await runPastReadBound(page);
  await expect(retry, "Retry is still held past the read bound").not.toHaveAttribute(
    "aria-disabled"
  );
  await expect(line.locator("p")).toHaveText(reason);
}

// A1/A4: naming a project's daemon on the Settings page, beside the Delivery settings. No Legion
// view exists for it to bring, so the row is the naming itself: a project that named no daemon is
// given one, and the section lists it once the page is read again from the server.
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

    // The section lists the daemon the naming stored, as the server reads it back: the section
    // fills its list before its refetch settles, so only a reload proves what was stored.
    await page.reload();
    await expect(page.locator("[data-legion-daemons]")).toContainText(DAEMON_URL);
  } finally {
    await context.close();
  }
});

// The other half of the Settings field: the URL it refuses, in the server's own words, and the
// Remove that stops the reading. A state URL that is not an absolute http(s) one with a host and no
// path is refused, and the page carries a second copy of that rule (`legionStateUrl` in
// LegionDaemonsSection.tsx) while only the server's copy decides what is stored.
test("the Settings page refuses a state URL that is not a daemon's, and its Remove stops the reading @legion", async ({
  browser,
}) => {
  await seedLegionDaemon(DAEMON_URL);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const bad = `${DAEMON_URL}/legion/v1/state`;

  try {
    // What the server says about this URL, so the page can be held to its wording.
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

    // The page refuses the same URL, in the server's own words, and sends no write at all.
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
    // The refusal changed nothing: the project still reads the daemon it did.
    await expect(section).toContainText(DAEMON_URL);

    // Remove stops the reading, and the section lists no daemon.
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

// SLOW(>=2s): runs the page's clock past the 30 s read bound twice.
// INFRA-5613: a save of a project's daemon holds Save Legion daemon, with the address box, the
// project list and every row's Remove, through the read of the project its answer starts. The
// save reaches Dispatch and lands, and the browser is offline before the page has its answer, so
// that read is one TanStack pauses and never answers. The row proves R1 there: Save is let go at
// the read bound (`REQUEST_DEADLINE_MS`), the section says why under the form, in the line its
// Retry is in, and that Retry reads the project again under the same bound without saving again;
// back online, the read lands, the line goes and the section lists the daemon saved. On main the
// first assertion after the jump past the bound fails: Save Legion daemon stays `aria-disabled`.
test("Save Legion daemon is released within the read bound while the page is offline, says why, and tries again @legion", async ({
  browser,
}) => {
  await seedLegionProject();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const save = await landOffline(page, "PUT");
    await page.clock.install();
    await page.goto("/settings");
    const section = page.locator("[data-legion-daemons]");
    const saveDaemon = section.getByRole("button", { name: "Save Legion daemon" });
    const line = section.getByRole("alert").filter({ hasText: DAEMON_NOT_LOADED });
    await expect(section.locator("[data-legion-daemons-empty]")).toBeVisible();
    await page.getByLabel("Legion daemon state URL").fill(DAEMON_URL);
    await pickFromList(listTrigger(page, "Legion project"), new RegExp(`^${LEGION_PROJECT} · `));
    try {
      await saveDaemon.click();
      // The save is out, Save held while it is.
      await expect(pendingWrites(page)).toBeVisible();
      await expect(saveDaemon).toHaveAttribute("aria-disabled", "true");
      save.land();
      // The save landed: the shell's account of it goes as it lands, and the hold through the
      // project's read (`onSettled`) begins in that same task, so the bound is running.
      await expect(pendingWrites(page)).toHaveCount(0);
      await expect(saveDaemon).toHaveAttribute("aria-disabled", "true");

      await runPastReadBound(page);
      await expect(
        saveDaemon,
        "Save Legion daemon is still held past the read bound"
      ).not.toHaveAttribute("aria-disabled");
      await retryOffline(page, line, `${DAEMON_NOT_LOADED} ${NETWORK_ERROR_MESSAGE}.`);
    } finally {
      await context.setOffline(false);
    }

    // Back online, the read lands: the line goes, and the section lists the daemon saved. Retry
    // read the project again and saved nothing again.
    await expect(line).toHaveCount(0);
    await expect(
      section.locator(`[data-legion-daemon="${LEGION_PROJECT}"] [data-legion-daemon-url]`)
    ).toHaveText(DAEMON_URL);
    expect(save.sent()).toBe(1);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): runs the page's clock past the 30 s read bound twice.
// INFRA-5613: a removal of a project's daemon holds the section's controls through the read of
// the project its answer starts, as a save does. Its row goes at the press, so the hold is read
// on Save Legion daemon. The removal reaches Dispatch and lands, and the browser is offline before
// the page has its answer, so that read is one TanStack pauses and never answers. The row proves
// R1 there: the section's controls are let go at the read bound (`REQUEST_DEADLINE_MS`), the
// section says why under the form, and its Retry reads the project again under the same bound
// without removing again; back online, the read lands, the line goes and the section lists no
// daemon. On main the first assertion after the jump past the bound fails: Save Legion daemon
// stays `aria-disabled`.
test("Remove of a Legion daemon is released within the read bound while the page is offline, says why, and tries again @legion", async ({
  browser,
}) => {
  await seedLegionDaemon(DAEMON_URL);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const remove = await landOffline(page, "DELETE");
    await page.clock.install();
    await page.goto("/settings");
    const section = page.locator("[data-legion-daemons]");
    const saveDaemon = section.getByRole("button", { name: "Save Legion daemon" });
    const line = section.getByRole("alert").filter({ hasText: DAEMON_NOT_LOADED });
    const empty = section.locator("[data-legion-daemons-empty]");
    await expect(section).toContainText(DAEMON_URL);
    try {
      await section
        .getByRole("button", { name: `Remove the Legion daemon of ${LEGION_PROJECT}` })
        .click();
      // The removal is out, its row gone and the section's controls held while it is.
      await expect(pendingWrites(page)).toBeVisible();
      await expect(empty).toBeVisible();
      await expect(saveDaemon).toHaveAttribute("aria-disabled", "true");
      remove.land();
      // The removal landed: the shell's account of it goes as it lands, and the hold through the
      // project's read (`onSettled`) begins in that same task, so the bound is running.
      await expect(pendingWrites(page)).toHaveCount(0);
      await expect(saveDaemon).toHaveAttribute("aria-disabled", "true");

      await runPastReadBound(page);
      await expect(saveDaemon, "the section is still held past the read bound").not.toHaveAttribute(
        "aria-disabled"
      );
      await retryOffline(page, line, `${DAEMON_NOT_LOADED} ${NETWORK_ERROR_MESSAGE}.`);
    } finally {
      await context.setOffline(false);
    }

    // Back online, the read lands: the line goes, and the section lists no daemon. Retry read
    // the project again and removed nothing again.
    await expect(line).toHaveCount(0);
    await expect(empty).toBeVisible();
    expect(remove.sent()).toBe(1);
  } finally {
    await context.close();
  }
});
