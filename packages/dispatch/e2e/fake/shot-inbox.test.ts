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
import { SIZES, shoot, type Target, warmPages } from "./shot-page";
import { browserOptions } from "./shot-server";

const PACKAGE = fileURLToPath(new URL("../..", import.meta.url));
const TOKEN = "shot-inbox-test";
const COLD_MS = 50_000;

let browser: Browser;
let fake: Fake;
let app: ViteDevServer;
let target: Target;
let out = "";

beforeAll(async () => {
  const scenario = shellScenario();
  fake = startFake({
    endpoints: scenario.endpoints,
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

test("the project page marks pending text even when a fixture uses the same wording", async () => {
  const page = await browser.newPage();
  const projects = Promise.withResolvers<void>();
  const issues = Promise.withResolvers<void>();
  const projectLoading = "Loading project…";
  const issuesLoading = "Loading issues…";
  const words = [projectLoading, issuesLoading];
  try {
    await page.route(
      (url) => url.pathname === "/api/v1/projects",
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
    await page.route("**/auth/shot-test/loading-words", (route) => route.fulfill({ json: words }));
    await page.goto(`${target.pageUrl}/projects/CORE/issues`, {
      timeout: 10_000,
      waitUntil: "commit",
    });
    const served = await page.evaluate(async () => {
      const answer = await fetch("/auth/shot-test/loading-words");
      return await answer.json();
    });
    expect(served).toEqual(words);

    const pendingProject = page.getByText(projectLoading, { exact: true });
    await pendingProject.waitFor({ timeout: 7_000 });
    const projectRole = await pendingProject.getAttribute("role");
    projects.resolve();

    const pendingIssues = page.getByText(issuesLoading, { exact: true });
    await pendingIssues.waitFor({ timeout: 7_000 });
    const issuesRole = await pendingIssues.getAttribute("role");
    issues.resolve();

    await page.getByRole("heading", { name: "Core", exact: true }).waitFor({ timeout: 7_000 });
    await pendingProject.waitFor({ state: "hidden", timeout: 7_000 });
    await pendingIssues.waitFor({ state: "hidden", timeout: 7_000 });
    expect({ projectRole, issuesRole }).toEqual({ projectRole: "status", issuesRole: "status" });
  } finally {
    projects.resolve();
    issues.resolve();
    await page.close();
  }
}, 30_000);
