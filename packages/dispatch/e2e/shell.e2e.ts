/** @stack real the server must revoke the session */
import { setTimeout as sleep } from "node:timers/promises";

import { EVENT_HEAD_RETRY_CEILING_MS } from "../web/src/api/query-client";
import { baseUrl, createIssue, createProject, sessionCookieName } from "./api";
import { holdFirstRequest } from "./editor";
import { failBuildScript, missEntryChunk, recordTabReloads, tabReloads } from "./shell";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

interface NavigationEventTrace {
  download?: unknown;
  sameDocument?: unknown;
  type: string;
  url?: unknown;
}

test("a transient whoami failure shows a retry banner and keeps the app, not the sign-in page", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.route("**/auth/whoami", (route) =>
    route.fulfill({
      body: JSON.stringify({ error: "Dispatch is unavailable" }),
      contentType: "application/json",
      status: 503,
    })
  );

  await page.goto("/");

  await expect(page.getByText("Couldn't reach Dispatch.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Retry" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Sign in with Google" })).toHaveCount(0);

  await page.unroute("**/auth/whoami");
  await page.getByRole("button", { name: "Retry" }).click();

  await expect(page.getByText("Signed in as alice")).toBeVisible();

  await context.close();
});

test("a page asks whoami again while it answers EVENT_HEAD_UNAVAILABLE, and opens once it answers", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const refusals = 5;
  let refused = 0;
  await page.route("**/auth/whoami", (route) => {
    if (refused >= refusals) {
      return route.continue();
    }
    refused++;
    return route.fulfill({
      body: JSON.stringify({
        code: "EVENT_HEAD_UNAVAILABLE",
        error: "the event log's head could not be read; ask again",
      }),
      contentType: "application/json",
      status: 503,
    });
  });

  await page.clock.install();
  await page.goto("/");
  for (let ask = 1; ask <= refusals; ask += 1) {
    await expect.poll(() => refused).toBeGreaterThanOrEqual(ask);
    await page.clock.fastForward(EVENT_HEAD_RETRY_CEILING_MS);
  }

  await expect(page.getByText("Signed in as alice")).toBeVisible();
  expect(refused).toBe(refusals);

  await context.close();
});

test("signing out revokes the session on the server and returns to the sign-in page", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.goto("/");
  await expect(page.getByText("Signed in as alice")).toBeVisible();
  const session = (await context.cookies()).find((cookie) => cookie.name === sessionCookieName);
  if (session === undefined) {
    throw new Error(`no ${sessionCookieName} cookie after sign-in`);
  }
  const whoami = () =>
    fetch(new URL("/auth/whoami", baseUrl), {
      headers: { Cookie: `${sessionCookieName}=${session.value}` },
    });
  expect((await whoami()).status).toBe(200);

  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();

  expect((await whoami()).status).toBe(401);
  await context.close();
});

