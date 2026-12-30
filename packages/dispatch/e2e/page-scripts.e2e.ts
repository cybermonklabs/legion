/** @stack real the server serves the built page and its policy, and the page under test is a seeded
 *  issue opened in a browser that already holds a signed-in session */
import type { Browser, BrowserContext, BrowserContextOptions, Page, Route } from "@playwright/test";

import { baseUrl, createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

const SIGNED_IN_KEY = "dispatch.signed-in";

const LIST_START = '<script id="dispatch-page-scripts" type="application/json">';

interface Visit {
  readonly errors: string[];
  readonly navigations: () => number;
  readonly page: Page;
  readonly requests: Map<string, number>;
}

interface Loaded {
  readonly initiator: string;
  readonly path: string;
  readonly transferred: boolean;
}

async function seededIssue(): Promise<{ key: string; title: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nContext\n",
    title: "Scripts of the page",
  });
  return { key: issue.key, title: issue.title };
}

async function signedInState(browser: Browser): Promise<BrowserContextOptions["storageState"]> {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect
      .poll(() => page.evaluate((key) => window.localStorage.getItem(key), SIGNED_IN_KEY))
      .toBe("1");
    return await alice.storageState();
  } finally {
    await alice.close();
  }
}

function recordViolations(): void {
  const seen: string[] = [];
  Object.assign(window, { __pageScriptViolations: seen });
  document.addEventListener(
    "securitypolicyviolation",
    (event) => seen.push(`${event.effectiveDirective} ${event.blockedURI}`),
    true
  );
}

async function visit(context: BrowserContext, path: string): Promise<Visit> {
  const page = await context.newPage();
  await page.addInitScript(recordViolations);
  const requests = new Map<string, number>();
  const errors: string[] = [];
  let navigations = 0;
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations += 1;
    const url = new URL(request.url());
    if (url.pathname.startsWith("/assets/")) {
      requests.set(url.pathname, (requests.get(url.pathname) ?? 0) + 1);
    }
  });
  page.on("pageerror", (error) => errors.push(String(error)));
  await page.goto(path);
  return { errors, navigations: () => navigations, page, requests };
}

function listedIn(page: string, route: string): string[] {
  const start = page.indexOf(LIST_START);
  expect(start, "the page lists the scripts of its routes").toBeGreaterThan(-1);
  const list = JSON.parse(
    page.slice(start + LIST_START.length, page.indexOf("</script>", start))
  ) as { files: string[]; routes: Record<string, number[]> };
  return (list.routes[route] ?? []).map((index) => list.files[index] ?? "");
}

async function servedList(context: BrowserContext, path: string): Promise<string[]> {
  const answer = await context.request.get(path);
  expect(answer.status()).toBe(200);
  return listedIn(await answer.text(), "issue");
}

async function loadedScripts(page: Page): Promise<Loaded[]> {
  return page.evaluate(() =>
    performance
      .getEntriesByType("resource")
      .filter(
        (entry): entry is PerformanceResourceTiming => entry instanceof PerformanceResourceTiming
      )
      .map((entry) => ({
        initiator: entry.initiatorType,
        path: new URL(entry.name).pathname,
        transferred: entry.transferSize > 0,
      }))
      .filter((entry) => entry.path.startsWith("/assets/") && entry.path.endsWith(".js"))
  );
}

async function expectWorking(found: Visit, title: string): Promise<void> {
  await expect(found.page.getByRole("heading", { level: 1, name: title })).toBeVisible();
  await expect(found.page.getByRole("article", { name: "Document" })).toContainText("Context");
  expect(found.navigations(), "the page loaded once, with no reload").toBe(1);
  expect(
    await found.page.evaluate(() => window.sessionStorage.getItem("dispatch.chunk-reloads")),
    "the page recorded no reload for a failed script"
  ).toBeNull();
  expect(found.errors).toEqual([]);
  expect(
    await found.page.evaluate(
      () => (window as unknown as { __pageScriptViolations: string[] }).__pageScriptViolations
    )
  ).toEqual([]);
}

async function serveRenamedList(route: Route): Promise<void> {
  const response = await route.fetch();
  const page = await response.text();
  const start = page.indexOf(LIST_START);
  expect(start, "the page lists the scripts of its routes").toBeGreaterThan(-1);
  const end = page.indexOf("</script>", start);
  const renamed = page.slice(start, end).replaceAll('"/assets/', '"/assets/gone-');
  await route.fulfill({
    body: page.slice(0, start) + renamed + page.slice(end),
    headers: Object.fromEntries(
      response
        .headersArray()
        .filter(({ name }) => !["content-length", "content-encoding"].includes(name.toLowerCase()))
        .map(({ name, value }) => [name, value])
    ),
    status: response.status(),
  });
}

