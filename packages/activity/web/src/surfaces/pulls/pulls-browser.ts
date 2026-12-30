import assert from "node:assert/strict";
import { once } from "node:events";
import { mkdirSync } from "node:fs";
import { createServer as createHttpServer } from "node:http";
import type { AddressInfo } from "node:net";
import { join } from "node:path";
import { createServer } from "vite";
import {
  apiRoutes,
  customWindowInputs,
  customWindowOption,
  pullsExperimentEmpty,
  windowControlAttribute,
} from "../../../../shared/page-markers";
import { type PullsServer, servePulls } from "./pulls-fixture";

const screenshots = process.argv[2];
if (screenshots) mkdirSync(screenshots, { recursive: true });
const session = `activity-pulls-${process.pid}`;
const pullsPage = "/pulls";
const browserEnv = {
  ...process.env,
  AGENT_BROWSER_DEFAULT_TIMEOUT: process.env.AGENT_BROWSER_DEFAULT_TIMEOUT ?? "10000",
};

async function browser(...args: string[]) {
  const child = Bun.spawn(["agent-browser", "--session", session, ...args], {
    stdout: "pipe",
    stderr: "pipe",
    env: browserEnv,
  });
  const [out, error, status] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  assert.equal(status, 0, `${args.join(" ")}: ${error || out}`);
  return out.trim();
}

const find = (selector: string) => browser("wait", selector);
const until = (script: string) => browser("wait", "--fn", script);
const click = (name: string) =>
  browser("find", "role", "button", "click", "--name", name, "--exact");
const choose = (control: string, option: string) =>
  browser("select", `[data-control="${control}"]`, option);
const evaluate = async (script: string): Promise<unknown> =>
  JSON.parse(await browser("eval", script));
const screenshot = (filename: string) =>
  screenshots ? browser("screenshot", join(screenshots, filename)) : undefined;

const repo = "demo/pull-receipts";
const pull = (number: number) => `${repo}#${number}`;
const day = { from: "2026-12-23T00:00:00.000Z", to: "2026-12-23T21:03:51.187Z" };
const control = { from: "2026-12-23T16:10:34.000Z", to: "2026-12-23T16:10:37.000Z" };
const window = (bounds: { from: string; to: string }) => `from=${bounds.from}&to=${bounds.to}`;
const beforeReview = "2026-12-23T16:10:39.826Z";
const atReview = "2026-12-23T16:10:39.827Z";
const table = 'table[aria-label="Pull requests"]';
const inspector = "#pulls-inspector";
const address = (name: string) => evaluate(`new URLSearchParams(location.search).get("${name}")`);
const totalIs = (count: number) =>
  until(`document.getElementById('pulls-list-title')?.dataset.total === '${count}'`);
const rowsInOrder = () =>
  evaluate(`[...document.querySelectorAll('${table} tbody tr')].map(tr => tr.dataset.pull)`);
const focusedRow = (key: string) =>
  `document.activeElement?.closest('[data-pull]')?.dataset.pull === '${key}'`;
const detailClosed = `!document.querySelector('${inspector}') && !new URLSearchParams(location.search).has('pull')`;
const listRequests = (path: string) =>
  evaluate(`performance.getEntriesByType("resource").map(e => new URL(e.name))
    .filter(u => u.pathname === "${path}").map(u => Object.fromEntries(u.searchParams))`);

async function row(key: string) {
  return evaluate(`(() => {
    const tr = document.querySelector('${table} tbody tr[data-pull="${key}"]');
    if (!tr) return null;
    const attention = tr.querySelector('[data-unit=attention]');
    return {
      units: Object.fromEntries([...tr.querySelectorAll('[data-unit]:not([data-unit=attention])')]
        .map(e => [e.dataset.unit, e.dataset.count])),
      signals: Object.fromEntries([...(attention?.querySelectorAll('[data-signal]') ?? [])]
        .map(e => [e.dataset.signal, Number(e.dataset.value)])),
      attention: attention ? attention.dataset.count ?? (attention.hasAttribute('data-quiet') ? 'none' : 'shown') : null,
      mark: tr.dataset.attention ?? null,
      state: tr.querySelector('[data-state]')?.dataset.state ?? null,
      decision: tr.querySelector('[data-decision]')?.dataset.decision ?? null,
      record: tr.querySelector('[data-record]')?.dataset.record ?? null,
    };
  })()`);
}

