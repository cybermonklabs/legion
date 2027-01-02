import { type ChildProcess, execFile, spawn } from "node:child_process";
import { writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { promisify } from "node:util";

import {
  createArtifactComment,
  createComment,
  createDirectPost,
  createProject,
  createProjectDocument,
  listComments,
  replyToDirectPost,
  resolveComment,
} from "./api";
import { agentRow, listedSession, setLiveSessions } from "./agents";
import { seedLargeConversation } from "./conversation-large-seed";
import { stackValue } from "./harness-ports";
import { inboxAt } from "./inbox-pane-scroll";
import { asSession, replyRowId, sessionActor } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { seedThreads } from "./issue-page-threads";
import { withDatabase } from "./pg-url";
import { databaseUrl, sql } from "./psql";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";

const exec = promisify(execFile);
const PG_BIN = process.env.DISPATCH_E2E_PG_BIN ?? "";
const OUT = process.env.SAME_ROWS_OUT ?? "/work/out/rows";
const LOADS = Number(process.env.SAME_ROWS_LOADS ?? "20");
const ONLY = new RegExp(process.env.SAME_ROWS_ONLY ?? ".");
const READER = "alice";
const ROWS = [
  "data-turn",
  "data-inbox-row",
  "data-inbox-thread-turn",
  "data-thread-row",
  "data-thread-entry",
  "data-history-item",
  "data-node-row",
  "data-margin-item",
  "data-issue-comment-result",
];

test.use({ trace: "off", video: "off" });

interface Build {
  readonly name: "old" | "new";
  readonly root: string;
}
interface Served extends Build {
  readonly database: string;
  readonly origin: string;
  readonly process: ChildProcess;
}
interface Scenario {
  readonly name: string;
  readonly path: string;
  readonly outline?: boolean;
  readonly delay?: number;
  readonly least: number;
  readonly act?: (page: Page) => Promise<void>;
  readonly also?: string;
}
interface Load {
  readonly at: number;
  readonly first: number;
  readonly rows: readonly string[];
  readonly requests: Record<string, number>;
}

const BUILDS: readonly Build[] = [
  { name: "old", root: process.env.SAME_ROWS_OLD ?? "/work/old" },
  { name: "new", root: process.env.SAME_ROWS_NEW ?? "/work/src" },
];

async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  await new Promise((resolve) => server.close(resolve));
  if (address === null || typeof address === "string") throw new Error("no port");
  return address.port;
}

async function copyDatabase(name: string): Promise<string> {
  const source = databaseUrl();
  const copy = withDatabase(source, name);
  await sql(`create database ${name}`);
  await exec("bash", ["-c", `"$0/pg_dump" -Fc "$1" | "$0/pg_restore" --no-owner -d "$2"`, PG_BIN, source, copy], {
    maxBuffer: 1 << 26,
  });
  await exec(`${PG_BIN}/psql`, [copy, "-c", "set statement_timeout = 0", "-c", "vacuum analyze"]);
  return copy;
}

