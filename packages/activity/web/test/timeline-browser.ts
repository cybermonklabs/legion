import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";

const origin = process.argv[2];
assert(origin, "Supply the activity Vite origin");
const session = `activity-timeline-${process.pid}`;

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

const find = (selector: string) => browser("wait", "--timeout", "12000", selector);
const text = (value: string) => browser("wait", "--timeout", "12000", "--text", value);
const click = (name: string, role = "button") =>
  browser("find", "role", role, "click", "--name", name, "--exact");
const evaluate = async (script: string): Promise<unknown> =>
  JSON.parse(await browser("eval", script));
const sample = "?root=TEST-1&related=TEST-2&hours=24";

try {
  await browser(
    "--init-script",
    fileURLToPath(new URL("./timeline-browser-init.js", import.meta.url)),
    "open",
    `${origin}/${sample}`
  );
  await find("h1");
  assert.equal(await evaluate('document.querySelector("h1").textContent'), "Timeline");
  await text("Measure browser activity");
  assert.deepEqual(
    await evaluate('[...document.querySelectorAll("nav a")].map(a => a.textContent)'),
    ["Timeline"]
  );
  await text("Partial coverage");
  await text("Last good data");
  assert.deepEqual(
    await evaluate("window.overviewRequests.map(query => [...new URLSearchParams(query)].sort())"),
    [
      [
        ["hours", "24"],
        ["related", "TEST-2"],
        ["root", "TEST-1"],
      ],
    ],
    "First paint requests the rolling window without client timestamps"
  );
  assert.equal(
    await evaluate(
      'performance.getEntriesByType("resource").filter(e => new URL(e.name).pathname.startsWith("/api/")).length'
    ),
    1,
    "No API preflight or detail request before the overview paints"
  );

  await browser("select", 'select[aria-label="Window"]', "custom");
  await text("Apply window");
  assert.deepEqual(
    await evaluate(`Array.from(document.querySelectorAll('input[type="datetime-local"]'),
      i => new Date(i.value + "Z").toISOString())`),
    ["2026-01-01T03:04:00.000Z", "2026-01-02T03:04:00.000Z"],
    "Custom dates start from the bounds the server read"
  );
  await browser("press", "Escape");

  await click("Expand TEST-1");
  await text("Architect");
  await click("Expand Architect for TEST-1");
  await text("Review browser evidence");
  await click("Inspect Review browser evidence");
  await text("fixture-host");
  await click("Time split", "tab");
  await text("Stalled");
  await click("Events", "tab");
  await text("Fixture compaction");
  await click("Transcript", "tab");
  await text("A transcript entry from the fixture.");
  assert.deepEqual(
    await evaluate(
      'performance.getEntriesByType("resource").map(e => new URL(e.name)).filter(u => /\\/api\\/timeline\\//.test(u.pathname)).map(u => [u.pathname.split("/").pop(), u.searchParams.get("generation"), u.searchParams.get("hours"), u.searchParams.has("from") || u.searchParams.has("to")])'
    ),
    [
      ["roles", "fixture-generation", "24", false],
      ["sessions", "fixture-generation", "24", false],
      ["markers", "fixture-generation", "24", false],
      ["transcript", "fixture-generation", "24", false],
    ]
  );
  await click("Close inspector");
  assert.equal(
    await evaluate('document.activeElement.getAttribute("aria-label")'),
    "Inspect Review browser evidence"
  );
  await find("canvas");
  assert.equal(
    await evaluate(`(() => {
    const entries = performance.getEntriesByType("resource");
    const overview = entries.find((item) => new URL(item.name).pathname === "/api/timeline");
    const minimap = entries.find((item) => new URL(item.name).pathname.endsWith("/timeline/minimap.tsx"));
    return !!overview && !!minimap && minimap.startTime >= overview.responseEnd;
  })()`),
    true,
    "The minimap loads only after the first overview response"
  );
  const [x, y, width] = (await evaluate(
    '(() => { const r = document.querySelector("canvas").getBoundingClientRect(); return [r.left, r.top + r.height / 2, r.width]; })()'
  )) as number[];
  assert(
    x !== undefined && y !== undefined && width !== undefined && width > 0,
    "The minimap has a visible brush area"
  );
  await browser("mouse", "move", String(x + width * 0.25), String(y));
  await browser("mouse", "down");
  await browser("mouse", "move", String(x + width * 0.65), String(y), "--steps", "5");
  await browser("mouse", "up");
  await browser(
    "wait",
    "--timeout",
    "12000",
    "--fn",
    'new URL(location.href).searchParams.has("from")'
  );
  await click("Fit full window");
  await browser(
    "wait",
    "--timeout",
    "12000",
    "--fn",
    'location.search.includes("hours=24") && !new URLSearchParams(location.search).has("from") && document.querySelector("[data-testid=timeline-result]") !== null'
  );
  console.log(
    "PASS /: one overview request, deferred ECharts, lazy evidence, inspector focus and chart zoom"
  );

  await browser("set", "viewport", "390", "844");
  await browser("open", `${origin}/timeline${sample}`);
  await find("canvas");
  await text("TEST-1");
  assert.equal(await evaluate("innerWidth"), 390);
  await click("Inspect events: Compaction for TEST-1");
  await text("Fixture compaction");
  assert.equal(await evaluate("document.documentElement.scrollWidth - innerWidth"), 0);
  await click("Close inspector");
  assert.equal(await evaluate("document.documentElement.scrollWidth - innerWidth"), 0);
  await browser("select", 'select[aria-label="Window"]', "168");
  await browser("wait", "--url", "**hours=168");
  await browser("back");
  await browser("wait", "--url", "**hours=24");
  const windowValue = `document.querySelector('select[aria-label="Window"]').value`;
  assert.equal(await evaluate(windowValue), "24", "Back restores the window picker");
  await browser("forward");
  await browser("wait", "--url", "**hours=168");
  assert.equal(await evaluate(windowValue), "168", "Forward restores the window picker");
  await click("Scope: TEST-1 + TEST-2");
  await browser("find", "label", "Root issue keys", "fill", "TEST-999");
  await click("Apply scope");
  await text("No issues in this scope");
  assert.equal(await evaluate("document.documentElement.scrollWidth - innerWidth"), 0);
  await browser("back");
  await find('[data-testid="timeline-result"]');
  await browser("forward");
  await find('[data-testid="timeline-empty"]');
  await browser("open", `${origin}/timeline?related=TEST-2&hours=24`);
  await text("Invalid selection");
  assert.equal(
    await evaluate(
      'performance.getEntriesByType("resource").filter(e => e.name.includes("/api/timeline")).length'
    ),
    0
  );
  await browser("open", `${origin}/ask${sample}`);
  await text("Page not found");
  await browser("open", `${origin}/timeline?root=TEST-500&hours=24`);
  await text("51 issues");
  assert.equal(await evaluate('document.querySelectorAll(".activity-lane").length < 50'), true);
  await click("Load more issues");
  await text("TEST-551");
  assert.equal(
    await evaluate(
      'performance.getEntriesByType("resource").map(e => new URL(e.name)).some(u => u.searchParams.get("cursor") === "next-issue" && u.searchParams.get("generation") === "fixture-generation")'
    ),
    true
  );
  // Production root keys are longer than the fixture's; the scope label must not push the window off screen.
  await browser(
    "open",
    `${origin}/timeline?root=TEST-50030&related=TEST-50110&from=2026-01-01T03:04:00.000Z&to=2026-01-02T03:04:00.000Z`
  );
  await text("TEST-50030 + TEST-50110");
  await find('[aria-label="Edit custom dates"]');
  assert.equal(
    await evaluate("document.documentElement.scrollWidth - innerWidth"),
    0,
    "Custom dates and their Edit control fit a 390 px screen"
  );
  console.log(
    "PASS /timeline: 390 px layout, custom dates, scope and window history, empty and invalid scope controls, virtual issue pages"
  );
} finally {
  await browser("close");
}
