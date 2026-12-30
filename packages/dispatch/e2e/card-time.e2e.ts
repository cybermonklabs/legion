/** @stack real the time until a decision's card is on the screen, from the real server */
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync } from "node:fs";
import { Agent, request as httpRequest } from "node:http";
import { createSecureServer } from "node:http2";
import { tmpdir } from "node:os";
import { join } from "node:path";

import type { Page } from "@playwright/test";

import { baseUrl, createIssue, createProject, editArtifact } from "./api";
import { DECISION_BLOCK, INBOX, seedInbox } from "./inbox-reading-pane";
import { test } from "./test";
import { asUser } from "./users";

const HOP = new Set(["connection", "keep-alive", "proxy-connection", "transfer-encoding", "upgrade", "host"]);

async function h2Front(): Promise<{ origin: string; close: () => void }> {
  const dir = mkdtempSync(join(tmpdir(), "card-time-"));
  execFileSync("openssl", [
    "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=127.0.0.1",
    "-keyout", join(dir, "key.pem"), "-out", join(dir, "cert.pem"),
  ], { stdio: "ignore" });
  const target = new URL(baseUrl);
  const agent = new Agent({ keepAlive: true, maxSockets: 64 });
  const server = createSecureServer(
    { allowHTTP1: true, cert: readFileSync(join(dir, "cert.pem")), key: readFileSync(join(dir, "key.pem")) },
    (req, res) => {
      const headers: Record<string, string | string[]> = {};
      for (const [name, value] of Object.entries(req.headers)) {
        if (name.startsWith(":") || HOP.has(name) || value === undefined) continue;
        headers[name] = value;
      }
      headers.host = target.host;
      if (typeof headers.origin === "string") headers.origin = target.origin;
      const upstream = httpRequest(
        { agent, headers, host: target.hostname, method: req.method, path: req.url, port: target.port },
        (answer) => {
          const out: Record<string, string | string[]> = {};
          for (const [name, value] of Object.entries(answer.headers)) {
            if (HOP.has(name) || value === undefined) continue;
            out[name] = value;
          }
          res.writeHead(answer.statusCode ?? 502, out);
          answer.pipe(res);
        }
      );
      upstream.on("error", () => {
        if (!res.headersSent) res.writeHead(502);
        res.end();
      });
      req.pipe(upstream);
    }
  );
  const { promise, resolve } = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", () => resolve());
  await promise;
  const address = server.address();
  const port = typeof address === "object" && address !== null ? address.port : 0;
  return { close: () => server.close(), origin: `https://127.0.0.1:${port}` };
}

let FRONT: { origin: string; close: () => void } | undefined;
let missed = 0;
const PROTOCOL = process.env.CARD_TIME_H2 === "1" ? "h2" : "h1";

interface Profile {
  readonly cpu: number;
  readonly down: number;
  readonly latency: number;
  readonly name: string;
  readonly up: number;
}

const PROFILES: readonly Profile[] = [
  { cpu: 1, down: -1, latency: 0, name: "normal", up: -1 },
  { cpu: 4, down: (1.6 * 1024 * 1024) / 8, latency: 150, name: "slow", up: (750 * 1024) / 8 },
];

const LABEL = process.env.CARD_TIME_LABEL ?? "unlabelled";
const SAMPLES = Number(process.env.CARD_TIME_N ?? "5");

function cardOf(block: string): string {
  return `[data-dispatch-ask-block="${block}"] article[data-testid^="ask-"]`;
}

function blockOf(card: string): string {
  return card.slice(0, card.indexOf("]") + 1);
}