test("a chunk that fails after a Download link was followed reloads the page", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "Downloadable spec.", title: "Files" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const transportCode = await holdFirstRequest(page, /\/assets\/transport-[^/]+\.js$/u);
  await page.addInitScript(() => {
    const seen: Array<{
      download?: unknown;
      sameDocument?: unknown;
      type: string;
      url?: unknown;
    }> = [];
    Object.assign(window, { seenNavigations: seen });
    const navigation = "navigation" in window ? window.navigation : undefined;
    if (navigation instanceof EventTarget) {
      navigation.addEventListener("navigate", (event) => {
        const destination = "destination" in event ? event.destination : undefined;
        seen.push({
          download: "downloadRequest" in event ? event.downloadRequest : undefined,
          sameDocument:
            typeof destination === "object" && destination !== null && "sameDocument" in destination
              ? destination.sameDocument
              : undefined,
          type: "navigate",
          url:
            typeof destination === "object" && destination !== null && "url" in destination
              ? destination.url
              : undefined,
        });
      });
    }
    window.addEventListener("pageshow", () => seen.push({ type: "pageshow" }));
    document.addEventListener("visibilitychange", () =>
      seen.push({ type: `visibilitychange:${document.visibilityState}` })
    );
  });
  let loads = 0;
  page.on("load", () => {
    loads += 1;
  });

  try {
    await page.goto(`/issues/${issue.key}/spec`);
    const held = await transportCode.held;
    await page.getByRole("tab", { name: /^Artifacts/ }).click();
    const download = page.waitForEvent("download");
    await page.getByRole("link", { name: "Download version 1" }).click();
    await download;
    if (testInfo.project.name === "firefox-download-navigation") {
      await expect
        .poll(() =>
          page.evaluate(() => {
            const eventWindow = window as Window & { seenNavigations?: NavigationEventTrace[] };
            const trace = eventWindow.seenNavigations ?? [];
            const downloadAt = trace.findIndex(
              (event) =>
                event.type === "navigate" && event.download !== null && event.download !== undefined
            );
            return (
              downloadAt >= 0 &&
              trace.some(
                (event, index) =>
                  index > downloadAt &&
                  event.type === "navigate" &&
                  event.download === null &&
                  event.sameDocument === false
              )
            );
          })
        )
        .toBe(true);
    }
    const events = await page.evaluate<NavigationEventTrace[] | undefined>(() => {
      const eventWindow = window as Window & { seenNavigations?: NavigationEventTrace[] };
      return eventWindow.seenNavigations;
    });
    expect(events).toBeDefined();
    const downloadNavigation = events?.findIndex(
      (event) =>
        event.type === "navigate" && event.download !== null && event.download !== undefined
    );
    expect(downloadNavigation).toBeGreaterThanOrEqual(0);
    expect(events?.[downloadNavigation ?? -1]).toMatchObject({
      download: expect.any(String),
      sameDocument: false,
      type: "navigate",
    });
    if (testInfo.project.name === "firefox-download-navigation") {
      console.log(`firefox event order: ${JSON.stringify(events)}`);
      const downloadEvent = events?.[downloadNavigation ?? -1];
      const followOnNavigation = events?.findIndex(
        (event, index) =>
          index > (downloadNavigation ?? -1) &&
          event.type === "navigate" &&
          event.download === null &&
          event.sameDocument === false &&
          event.url === downloadEvent?.url
      );
      expect(followOnNavigation).toBeGreaterThan(downloadNavigation ?? -1);
      expect(
        events
          ?.slice((downloadNavigation ?? -1) + 1, followOnNavigation)
          .some((event) => event.type === "pageshow" || event.type === "visibilitychange:visible")
      ).toBe(false);
    }
    expect(loads).toBe(1);

    await held.abort();
    await expect.poll(() => loads).toBe(2);
  } finally {
    await context.close();
  }
});

test("a tab whose three reloads are older than five minutes reloads for a new failure", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const counts = await missEntryChunk(page, () => false, baseUrl);

  try {
    await page.goto("/");
    await expect(page.getByText("Signed in as alice")).toBeVisible();
    const spent = await recordTabReloads(page, [8, 7, 6]);
    await page.evaluate(() => window.sessionStorage.setItem("dispatch.reloaded-for-chunk", "true"));

    await failBuildScript(page);
    await expect.poll(() => counts.documents).toBe(2);
    await expect(page.getByText("Signed in as alice")).toBeVisible();
    const reloads = await tabReloads(page);
    expect(reloads).toHaveLength(1);
    expect(reloads?.[0]).toBeGreaterThan(Math.max(...spent));
  } finally {
    await context.close();
  }
});

test("a tab that reloaded three times in the last five minutes does not reload for a new failure", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const counts = await missEntryChunk(page, () => false, baseUrl);

  try {
    await page.goto("/");
    await expect(page.getByText("Signed in as alice")).toBeVisible();
    const spent = await recordTabReloads(page, [3, 2, 1]);

    const failed = page.waitForResponse((response) =>
      response.url().endsWith("/assets/index-missing.js")
    );
    await failBuildScript(page);
    await failed;
    await sleep(250);
    expect(counts).toEqual({ documents: 1, entryRequests: 1 });
    expect(await tabReloads(page)).toEqual(spent);
  } finally {
    await context.close();
  }
});

/** Has each load of `page` fail a script of this build the server never had, once the app runs:
 *  a page whose assets keep failing, whichever recovery answers it. */
async function failBuildScriptOnEveryLoad(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.addEventListener("load", () => {
      const script = document.createElement("script");
      script.src = "/assets/index-missing.js";
      document.head.append(script);
    });
  });
}