const columns = () =>
  evaluate(`[...document.querySelectorAll('${table} thead th')].map(th => th.dataset.column)`);
const behindLine = () =>
  evaluate(`(() => {
    const line = document.querySelector('main [data-behind]');
    return line && { count: line.dataset.behind, since: line.dataset.since, shown: line.getClientRects().length > 0 };
  })()`);
const behindRows = () =>
  evaluate(
    `[...document.querySelectorAll('${table} tbody tr')].filter(tr => tr.querySelector('[data-row-behind]')).map(tr => tr.dataset.pull)`
  );
const behindHeader = () =>
  evaluate(
    `document.querySelector('${inspector} [data-behind-since]')?.textContent.replace(/\\s+/g, ' ') ?? null`
  );
const dashes = () =>
  evaluate(`document.querySelector('main [data-dashes]')?.dataset.dashes ?? null`);
const detailUnits = () =>
  evaluate(`({
    ...Object.fromEntries([...document.querySelectorAll('${inspector} dl [data-unit]')]
      .map(e => [e.dataset.unit, e.querySelector('dd').dataset.count])),
    unresolved: document.querySelector('${inspector} p[data-unit=unresolved]')?.dataset.count ?? null,
  })`);
const eventKinds = () =>
  evaluate(
    `[...document.querySelectorAll('${inspector} li[data-kind]')].map(li => li.dataset.kind)`
  );
const outcomes = (kind: string) =>
  evaluate(`[...document.querySelectorAll('${inspector} li[data-kind="${kind}"] [data-outcome]')]
    .map(e => [e.dataset.outcome, e.dataset.tone ?? null])`);
const viewIs = (view: string) =>
  until(
    `document.querySelector('${inspector} section[data-view]')?.dataset.view === '${view}' && !document.querySelector('${inspector} [role=status]')`
  );
async function showView(view: "all" | "findings") {
  await browser("click", `${inspector} [role=tab][data-view="${view}"]`);
  await viewIs(view);
}

async function openList(query: string, expected: number) {
  await browser("open", `${origin()}${pullsPage}?${query}`);
  await totalIs(expected);
}

let viteOrigin: string | undefined;
const origin = () => {
  assert(viteOrigin, "The Vite server has not started");
  return viteOrigin;
};

await servePulls(async (api) => {
  const vite = await createServer({
    configFile: join(import.meta.dir, "../../../../vite.config.ts"),
    server: { middlewareMode: true, hmr: false },
    appType: "spa",
    logLevel: "error",
  });
  const site = createHttpServer((request, response) => {
    if (!request.url?.startsWith("/api/")) return vite.middlewares(request, response);
    void fetch(new URL(request.url, api.url)).then(async (answer) => {
      response.writeHead(answer.status, Object.fromEntries(answer.headers));
      response.end(Buffer.from(await answer.arrayBuffer()));
    });
  });
  site.listen(0, "127.0.0.1");
  await once(site, "listening");
  viteOrigin = `http://127.0.0.1:${(site.address() as AddressInfo).port}`;
  try {
    await browser("set", "viewport", "1280", "800");
    await laptop(api);
    await browser("set", "viewport", "390", "844");
    await phone();
    await behind(api);
    console.log(
      "PASS /pulls at 1280x800 and 390x844 over the real routes: census, counts and attention from the records, sort with nulls last, filters, search, cutoff on both sides of a receipt, findings view first, pull requests behind in the list and in the opened one, unknown workflow state, dismissal, dashes, rows with no GitHub record, absent sources, pages, virtual rows, deep link, history, focus, scope reset, data change, experiments, layout"
    );
  } catch (error) {
    await screenshot("failure.png");
    console.error(`Failed at ${await evaluate("location.href")}`);
    throw error;
  } finally {
    await browser("close");
    await vite.close();
    site.close();
  }
});

