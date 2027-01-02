import { afterAll, beforeAll } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type Browser, chromium } from "@playwright/test";
import { createServer, type ViteDevServer } from "vite";

import { dispatchProxy } from "../../web/dev-proxy";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";
import { LIMITS, type Pages, type Shot, SIZES, shoot, type Target, warmPages } from "./shot-page";
import { browserOptions } from "./shot-server";

export const TOKEN = "shot-test";
const LIVE = 'new WebSocket("ws://" + location.host + "/ws/live?web_build=shot-test");';
const SHOWN = 'document.getElementById("shown")';
const ANSWERED = 'await (await fetch("/api/v2/projects?limit=200&offset=0")).json();';
const CACHED_ARTIFACT = "/api/v1/artifacts/019a2c01-0000-7000-8000-000000000201/versions/1";
const EMPTY_ARTIFACT = "/api/v1/artifacts/019a2c01-0000-7000-8000-000000000202/versions/1";
export const COVERED_FAILURE = "/api/v1/artifacts/019a2c01-0000-7000-8000-000000000203/versions/1";
export const STATIC_FAILURE = "/shot-test/unavailable";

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

export function eachSize(text: string): string[] {
  return SIZES.map((size) => `${size.name}: ${text}`);
}

export interface ShotFixture {
  readonly fake: Fake;
  readonly out: string;
  readonly pages: Pages;
  readonly target: Target;
  shot(route: string, expects?: readonly string[]): Promise<Shot>;
}

export function useShotFixture(): ShotFixture {
  const stuckMs = LIMITS.stuckMs;
  let browser: Browser | undefined;
  let pages: Pages | undefined;
  let fake: Fake | undefined;
  let vite: ViteDevServer | undefined;
  let away: ReturnType<typeof Bun.serve> | undefined;
  let target: Target;
  let root: string | undefined;
  let out: string | undefined;
  let started: Omit<ShotFixture, "shot"> | undefined;

  beforeAll(async () => {
    LIMITS.stuckMs = 2_500;
    const scenario = shellScenario();
    fake = startFake({
      endpoints: [
        {
          answer: () => ({
            body: "Cached artifact",
            headers: {
              "cache-control": "private, max-age=600",
              "content-disposition": 'attachment; filename="cached.md"',
              "content-type": "text/markdown",
            },
            status: 200,
          }),
          method: "GET",
          path: CACHED_ARTIFACT,
          queries: ["download"],
        },
        {
          answer: () => ({
            body: "",
            headers: {
              "cache-control": "no-store",
              "content-disposition": 'attachment; filename="empty.md"',
              "content-type": "text/markdown",
            },
            status: 200,
          }),
          method: "GET",
          path: EMPTY_ARTIFACT,
          queries: ["download"],
        },
        {
          answer: () => ({
            body: { code: "INTERNAL_ERROR", error: "could not read the artifact" },
            status: 500,
          }),
          method: "GET",
          path: COVERED_FAILURE,
        },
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
      "non-api-failure.html": html(
        "Loading projects…",
        `${LIVE} ${ANSWERED} const response = await fetch("${STATIC_FAILURE}");
        if (response.status === 503 && (await response.text()) === "Page asset is unavailable") {
          ${ready}
        }`
      ),
      "blank.html": `<!doctype html><html><head><meta charset="utf-8"><title>blank</title></head><body><script type="module">${LIVE} ${ANSWERED}</script></body></html>`,
      "bounce-to-no-socket.html": html(
        "Loading projects…",
        `const live = ${LIVE.slice(0, -1)}; live.onopen = () => { location.href = "http://127.0.0.1:${away.port}/?to=/no-socket.html"; };`
      ),
      "bounce.html": html(
        "Loading projects…",
        `const live = ${LIVE.slice(0, -1)}; live.onopen = () => { location.href = "http://127.0.0.1:${away.port}/?to=/ok.html"; };`
      ),
      "cached-answer.html": html(
        "Loading artifact…",
        `${LIVE} const response = await fetch("${CACHED_ARTIFACT}?download=true");
        if (response.ok && (await response.text()) === "Cached artifact") { ${ready} }`
      ),
      "closing.html": html(
        "Loading projects…",
        `const live = ${LIVE.slice(0, -1)}; live.onopen = () => live.close(); ${ANSWERED} ${ready}`
      ),
      "covered-failure.html": html(
        "Loading projects…",
        `${LIVE} ${ANSWERED} const response = await fetch("${COVERED_FAILURE}");
        if (response.status === 500 && (await response.json()).code === "INTERNAL_ERROR") {
          ${ready}
        }`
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
      "empty-artifact.html": html(
        "Loading artifact…",
        `${LIVE} const response = await fetch("${EMPTY_ARTIFACT}?download=true");
        if (response.ok && (await response.arrayBuffer()).byteLength === 0) { ${ready} }`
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
      plugins: [
        {
          name: "shot-test-responses",
          configureServer(server) {
            let breakStream: (() => void) | undefined;
            server.middlewares.use((request, response, next) => {
              const url = new URL(request.url ?? "/", "http://127.0.0.1");
              if (url.pathname === STATIC_FAILURE) {
                response.writeHead(503, { "content-type": "text/plain" });
                response.end("Page asset is unavailable");
                return;
              }
              if (url.pathname === "/shot-test/disconnect") {
                if (breakStream === undefined) {
                  response.writeHead(409).end();
                  return;
                }
                breakStream();
                breakStream = undefined;
                response.writeHead(204).end();
                return;
              }
              const stream = url.searchParams.get("shot-stream");
              if (url.pathname !== "/api/v1/projects" || stream === null) {
                next();
                return;
              }
              response.writeHead(stream === "error" ? 503 : 200, {
                "cache-control": "no-store",
                "content-type": "application/json",
              });
              response.write('{"data":[');
              if (stream === "broken") {
                breakStream = () => {
                  response.destroy();
                };
              }
            });
          },
        },
      ],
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
    started = { fake, out, pages, target };
  }, 60_000);

  afterAll(async () => {
    LIMITS.stuckMs = stuckMs;
    await browser?.close();
    await vite?.close();
    await away?.stop(true);
    await fake?.stop();
    if (root !== undefined) rmSync(root, { force: true, recursive: true });
    if (out !== undefined) rmSync(out, { force: true, recursive: true });
  });

  const held = (): Omit<ShotFixture, "shot"> => {
    if (started === undefined) throw new Error("the shot fixture did not start");
    return started;
  };
  return {
    get fake() {
      return held().fake;
    },
    get out() {
      return held().out;
    },
    get pages() {
      return held().pages;
    },
    get target() {
      return held().target;
    },
    async shot(route, expects = ["Projects ready"]) {
      const ready = held();
      return await shoot(ready.pages, ready.target, {
        dark: false,
        expects,
        out: ready.out,
        route,
        sizes: SIZES,
      });
    },
  };
}