test("a signed-in visit to an issue asks for the issue page's scripts as the first script starts, and downloads each once", async ({
  browser,
}) => {
  const issue = await seededIssue();
  const context = await browser.newContext({ storageState: await signedInState(browser) });
  try {
    const listed = await servedList(context, `/issues/${issue.key}`);
    expect(listed.some((path) => /^\/assets\/IssuePage-[\w-]+\.js$/.test(path))).toBe(true);
    const found = await visit(context, `/issues/${issue.key}`);
    await expectWorking(found, issue.title);
    const loaded = await loadedScripts(found.page);
    expect(
      listed.filter(
        (path) =>
          loaded.filter((entry) => entry.path === path && entry.initiator === "fetch").length !== 1
      ),
      "each listed script was asked for once ahead of the page's own load"
    ).toEqual([]);
    expect(
      listed.filter(
        (path) => loaded.filter((entry) => entry.path === path && entry.transferred).length !== 1
      ),
      "each listed script went over the wire once"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

test("the sign-in page asks for no page scripts ahead of its own load, and a browser shown it loses its signed-in mark", async ({
  browser,
}) => {
  const issue = await seededIssue();
  const fresh = await browser.newContext();
  try {
    const found = await visit(fresh, `/issues/${issue.key}`);
    await expect(found.page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    expect(
      (await loadedScripts(found.page)).filter((entry) => entry.initiator === "fetch")
    ).toEqual([]);
  } finally {
    await fresh.close();
  }
  const stale = await browser.newContext({
    storageState: {
      cookies: [],
      origins: [
        { localStorage: [{ name: SIGNED_IN_KEY, value: "1" }], origin: new URL(baseUrl).origin },
      ],
    },
  });
  try {
    const first = await visit(stale, `/issues/${issue.key}`);
    await expect(first.page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    await expect
      .poll(() => first.page.evaluate((key) => window.localStorage.getItem(key), SIGNED_IN_KEY))
      .toBeNull();
    const second = await visit(stale, `/issues/${issue.key}`);
    await expect(second.page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    expect(
      (await loadedScripts(second.page)).filter((entry) => entry.initiator === "fetch")
    ).toEqual([]);
  } finally {
    await stale.close();
  }
});

test("listed scripts that fail to download ahead of the page's own load leave the issue page loading as it does without them", async ({
  browser,
}) => {
  const issue = await seededIssue();
  const context = await browser.newContext({ storageState: await signedInState(browser) });
  try {
    const listed = await servedList(context, `/issues/${issue.key}`);
    expect(listed.length).toBeGreaterThan(5);
    const refused = new Set<string>();
    await context.route("**/assets/**", async (route) => {
      const path = new URL(route.request().url()).pathname;
      if (!listed.includes(path) || refused.has(path)) return route.fallback();
      refused.add(path);
      return route.fulfill({ body: "", status: 503 });
    });
    const found = await visit(context, `/issues/${issue.key}`);
    await expectWorking(found, issue.title);
    expect([...refused].sort()).toEqual([...listed].sort());
    expect(
      listed.filter((path) => (found.requests.get(path) ?? 0) < 2),
      "the page's own load asked again for each refused script"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

test("a script list that names the files of another release leaves the issue page loading as it does without it", async ({
  browser,
}) => {
  const issue = await seededIssue();
  const context = await browser.newContext({ storageState: await signedInState(browser) });
  try {
    const listed = await servedList(context, `/issues/${issue.key}`);
    expect(listed.length).toBeGreaterThan(5);
    await context.route(
      (url) => url.pathname === `/issues/${issue.key}`,
      (route) => serveRenamedList(route)
    );
    const found = await visit(context, `/issues/${issue.key}`);
    await expectWorking(found, issue.title);
    const gone = listed.map((path) => path.replace("/assets/", "/assets/gone-"));
    expect(
      gone.filter((path) => found.requests.get(path) !== 1),
      "the page asked once for each renamed file"
    ).toEqual([]);
    expect(
      listed.filter((path) => (found.requests.get(path) ?? 0) === 0),
      "the page loaded each script the renamed list stood for"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});