async function laptop(api: PullsServer) {
  await openList(`root=DEMO-1&${window(day)}`, 4);
  assert.deepEqual(
    await listRequests(apiRoutes.pullsDetail),
    [],
    "The list requests no detail before a selection"
  );
  assert.deepEqual(await columns(), [
    "identity",
    "attention",
    "reviews",
    "decisions",
    "attempts",
    "jobs",
  ]);
  assert.deepEqual(
    await rowsInOrder(),
    [pull(10), pull(7), pull(8), pull(11)],
    "Change requests sort first by count, then unknown counts last"
  );
  assert.deepEqual(await row(pull(7)), {
    units: { reviews: "2", decisions: "1", attempts: "1", jobs: "2" },
    signals: { failedJobs: 1 },
    attention: "shown",
    mark: "danger",
    state: "draft",
    decision: "approved",
    record: null,
  });
  assert.deepEqual(
    await row(pull(10)),
    {
      units: { reviews: "1", decisions: "1", attempts: "unknown", jobs: "1" },
      signals: { changesRequested: 1 },
      attention: "shown",
      mark: null,
      state: "unknown",
      decision: "unknown",
      record: null,
    },
    "A pull request that is not open or draft has no edge, and unresolved records are not a finding"
  );
  assert.deepEqual(await row(pull(8)), {
    units: { reviews: "unknown", decisions: "unknown", attempts: "unknown", jobs: "unknown" },
    signals: {},
    attention: "unknown",
    mark: null,
    state: "merged",
    decision: "unknown",
    record: null,
  });
  assert.equal(await dashes(), "3", "#10, #8 and #11 each have a count with no record");
  assert.deepEqual(
    await evaluate(`(() => {
      const time = document.querySelector('${table} tr[data-pull="${pull(7)}"] time');
      return { seconds: /\\d\\d:\\d\\d:\\d\\d/.test(time.textContent), title: /\\d\\d:\\d\\d:\\d\\d/.test(time.title) };
    })()`),
    { seconds: false, title: true },
    "A list time shows the minute and keeps the full time in its title"
  );
  assert.equal(await behindLine(), null, "No pull request is behind, so no line says so");
  await checkLayout(1280);
  await screenshot("pulls-desktop-list.png");
  await openList("project=DEMO&hours=168", 55);
  await checkLayout(1280);
  await screenshot("pulls-desktop-project.png");
  await openList(`root=DEMO-1&${window(day)}`, 4);

  await browser("click", `${table} tr[data-pull="${pull(7)}"] a`);
  await viewIs("findings");
  await until(`document.activeElement?.id === 'pulls-detail-title'`);
  assert.deepEqual(
    await eventKinds(),
    ["job", "attempt", "queue"],
    "The detail opens on the change requests and failures, dated newest first, then the undated"
  );
  assert.deepEqual(await outcomes("job"), [["failure", "danger"]]);
  assert.deepEqual(await outcomes("attempt"), [["failure", "danger"]]);
  assert.deepEqual(await outcomes("queue"), [["dequeued", "danger"]]);
  assert.deepEqual(await detailUnits(), {
    reviews: "2",
    decisions: "1",
    attempts: "1",
    requests: "0",
    jobs: "2",
    unresolved: "1",
  });
  await checkLayout(1280);
  await screenshot("pulls-desktop-detail.png");
  await showView("all");
  assert.ok(
    ((await eventKinds()) as string[]).includes("review"),
    "All events lists the reviews the findings leave out"
  );
  await click("Close pull request");
  await until(detailClosed);
  await until(focusedRow(pull(7)));

  await choose("sort", "Failed jobs");
  await until(`new URLSearchParams(location.search).get('sort') === 'checks'`);
  await until(`${JSON.stringify([pull(7), pull(10), pull(8), pull(11)])}.join() === ${rowKeys()}`);
  await browser("click", '[data-control="order"]');
  await until(`new URLSearchParams(location.search).get('order') === 'asc'`);
  assert.equal(
    await evaluate(`document.querySelector('[data-control="order"]').dataset.value`),
    "asc"
  );
  await until(`${JSON.stringify([pull(10), pull(7), pull(8), pull(11)])}.join() === ${rowKeys()}`);
  await choose("state", "Merged");
  await totalIs(2);
  assert.equal(await address("state"), "merged");
  assert.deepEqual(await rowsInOrder(), [pull(8), pull(11)]);
  await choose("state", "All");
  await totalIs(4);
  await browser("find", "label", "Search", "fill", "demo-3");
  await click("Search");
  await totalIs(2);
  assert.equal(await address("q"), "demo-3");
  assert.deepEqual((await rowsInOrder()) as string[], [pull(10), pull(11)]);

  await openList(`root=DEMO-1&${window(control)}`, 4);
  assert.deepEqual(await row(pull(7)), {
    units: { reviews: "1", decisions: "1", attempts: "1", jobs: "0" },
    signals: {},
    attention: "none",
    mark: null,
    state: "draft",
    decision: "approved",
    record: null,
  });
  await browser("click", `${table} tr[data-pull="${pull(7)}"] a`);
  await viewIs("findings");
  await until(`document.activeElement?.id === 'pulls-detail-title'`);
  assert.equal(await address("pull"), pull(7), "The open pull request is in the address");
  assert.deepEqual(await eventKinds(), ["attempt"]);
  assert.deepEqual(await detailUnits(), {
    reviews: "1",
    decisions: "1",
    attempts: "1",
    requests: "0",
    jobs: "0",
    unresolved: null,
  });
  await browser("back");
  await until(detailClosed);
  await until(focusedRow(pull(7)));
  await browser("forward");
  await viewIs("findings");
  await until(`document.activeElement?.id === 'pulls-detail-title'`);
  await showView("all");
  await find(`${inspector} li[data-kind="review"]`);

  await cutoff(beforeReview);
  await until(`!document.querySelector('${inspector} li[data-kind="review"]')`);
  assert.deepEqual(await eventKinds(), ["attempt_unknown"]);
  assert.equal(
    await evaluate(
      `document.querySelector('${inspector} li[data-kind="attempt_unknown"] [data-receipt]').dataset.receipt`
    ),
    "kept",
    "An unknown version names the store's one row, not a receipt of its own"
  );
  assert.deepEqual(await detailUnits(), {
    reviews: "0",
    decisions: "0",
    attempts: "unknown",
    requests: "unknown",
    jobs: "0",
    unresolved: null,
  });
  assert.deepEqual(await row(pull(7)), {
    units: { reviews: "0", decisions: "0", attempts: "unknown", jobs: "0" },
    signals: {},
    attention: "unknown",
    mark: null,
    state: "draft",
    decision: "unknown",
    record: null,
  });
  await showView("findings");
  await find(`${inspector} [data-empty="findings"]`);
  await showView("all");
  await cutoff(atReview);
  await find(`${inspector} li[data-kind="review"]`);
  assert.equal(((await detailUnits()) as Record<string, string>).reviews, "1");
  await click("Clear cutoff");
  await until(`!new URLSearchParams(location.search).has('observedAt')`);
  await click("Close pull request");
  await until(detailClosed);
  await until(focusedRow(pull(7)));

  const deep = `root=DEMO-1&${window(control)}&pull=${encodeURIComponent(pull(7))}&observedAt=${atReview}&state=draft&sort=checks&order=asc&q=example`;
  await browser("open", `${origin()}${pullsPage}?${deep}`);
  await find(`${inspector} [data-empty="findings"]`);
  assert.deepEqual(
    await evaluate(`({
      focus: document.activeElement.tagName,
      controls: Object.fromEntries([...document.querySelectorAll('main [data-control]')].map(e => [e.dataset.control, e.dataset.value])),
      search: document.querySelector('main input[type=search]').value,
    })`),
    {
      focus: "BODY",
      controls: { state: "draft", sort: "checks", order: "asc" },
      search: "example",
    },
    "A deep link restores the list settings and leaves focus where the page load put it"
  );
  const [list] = (await listRequests(apiRoutes.pulls)) as Record<string, string>[];
  const [detail] = (await listRequests(apiRoutes.pullsDetail)) as Record<string, string>[];
  assert.deepEqual(
    { list: { ...list, generation: undefined }, detail: { ...detail, generation: undefined } },
    {
      list: {
        root: "DEMO-1",
        ...control,
        sort: "checks",
        order: "asc",
        q: "example",
        state: "draft",
        observedAt: atReview,
        generation: undefined,
      },
      detail: {
        root: "DEMO-1",
        ...control,
        repo,
        number: "7",
        observedAt: atReview,
        view: "findings",
        generation: undefined,
      },
    }
  );
  await checkLayout(1280);
  await click("Change scope: DEMO-1");
  await browser("find", "label", "Root issue keys", "fill", "DEMO-3");
  await click("Apply scope");
  await until(`new URLSearchParams(location.search).get('root') === 'DEMO-3'`);
  assert.deepEqual(
    await evaluate(`(() => {
      const p = new URLSearchParams(location.search);
      return { pull: p.get('pull'), sort: p.get('sort'), observedAt: p.get('observedAt'), detail: !!document.querySelector('${inspector}') };
    })()`),
    { pull: null, sort: "checks", observedAt: atReview, detail: false },
    "The shell's scope change drops the open pull request and keeps the list settings"
  );

  await openList(`root=DEMO-3&${window(day)}`, 2);
  assert.equal(
    await evaluate(`document.querySelector('main [data-absent]')?.dataset.absent`),
    "attempts"
  );
  assert.deepEqual(await columns(), ["identity", "attention", "reviews", "decisions", "jobs"]);
  assert.equal(await dashes(), "1", "#11 has no review or job record");
  await checkLayout(1280);
  await screenshot("pulls-desktop-absent.png");

  await openList(`root=DEMO-4&${window(day)}&sort=name&order=asc`, 51);
  assert.equal(
    await evaluate(`document.querySelector('main [data-absent]')?.dataset.absent`),
    "reviews attempts jobs unresolved"
  );
  assert.deepEqual(await columns(), ["identity", "attention"]);
  assert.equal(((await rowsInOrder()) as string[])[0], pull(200));
  assert.deepEqual(
    await row(pull(200)),
    {
      units: {},
      signals: {},
      attention: null,
      mark: null,
      state: null,
      decision: null,
      record: "none",
    },
    "A pull request with no GitHub record says so once, with no count"
  );
  assert.equal(await dashes(), "0");
  assert.ok(
    ((await rowsInOrder()) as string[]).length < 50,
    "The list renders only the rows near the screen"
  );
  await click("Load more pull requests");
  await until(
    `!document.querySelector('main button[aria-busy]') && ![...document.querySelectorAll('main button')].some(b => b.textContent === 'Load more pull requests')`
  );
  const pages = (await listRequests(apiRoutes.pulls)) as Record<string, string>[];
  assert.deepEqual(
    pages.map((page) => [page.cursor !== undefined, page.generation === api.generation()]),
    [
      [false, false],
      [true, true],
    ],
    "The second page carries the first page's cursor and generation"
  );
  await evaluate("scrollTo(0, document.body.scrollHeight) ?? true");
  await find(`${table} tr[data-pull="${pull(250)}"]`);

  await openList(`root=DEMO-1&${window(day)}`, 4);
  api.publish();
  await browser("click", `${table} tr[data-pull="${pull(7)}"] a`);
  await find(`${inspector} [role=alert]`);
  await click("Reload pull requests");
  await find(`${inspector} li[data-kind="queue"]`);
  assert.equal(
    ((await listRequests(apiRoutes.pulls)) as Record<string, string>[]).length,
    2,
    "Reload reads the list again"
  );

  await browser("open", `${origin()}${pullsPage}?root=DEMO-1&hours=24`);
  await totalIs(4);
  await browser("select", `select[${windowControlAttribute}]`, customWindowOption);
  const customStart = `input[name="${customWindowInputs.from}"]`;
  await find(customStart);
  assert.match(
    String(await evaluate(`document.querySelector(${JSON.stringify(customStart)}).value`)),
    /^2026-12-23T00:00/,
    "The shell starts the custom window at the bounds the server read"
  );
  console.log("PASS /pulls: the custom window starts at the server’s lower bound");

  await browser("open", `${origin()}${pullsPage}?root=DEMO-999&${window(day)}`);
  await find('main [data-empty="scope"]');

  await browser("open", `${origin()}${pullsPage}?experiment=fixture-trial&hours=24`);
  const experimentMarker = Object.entries(pullsExperimentEmpty)
    .map(([name, value]) => `[${name}=${JSON.stringify(value)}]`)
    .join("");
  await find(`main ${experimentMarker}`);
  assert.deepEqual(
    await evaluate(`({
      alerts: document.querySelectorAll('main [role=alert]').length,
      requests: performance.getEntriesByType("resource").filter(e => new URL(e.name).pathname === ${JSON.stringify(apiRoutes.pulls)}).length,
    })`),
    { alerts: 0, requests: 0 },
    "An experiment scope gets the designed state, not a refused request"
  );
  await checkLayout(1280);
  await screenshot("pulls-desktop-experiments.png");
}