// A tab whose `sessionStorage` refuses writes keeps no record of a recovery reload, so nothing
// would bound them: the page reloads for none of its failures, as `web/index.html`'s inline
// script does before the app runs, and shows the failure instead of reloading for ever.
// SLOW(>=2s): the row watches the page for 8 s, long enough for an unbounded recovery to reload
// it several times over.
test("a tab whose sessionStorage refuses writes does not reload for an asset that keeps failing", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const counts = await missEntryChunk(page, () => false, baseUrl);
  await page.addInitScript(() => {
    const setItem = Storage.prototype.setItem;
    Storage.prototype.setItem = function (this: Storage, key: string, value: string) {
      if (this === window.sessionStorage) {
        throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
      }
      setItem.call(this, key, value);
    };
  });
  await failBuildScriptOnEveryLoad(page);
  try {
    await page.goto("/");
    // No reload may come: an unbounded recovery reloads within a second of each failed load, so
    // 8 s would show several reloads, where the bounded one shows none.
    await sleep(8_000);
    expect(counts.documents, "the page loaded once and reloaded never").toBe(1);
    await expect(page.getByText("Signed in as alice")).toBeVisible();
  } finally {
    await context.close();
  }
});

// The control of the row above: the same failing asset in a tab whose storage keeps its record
// reloads the page, three times in five minutes and then no more.
// SLOW(>=2s): the page reloads three times, then is watched for 3 s more.
test("a tab whose assets keep failing reloads three times and then stops", async ({ browser }) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const counts = await missEntryChunk(page, () => false, baseUrl);
  await failBuildScriptOnEveryLoad(page);
  try {
    await page.goto("/");
    await expect.poll(() => counts.documents, { timeout: 30_000 }).toBe(4);
    // No fourth reload may come: the recovery reloads within a second of a failed load, so 3 s
    // after the third reload's failure would show a fourth one.
    await sleep(3_000);
    expect(counts.documents, "no fourth reload").toBe(4);
    expect(await tabReloads(page)).toHaveLength(3);
  } finally {
    await context.close();
  }
});

for (const leaving of ["beforeunload", "pagehide"]) {
  test(`a page whose entry chunk fails after ${leaving} stays until it is shown again`, async ({
    browser,
  }) => {
    const context = await asUser(browser, "alice");
    const page = await context.newPage();
    const requested = Promise.withResolvers<void>();
    const released = Promise.withResolvers<void>();
    const counts = await missEntryChunk(
      page,
      async (request) => {
        if (request > 1) {
          return false;
        }
        requested.resolve();
        await released.promise;
        return true;
      },
      baseUrl
    );

    try {
      await page.goto("/", { waitUntil: "commit" });
      await requested.promise;
      await page.evaluate((type) => window.dispatchEvent(new Event(type)), leaving);
      const missed = page.waitForResponse((response) => response.status() === 404);
      released.resolve();
      await missed;
      await sleep(250);
      expect(counts).toEqual({ documents: 1, entryRequests: 1 });

      await page.evaluate(() => {
        window.dispatchEvent(new Event("pageshow"));
        const script = document.createElement("script");
        script.src = "/assets/index-missing.js";
        document.head.append(script);
      });
      await expect(page.getByText("Signed in as alice")).toBeVisible();
      expect(counts).toEqual({ documents: 2, entryRequests: 2 });
    } finally {
      await context.close();
    }
  });
}

test("the document editor renders headings and ordered lists with real typography", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Title\n\nSome body text.\n\n## Section\n\n### Detail\n\n1. First\n2. Second\n",
    title: "Spec typography",
  });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.goto(`/issues/${issue.key}`);
  await page.getByRole("tab", { name: "Spec" }).click();

  await expect(page.getByRole("heading", { level: 1, name: "Title" })).toBeVisible();
  await expect(page.getByRole("heading", { level: 2, name: "Section" })).toBeVisible();

  const sizes = await page.evaluate(() => {
    const root = document.querySelector('[role="textbox"][aria-label="Document editor"]');
    const h1 = root?.querySelector("h1");
    const h2 = root?.querySelector("h2");
    const paragraph = root?.querySelector("p");
    const list = root?.querySelector("ol");
    return {
      h1: h1 ? Number.parseFloat(getComputedStyle(h1).fontSize) : 0,
      h2: h2 ? Number.parseFloat(getComputedStyle(h2).fontSize) : 0,
      listStyleType: list ? getComputedStyle(list).listStyleType : "",
      paragraph: paragraph ? Number.parseFloat(getComputedStyle(paragraph).fontSize) : 0,
    };
  });

  expect(sizes.h1).toBeGreaterThan(sizes.paragraph);
  expect(sizes.h2).toBeGreaterThan(sizes.paragraph);
  expect(sizes.h1).toBeGreaterThan(sizes.h2);
  expect(sizes.listStyleType).not.toBe("none");

  await context.close();
});
