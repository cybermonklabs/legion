import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { type Browser, chromium, type LaunchOptions } from "@playwright/test";
import { createServer, type ViteDevServer } from "vite";

import { dispatchProxy } from "../../web/dev-proxy";
import { chromiumLaunch } from "../chromium-network";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";
import { failures } from "./shot";
import { LIMITS, type Pages, type Shot, SIZES, shoot, type Target, warmPages } from "./shot-page";
import { chromiumExecutable } from "./shot-server";

const PACKAGE = fileURLToPath(new URL("../..", import.meta.url));
const TOKEN = "shot-test";
const LIVE = 'new WebSocket("ws://" + location.host + "/ws/live?web_build=shot-test");';
const SHOWN = 'document.getElementById("shown")';

let browser: Browser;
let pages: Pages;
let fake: Fake;
let vite: ViteDevServer;
let target: Target;
let root: string;
let out: string;

function html(first: string, script: string): string {
  return `<!doctype html><html><head><meta charset="utf-8"><title>shot</title></head><body><p id="shown">${first}</p><script type="module">${script}</script></body></html>`;
}

function listening(server: ViteDevServer): string {
  const address = server.httpServer?.address();
  if (address === null || address === undefined || typeof address === "string") {
    throw new Error("Vite did not listen on a TCP port");
  }
  return `http://127.0.0.1:${address.port}`;
}

function launchOptions(): LaunchOptions {
  const options: LaunchOptions = { executablePath: chromiumExecutable(), headless: true };
  return process.env.BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK ? chromiumLaunch(options) : options;
}

beforeAll(async () => {
  const scenario = shellScenario();
  fake = startFake({
    endpoints: [
      {
        answer: () => ({ body: { key: 1 }, status: 200 }),
        method: "GET",
        path: "/api/v1/projects/{key}",
      },
      ...scenario.endpoints,
    ],
    log: () => undefined,
    token: TOKEN,
    world: scenario.world,
  });
  root = mkdtempSync(join(tmpdir(), "shot-pages-"));
  out = mkdtempSync(join(tmpdir(), "shot-out-"));
  const answered = 'await (await fetch("/api/v1/projects")).json();';
  const pagesByName: Record<string, string> = {
    "elsewhere.html": html(
      "Projects ready",
      `${LIVE} ${answered} location.href = "${fake.url}/__fake/report";`
    ),
    "no-socket.html": html(
      "Loading projects…",
      `${answered} ${SHOWN}.textContent = "Projects ready";`
    ),
    "off-contract.html": html(
      "Loading project…",
      `${LIVE} ${answered} await fetch("/api/v1/projects/CORE"); ${SHOWN}.textContent = "Projects ready";`
    ),
    "ok.html": html(
      "Loading projects…",
      `${LIVE} ${answered} ${SHOWN}.textContent = "Projects ready";`
    ),
    "storage.html": html(
      "Loading projects…",
      `${LIVE} ${answered} ${SHOWN}.textContent = localStorage.getItem("shot") === null ? "Nothing stored" : "Stored before"; localStorage.setItem("shot", "1");`
    ),
    "stuck.html": html("Loading issue…", `${LIVE} ${answered}`),
    "unanswered.html": html(
      "Loading projects…",
      `${LIVE} ${answered} await fetch("/api/v1/shot-test/nobody-answers"); ${SHOWN}.textContent = "Projects ready";`
    ),
    "unchecked.html": html(
      "Loading you…",
      `${LIVE} await fetch("/auth/whoami"); ${SHOWN}.textContent = "Projects ready";`
    ),
  };
  for (const [name, text] of Object.entries(pagesByName)) writeFileSync(join(root, name), text);
  vite = await createServer({
    appType: "mpa",
    configFile: false,
    logLevel: "silent",
    root,
    server: { host: "127.0.0.1", port: 0, proxy: dispatchProxy(fake.url), strictPort: false },
  });
  await vite.listen();
  target = { fakeUrl: fake.url, pageUrl: listening(vite), token: TOKEN };
  browser = await chromium.launch(launchOptions());
  pages = warmPages(browser);
}, 120_000);

afterAll(async () => {
  await browser?.close();
  await vite?.close();
  await fake?.stop();
  rmSync(root, { force: true, recursive: true });
  rmSync(out, { force: true, recursive: true });
});

async function shot(route: string, expects: readonly string[] = ["Projects ready"]): Promise<Shot> {
  return await shoot(pages, target, { dark: false, expects, out, route, sizes: SIZES });
}