async function watch(page: Page, card: string): Promise<void> {
  await page.addInitScript(
    ({ block, selector }: { block: string; selector: string }) => {
      const tick = () => {
        const marks = document.documentElement.dataset;
        const wrapper = document.querySelector(block);
        if (marks.blockTime === undefined && wrapper !== null && wrapper.getBoundingClientRect().height > 0) {
          marks.blockTime = String(performance.now());
        }
        const element = document.querySelector(selector);
        if (element !== null && element.getBoundingClientRect().height > 0) {
          marks.cardTime = String(performance.now());
          return;
        }
        requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
    },
    { block: blockOf(card), selector: card }
  );
}

async function sample(
  browser: Parameters<typeof asUser>[0],
  page: string,
  path: string,
  card: string,
  profile: Profile,
  run: number
): Promise<void> {
  const context = await asUser(browser, "alice", {
    ignoreHTTPSErrors: true,
    viewport: { height: 900, width: 1440 },
  });
  try {
    const tab = await context.newPage();
    const cdp = await context.newCDPSession(tab);
    await cdp.send("Network.enable");
    await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
    if (profile.latency > 0) {
      await cdp.send("Network.emulateNetworkConditions", {
        downloadThroughput: profile.down,
        latency: profile.latency,
        offline: false,
        uploadThroughput: profile.up,
      });
    }
    if (profile.cpu > 1) await cdp.send("Emulation.setCPUThrottlingRate", { rate: profile.cpu });
    const trace = new Map<string, { end?: number; bytes?: number; priority: string; start: number; type: string; url: string }>();
    let origin: number | undefined;
    if (run < 2) {
      cdp.on("Network.requestWillBeSent", (event) => {
        origin ??= event.timestamp;
        trace.set(event.requestId, {
          priority: event.request.initialPriority,
          start: event.timestamp,
          type: event.type ?? "",
          url: event.request.url,
        });
      });
      cdp.on("Network.loadingFinished", (event) => {
        const row = trace.get(event.requestId);
        if (row !== undefined) {
          row.end = event.timestamp;
          row.bytes = event.encodedDataLength;
        }
      });
    }
    const failures: string[] = [];
    cdp.on("Network.responseReceived", (event) => {
      if (event.response.status >= 400) failures.push(`${event.response.status} ${new URL(event.response.url).pathname}`);
    });
    cdp.on("Network.loadingFailed", (event) => {
      failures.push(`failed ${event.errorText} ${event.type ?? ""} ${event.requestId}`);
    });
    tab.on("pageerror", (error) => failures.push(`pageerror ${String(error).slice(0, 200)}`));
    await watch(tab, card);
    await tab.goto(FRONT === undefined ? path : `${FRONT.origin}${path}`, { timeout: 120_000 });
    try {
      await tab.locator(card).first().waitFor({ state: "visible", timeout: 60_000 });
    } catch {
      const shown = await tab.evaluate(() => ({
        blocks: [...document.querySelectorAll("[data-dispatch-ask-block]")].map((block) =>
          block.outerHTML.slice(0, 400)
        ),
        protocol: performance.getEntriesByType("navigation")[0]?.toJSON().nextHopProtocol,
        text: document.body.innerText.slice(0, 600),
      }));
      missed += 1;
      console.log(`CARDMISS ${JSON.stringify({ dist: LABEL, failures: failures.slice(0, 30), page, profile: profile.name, protocol: PROTOCOL, ...shown })}`);
      return;
    }
    const read = await tab.evaluate(() => {
      const paint = performance.getEntriesByName("first-contentful-paint")[0];
      const card = Number(document.documentElement.dataset.cardTime ?? "-1");
      const before = performance
        .getEntriesByType("resource")
        .filter((entry): entry is PerformanceResourceTiming => entry instanceof PerformanceResourceTiming)
        .filter((entry) => entry.responseEnd <= card);
      const last = (pick: (name: string) => boolean) =>
        Math.max(-1, ...before.filter((entry) => pick(new URL(entry.name).pathname)).map((entry) => entry.responseEnd));
      const scripts = before.filter((entry) => new URL(entry.name).pathname.endsWith(".js"));
      return {
        block: Number(document.documentElement.dataset.blockTime ?? "-1"),
        card,
        code: last((path) => path.endsWith(".js")),
        data: last((path) => path.startsWith("/api/")),
        fcp: paint?.startTime ?? -1,
        scriptBytes: scripts.reduce((sum, entry) => sum + entry.encodedBodySize, 0),
        scripts: scripts.length,
      };
    });
    const errors = await tab.getByText("Could not load your inbox.").count();
    console.log(
      `CARDTIME ${JSON.stringify({ dist: LABEL, errors, page, profile: profile.name, protocol: PROTOCOL, run, ...read })}`
    );
    if (origin !== undefined) {
      const zero = origin;
      const rows = [...trace.values()].map((row) => {
        const url = new URL(row.url);
        return {
          bytes: row.bytes ?? -1,
          end: row.end === undefined ? -1 : Math.round((row.end - zero) * 1000),
          path: (url.pathname + url.search).slice(0, 90),
          priority: row.priority,
          start: Math.round((row.start - zero) * 1000),
          type: row.type,
        };
      });
      console.log(
        `CARDTRACE ${JSON.stringify({ card: read.card, dist: LABEL, fcp: read.fcp, page, profile: profile.name, protocol: PROTOCOL, rows, run })}`
      );
    }
  } finally {
    await context.close();
  }
}

test("time until the decision's card is on the screen", async ({ browser }) => {
  test.setTimeout(3_600_000);
  FRONT = PROTOCOL === "h2" ? await h2Front() : undefined;
  await seedInbox();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nContext\n",
    title: "Ask block",
  });
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown:
            ':::ask{#ship-decision urgency="high" multiple="false" state="open"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n',
          op: "insert",
        },
      ],
    },
    { as: "agent" }
  );
  const pages = [
    { card: cardOf(DECISION_BLOCK), page: "inbox", path: INBOX },
    { card: cardOf("ship-decision"), page: "issue", path: `/issues/${issue.key}` },
  ];
  for (let run = 0; run < SAMPLES; run++) {
    for (const profile of PROFILES) {
      for (const target of pages) {
        if (missed >= 2) return;
        await sample(browser, target.page, target.path, target.card, profile, run);
      }
    }
  }
  FRONT?.close();
});