async function serve(build: Build): Promise<Served> {
  const database = await copyDatabase(`rows_${build.name}`);
  const port = await freePort();
  const env: NodeJS.ProcessEnv = { ...process.env };
  for (const name of Object.keys(env)) if (/^(DISPATCH_|NATS_|FAKE_)/.test(name)) delete env[name];
  for (const name of ["FAKE_ENVOY_PORT", "FAKE_GITHUB_PORT", "FAKE_BROKER_PORT", "FAKE_MODEL_PORT"]) {
    const value = stackValue(process.env, name);
    if (value !== undefined) env[name] = value;
  }
  const origin = `http://127.0.0.1:${port}`;
  const server = spawn("bash", [`${build.root}/packages/dispatch/e2e/run-server.sh`], {
    cwd: `${build.root}/packages/dispatch/e2e`,
    env: {
      ...env,
      DATABASE_URL: database,
      DISPATCH_E2E_PORT: String(port),
      DISPATCH_E2E_SERVER_BIN: `${build.root}/packages/envoy/dispatch-rows`,
      DISPATCH_E2E_WEB_DIST: `${build.root}/packages/dispatch/web/dist`,
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let log = "";
  const keep = (chunk: Buffer) => {
    log = `${log}${chunk}`.slice(-20_000);
  };
  server.stdout?.on("data", keep);
  server.stderr?.on("data", keep);
  await expect
    .poll(
      async () => {
        if (server.exitCode !== null) throw new Error(`${build.name} ended: ${log}`);
        try {
          return (await fetch(`${origin}/auth/_dev/signin?login=${READER}`, { redirect: "manual" })).status;
        } catch {
          return 0;
        }
      },
      { timeout: 120_000 }
    )
    .toBe(302);
  console.log(`ROWS served ${build.name} at ${origin}`);
  return { ...build, database, origin, process: server };
}

async function indexesOf({ database }: Served): Promise<readonly string[]> {
  const read = await exec(
    `${PG_BIN}/psql`,
    [
      database,
      "-Atc",
      "select indexrelid::regclass || case when indisvalid then '' else ' INVALID' end from pg_index where indexrelid::regclass::text not like 'pg_toast%' order by 1",
    ],
    { maxBuffer: 1 << 24 }
  );
  return read.stdout.trim().split("\n");
}

async function sameIndexes(old: Served, fresh: Served): Promise<void> {
  const until = Date.now() + 300_000;
  for (;;) {
    const [left, right] = await Promise.all([indexesOf(old), indexesOf(fresh)]);
    const only = [
      ...left.filter((name) => !right.includes(name)).map((name) => `old only ${name}`),
      ...right.filter((name) => !left.includes(name)).map((name) => `new only ${name}`),
    ];
    const invalid = [...left, ...right].filter((name) => name.endsWith("INVALID"));
    if (only.length === 0 && invalid.length === 0) {
      console.log(`ROWS indexes: both databases hold the same ${left.length}, all valid`);
      return;
    }
    if (Date.now() > until) {
      throw new Error(`the indexes differ: ${[...only, ...invalid].slice(0, 20).join("; ")}`);
    }
    await new Promise((resolve) => setTimeout(resolve, 2_000));
  }
}

async function contextOf(browser: Browser, served: Served, scenario: Scenario): Promise<BrowserContext> {
  const context = await browser.newContext({
    baseURL: served.origin,
    viewport: { height: 900, width: 1440 },
  });
  const response = await context.request.get(`${served.origin}/auth/_dev/signin?login=${READER}`, {
    maxRedirects: 0,
  });
  expect(response.status()).toBe(302);
  await context.addInitScript(
    (key) => window.localStorage.setItem(key, "today"),
    `dispatch.conversation.page:${READER}`
  );
  if (scenario.outline) await withIssuePage(context, READER);
  await context.addInitScript((selector) => {
    const watch = { at: 0, count: 0, first: 0 };
    (window as unknown as { __rows: typeof watch }).__rows = watch;
    const look = () => {
      const count = document.querySelectorAll(selector).length;
      if (count !== watch.count) {
        watch.count = count;
        watch.at = performance.now();
        if (watch.first === 0) watch.first = watch.at;
      }
      requestAnimationFrame(look);
    };
    requestAnimationFrame(look);
  }, [...ROWS.map((name) => `[${name}]`), ...(scenario.also === undefined ? [] : [scenario.also])].join(","));
  return context;
}

async function settled(page: Page, inFlight: () => number, least: number, name: string): Promise<{ readonly at: number; readonly first: number }> {
  const until = Date.now() + 240_000;
  for (;;) {
    const read = await page.evaluate(() => ({
      now: performance.now(),
      rows: (window as unknown as { __rows: { at: number; count: number; first: number } }).__rows,
    }));
    if (inFlight() === 0 && read.rows.count >= least && read.now - read.rows.at > 1_500) {
      return { at: read.rows.at, first: read.rows.first };
    }
    if (Date.now() > until) {
      throw new Error(`${name}: ${read.rows.count} rows of ${least} after 240 s, ${inFlight()} requests open`);
    }
    await page.waitForTimeout(100);
  }
}

async function load(
  browser: Browser,
  served: Served,
  scenario: Scenario,
  prepare?: (page: Page) => Promise<void>,
  least = scenario.least
): Promise<Load> {
  const context = await contextOf(browser, served, scenario);
  try {
    const page = await context.newPage();
    if (scenario.delay !== undefined) {
      const session = await context.newCDPSession(page);
      await session.send("Network.enable");
      await session.send("Network.emulateNetworkConditions", {
        downloadThroughput: -1,
        latency: scenario.delay,
        offline: false,
        uploadThroughput: -1,
      });
    }
    await prepare?.(page);
    let open = 0;
    const requests: Record<string, number> = {};
    page.on("request", (request) => {
      open += 1;
      const url = new URL(request.url());
      if (!url.pathname.startsWith("/api/")) return;
      const name = (path: string) =>
        path
          .replace(/\?.*$/, "")
          .replace(/\/issues\/[^/]+/, "/issues/{key}")
          .replace(/[0-9a-f]{8}-[0-9a-f-]{27}/g, "{id}");
      const say = (key: string) => {
        requests[key] = (requests[key] ?? 0) + 1;
      };
      say(name(url.pathname));
      for (const read of url.searchParams.getAll("read")) say(`read=${name(read)}`);
    });
    const ended = () => {
      open -= 1;
    };
    page.on("requestfinished", ended);
    page.on("requestfailed", ended);
    await page.goto(scenario.path);
    await scenario.act?.(page);
    const { at, first } = await settled(page, () => open, least, `${served.name} ${scenario.name}`);
    await page.screenshot({
      path: `${OUT}/${served.name}-${scenario.name.replace(/[^a-z0-9]+/g, "-")}${prepare === undefined ? "" : "-cut"}.png`,
    });
    const rows = await page.evaluate(({ also, names }) => {
      const selector = [...names.map((name) => `[${name}]`), ...(also === null ? [] : [also])].join(",");
      return Array.from(document.querySelectorAll(selector), (row) => {
        const copy = row.cloneNode(true) as Element;
        for (const time of copy.querySelectorAll("time,[data-relative-time]")) time.remove();
        const marks = names
          .filter((name) => row.hasAttribute(name))
          .map((name) => `${name}=${row.getAttribute(name)}`);
        return `${marks.join(" ")} | ${(copy.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 600)}`;
      });
    }, { also: scenario.also ?? null, names: ROWS });
    return { at, first, requests, rows };
  } finally {
    await context.close();
  }
}

const sorted = (values: readonly number[]) => [...values].sort((left, right) => left - right);
const median = (values: readonly number[]) => {
  const list = sorted(values);
  const middle = list.length / 2;
  return list.length % 2 === 0
    ? ((list[middle - 1] ?? 0) + (list[middle] ?? 0)) / 2
    : (list[Math.floor(middle)] ?? 0);
};

function differences(left: readonly string[], right: readonly string[]): string[] {
  const found: string[] = [];
  for (let index = 0; index < Math.max(left.length, right.length) && found.length < 5; index += 1) {
    if (left[index] !== right[index]) {
      found.push(`row ${index}: old ${left[index]?.slice(0, 200)} / new ${right[index]?.slice(0, 200)}`);
    }
  }
  return found;
}

async function seedInbox(issue: string): Promise<{ readonly anchored: string; readonly slug: string; readonly thread: string }> {
  const root = await createComment(issue, { body: "How far back does a cold start replay?" });
  for (let index = 1; index <= 30; index += 1) {
    await createComment(
      issue,
      { body: `Answer ${index}: the replay goes back \`${index}\` windows.`, reply_to: root.id },
      asSession()
    );
  }
  await createProject({ key: "ROWS", name: "Rows" });
  const line = "The mirror replays the ledger on a cold start, window by window.";
  const notes = Array.from({ length: 20 }, (_, index) => [`Note ${index + 1}: the ledger keeps a clock.`, ""]).flat();
  const document = await createProjectDocument("ROWS", {
    content: ["# Mirror runbook", "", ...notes, line, "", ...notes.map((note) => note.replace("Note", "Later note"))].join("\n"),
    name: "mirror-runbook.md",
  });
  const head = await createArtifactComment(document.artifact.id, {
    anchor: { artifact: document.artifact.slug, quote: "replays the ledger" },
    body: "How long is one window?",
  });
  for (let index = 1; index <= 3; index += 1) {
    await createArtifactComment(
      document.artifact.id,
      { body: `Answer ${index}: one hour.`, reply_to: head.id },
      asSession()
    );
  }
  for (let index = 1; index <= 12; index += 1) {
    await createArtifactComment(document.artifact.id, {
      anchor: { artifact: document.artifact.slug, quote: `Later note ${index + 1}: the ledger` },
      body: `Note ${index}: see dispatch://${issue}/comment/${root.id} and dispatch://${issue}.`,
    });
  }
  const session = sessionActor();
  await setLiveSessions([listedSession(session.id, "Release bot")]);
  for (let index = 1; index <= 8; index += 1) {
    const asked = await createDirectPost(
      session.id,
      { body: `Question ${index} about dispatch://${issue}/comment/${root.id}.`, delivery: "aside" },
      { login: READER }
    );
    await replyToDirectPost(asked.id, { attempt: 1, body: `Answer ${index}, as dispatch://${issue} says.` }, session);
  }
  return { anchored: head.id, slug: document.artifact.slug, thread: root.id };
}

test("the new page draws the rows of the old page, in their order, as fast", async ({ browser }) => {
  test.setTimeout(14_000_000);
  await sql("set statement_timeout = 0");
  const long = await seedLargeConversation();
  const small = await seedThreads();
  const inbox = await seedInbox(small.key);
  const counts = {
    long: (await sql(`select count(*) from comments where issue_key = '${long.key}'`)).trim(),
    small: (await listComments(small.key)).length,
  };
  console.log(`ROWS seeded ${long.key} with ${counts.long} comments and ${small.key} with ${counts.small}`);
  expect(resolveComment).toBeDefined();
  const turns = long.roots.length + long.asks.length + long.handoffs.length;
  const link = `/issues/${small.key}/comments/${small.comments.textReply}`;
  const scenarios: readonly Scenario[] = [
    { least: turns, name: "long conversation", path: `/issues/${long.key}/conversation` },
    { delay: 50, least: turns, name: "long conversation, 50 ms", path: `/issues/${long.key}/conversation` },
    { least: 10, name: "small conversation", path: `/issues/${small.key}/conversation` },
    { least: 1, name: "small spec margin", path: `/issues/${small.key}/spec` },
    { least: 1, name: "small threads tab", path: `/issues/${small.key}/threads?threads=1` },
    { least: 1, name: "small comment link", path: link },
    { least: 10, name: "long threads tab", path: `/issues/${long.key}/threads?threads=1` },
    { least: 6, name: "inbox thread", path: inboxAt(replyRowId(inbox.thread)) },
    { least: 5, name: "inbox document thread", path: inboxAt(replyRowId(inbox.anchored)) },
    { least: 10, name: "project document", path: `/projects/ROWS/documents/${inbox.slug}` },
    {
      act: (page) =>
        agentRow(page, sessionActor().id).getByRole("button", { exact: true, name: "Release bot" }).click(),
      also: '[data-agent-row] ol[aria-label^="Conversation with"] > li',
      least: 2,
      name: "agent conversation",
      path: "/agents",
    },
    { least: 10, name: "small outline", outline: true, path: `/issues/${small.key}/conversation` },
    { least: 1, name: "small outline spec", outline: true, path: `/issues/${small.key}/spec` },
    { least: 10, name: "small outline threads", outline: true, path: `/issues/${small.key}/threads` },
    { least: 1, name: "small outline comment link", outline: true, path: link },
    { least: 10, name: "long outline threads", outline: true, path: `/issues/${long.key}/threads` },
    { least: 50, name: "long outline", outline: true, path: `/issues/${long.key}/conversation` },
    { delay: 50, least: 50, name: "long outline, 50 ms", outline: true, path: `/issues/${long.key}/conversation` },
  ].filter(({ name }) => ONLY.test(name));
  const served: Served[] = [];
  const faults: string[] = [];
  const report: unknown[] = [];
  try {
    for (const build of BUILDS) served.push(await serve(build));
    const [old, fresh] = served as [Served, Served];
    await sameIndexes(old, fresh);
    for (const scenario of scenarios) {
      try {
        for (const one of [old, fresh]) await load(browser, one, scenario);
        const times = { new: [] as number[], old: [] as number[] };
        const starts = { new: [] as number[], old: [] as number[] };
        const requests: Record<string, Record<string, number>> = {};
        let first: readonly string[] | undefined;
        let differs: string[] = [];
        const round = async () => {
          for (let index = 0; index < LOADS; index += 1) {
            const pair = index % 2 === 0 ? [old, fresh] : [fresh, old];
            const read: Partial<Record<Build["name"], Load>> = {};
            for (const one of pair) read[one.name] = await load(browser, one, scenario);
            const before = read.old as Load;
            const after = read.new as Load;
            times.old.push(before.at);
            times.new.push(after.at);
            starts.old.push(before.first);
            starts.new.push(after.first);
            requests.old ??= before.requests;
            requests.new ??= after.requests;
            first ??= before.rows;
            if (differs.length === 0) differs = differences(before.rows, after.rows);
          }
        };
        await round();
        const verdict = () => {
          const limit = sorted(times.old.slice(-LOADS))[Math.ceil(LOADS * 0.75) - 1] ?? 0;
          const mid = median(times.new.slice(-LOADS));
          return { fast: mid <= limit, limit, mid, old: median(times.old.slice(-LOADS)) };
        };
        let judged = verdict();
        const rounds = [judged];
        if (!judged.fast) {
          await round();
          judged = verdict();
          rounds.push(judged);
        }
        const line = `ROWS ${scenario.name}: ${first?.length} rows, ${differs.length === 0 ? "the same" : "DIFFERENT"}; ${rounds
          .map(({ limit, mid, old: was }) => `old median ${Math.round(was)} ms, 15 of 20 by ${Math.round(limit)} ms, new median ${Math.round(mid)} ms`)
          .join("; then ")}; ${judged.fast ? "as fast" : "SLOWER"}`;
        console.log(line);
        console.log(
          `ROWS ${scenario.name} first rows: old median ${Math.round(median(starts.old))} ms, new median ${Math.round(median(starts.new))} ms`
        );
        console.log(`ROWS ${scenario.name} requests old ${JSON.stringify(requests.old)}`);
        console.log(`ROWS ${scenario.name} requests new ${JSON.stringify(requests.new)}`);
        for (const difference of differs) console.log(`ROWS ${scenario.name} ${difference}`);
        if (!judged.fast || differs.length > 0) faults.push(line);
        report.push({ differs, first, requests, rounds, scenario, starts, times });
      } catch (error) {
        console.log(`ROWS ${scenario.name} FAILED ${String(error).slice(0, 600)}`);
        faults.push(`${scenario.name}: ${String(error).slice(0, 300)}`);
      }
      writeFileSync(`${OUT}/report.json`, JSON.stringify(report));
    }
    const control = process.env.SAME_ROWS_CONTROL === "none" ? undefined : (scenarios.find(({ name }) => name === process.env.SAME_ROWS_CONTROL) ?? scenarios[0]);
    if (control !== undefined) {
      const before = await load(browser, old, control);
      const cut = await load(
        browser,
        fresh,
        control,
        async (page) => {
          await page.route(/\/api\/v2\/issues\/[^/]+\/(?:comment-threads|comments)\?/, async (route) => {
            const answer = await route.fetch();
            const body = (await answer.json()) as { items: unknown[]; total: number };
            await route.fulfill({
              json: { ...body, total: body.items.length },
              response: answer,
            });
          });
          if (!control.name.startsWith("inbox")) return;
          await page.route(/\/api\/v2\/reference-reads\?/, async (route) => {
            const answer = await route.fetch();
            const body = (await answer.json()) as { items: { body: { replies?: unknown[] }; read: string }[] };
            await route.fulfill({
              json: {
                ...body,
                items: body.items.map((item) =>
                  item.read.startsWith("/api/v2/comments/")
                    ? { ...item, body: { ...item.body, replies: item.body.replies?.slice(0, 20) } }
                    : item
                ),
              },
              response: answer,
            });
          });
          await page.route(/\/api\/v2\/comments\/[0-9a-f-]+$/, async (route) => {
            if (route.request().method() !== "GET") return route.fallback();
            const answer = await route.fetch();
            const body = (await answer.json()) as { replies: unknown[] };
            await route.fulfill({
              json: { ...body, replies: body.replies.slice(0, 20) },
              response: answer,
            });
          });
        },
        1
      );
      console.log(
        `ROWS control ${control.name}: the new page that reads only the first page${control.name.startsWith("inbox") ? ", and of one thread the first 20 replies," : ""} draws ${cut.rows.length} rows where the old page draws ${before.rows.length}; ${differences(before.rows, cut.rows).length > 0 ? "the comparison fails" : "THE COMPARISON SEES NOTHING"}`
      );
    }

    if (process.env.SAME_ROWS_LIVE !== undefined) {
      const rounds = Number(process.env.SAME_ROWS_LIVE);
      const scenario = scenarios.find(({ name }) => name === "long outline");
      if (scenario === undefined) throw new Error("no long outline");
      const times: Record<string, Record<string, number[]>> = { new: {}, old: {} };
      for (let round = 0; round < rounds; round += 1) {
        const lists: Record<string, readonly string[]> = {};
        for (const one of round % 2 === 0 ? [old, fresh] : [fresh, old]) {
          const context = await contextOf(browser, one, scenario);
          const failures: string[] = [];
          try {
            const page = await context.newPage();
            let open = 0;
            const began = Date.now();
            const walks: string[] = [];
            const asked: { at: number; ended: number; name: string }[] = [];
            page.on("request", (request) => {
              open += 1;
              const url = new URL(request.url());
              if (url.pathname.startsWith("/api/")) {
                const said = { at: Date.now(), ended: 0, name: `${request.method() === "GET" ? "" : request.method()}${url.pathname.slice(5).replace(/[0-9a-f]{8}-[0-9a-f-]{27}/g, "{id}")}${url.searchParams.has("offset") ? `@${url.searchParams.get("offset")}` : ""}` };
                asked.push(said);
                void request.response().then((answer) => answer?.finished()).then(() => { said.ended = Date.now(); }, () => undefined);
              }
              if (request.method() === "GET" && /\/issues\/[^/]+\/comments$/.test(url.pathname)) {
                walks.push(`${((Date.now() - began) / 1000).toFixed(1)}s ${url.pathname.slice(5, 7)}${url.search.replace("limit=5000&", "")}`);
              }
            });
            page.on("requestfinished", () => {
              open -= 1;
            });
            page.on("requestfailed", (request) => {
              open -= 1;
              failures.push(`${request.method()} ${new URL(request.url()).pathname} ${request.failure()?.errorText}`);
            });
            const say = async (method: "post" | "delete" | "patch", path: string, data: unknown) => {
              const answer = await context.request[method](`${one.origin}${path}`, {
                data: data as object,
                headers: { Origin: one.origin },
              });
              if (!answer.ok()) throw new Error(`${one.name} ${method} ${path}: ${answer.status()} ${await answer.text()}`);
              return (answer.status() === 204 ? {} : await answer.json()) as { id: string };
            };
            const rowsNow = () =>
              page.evaluate((names) => {
                const selector = names.map((name) => `[${name}]`).join(",");
                return Array.from(document.querySelectorAll(selector), (row) => {
                  const copy = row.cloneNode(true) as Element;
                  for (const time of copy.querySelectorAll("time,[data-relative-time]")) time.remove();
                  return (copy.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 300);
                });
              }, ROWS);
            const caughtUp = async (step: string, shown: readonly string[], hidden: readonly string[]) => {
              const from = Date.now();
              for (;;) {
                const text = (await rowsNow()).join("\n");
                const missing = shown.filter((words) => !text.includes(words));
                const left = hidden.filter((words) => text.includes(words));
                const ms = Date.now() - from;
                if (missing.length === 0 && left.length === 0) {
                  (times[one.name][step] ??= []).push(ms);
                  if (step !== "burst") {
                    const groups: string[] = [];
                    for (const { at, ended, name } of asked.filter(({ at }) => at >= from - 300)) {
                      groups.push(`${((at - from) / 1000).toFixed(1)}-${ended === 0 ? "" : ((ended - from) / 1000).toFixed(1)} ${name}`);
                    }
                    console.log(`ROWS reads ${one.name} ${step} ${ms}: ${groups.length}: ${groups.join(" | ").slice(0, 5_000)}`);
                  }
                  return ms;
                }
                if (ms > 150_000) {
                  faults.push(`round ${round} ${one.name} ${step}: never caught up`);
                  console.log(`ROWS live ${round} ${one.name} ${step}: NOT CAUGHT UP after 150 s; missing ${missing.length} of ${shown.length} ${JSON.stringify(missing.slice(0, 3))}; still there ${left.length} of ${hidden.length}`);
                  return -1;
                }
                await page.waitForTimeout(150);
              }
            };
            const note = (index: number | string) => `Round ${round} note ${index}.`;
            const loaded = page.goto(scenario.path);
            const ids: string[] = [];
            for (let index = 0; index < 30; index += 1) {
              ids.push((await say("post", `/api/v1/issues/${long.key}/comments`, { body: note(index) })).id);
              if (index % 10 === 5) await say("delete", `/api/v1/comments/${ids[index - 1]}`, {});
            }
            const deleted = [4, 14, 24];
            const kept = Array.from({ length: 30 }, (_, index) => index).filter((index) => !deleted.includes(index));
            const spent: string[] = [];
            await loaded;
            spent.push(`burst ${await caughtUp("burst", kept.map(note), deleted.map(note))}`);
            await settled(page, () => open, Number(process.env.SAME_ROWS_LEAST ?? "2900"), `${one.name} ${round} after the burst`);
            await page.waitForTimeout(30_000);
            await say("post", `/api/v1/issues/${long.key}/comments`, { body: note("alone") });
            spent.push(`one post ${await caughtUp("one post", [note("alone")], [])}`);
            await page.waitForTimeout(30_000);
            await say("patch", `/api/v1/comments/${ids[7]}`, { body: note("edited") });
            spent.push(`edit ${await caughtUp("edit", [note("edited")], [note(7)])}`);
            await page.waitForTimeout(30_000);
            await say("delete", `/api/v1/comments/${ids[8]}`, {});
            spent.push(`delete ${await caughtUp("delete", [], [note(8)])}`);
            await settled(page, () => open, Number(process.env.SAME_ROWS_LEAST ?? "2900"), `${one.name} ${round} after all`);
            const rows = await rowsNow();
            lists[one.name] = rows;
            const alerts = await page.locator('[role="alert"]').allInnerTexts();
            console.log(
              `ROWS live ${round} ${one.name}: ${rows.length} rows; ms after the last write until all is shown: ${spent.join(", ")}; alerts ${JSON.stringify(alerts)}; failed ${JSON.stringify(failures)}; list reads ${walks.length}: ${walks.join(" | ").slice(0, 1_200)}`
            );
          } finally {
            await context.close();
          }
        }
        const differs = differences(lists.old ?? [], lists.new ?? []);
        console.log(`ROWS live ${round}: ${differs.length === 0 ? "the same rows" : "DIFFERENT"}`);
        for (const difference of differs) console.log(`ROWS live ${round} ${difference}`);
        if (differs.length > 0) faults.push(`round ${round}: live rows differ`);
      }
      for (const step of ["burst", "one post", "edit", "delete"]) {
        const of = (name: string) => [...(times[name]?.[step] ?? [])].sort((left, right) => left - right);
        console.log(`ROWS live times ${step}: old ${of("old").join(" ")}; new ${of("new").join(" ")}`);
      }
    }
  } finally {
    for (const one of served) one.process.kill("SIGTERM");
  }
  expect(faults).toEqual([]);
});
