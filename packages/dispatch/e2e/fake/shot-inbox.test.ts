import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { type Browser, chromium } from "@playwright/test";
import { createServer, type ViteDevServer } from "vite";

import { dispatchProxy } from "../../web/dev-proxy";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";
import { failures } from "./shot";
import {
  LOADING_LINE,
  LOADING_TEXTS,
  readDocumentState,
  SIZES,
  servedLines,
  shoot,
  type Target,
  warmPages,
} from "./shot-page";
import { browserOptions } from "./shot-server";

const PACKAGE = fileURLToPath(new URL("../..", import.meta.url));
const TOKEN = "shot-inbox-test";
const COLD_MS = 50_000;
const LOADING_WORDS_ROUTE = "/auth/shot-test/loading-words";
const PROJECT_LOADING = "Loading project…";
const ISSUES_LOADING = "Loading issues…";

let browser: Browser;
let fake: Fake;
let app: ViteDevServer;
let target: Target;
let out = "";

beforeAll(async () => {
  const scenario = shellScenario();
  fake = startFake({
    endpoints: [
      ...scenario.endpoints,
      {
        answer: () => ({ body: { titles: [PROJECT_LOADING, ISSUES_LOADING] }, status: 200 }),
        method: "GET",
        path: LOADING_WORDS_ROUTE,
      },
    ],
    log: () => undefined,
    token: TOKEN,
    world: scenario.world,
  });
  app = await createServer({
    configFile: join(PACKAGE, "web/vite.config.ts"),
    logLevel: "silent",
    root: join(PACKAGE, "web"),
    server: { host: "127.0.0.1", port: 0, proxy: dispatchProxy(fake.url), strictPort: false },
  });
  await app.listen();
  const address = app.httpServer?.address();
  if (address === null || address === undefined || typeof address === "string") {
    throw new Error("Vite did not listen on a TCP port");
  }
  target = { fakeUrl: fake.url, pageUrl: `http://127.0.0.1:${address.port}`, token: TOKEN };
  out = mkdtempSync(join(tmpdir(), "shot-inbox-"));
  browser = await chromium.launch(browserOptions());
  const cold = await browser.newPage();
  const until = performance.now() + COLD_MS;
  await cold.goto(`${target.pageUrl}/`, { timeout: COLD_MS, waitUntil: "load" });
  await cold
    .getByText("Inbox")
    .first()
    .waitFor({ timeout: Math.max(1, until - performance.now()) });
  await cold.close();
}, 55_000);

afterAll(async () => {
  await browser?.close();
  await app?.close();
  await fake?.stop();
  if (out !== "") rmSync(out, { force: true, recursive: true });
});

test("the Inbox of the shell scenario passes at both sizes through the real page, within the command's own limits", async () => {
  const taken = await shoot(warmPages(browser), target, {
    dark: false,
    expects: ["Inbox"],
    out,
    route: "/",
    sizes: SIZES,
  });

  expect(failures(taken)).toEqual([]);
  expect(taken.sizes.map(({ size }) => size.name)).toEqual(["desktop", "phone"]);
}, 60_000);

test("the screenshot detector recognizes both project loading states when fake data matches", async () => {
  const page = await browser.newPage();
  const projects = Promise.withResolvers<void>();
  const issues = Promise.withResolvers<void>();
  try {
    await page.route(
      (url) => url.pathname === "/api/v2/projects",
      async (route) => {
        await projects.promise;
        await route.continue();
      }
    );
    await page.route(
      (url) => url.pathname === "/src/features/project/IssuesTable.tsx",
      async (route) => {
        await issues.promise;
        await route.continue();
      }
    );
    await page.goto(`${target.pageUrl}/projects/CORE/issues`, {
      timeout: 10_000,
      waitUntil: "commit",
    });
    const answer = await page.evaluate(async (path) => {
      const response = await fetch(path);
      if (!response.ok) throw new Error(`the loading-words fixture returned ${response.status}`);
      return await response.json();
    }, LOADING_WORDS_ROUTE);
    const seeded = new Set<string>();
    servedLines(answer, seeded);
    if (!seeded.has(PROJECT_LOADING) || !seeded.has(ISSUES_LOADING)) {
      throw new Error("the fake response did not seed both project loading messages");
    }
    const marks = {
      capture: undefined,
      data: [...seeded],
      line: LOADING_LINE.source,
      texts: LOADING_TEXTS,
    };
    const projectMessage = `"${PROJECT_LOADING}"`;
    const issuesMessage = `"${ISSUES_LOADING}"`;

    const pendingProject = page.getByText(PROJECT_LOADING, { exact: true });
    await pendingProject.waitFor({ timeout: 7_000 });
    const project = await page.evaluate(readDocumentState, marks);
    projects.resolve();

    const pendingIssues = page.getByText(ISSUES_LOADING, { exact: true });
    await pendingIssues.waitFor({ timeout: 7_000 });
    const list = await page.evaluate(readDocumentState, marks);
    issues.resolve();

    await page.getByRole("heading", { name: "Core", exact: true }).waitFor({ timeout: 7_000 });
    await pendingProject.waitFor({ state: "hidden", timeout: 7_000 });
    await pendingIssues.waitFor({ state: "hidden", timeout: 7_000 });
    const ready = await page.evaluate(readDocumentState, marks);
    expect({
      projectWhileHeld: project.loading.includes(projectMessage),
      listWhileHeld: list.loading.includes(issuesMessage),
      projectAfterRelease: ready.loading.includes(projectMessage),
      listAfterRelease: ready.loading.includes(issuesMessage),
    }).toEqual({
      projectWhileHeld: true,
      listWhileHeld: true,
      projectAfterRelease: false,
      listAfterRelease: false,
    });
  } finally {
    projects.resolve();
    issues.resolve();
    await page.close();
  }
}, 30_000);
