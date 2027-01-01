import { afterAll, beforeAll, expect, test } from "bun:test";
import { existsSync, mkdtempSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { type Browser, chromium } from "@playwright/test";
import { createServer, type ViteDevServer } from "vite";

import { dispatchProxy } from "../../web/dev-proxy";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";
import { failures } from "./shot";
import { type Pages, type Shot, SIZES, shoot, type Target, warmPages } from "./shot-page";
import { browserOptions } from "./shot-server";
import { publishLauncher, readServer, serverFile } from "./ui-state";

const PACKAGE = fileURLToPath(new URL("../..", import.meta.url));
const TOKEN = "shot-test";
const LIVE = 'new WebSocket("ws://" + location.host + "/ws/live?web_build=shot-test");';
const SHOWN = 'document.getElementById("shown")';
const ANSWERED = 'await (await fetch("/api/v1/projects")).json();';

let browser: Browser;
let pages: Pages;
let fake: Fake;
let vite: ViteDevServer;
let away: ReturnType<typeof Bun.serve>;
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

beforeAll(async () => {
  const scenario = shellScenario();
  fake = startFake({
    endpoints: [
      {
        answer: () => ({ body: { key: 1 }, status: 200 }),
        method: "GET",
        path: "/api/v1/projects/{key}",
      },
      {
        answer: () => ({ body: { title: "Loading the next chapter…" }, status: 200 }),
        method: "GET",
        path: "/auth/shot-test/chapter",
      },
      {
        answer: () => ({ body: { title: "Loading issue… was the old page title" }, status: 200 }),
        method: "GET",
        path: "/auth/shot-test/old-title",
      },
      ...scenario.endpoints,
    ],
    log: () => undefined,
    token: TOKEN,
    world: scenario.world,
  });
  away = Bun.serve({
    fetch: (request) =>
      new Response(
        `<!doctype html><title>away</title><script>location.href = ${JSON.stringify(`${target.pageUrl}${new URL(request.url).searchParams.get("to") ?? "/"}`)};</script>`,
        { headers: { "content-type": "text/html" } }
      ),
    hostname: "127.0.0.1",
    port: 0,
  });
  root = mkdtempSync(join(tmpdir(), "shot-pages-"));
  out = mkdtempSync(join(tmpdir(), "shot-out-"));
  const ready = `${SHOWN}.textContent = "Projects ready";`;
  const pagesByName: Record<string, string> = {
    "blank.html": `<!doctype html><html><head><meta charset="utf-8"><title>blank</title></head><body><script type="module">${LIVE} ${ANSWERED}</script></body></html>`,
    "bounce-to-no-socket.html": html(
      "Loading projects…",
      `const live = ${LIVE.slice(0, -1)}; live.onopen = () => { location.href = "http://127.0.0.1:${away.port}/?to=/no-socket.html"; };`
    ),
    "bounce.html": html(
      "Loading projects…",
      `const live = ${LIVE.slice(0, -1)}; live.onopen = () => { location.href = "http://127.0.0.1:${away.port}/?to=/ok.html"; };`
    ),
    "closing.html": html(
      "Loading projects…",
      `const live = ${LIVE.slice(0, -1)}; live.onopen = () => live.close(); ${ANSWERED} ${ready}`
    ),
    "crash.html": html(
      "Loading projects…",
      `${LIVE} await fetch("/api/v1/shot-test/crash"); ${ready}`
    ),
    "data-line.html": html(
      "Loading projects…",
      `${LIVE} ${ANSWERED} ${SHOWN}.textContent = (await (await fetch("/auth/shot-test/chapter")).json()).title;`
    ),
    "elsewhere.html": html(
      "Projects ready",
      `${LIVE} ${ANSWERED} location.href = "${fake.url}/__fake/report";`
    ),
    "late-socket.html": html(
      "Loading projects…",
      `${ANSWERED} ${ready} window.openLive = () => new Promise((opened) => { const live = ${LIVE.slice(0, -1)}; live.addEventListener("open", opened); });`
    ),
    "no-socket.html": html("Loading projects…", `${ANSWERED} ${ready}`),
    "off-contract.html": html(
      "Loading project…",
      `${LIVE} ${ANSWERED} await fetch("/api/v1/projects/CORE"); ${ready}`
    ),
    "ok.html": html("Loading projects…", `${LIVE} ${ANSWERED} ${ready}`),
    "one-size-off.html": html(
      "Loading projects…",
      `${LIVE} ${ANSWERED} if (innerWidth > 1000) await fetch("/api/v1/projects/CORE"); ${ready}`
    ),
    "split-line.html": html(
      "Loading projects…",
      `${LIVE} ${ANSWERED} ${SHOWN}.replaceChildren("Loading ", "people", "…");`
    ),
    "storage.html": html(
      "Loading projects…",
      `${LIVE} ${ANSWERED} ${SHOWN}.textContent = localStorage.getItem("shot") === null ? "Nothing stored" : "Stored before"; localStorage.setItem("shot", "1");`
    ),
    "stuck-with-data.html": html(
      "Loading issue…",
      `${LIVE} ${ANSWERED} await fetch("/auth/shot-test/old-title");`
    ),
    "stuck.html": html("Loading issue…", `${LIVE} ${ANSWERED}`),
    "unanswered.html": html(
      "Loading projects…",
      `${LIVE} ${ANSWERED} await fetch("/api/v1/shot-test/nobody-answers"); await fetch("/auth/shot-test/nobody-answers"); ${ready}`
    ),
    "unchecked.html": html("Loading you…", `${LIVE} await fetch("/auth/whoami"); ${ready}`),
  };
  for (const [name, text] of Object.entries(pagesByName)) writeFileSync(join(root, name), text);
  vite = await createServer({
    appType: "mpa",
    configFile: false,
    logLevel: "silent",
    root,
    server: {
      host: "127.0.0.1",
      port: 0,
      proxy: {
        "/api/v1/shot-test/crash": { target: "http://127.0.0.1:1" },
        ...dispatchProxy(fake.url),
      },
      strictPort: false,
    },
  });
  await vite.listen();
  target = { fakeUrl: fake.url, pageUrl: listening(vite), token: TOKEN };
  browser = await chromium.launch(browserOptions());
  pages = warmPages(browser);
}, 120_000);

afterAll(async () => {
  await browser?.close();
  await vite?.close();
  await away?.stop(true);
  await fake?.stop();
  rmSync(root, { force: true, recursive: true });
  rmSync(out, { force: true, recursive: true });
});

async function shot(route: string, expects: readonly string[] = ["Projects ready"]): Promise<Shot> {
  return await shoot(pages, target, { dark: false, expects, out, route, sizes: SIZES });
}

function eachSize(text: string): string[] {
  return SIZES.map((size) => `${size.name}: ${text}`);
}

test("a page that settles, answered and on the contract, passes at both sizes with a PNG each", async () => {
  const taken = await shot("/ok.html");

  expect(failures(taken)).toEqual([]);
  expect(taken.sizes.map(({ size }) => size.name)).toEqual(["desktop", "phone"]);
  for (const size of taken.sizes) {
    expect(size.settledMs).toBeGreaterThan(0);
    expect(statSync(size.png ?? "").size).toBeGreaterThan(1000);
    expect(size.checks.map((check) => check.text)).toContain("the screenshot is not blank");
  }
}, 60_000);

test("a request under /api or /auth the fake does not answer fails at each size, and again on the next run", async () => {
  const refused =
    "the fake could not answer GET /api/v1/shot-test/nobody-answers: no endpoint takes this request; GET /auth/shot-test/nobody-answers: no endpoint takes this request";
  const first = failures(await shot("/unanswered.html"));
  const again = failures(await shot("/unanswered.html"));

  expect(first).toEqual(eachSize(refused));
  expect(again).toEqual(eachSize(refused));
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

test("a page that draws nothing fails at each size as a blank screenshot", async () => {
  const failing = failures(await shot("/blank.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toMatch(
      new RegExp(
        `^${size.name}: the screenshot is blank: every pixel is rgba?\\(255, 255, 255`,
        "u"
      )
    );
  }
}, 60_000);

test("a text the page does not show fails at each size", async () => {
  const failing = failures(await shot("/ok.html", ["Projects ready", "Sign in"]));

  expect(failing).toEqual(eachSize('does not show "Sign in"'));
}, 60_000);

test("a page the fake checked no answer for fails at each size and for the run", async () => {
  const failing = failures(await shot("/unchecked.html"));

  expect(failing).toEqual([
    ...eachSize(
      "none of this page's answers could be checked against the API contract, so nothing was checked"
    ),
    "this run: the fake checked no answer against the API contract during this run, so nothing was checked",
  ]);
}, 60_000);

test("answers the fake checked for another client during the run do not pass a page that checked none", async () => {
  let running = true;
  const traffic = (async () => {
    while (running) await fetch(`${fake.url}/api/v1/projects`);
  })();
  const taken = await shot("/unchecked.html");
  running = false;
  await traffic;

  expect(failures(taken)).toEqual(
    eachSize(
      "none of this page's answers could be checked against the API contract, so nothing was checked"
    )
  );
}, 60_000);

test("a server error the fake never checked, on the page's only API request, fails each size while another client's answers pass the fake's check", async () => {
  let running = true;
  const traffic = (async () => {
    while (running) await fetch(`${fake.url}/api/v1/projects`);
  })();
  const taken = await shot("/crash.html");
  running = false;
  await traffic;

  expect(failures(taken)).toEqual(
    SIZES.flatMap((size) => [
      `${size.name}: the fake or the page's proxy to it failed, with no body the tool could read: GET /api/v1/shot-test/crash 500`,
      `${size.name}: none of this page's answers could be checked against the API contract, so nothing was checked`,
    ])
  );
}, 60_000);

test("a loading line that came from the fake's data is content, not a loading screen", async () => {
  expect(failures(await shot("/data-line.html", ["Loading the next chapter…"]))).toEqual([]);
}, 60_000);

test("a loading line the app writes stays a loading screen when the fake's data holds the same words", async () => {
  const failing = failures(await shot("/stuck-with-data.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toStartWith(`${size.name}: still shows "Loading issue…"`);
  }
}, 60_000);

test("a loading line drawn from several text pieces is still a loading screen", async () => {
  const failing = failures(await shot("/split-line.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toStartWith(`${size.name}: still shows "Loading people…"`);
  }
}, 60_000);

test("a live socket that opens only after the page was given up on fails at each size", async () => {
  const late: Pages = {
    close: pages.close,
    async open(size, dark, origin) {
      const page = await pages.open(size, dark, origin);
      const screenshot = page.screenshot.bind(page);
      page.screenshot = async (options) => {
        await page.evaluate(async () => {
          const openLive: unknown = Reflect.get(window, "openLive");
          if (typeof openLive !== "function") throw new Error("the page has no openLive");
          await openLive();
        });
        return await screenshot(options);
      };
      return page;
    },
  };
  const taken = await shoot(late, target, {
    dark: false,
    expects: ["Projects ready"],
    out,
    route: "/late-socket.html",
    sizes: SIZES,
  });
  const failing = failures(taken);

  expect(taken.sizes.map((size) => size.settledMs)).toEqual([undefined, undefined]);
  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toMatch(
      new RegExp(
        `^${size.name}: did not settle: the live socket /ws/live had not opened \\d+\\.\\d s after the page's last request$`,
        "u"
      )
    );
  }
}, 60_000);

test("a page without the live socket fails at each size", async () => {
  expect(failures(await shot("/no-socket.html"))).toEqual(
    eachSize("the live socket /ws/live did not open")
  );
}, 60_000);

test("a live socket that opens and then closes fails at each size", async () => {
  expect(failures(await shot("/closing.html"))).toEqual(
    eachSize("the live socket /ws/live opened and then closed")
  );
}, 60_000);

test("a page that ends on another origin fails at each size", async () => {
  expect(failures(await shot("/elsewhere.html", []))).toEqual(
    eachSize(`the page ended on ${fake.url}/__fake/report, not on ${target.pageUrl}`)
  );
}, 60_000);

test("a page that passes through another origin and comes back passes", async () => {
  const taken = await shot("/bounce.html");

  expect(failures(taken)).toEqual([]);
}, 60_000);

test("the live socket of a page the run left does not count for the page it ended on", async () => {
  expect(failures(await shot("/bounce-to-no-socket.html"))).toEqual(
    eachSize("the live socket /ws/live did not open")
  );
}, 60_000);

test("an answer off the contract fails at each size, and again on the next run", async () => {
  const lead = "the fake answered off the API contract: GET /api/v1/projects/CORE 200:";
  for (const failing of [
    failures(await shot("/off-contract.html")),
    failures(await shot("/off-contract.html")),
  ]) {
    expect(failing).toHaveLength(2);
    for (const [at, size] of SIZES.entries()) {
      expect(failing[at]?.startsWith(`${size.name}: ${lead}`)).toBe(true);
    }
  }
}, 60_000);

test("an answer off the contract at one size fails that size alone, on each run", async () => {
  for (const failing of [
    failures(await shot("/one-size-off.html")),
    failures(await shot("/one-size-off.html")),
  ]) {
    expect(failing).toHaveLength(1);
    expect(failing[0]).toStartWith(
      "desktop: the fake answered off the API contract: GET /api/v1/projects/CORE 200:"
    );
  }
}, 60_000);

test("a warm browser keeps no stored state from one run to the next", async () => {
  await shot("/storage.html", ["Nothing stored"]);

  expect(failures(await shot("/storage.html", ["Nothing stored"]))).toEqual([]);
}, 60_000);

interface Ran {
  readonly code: number;
  readonly stderr: string;
  readonly stdout: string;
}

async function command(
  args: readonly string[],
  env: Record<string, string | undefined>
): Promise<Ran> {
  const child = Bun.spawn([process.execPath, join(PACKAGE, "e2e/fake/shot.ts"), ...args], {
    cwd: PACKAGE,
    env,
    stderr: "pipe",
    stdout: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stderr, stdout };
}

function shortDir(): string {
  return mkdtempSync(join(existsSync("/tmp") ? "/tmp" : tmpdir(), "uis-"));
}

test("the command exits 1 naming each size for a blank page, starts one browser for two runs at once, and reuses it", async () => {
  const dir = shortDir();
  const port = Number(new URL(target.pageUrl).port);
  publishLauncher(
    { fakeUrl: fake.url, pageUrl: target.pageUrl, pid: process.pid, token: TOKEN },
    dir
  );
  const env = { ...process.env, XDG_RUNTIME_DIR: dir };
  try {
    const [blank, ok] = await Promise.all([
      command(["/blank.html", "--out", out], env),
      command(["/ok.html", "--expect", "Projects ready", "--out", out], env),
    ]);
    const warm = await command(["/ok.html", "--expect", "Projects ready", "--out", out], env);

    expect(blank.code).toBe(1);
    for (const size of ["desktop", "phone"]) {
      expect(blank.stderr).toContain(
        `ui:shot: FAIL ${size}: the screenshot is blank: every pixel is`
      );
    }
    expect(ok.code).toBe(0);
    expect(ok.stdout).toContain("ui:shot: pass in");
    expect(
      [blank.stdout, ok.stdout]
        .map((printed) => printed.match(/browser (started|started by another ui:shot) in/u)?.[1])
        .sort()
    ).toEqual(["started", "started by another ui:shot"]);
    expect(warm.code).toBe(0);
    expect(warm.stdout).toContain("browser warm in");
  } finally {
    const server = readServer(serverFile(port, dir));
    if (server !== undefined) process.kill(server.pid, "SIGTERM");
    rmSync(dir, { force: true, recursive: true });
  }
}, 180_000);