async function phone() {
  await openList(`root=DEMO-1&${window(day)}`, 4);
  await firstRowWithinHalf();
  assert.equal(
    await evaluate(
      `[...document.querySelectorAll('${table} [data-count=unknown], main [data-dash-sentence]')].every(e => e.getClientRects().length === 0)`
    ),
    true,
    "The phone leaves out counts with no record, and the sentence about dashes"
  );
  await checkLayout(390);
  await screenshot("pulls-phone-list.png");
  await openList("project=DEMO&hours=168", 55);
  await firstRowWithinHalf(false);
  await checkLayout(390);
  await screenshot("pulls-phone-project.png");
  await openList(`root=DEMO-1&${window(day)}`, 4);
  await browser("find", "role", "button", "click", "--name", "Cutoff: latest");
  await until(
    `[...document.querySelectorAll('main time')].some(t => Date.parse(t.dateTime) === ${Date.parse(day.from)} && t.getClientRects().length > 0)`
  );
  await browser("find", "role", "button", "click", "--name", "Cutoff: latest");
  await browser("click", `${table} tr[data-pull="${pull(7)}"] a`);
  await viewIs("findings");
  await find(`${inspector} li[data-kind="job"]`);
  await until(`document.activeElement?.id === 'pulls-detail-title'`);
  assert.equal(
    await evaluate(
      `getComputedStyle(document.querySelector('section[aria-labelledby="pulls-list-title"]')).visibility`
    ),
    "hidden",
    "On the phone the detail replaces the list"
  );
  await checkLayout(390);
  await screenshot("pulls-phone-detail.png");
  await browser("back");
  await until(detailClosed);
  await until(focusedRow(pull(7)));
  await browser("forward");
  await find(`${inspector} li[data-kind="job"]`);
  await click("Back to pull requests");
  await until(focusedRow(pull(7)));
  await firstRowWithinHalf();

  const shownCutoff = () =>
    evaluate(
      `[...document.querySelectorAll('${inspector} [data-cutoff]')].filter(e => e.getClientRects().length > 0).map(e => e.textContent)`
    );
  await browser(
    "open",
    `${origin()}${pullsPage}?root=DEMO-1&${window(control)}&pull=${encodeURIComponent(pull(7))}&observedAt=${beforeReview}`
  );
  await viewIs("findings");
  assert.deepEqual(
    await shownCutoff(),
    ["Cutoff at 23 December, 16:10 UTC"],
    "On the phone the opened pull request names an earlier cutoff, to the minute"
  );
  await checkLayout(390);
  await screenshot("pulls-phone-detail-cutoff.png");
  await browser(
    "open",
    `${origin()}${pullsPage}?root=DEMO-1&${window(control)}&pull=${encodeURIComponent(pull(7))}`
  );
  await viewIs("findings");
  assert.deepEqual(
    await shownCutoff(),
    [],
    "At the latest cutoff the opened pull request names none"
  );

  await openList(`root=DEMO-3&${window(day)}`, 2);
  await firstRowWithinHalf(false);
  await checkLayout(390);
  await screenshot("pulls-phone-absent.png");
}

