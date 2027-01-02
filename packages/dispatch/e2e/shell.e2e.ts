/** @stack real the server must revoke the session */
import { setTimeout as sleep } from "node:timers/promises";
import type { Route } from "@playwright/test";

import { EVENT_HEAD_RETRY_CEILING_MS } from "../web/src/api/query-client";
import { ROUTES } from "../web/src/route-data";
import { baseUrl, createIssue, createProject, sessionCookieName, uploadAgentPicture } from "./api";
import { holdFirstRequest } from "./editor";
import { typefaceAddress, typefaceStatuses } from "./issue-page-typeface";
import { openView } from "./issue-views";
import { reviewedRoutes } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import {
  failBuildScript,
  missEntryChunk,
  openSignOut,
  recordTabReloads,
  tabReloads,
} from "./shell";
import { expect, type Page, test } from "./test";
import { asUser, withAlice } from "./users";
import { reviewSessions } from "./workspace";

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

  await (await openSignOut(page)).click();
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

async function failBuildScriptOnEveryLoad(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.addEventListener("load", () => {
      const script = document.createElement("script");
      script.src = "/assets/index-missing.js";
      document.head.append(script);
    });
  });
}

// SLOW(>=2s): the row watches the page for 8 s, long enough for an unbounded recovery to reload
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
    await sleep(8_000);
    expect(counts.documents, "the page loaded once and reloaded never").toBe(1);
    await expect(page.getByText("Signed in as alice")).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the page reloads three times, then is watched for 3 s more.
test("a tab whose assets keep failing reloads three times and then stops", async ({ browser }) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const counts = await missEntryChunk(page, () => false, baseUrl);
  await failBuildScriptOnEveryLoad(page);
  try {
    await page.goto("/");
    await expect.poll(() => counts.documents, { timeout: 30_000 }).toBe(4);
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

test("a page asks for its own code and its Markdown engine before the first script has run most of its modules, and fetches each once", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Code asked early" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const fetched: string[] = [];
  page.on("request", (request) => fetched.push(new URL(request.url()).pathname));
  await page.addInitScript(() => {
    const asked: { readonly path: string; readonly stack: string }[] = [];
    Object.assign(window, { askedBeforeRecovery: asked });
    Error.stackTraceLimit = 100;
    const append = Node.prototype.appendChild;
    Node.prototype.appendChild = function appendChild<T extends Node>(this: Node, node: T): T {
      if (
        node instanceof HTMLLinkElement &&
        node.rel === "modulepreload" &&
        !("__dispatchChunkFailed" in window)
      ) {
        asked.push({ path: new URL(node.href).pathname, stack: new Error().stack ?? "" });
      }
      return append.call(this, node) as T;
    };
  });

  try {
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("heading", { level: 1, name: "Code asked early" })).toBeVisible();
    const { asked, entry } = await page.evaluate(() => ({
      asked:
        (
          window as Window & {
            readonly askedBeforeRecovery?: readonly {
              readonly path: string;
              readonly stack: string;
            }[];
          }
        ).askedBeforeRecovery ?? [],
      entry: document.querySelector<HTMLScriptElement>('script[type="module"][src]')?.src ?? "",
    }));
    const source = await (await context.request.get(entry)).text();
    for (const chunk of [
      /^\/assets\/IssuePage-[^/]+\.js$/u,
      /^\/assets\/lib-headless-[^/]+\.js$/u,
      /^\/assets\/markdown-serializer-[^/]+\.js$/u,
    ]) {
      expect({
        chunk: chunk.source,
        fetched: fetched.filter((path) => chunk.test(path)).length,
      }).toEqual({ chunk: chunk.source, fetched: 1 });
      const early = asked
        .filter(({ path }) => chunk.test(path))
        .map(({ stack }) => shareOfFirstScriptRun(stack, entry, source));
      expect({ chunk: chunk.source, early }).toEqual({
        chunk: chunk.source,
        early: [expect.any(Number)],
      });
      expect(early[0], `${chunk.source} is asked at ${early[0]} of the first script`).toBeLessThan(
        0.1
      );
    }
  } finally {
    await context.close();
  }
});