test("a page that settles, answered and on the contract, passes at both sizes with a PNG each", async () => {
  const taken = await shot("/ok.html");

  expect(failures(taken)).toEqual([]);
  expect(taken.sizes.map(({ size }) => size.name)).toEqual(["desktop", "phone"]);
  for (const size of taken.sizes) {
    expect(size.settledMs).toBeGreaterThan(0);
    expect(statSync(size.png ?? "").size).toBeGreaterThan(1000);
  }
}, 60_000);

test("a request the fake does not answer fails at each size, and again on the next run", async () => {
  const first = failures(await shot("/unanswered.html"));
  const again = failures(await shot("/unanswered.html"));

  for (const size of ["desktop", "phone"]) {
    expect(first).toContain(
      `${size}: the fake could not answer GET /api/v1/shot-test/nobody-answers: no endpoint takes this request`
    );
    expect(again).toContain(
      `${size}: the fake could not answer GET /api/v1/shot-test/nobody-answers: no endpoint takes this request`
    );
  }
  expect(first).toContain(
    "this run: the fake could not answer GET /api/v1/shot-test/nobody-answers: no endpoint takes this request"
  );
}, 60_000);

test("a page stuck on its loading line fails at each size and still saves its PNG", async () => {
  const taken = await shot("/stuck.html", []);

  for (const size of taken.sizes) {
    const reasons = size.checks.filter((check) => !check.ok).map((check) => check.text);
    expect(reasons).toHaveLength(1);
    expect(reasons[0]).toMatch(
      /^still shows "Loading issue…" \d+\.\d s after the page's last request$/u
    );
    expect(statSync(size.png ?? "").size).toBeGreaterThan(1000);
  }
}, 60_000);

test("a text the page does not show fails at each size", async () => {
  const failing = failures(await shot("/ok.html", ["Projects ready", "Sign in"]));

  expect(failing).toEqual(['desktop: does not show "Sign in"', 'phone: does not show "Sign in"']);
}, 60_000);

test("a run in which the fake checked no answer fails", async () => {
  const failing = failures(await shot("/unchecked.html"));

  expect(failing).toEqual([
    "this run: the fake checked no answer against the API contract during this run, so nothing was checked",
  ]);
}, 60_000);

test("a page without the live socket fails at each size", async () => {
  const failing = failures(await shot("/no-socket.html"));

  expect(failing).toEqual([
    "desktop: the live socket /ws/live did not open",
    "phone: the live socket /ws/live did not open",
  ]);
}, 60_000);

test("a page that leaves for another origin fails at each size", async () => {
  const failing = failures(await shot("/elsewhere.html", []));

  expect(failing).toEqual(
    ["desktop", "phone"].map(
      (size) => `${size}: the page left ${target.pageUrl} for ${fake.url}/__fake/report`
    )
  );
}, 60_000);

test("an answer off the contract fails, and again on the next run", async () => {
  const first = failures(await shot("/off-contract.html"));
  const again = failures(await shot("/off-contract.html"));

  expect(
    first.some((line) =>
      line.startsWith(
        "this run: the fake answered off the API contract: GET /api/v1/projects/CORE 200"
      )
    )
  ).toBe(true);
  for (const size of ["desktop", "phone"]) {
    expect(
      again.some((line) =>
        line.startsWith(
          `${size}: answered off the API contract again: GET /api/v1/projects/CORE 200`
        )
      )
    ).toBe(true);
  }
}, 60_000);

test("a warm browser keeps no stored state from one run to the next", async () => {
  await shot("/storage.html", ["Nothing stored"]);
  const failing = failures(await shot("/storage.html", ["Nothing stored"]));

  expect(failing).toEqual([]);
}, 60_000);

test("the Inbox of the shell scenario passes at both sizes through the real page", async () => {
  const scenario = shellScenario();
  const inboxFake = startFake({
    endpoints: scenario.endpoints,
    log: () => undefined,
    token: TOKEN,
    world: scenario.world,
  });
  const app = await createServer({
    configFile: join(PACKAGE, "web/vite.config.ts"),
    logLevel: "silent",
    root: join(PACKAGE, "web"),
    server: { host: "127.0.0.1", port: 0, proxy: dispatchProxy(inboxFake.url), strictPort: false },
  });
  const limits = { ...LIMITS };
  Object.assign(LIMITS, { navigateMs: 240_000, settleMs: 120_000, stuckMs: 30_000 });
  try {
    await app.listen();
    const inbox = { fakeUrl: inboxFake.url, pageUrl: listening(app), token: TOKEN };
    const taken = await shoot(pages, inbox, {
      dark: false,
      expects: ["Inbox"],
      out,
      route: "/",
      sizes: SIZES,
    });

    expect(failures(taken)).toEqual([]);
  } finally {
    Object.assign(LIMITS, limits);
    await app.close();
    await inboxFake.stop();
  }
}, 420_000);