/** Runs last: a pull request marked behind stays in the read model for the rest of the run. */
async function behind(api: PullsServer) {
  api.markBehind(7, "2026-12-23T20:05:00.000Z");
  const expected = { count: "1", since: "2026-12-23T20:05:00.000Z", shown: true };
  await openList(`root=DEMO-1&${window(day)}`, 4);
  assert.deepEqual(
    await behindLine(),
    expected,
    "The phone names the behind pull requests above the table"
  );
  assert.deepEqual(
    await behindRows(),
    [pull(7)],
    "Only the behind pull request's row says that its counts are older than its last change"
  );
  await firstRowWithinHalf(false);
  await checkLayout(390);
  await screenshot("pulls-phone-behind.png");
  await browser("click", `${table} tr[data-pull="${pull(7)}"] a`);
  await viewIs("findings");
  assert.equal(
    await behindHeader(),
    "Changed since 20:05 UTC, updated soon",
    "The opened behind pull request names the minute of its change"
  );
  await checkLayout(390);
  await screenshot("pulls-phone-behind-detail.png");
  await click("Back to pull requests");
  await until(detailClosed);
  await browser("click", `${table} tr[data-pull="${pull(10)}"] a`);
  await viewIs("findings");
  assert.equal(
    await behindHeader(),
    null,
    "A pull request that is not behind says nothing in its header"
  );
  await click("Back to pull requests");
  await until(detailClosed);
  await openList(`root=DEMO-3&${window(day)}`, 2);
  assert.equal(
    await behindLine(),
    null,
    "#7 has no credit under DEMO-3, so nothing there is behind"
  );
  assert.deepEqual(await behindRows(), [], "No row under DEMO-3 says that it is behind");
  await browser("set", "viewport", "1280", "800");
  await openList(`root=DEMO-1&${window(day)}`, 4);
  assert.deepEqual(
    await behindLine(),
    expected,
    "The laptop names the behind pull requests above the table"
  );
  assert.deepEqual(await behindRows(), [pull(7)]);
  await browser("click", `${table} tr[data-pull="${pull(7)}"] a`);
  await viewIs("findings");
  assert.equal(await behindHeader(), "Changed since 20:05 UTC, updated soon");
  await checkLayout(1280);
  await screenshot("pulls-desktop-behind.png");
}