test("an issue page asks for its spec's questions while the code of its margin, document and page is still on the way", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Questions asked early" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const readers = /\/assets\/(?:IssuePage|Margin|ProofDocument)-[^/]+\.js$/u;
  const held: Route[] = [];
  let released = false;
  await page.route(readers, async (route) => {
    if (released) await route.continue();
    else held.push(route);
  });
  try {
    const questions = page.waitForRequest((request) => {
      const url = new URL(request.url());
      return (
        url.pathname === `/api/v1/issues/${issue.key}/asks` && url.searchParams.has("document")
      );
    });
    await page.goto(`/issues/${issue.key}`, { waitUntil: "commit" });
    await questions;
    expect(held.map((route) => new URL(route.request().url()).pathname.split("-")[0])).toEqual(
      expect.arrayContaining(["/assets/IssuePage", "/assets/Margin"])
    );
    released = true;
    for (const route of held.splice(0)) await route.continue();
    await expect(
      page.getByRole("heading", { level: 1, name: "Questions asked early" })
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

function shareOfFirstScriptRun(stack: string, entry: string, source: string): number {
  const frames = [...stack.matchAll(/(https?:\/\/[^\s()]+):(\d+):(\d+)\)?$/gmu)].filter(
    (frame) => frame[1] === entry
  );
  const outermost = frames.at(-1);
  if (outermost === undefined) return 1;
  const lines = source.split("\n");
  const line = Number(outermost[2]);
  const before = lines.slice(0, line - 1).reduce((total, text) => total + text.length + 1, 0);
  return (before + Number(outermost[3]) - 1) / source.length;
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
  await openView(page, "Spec");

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

// SLOW(>=2s): open every registered route and read the font of each visible text.
test("shared Inter, monospace and notices on each registered route", async ({ browser }) => {
  test.setTimeout(240_000);
  const seed = await seedReviewRoutes({ boundMs: 60000 });
  const agent = reviewSessions[0];
  if (!agent) throw new Error("missing seeded review session");
  const session = agent.session_id;
  const slug = await uploadAgentPicture(session, "shot.png");
  const covered = new Set<string>();
  await withAlice(browser, async (page) => {
    const matchesFont = async () =>
      page.evaluate(async () => {
        await document.fonts.ready;
        const first = (node: Element) =>
          getComputedStyle(node).fontFamily.split(",")[0].trim().replace(/["']/g, "");
        const root =
          document.querySelector("main") ?? document.querySelector("#root") ?? document.body;
        const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        const wrong: string[] = [];
        let count = 0,
          monospace = 0;
        for (let text = walk.nextNode(); text; text = walk.nextNode()) {
          const el = text.parentElement;
          if (
            !el ||
            !text.textContent?.trim() ||
            el.closest("svg,style,script,[hidden]") ||
            !el.checkVisibility({ visibilityProperty: true, opacityProperty: true })
          )
            continue;
          const range = document.createRange();
          range.selectNodeContents(text);
          if (![...range.getClientRects()].some((b) => b.width > 1 && b.height > 1)) continue;
          const stack = getComputedStyle(el).fontFamily;
          const family = first(el);
          const code = el.closest("code, pre, samp") !== null;
          const key = el.closest("kbd") !== null;
          const mono = /mono/i.test(family);
          if (mono) monospace++;
          count++;
          if (code ? !mono : family !== "Dispatch Inter" && !(key && mono)) {
            wrong.push(`${el.tagName} ${text.textContent.trim().slice(0, 32)}: ${stack}`);
          }
        }
        return {
          html: first(document.documentElement),
          body: first(document.body),
          count,
          monospace,
          wrong: wrong.slice(0, 6),
        };
      });
    const notices = await page.request.get("/THIRD_PARTY_NOTICES.txt");
    expect(notices.status()).toBe(200);
    const text = await notices.text();
    const interNotice = (body: string) =>
      /^Inter@4\.1\nLicense: OFL-1\.1$/m.test(body) &&
      body.includes("SIL OPEN FONT LICENSE Version 1.1");
    expect(interNotice(text.replace(/^Inter@4\.1\nLicense: OFL-1\.1$/gm, ""))).toBe(false);
    expect(interNotice(text)).toBe(true);
    for (const route of ROUTES) {
      const ofRoute = reviewedRoutes.filter((r) => route.paths.some((p) => p === r.pattern));
      const reviewed = ofRoute.find((r) => r.name === route.id) ?? ofRoute[0];
      let url: string | undefined = reviewed?.path(seed) ?? route.paths[0];
      if (!url) throw new Error(`missing path for ${route.id}`);
      if (route.id === "agent-artifact") url = `/agents/${session}/artifacts/${slug}`;
      expect(url, route.id).not.toMatch(/[:*]/);
      const response = await page.goto(url);
      expect(response?.status(), route.id).toBe(200);
      if (reviewed) {
        const ready = reviewed.ready(page);
        expect(ready.length, route.id).toBeGreaterThan(0);
        for (const located of ready)
          await expect(located, route.id).toBeVisible({ timeout: 15000 });
      } else if ("redirectTo" in route) {
        const { pathname } = new URL(route.redirectTo, page.url());
        await expect.poll(() => new URL(page.url()).pathname, { message: route.id }).toBe(pathname);
        const name = pathname === "/agents" ? "Agents" : /^(Inbox|Done|Answered by you)/;
        await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
      } else if (route.id === "agent-artifact") {
        await expect(page.getByRole("img", { name: "shot.png version 1" })).toBeVisible();
      } else if (route.id === "unsent-edits") {
        await expect(page.getByText("No unsent edits are kept in this browser.")).toBeVisible();
      } else if (route.id === "command-bar") {
        const history = page.getByTestId("command-bar-history");
        await expect(
          history.getByRole("heading", { level: 1, name: "Command bar" }),
          route.id
        ).toBeVisible();
        await expect(
          history.getByText("Your conversations with the command bar. Only you see them."),
          route.id
        ).toBeVisible();
      } else throw new Error(`No live route assertion for ${route.id}`);
      if (covered.size === 0) {
        const wrong = await page.addStyleTag({
          content: "main h1, main h1 * {font-family: system-ui !important}",
        });
        const broken = await matchesFont();
        expect(broken.body).toBe("Dispatch Inter");
        expect(
          broken.wrong.some((line) => line.includes("system-ui")),
          route.id
        ).toBe(true);
        await wrong.evaluate((node) => node.parentNode?.removeChild(node));
        const heading = page.locator("main h1:visible").first();
        const sample = await heading.evaluateHandle((node) => {
          const code = document.createElement("code");
          code.textContent = "example.ts";
          code.style.fontFamily = "monospace";
          node.append(code);
          return code;
        });
        try {
          await heading.evaluate((node) => node.classList.add("font-mono"));
          try {
            const stack = await heading.evaluate((node) => getComputedStyle(node).fontFamily);
            expect(stack.split(",")[0], route.id).toMatch(/mono/i);
            const reading = await matchesFont();
            expect(
              reading.wrong.some((line) => line.includes("example.ts")),
              route.id
            ).toBe(false);
            expect(
              reading.wrong.some((line) => line.endsWith(`: ${stack}`)),
              `${route.id}: missed font-mono class on ordinary heading`
            ).toBe(true);
          } finally {
            await heading.evaluate((node) => node.classList.remove("font-mono"));
          }
          const headingFont = await page.addStyleTag({
            content: "main h1, main h1 * { font-family: monospace !important }",
          });
          try {
            const reading = await matchesFont();
            expect(reading.monospace, route.id).toBeGreaterThan(0);
            expect(
              reading.wrong.some((line) => line.includes("example.ts")),
              route.id
            ).toBe(false);
            expect(
              reading.wrong.some((line) => line.endsWith(": monospace")),
              `${route.id}: missed monospace heading`
            ).toBe(true);
          } finally {
            await headingFont.evaluate((node) => node.parentNode?.removeChild(node));
          }
          await sample.evaluate((node) => {
            node.style.fontFamily = "sans-serif";
          });
          expect(
            (await matchesFont()).wrong.some((line) => line.includes("example.ts")),
            route.id
          ).toBe(true);
        } finally {
          await sample.evaluate((node) => node.remove());
        }
        const address = await typefaceAddress(page);
        const asset = await page.request.get(address);
        expect(asset.status()).toBe(200);
        expect((await asset.body()).subarray(0, 4).toString("ascii")).toBe("wOF2");
      }
      const actual = await matchesFont();
      expect(actual.html, route.id).toBe("Dispatch Inter");
      expect(actual.body, route.id).toBe("Dispatch Inter");
      expect(actual.count, route.id).toBeGreaterThan(0);
      if (route.id === "agents") {
        const row = page.locator(`[data-agent-row="${session}"]`);
        await expect(row).toBeVisible();
        await page.evaluate(() => {
          Object.defineProperty(navigator, "clipboard", {
            configurable: true,
            value: { writeText: () => Promise.reject(new Error("refused")) },
          });
          document.execCommand = () => false;
        });
        for (const { label, value, what } of [
          { label: "ID", value: session, what: "session ID" },
          { label: "title", value: agent.title, what: "session title" },
        ]) {
          const copy = row.getByRole("button", { name: `Copy ${what} ${value}`, exact: true });
          await expect(
            copy.getByText(label, { exact: true }),
            `Agents ${label} label uses Inter`
          ).toHaveCSS("font-family", /^"?Dispatch Inter"?(?:,|$)/u);
          await copy.click();
          const part = copy.locator("..");
          await expect(part.getByRole("status")).toHaveText("Copy failed");
          const code = part.locator("code").and(part.getByText(value, { exact: true }));
          await expect(code).toBeVisible();
          await expect(code, `Agents ${label} copy value uses monospace`).toHaveCSS(
            "font-family",
            /^[^,]*mono/i
          );
        }
      }
      expect(actual.wrong, route.id).toEqual([]);
      await expect.poll(() => typefaceStatuses(page), { message: route.id }).toContain("loaded");
      covered.add(route.id);
    }
  });
  expect(covered.size).toBeGreaterThan(0);
  expect(covered.size).toBe(ROUTES.length);
});
