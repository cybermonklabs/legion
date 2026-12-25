// Run from packages/activity, each server in its own terminal:
//   bun web/src/surfaces/pulls/pulls-fixture.ts            (prints the fixture URL)
//   ACTIVITY_PORT=<fixture port> bunx --no-install vite --host 127.0.0.1
//   AGENT_BROWSER_DEFAULT_TIMEOUT=10000 bun web/src/surfaces/pulls/pulls-browser.ts <Vite origin> [screenshot dir]
// Set AGENT_BROWSER_EXECUTABLE_PATH when agent-browser has no Chromium of its own.
import assert from "node:assert/strict";
import { join } from "node:path";

const [origin, screenshots] = process.argv.slice(2);
assert(origin, "Supply the Activity Vite origin");
const session = `activity-pulls-${process.pid}`;

async function browser(...args: string[]) {
  const child = Bun.spawn(["agent-browser", "--session", session, ...args], {
    stdout: "pipe",
    stderr: "pipe",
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
const text = (value: string) => browser("wait", "--text", value);
const until = (script: string) => browser("wait", "--fn", script);
const click = (name: string) =>
  browser("find", "role", "button", "click", "--name", name, "--exact");
const choose = (control: string, option: string) =>
  browser("select", `[data-control="${control}"]`, option);
const evaluate = async (script: string): Promise<unknown> =>
  JSON.parse(await browser("eval", script));
const screenshot = (filename: string) =>
  screenshots && browser("screenshot", join(screenshots, filename));
const windowQuery = "from=2026-12-23T16:10:14.000Z&to=2026-12-23T16:10:17.000Z";
const url = (scope = "root=TEST-1&related=TEST-2") => `${origin}/pulls?${scope}&${windowQuery}`;
const table = 'table[aria-label="Pull requests"]';
const rowButtons = `${table} .pulls-table-body tr button`;
const timeline = '[aria-label="Pull request events"]';
const repair = "cybermonklabs/legion#11101";
const repairRow = `[data-pull="${repair}"]`;
const firstRow = `document.querySelector('${table} .pulls-table-body tr')?.dataset.pull`;
const reviewLink = `${timeline} a[href="https://github.com/cybermonklabs/legion/pull/11101#pullrequestreview-6482745324"]`;
const early = "2026-12-23T16:10:17.000Z";
const deepLink = `root=TEST-1&related=TEST-2&pull=${encodeURIComponent(repair)}&observedAt=${early}&state=draft&sort=checks&order=asc&q=receipt`;
const address = (name: string) => evaluate(`new URLSearchParams(location.search).get("${name}")`);
const rowFocused = `document.activeElement?.closest('[data-pull]')?.dataset.pull === '${repair}'`;
const detailClosed = `!document.getElementById('pulls-inspector') && !new URLSearchParams(location.search).has('pull')`;

try {
  await browser("open", url());
  await find("h1");
  assert.equal(await evaluate('document.querySelector("h1").textContent'), "Pull requests");
  if (process.env.PULLS_ROUTE_CONTROL !== "1") {
    await browser("set", "viewport", "1280", "800");
    await checkPulls();
  }
} finally {
  await browser("close");
}

async function checkPulls() {
  await text("56 pull requests");
  assert.equal(
    await evaluate('document.querySelector("nav a[aria-current=page]").pathname'),
    "/pulls"
  );
  await text("Partial coverage");
  assert.equal(
    await evaluate(
      'performance.getEntriesByType("resource").some(e => new URL(e.name).pathname === "/api/pulls/detail")'
    ),
    false,
    "The list must not request detail before selection"
  );
  await find(table);
  assert.equal(
    await evaluate(
      `[...document.querySelectorAll('${rowButtons}')].every(b => !b.hasAttribute('aria-label') && b.textContent.startsWith('Inspect '))`
    ),
    true,
    "Each row button keeps its visible title as its name"
  );
  assert.deepEqual(
    await headers(),
    ["Pull request", "Needs attention", "Reviews", "Decisions", "Attempts", "Jobs"],
    "A unit known for some rows keeps its column"
  );
  assert.equal(await evaluate(`document.querySelector('main [data-absent]')`), null);
  await checkLayout(1280);
  await screenshot("pulls-desktop-list.png");

  await choose("sort", "Last updated");
  await until(`${firstRow} === 'cybermonklabs/legion#1'`);
  assert.equal(await address("sort"), "recent", "The sort is in the address");
  assert.equal(
    await evaluate(`document.querySelectorAll('${table} .pulls-table-body tr').length < 50`),
    true
  );
  assert.deepEqual(await units("cybermonklabs/legion#1"), {
    reviews: "0",
    decisions: "0",
    attempts: "Unknown",
    jobs: "0",
    attention: "1 unresolved",
  });
  assert.deepEqual(await units("cybermonklabs/legion#2"), {
    reviews: "0",
    decisions: "0",
    attempts: "0",
    jobs: "0",
    attention: "None",
  });
  await click("Load more pull requests");
  await find(repairRow);
  const pageTwo = await evaluate(`performance.getEntriesByType("resource").map(e => new URL(e.name))
    .filter(u => u.pathname === "/api/pulls" && u.searchParams.has("cursor"))
    .map(u => [u.searchParams.get("generation"), u.searchParams.get("sort"), u.searchParams.has("after")])`);
  assert.deepEqual(pageTwo, [["pulls-fixture-generation", "recent", false]]);
  assert.deepEqual(await units(repair), {
    reviews: "1",
    decisions: "1",
    attempts: "1",
    jobs: "1",
    attention: "1 change request1 failed job1 unstarted request1 unresolved",
  });

  await choose("sort", "Failed jobs");
  await until(`${firstRow} === '${repair}'`);
  await browser("click", '[data-control="order"]');
  assert.equal(
    await evaluate(`document.querySelector('[data-control="order"]').getAttribute('aria-label')`),
    "Order: Ascending"
  );
  await until(`${firstRow} === 'cybermonklabs/legion#1'`);
  await choose("state", "Draft");
  await text("1 pull request");
  await browser("click", `${repairRow} button`);
  await find(reviewLink);
  await until(`document.activeElement?.id === 'pulls-detail-title'`);
  assert.equal(await address("pull"), repair, "The open pull request is in the address");
  await browser("back");
  await until(detailClosed);
  await until(rowFocused);
  assert.equal(await address("state"), "draft");
  await browser("forward");
  await find(reviewLink);
  await until(`document.activeElement?.id === 'pulls-detail-title'`);
  await text("Browser checks");
  await text("Changes requested");
  assert.equal(
    await evaluate(
      `document.querySelector('${timeline} time[datetime="2026-12-23T16:10:19.827Z"]') !== null`
    ),
    true
  );
  assert.deepEqual(
    await evaluate(`Object.fromEntries([...document.querySelectorAll('#pulls-inspector [data-unit]')]
      .map(e => [e.dataset.unit, e.querySelector('dd').textContent]))`),
    {
      reviews: "1",
      decisions: "1",
      attempts: "1",
      requests: "1",
      jobs: "1",
      unresolved: "1",
    }
  );
  await click("Load more events");
  await find(
    `${timeline} a[href="https://github.com/cybermonklabs/legion/actions/runs/55/job/71"]`
  );
  await text("Unstarted workflow request");
  await text("Check run without a job link");
  await text("No event time");
  assert.equal(
    await evaluate(
      `[...document.querySelectorAll('${timeline} [data-tone="danger"]')].map(e => e.textContent).sort().join()`
    ),
    "Failed,Failed,Timed out"
  );
  await evaluate("scrollTo(0, 0) ?? true");
  await checkLayout(1280);
  await screenshot("pulls-desktop-detail.png");
  await browser("find", "role", "button", "click", "--name", "How we count");
  await text("Unresolved counts checks with no job link and records with no event time.");
  await text("Requests count unstarted workflow requests");

  await browser("find", "role", "button", "click", "--name", "Cutoff: latest");
  await browser("find", "label", "Cutoff (UTC)", "fill", "2026-12-23 16:10:17.000");
  await click("Apply cutoff");
  await until(`!document.querySelector('${reviewLink}')`);
  await text("Browser integration");
  await text("Decision unknown");
  await click("Clear cutoff");
  await find(reviewLink);
  await click("Close pull request");
  await until(rowFocused);

  await choose("state", "All");
  await text("56 pull requests");
  await browser("find", "label", "Search", "fill", "receipt clocks");
  await click("Search");
  await text("1 pull request");
  await find(repairRow);

  await browser("open", url("root=TEST-3"));
  await farmScope();
  await checkLayout(1280);
  await screenshot("pulls-desktop-farm.png");
  await browser("open", url("root=TEST-4"));
  await text("No reviews, workflow attempts or jobs are recorded.");
  assert.deepEqual(
    await evaluate(`({
      headers: [...document.querySelectorAll('${table} thead th')].map(e => e.textContent),
      attention: [...document.querySelectorAll('${table} [data-unit=attention]')].map(e => e.textContent),
      decisionWord: document.querySelector('${table} tbody').textContent.includes('Decision unknown'),
    })`),
    {
      headers: ["Pull request", "Needs attention"],
      attention: ["None", "None", "None"],
      decisionWord: false,
    },
    "A scope with no review drops the review columns and the per-row decision word"
  );

  await browser("open", url(deepLink));
  await deepLinkRestores(1280);
  await screenshot("pulls-desktop-deep-link.png");
  await click("Scope: TEST-1 + TEST-2");
  await browser("find", "label", "Root issue keys", "fill", "TEST-999");
  await click("Apply scope");
  await text("No pull requests match these filters.");
  assert.deepEqual(
    await evaluate(`(() => {
      const p = new URLSearchParams(location.search);
      return { root: p.get('root'), pull: p.get('pull'), sort: p.get('sort'), observedAt: p.get('observedAt'),
        detail: !!document.getElementById('pulls-inspector') };
    })()`),
    { root: "TEST-999", pull: null, sort: "checks", observedAt: early, detail: false },
    "A scope change drops the open pull request and keeps the list settings"
  );

  await browser("open", `${origin}/pulls?root=TEST-1&related=TEST-2&hours=24`);
  await text("56 pull requests");
  await browser("select", 'select[aria-label="Window"]', "custom");
  await find('input[name="from"]');
  assert.match(
    String(await evaluate(`document.querySelector('input[name="from"]').value`)),
    /^2026-12-23T16:10:14/,
    "The shell starts the custom window at the bounds the server read"
  );

  await browser("set", "viewport", "390", "844");
  await browser("open", url());
  await text("56 pull requests");
  await firstRowWithinHalf();
  await checkLayout(390);
  await screenshot("pulls-phone-list.png");
  await browser("find", "role", "button", "click", "--name", "Cutoff: latest");
  await text("Window: 23 Dec, 16:10:14 to 23 Dec, 16:10:17 UTC.");
  await browser("find", "role", "button", "click", "--name", "Cutoff: latest");
  await choose("sort", "Failed jobs");
  await until(`${firstRow} === '${repair}'`);
  await checkLayout(390);
  await browser("click", `${repairRow} button`);
  await find(reviewLink);
  await until(`document.activeElement?.id === 'pulls-detail-title'`);
  await checkLayout(390);
  await screenshot("pulls-phone-detail.png");
  await browser("back");
  await until(detailClosed);
  await until(rowFocused);
  await browser("forward");
  await find(reviewLink);
  await click("Back to pull requests");
  await until(rowFocused);
  await text("56 pull requests");

  await browser("open", url(deepLink));
  await deepLinkRestores(390);
  assert.equal(
    await evaluate(`getComputedStyle(document.querySelector('.pulls-master')).visibility`),
    "hidden",
    "On the phone the detail replaces the list"
  );
  await checkLayout(390);
  await screenshot("pulls-phone-deep-link.png");
  await click("Back to pull requests");
  await until(detailClosed);
  await until(rowFocused);
  await text("1 pull request");
  await firstRowWithinHalf();

  await browser("open", url("root=TEST-3"));
  await farmScope();
  await firstRowWithinHalf();
  await checkLayout(390);
  await screenshot("pulls-phone-farm.png");

  await browser("open", url("root=TEST-999"));
  await text("No pull requests in this scope");
  await browser("open", url("root=TEST-400"));
  await text("The server returned an invalid activity response.");
  assert.equal(await evaluate(`document.querySelector('${table}')`), null);

  await browser("open", url("root=TEST-409"));
  await text("56 pull requests");
  await click("Load more pull requests");
  await text("The data changed.");
  await click("Reload pull requests");
  await text("56 pull requests");
  assert.equal(await evaluate('document.querySelector("[role=alert]")'), null);
  console.log(
    "PASS /pulls: scope, checked responses, full-result sort and filters, virtual pages, distinct counts, timed native evidence, stale cursor, phone layout, untruncated controls, deep link, history, scope reset, window report, absent units, first row in view"
  );
}

async function headers() {
  return evaluate(`[...document.querySelectorAll('${table} thead th')].map(e => e.textContent)`);
}

/**
 * A scope with no workflow record at all: the attempt and job columns and per-row labels go, one
 * sentence says why, and those units no longer turn "Needs attention" into "Unknown".
 */
async function farmScope() {
  await text("3 pull requests");
  await text("No workflow attempts or jobs are recorded.");
  assert.deepEqual(await headers(), ["Pull request", "Needs attention", "Reviews", "Decisions"]);
  assert.deepEqual(
    await evaluate(`Object.fromEntries([...document.querySelectorAll('${table} .pulls-table-body tr')].map(tr => [
      tr.dataset.pull,
      [...tr.querySelectorAll('[data-unit], .pulls-unit-label')].map(e => (e.dataset.unit ?? 'label') + '=' + e.textContent.trim()),
    ]))`),
    {
      "theorem-labs/vlx-farm#17": [
        "attention=2 change requests",
        "label=Reviews",
        "reviews=4",
        "label=Decisions",
        "decisions=2",
      ],
      "theorem-labs/vlx-farm#24": [
        "attention=None",
        "label=Reviews",
        "reviews=11",
        "label=Decisions",
        "decisions=0",
      ],
      "theorem-labs/vlx-farm#2": [
        "attention=None",
        "label=Reviews",
        "reviews=0",
        "label=Decisions",
        "decisions=0",
      ],
    },
    "Units unknown for the whole scope have no column, label or attention effect"
  );
}

/** On the phone, the first pull request starts in the top half of the screen. */
async function firstRowWithinHalf() {
  const top = await evaluate(
    `Math.round(document.querySelector('${table} .pulls-table-body tr').getBoundingClientRect().top + scrollY)`
  );
  assert.ok(Number(top) <= 422, `The first row starts at ${top} px, below the top half of 844 px`);
}

async function units(pull: string) {
  return evaluate(`(() => {
    const row = document.querySelector('[data-pull="${pull}"]');
    return Object.fromEntries([...row.querySelectorAll('[data-unit]')].map(e => [e.dataset.unit, e.textContent]));
  })()`);
}

/** A deep link with pull, cutoff and list settings reopens the same list and detail. */
async function deepLinkRestores(width: number) {
  await until(`document.getElementById('pulls-list-title')?.textContent === '1 pull request'`);
  await find(`#pulls-detail-title`);
  await text("Browser integration");
  await text("Decision unknown");
  assert.deepEqual(
    await evaluate(`(() => {
      const last = path => {
        const hit = performance.getEntriesByType("resource").map(e => new URL(e.name)).filter(u => u.pathname === path).at(-1);
        return hit && Object.fromEntries([...hit.searchParams].filter(([k]) => !['root', 'related', 'from', 'to', 'generation'].includes(k)));
      };
      return {
        width: innerWidth,
        heading: document.getElementById('pulls-detail-title').textContent,
        focus: document.activeElement.tagName,
        review: !!document.querySelector('${reviewLink}'),
        controls: [...document.querySelectorAll('main [data-control]')].map(e =>
          e.dataset.control === 'order' ? e.getAttribute('aria-label') : e.textContent),
        search: document.querySelector('main input[type=search]').value,
        cutoff: [...document.querySelectorAll('main button')].map(e => e.textContent).find(t => t.startsWith('Cutoff:')),
        list: last('/api/pulls'),
        detail: last('/api/pulls/detail'),
      };
    })()`),
    {
      width,
      heading: "Repair dispatch receipt clocks across related issue scopes",
      focus: "BODY",
      review: false,
      controls: ["StateDraft", "SortFailed jobs", "Order: Ascending"],
      search: "receipt",
      cutoff: "Cutoff: 23 Dec, 16:10:17 UTC",
      list: { sort: "checks", order: "asc", q: "receipt", state: "draft", observedAt: early },
      detail: { repo: "cybermonklabs/legion", number: "11101", observedAt: early },
    }
  );
}

/**
 * No native select (its text cannot be measured, and the design system's Select replaces it), no
 * horizontal overflow, no count split over two lines, and no control whose visible text is cut
 * off, spills out of its box, or runs past the screen edge. Text a screen reader alone reads (one
 * pixel wide) is not visible text. The phone also scrolls the page only: no nested scroll box.
 */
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
  assert.deepEqual(found, {
    width,
    nativeSelects: 0,
    horizontalOverflow: false,
    nestedVerticalScroll: false,
    wrappedCounts: [],
    truncatedControls: [],
  });
}