function rowKeys() {
  return `[...document.querySelectorAll('${table} tbody tr')].map(tr => tr.dataset.pull).join()`;
}

async function cutoff(at: string) {
  const open = await evaluate(
    `[...document.querySelectorAll('main button')].some(b => b.textContent.startsWith('Cutoff:') && b.hasAttribute('data-panel-open'))`
  );
  if (!open) {
    const label = await evaluate(
      `[...document.querySelectorAll('main button')].map(b => b.textContent).find(t => t.startsWith('Cutoff:'))`
    );
    await click(String(label));
  }
  await browser("find", "label", "Cutoff (UTC)", "fill", at.replace("T", " ").replace("Z", ""));
  await click("Apply cutoff");
  await until(`new URLSearchParams(location.search).get('observedAt') === '${at}'`);
}

async function firstRowWithinHalf(required = true) {
  const top = Number(
    await evaluate(
      `Math.round(document.querySelector('${table} tbody tr').getBoundingClientRect().top + scrollY)`
    )
  );
  console.log(`first row at ${top} px of 844 (${await evaluate("location.search")})`);
  if (required)
    assert.ok(top <= 422, `The first row starts at ${top} px, below the top half of 844 px`);
}

async function checkLayout(width: number) {
  const phone = width < 600;
  const found = await evaluate(`(() => {
    const shown = el => el.getClientRects().length > 0;
    const visible = el => el.getBoundingClientRect().width > 1;
    const cut = el => {
      const box = el.getBoundingClientRect();
      const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      let spilled = false;
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        if (!node.textContent.trim() || !visible(node.parentElement)) continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        for (const ink of range.getClientRects())
          spilled ||= ink.right > box.right + 1 || ink.left < box.left - 1;
      }
      return spilled || box.right > innerWidth + 1 || box.left < -1 ||
        [el, ...el.querySelectorAll('*')].some(n => visible(n) && n.scrollWidth > n.clientWidth + 1 &&
          getComputedStyle(n).overflowX !== 'visible');
    };
    return {
      width: innerWidth,
      nativeSelects: document.querySelectorAll('main select').length,
      horizontalOverflow: document.documentElement.scrollWidth > innerWidth,
      nestedVerticalScroll: ${phone} && [...document.querySelectorAll('main *')].some(el =>
        el.clientHeight > 0 && /^(auto|scroll)$/.test(getComputedStyle(el).overflowY) &&
        el.scrollHeight > el.clientHeight),
      wrappedCounts: [...document.querySelectorAll('main [data-unit]:not([data-unit=attention])')]
        .filter(el => el.getClientRects().length > 1).map(el => el.textContent),
      truncatedControls: [...document.querySelectorAll('main :is(button, [role=combobox], label, summary, a)')]
        .filter(shown).filter(cut).map(el => el.textContent.trim()),
    };
  })()`);
  assert.deepEqual(
    found,
    {
      width,
      nativeSelects: 0,
      horizontalOverflow: false,
      nestedVerticalScroll: false,
      wrappedCounts: [],
      truncatedControls: [],
    },
    "No native select, no page wider than the screen, no nested scroll box on the phone, no count over two lines, and no control text that is cut off or runs past its box or the screen"
  );
}
