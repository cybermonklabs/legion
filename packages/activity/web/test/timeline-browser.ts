import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { selectionFrom } from "../../shared/contract";
import {
  apiRoutes,
  customWindowFormAttribute,
  customWindowInputs,
  customWindowOption,
  parseReadTag,
  readAheadParts,
  readHeader,
  timelineEmptyTestId,
  timelineResultTestId,
  timelineRowTitleClass,
  windowControlAttribute,
  windowKey,
} from "../../shared/page-markers";
import { activityAddress } from "../src/address";
import { timelineFirstRead } from "../src/surfaces/timeline/first-read";

const timelineDetailRoutes = JSON.stringify([
  apiRoutes.timelineSummary,
  apiRoutes.timelineRoles,
  apiRoutes.timelineSessions,
  apiRoutes.timelineMarkers,
  apiRoutes.timelineTranscript,
  apiRoutes.timelineSkills,
  apiRoutes.timelineSkillSubagents,
  apiRoutes.timelineWorkflowSkillSessions,
]);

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
const windowControl = `select[${windowControlAttribute}]`;
const customWindowForm = `[${customWindowFormAttribute}]`;
const timelineResult = `[data-testid="${timelineResultTestId}"]`;
const timelineEmpty = `[data-testid="${timelineEmptyTestId}"]`;
const markersPath = apiRoutes.timelineMarkers;

interface BrowserRead {
  url: string;
  headers: Record<string, string>;
  status: number;
}

async function checkInitialReads() {
  const selection = selectionFrom(new URLSearchParams(sample));
  const firstRead = timelineFirstRead.read(selection);
  const count = 1 + readAheadParts.timeline;
  await browser(
    "wait",
    "--timeout",
    "12000",
    "--fn",
    `window.activityReadPaths.filter(path => path === ${JSON.stringify(apiRoutes.timeline)}).length >= ${count} && performance.getEntriesByType("resource")
      .filter(entry => new URL(entry.name).pathname === ${JSON.stringify(firstRead.path)})
      .length >= ${count}`
  );
  await evaluate(`(() => {
    const { promise, resolve } = Promise.withResolvers();
    requestAnimationFrame(() => setTimeout(resolve, 0, true));
    return promise;
  })()`);
  const { data }: { data: { requests: BrowserRead[] } } = JSON.parse(
    await browser("--json", "network", "requests", "--filter", "/api/")
  );
  const [first, ...ahead] = data.requests.map(({ url, headers, status }) => {
    const { pathname, search } = new URL(url);
    return {
      address: pathname + search,
      tag: parseReadTag(new Headers(headers).get(readHeader)),
      status,
    };
  });
  assert.deepEqual(
    first,
    {
      address: activityAddress(firstRead),
      tag: { role: "first", attempt: 1, window: windowKey(selection.window) },
      status: 200,
    },
    "The first request reads the selected rolling window"
  );
  assert.equal(ahead.length, readAheadParts.timeline, "Only the declared reads ahead follow");
  const aheadSelection = { ...selection, window: { hours: 168 } as const };
  assert.deepEqual(
    ahead,
    [
      {
        address: activityAddress(timelineFirstRead.read(aheadSelection)),
        tag: { role: "ahead", attempt: 1, window: windowKey(aheadSelection.window) },
        status: 200,
      },
    ],
    "The other rolling window is read ahead"
  );
}

// For each effort cell, the text each line shows. A line that leaves its cell or that an
// ellipsis cuts ends in " (cut)": the cell must show its whole value, not a part of it.
const effortLines = async () =>
  (await evaluate(`[...document.querySelectorAll('.row-effort')].map((cell) => {
    const box = cell.getBoundingClientRect();
    return [...cell.children].filter((line) => line.getBoundingClientRect().width > 0).map((line) => {
      const part = line.getBoundingClientRect();
      const whole = line.scrollWidth <= line.clientWidth && part.left >= box.left - 0.5 &&
        part.right <= box.right + 0.5 && part.top >= box.top - 0.5 && part.bottom <= box.bottom + 0.5;
      const shown = (line.querySelector('[aria-hidden="true"]') ?? line).innerText;
      return whole ? shown : shown + " (cut)";
    });
  })`)) as string[][];

try {
  await browser(
    "--init-script",
    fileURLToPath(new URL("./timeline-browser-init.js", import.meta.url)),
    "open",
    `${origin}/timeline${sample}`
  );
  // The desktop width that the effort check below names.
  await browser("set", "viewport", "1280", "900");
  await find("h1");
  assert.equal(await evaluate('document.querySelector("h1").textContent'), "Timeline");
  await text("Measure browser activity");
  // The menu marks the Timeline as the page shown.
  const current = await evaluate(
    '[...document.querySelectorAll("nav a[aria-current=page]")].filter(a => a.offsetParent).map(a => a.textContent)'
  );
  assert.deepEqual(current, ["Timeline"], `Current menu links: ${JSON.stringify(current)}`);
  await text("Partial coverage");
  await text("Issues are sorted by active effort in this window, highest first.");
  // The order sentence starts where the table's first column starts, and the line also says,
  // on its right, what the red and green marks mean.
  const orderLine = async () =>
    (await evaluate(`(() => {
      const sentence = document.querySelector(".lane-order p").getBoundingClientRect();
      const first = document.querySelector(".lane-head > div:first-child");
      const column = first.getBoundingClientRect().left + parseFloat(getComputedStyle(first).paddingLeft);
      const legend = document.querySelector(".lane-order .mark-legend");
      return { offset: Math.round(sentence.left - column), legend: legend?.innerText.replace(/\\s+/g, " ").trim() ?? null,
        right: legend ? legend.getBoundingClientRect().left > sentence.right : false };
    })()`)) as { offset: number; legend: string | null; right: boolean };
  assert.deepEqual(await orderLine(), {
    offset: 0,
    legend: "Compaction or failure Pull request",
    right: true,
  });
  await text("Last good data");
  // The fixture's import ends before the window does: the page states it once, not on each row.
  await text("measured through");
  assert.equal(
    await evaluate('document.body.innerText.split("measured through").length - 1'),
    1,
    "The page names the import's cutoff once"
  );
  await checkInitialReads();
  console.log("PASS /timeline: one first read and exactly the declared reads ahead");

  await browser("select", windowControl, customWindowOption);
  await find(customWindowForm);
  const inputs = Object.values(customWindowInputs).map((name) => `input[name="${name}"]`);
  assert.deepEqual(
    await evaluate(`${JSON.stringify(inputs)}.map(
      selector => new Date(document.querySelector(selector).value + "Z").toISOString())`),
    ["2026-01-01T03:04:00.000Z", "2026-01-02T03:04:00.000Z"],
    "Custom dates start from the bounds the server read"
  );
  console.log("PASS /timeline: the custom window starts at the server’s bounds");
  await browser("press", "Escape");

  await click("Expand TEST-1");
  await text("Architect");
  await find('section[aria-label="Issue hours"] p');
  const issueHoursSummary = String(
    await evaluate(`document.querySelector('section[aria-label="Issue hours"]').innerText`)
  ).replace(/\s+/g, " ");
  assert.match(
    issueHoursSummary,
    /^The issue's own agents: 10 h in 6 sessions\. Their subagents: 3,?575 h in 1,?587 sessions\. 0\.5 h are in sessions that also belong to another issue\.$/
  );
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
  const detailRequests = (await evaluate(
    `performance.getEntriesByType("resource").map(e => new URL(e.name)).filter(u => ${timelineDetailRoutes}.includes(u.pathname)).map(u => [u.pathname.split("/").pop(), u.searchParams.get("generation"), u.searchParams.get("hours"), u.searchParams.has("from") || u.searchParams.has("to")])`
  )) as [string, string | null, string | null, boolean][];
  assert.deepEqual(detailRequests[0], ["roles", "fixture-generation", "24", false]);
  // The first transcript page starts when the session panel opens, before the Events tab.
  assert.deepEqual(detailRequests.slice(1), [
    ["sessions", "fixture-generation", "24", false],
    ["transcript", "fixture-generation", "24", false],
    ["markers", "fixture-generation", "24", false],
  ]);
  await click("Close inspector");
  assert.equal(
    await evaluate('document.activeElement.getAttribute("aria-label")'),
    "Inspect Review browser evidence"
  );
  await click("Load more sessions");
  await text("Check the second page");
  assert.deepEqual(
    await effortLines(),
    [
      ["3,585 h", "15.7 h unknown", "1.4K/2.9K incomplete"],
      ["1.5 h", "1/2 incomplete"],
      ["1.5 h", "1/1 incomplete"],
      ["1.5 h", "1/1 incomplete"],
    ],
    "Each effort line shows its whole short form at 1280 px"
  );
  assert.deepEqual(
    await evaluate(`(() => {
      const cell = document.querySelector('.row-effort');
      const unknown = cell.querySelector('small[title*="unknown"]');
      return [cell.querySelector('.row-effort-hours').title, unknown.title,
        unknown.querySelector('.sr-only').textContent];
    })()`),
    ["3,584.6 h", "15.7 h with unknown classification", "15.7 h with unknown classification"],
    "The title and the screen-reader text keep each effort line's full value"
  );
  // At a desktop width where the summary wraps, no line starts with a separator: each fact that
  // starts a line has no separator before it.
  await browser("set", "viewport", "700", "900");
  const summaryLines = await evaluate(`(() => {
    const facts = [...document.querySelectorAll('.scope-summary > span:not(.window-caption)')];
    const tops = [...new Set(facts.map((fact) => Math.round(fact.getBoundingClientRect().top)))];
    return tops.map((top) => {
      const first = facts.find((fact) => Math.round(fact.getBoundingClientRect().top) === top);
      return { lines: tops.length, before: getComputedStyle(first, '::before').content };
    });
  })()`);
  assert(summaryLines.length > 1, "The summary wraps at 700 px");
  assert(
    summaryLines.every(({ before }) => before === "none" || before === "normal"),
    `A summary line starts with a separator: ${JSON.stringify(summaryLines)}`
  );
  await browser("set", "viewport", "1280", "900");
  await find("canvas");
  assert.equal(
    await evaluate(`(() => {
    const entries = performance.getEntriesByType("resource");
    const path = ${JSON.stringify(timelineFirstRead.read(selectionFrom(new URLSearchParams(sample))).path)};
    const overview = entries.find((item) => new URL(item.name).pathname === path);
    const minimap = entries.find((item) => new URL(item.name).pathname.endsWith("/timeline/minimap.tsx"));
    return !!overview && !!minimap && minimap.startTime >= overview.startTime;
  })()`),
    true,
    "The first Timeline read starts before or with the minimap load"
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
    `location.search.includes("hours=24") && !new URLSearchParams(location.search).has("from") && document.querySelector(${JSON.stringify(timelineResult)}) !== null`
  );
  console.log("PASS /timeline: deferred ECharts, lazy evidence, inspector focus and chart zoom");

  await browser("set", "viewport", "390", "844");
  await browser("open", `${origin}/timeline${sample}`);
  await find("canvas");
  await text("TEST-1");
  // On a phone the legend may wrap below the sentence, but the sentence still lines up.
  assert.equal(
    (await orderLine()).offset,
    0,
    "The order sentence lines up with the table at 390 px"
  );
  assert.equal(await evaluate("innerWidth"), 390);
  // Each effort cell shows its whole value in its narrow phone column instead of cutting it.
  assert.deepEqual(
    await effortLines(),
    [["3,585 h", "15.7 h", "1.4K/2.9K"]],
    "Active effort shows whole values at 390 px"
  );
  await click("Expand TEST-1");
  await click("Expand Architect for TEST-1");
  await text("Review browser evidence");
  assert.deepEqual(
    await effortLines(),
    [
      ["3,585 h", "15.7 h", "1.4K/2.9K"],
      ["1.5 h", "1/2"],
      ["1.5 h", "1/1"],
    ],
    "Role and session effort shows whole values at 390 px"
  );
  await click("Collapse TEST-1");
  // Where a row's key or ID sits in its phone column: cut by an ellipsis or not, inside the
  // column or not, and the whole text that the row's title keeps.
  const keyPlace = (label: string) =>
    evaluate(`(() => {
      const key = [...document.querySelectorAll('.row-key')].find((node) => node.textContent === ${JSON.stringify(label)});
      const column = key.closest('.lane-cell').getBoundingClientRect();
      const box = key.getBoundingClientRect();
      return { cut: key.scrollWidth > key.clientWidth,
        inside: box.left >= column.left - 0.5 && box.right <= column.right + 0.5,
        title: key.closest('.${timelineRowTitleClass}').title };
    })()`);
  // A 15-character issue key, with wide letters and its status glyph, is shown whole in the
  // phone's first column: the key is not cut, and it ends inside its column.
  const longKey = "BACKENDS-712345";
  await browser("open", `${origin}/timeline?root=${longKey}&hours=24`);
  await text(longKey);
  assert.deepEqual(
    await keyPlace(longKey),
    { cut: false, inside: true, title: "Redraw a changed lane" },
    "A whole 15-character issue key shows at 390 px"
  );
  // A 30-character experiment ID does not fit: it ends in an ellipsis inside its column, not
  // under the activity bar, and the row's title keeps the whole ID.
  const longExperiment = "nightly-boot-matrix-0a1b2c3d4e";
  await browser("open", `${origin}/timeline?experiment=${longExperiment}&hours=24`);
  await text(`Experiments: ${longExperiment}`);
  assert.deepEqual(
    await keyPlace(longExperiment),
    { cut: true, inside: true, title: longExperiment },
    "A long experiment ID ends in an ellipsis inside its column at 390 px"
  );
  await browser("open", `${origin}/timeline${sample}`);
  await text("TEST-1");
  await find("canvas");
  // Every mark stands above its lane's activity bar, so no mark hides activity.
  const overlap = (await evaluate(`(() => {
    const ticks = [...document.querySelectorAll('.marker-tick')];
    const over = ticks.filter((tick) => {
      const heat = tick.closest('.lane').querySelector('.lane-heat').getBoundingClientRect();
      return tick.getBoundingClientRect().bottom > heat.top + 0.5;
    });
    return [ticks.length, over.length];
  })()`)) as [number, number];
  assert.ok(overlap[0] > 0, "The page shows marks");
  assert.equal(overlap[1], 0, "No mark crosses its lane's activity bar");
  const coordinates = (await evaluate(`(() => {
    const box = document.querySelector('.marker-tick[data-tone="alert"]').getBoundingClientRect();
    return [box.x + box.width / 2, box.y + box.height / 2];
  })()`)) as [number, number];
  await browser("mouse", "move", String(coordinates[0]), String(coordinates[1]));
  await browser("mouse", "down");
  await browser("mouse", "up");
  await text("Fixture compaction");
  assert.deepEqual(
    await evaluate(`(() => {
    const paths = performance.getEntriesByType("resource").map(entry => new URL(entry.name));
    const detail = paths.find(item => item.pathname === ${JSON.stringify(markersPath)});
    return [detail.searchParams.has("hours"), detail.searchParams.get("from"),
      detail.searchParams.get("to"), document.querySelectorAll("button.marker-tick").length];
  })()`),
    [false, "2026-01-01T09:04:00.000Z", "2026-01-01T12:04:00.000Z", 0],
    "A marker opens its time bucket with no overlapping marker buttons"
  );
  assert.equal(await evaluate("document.documentElement.scrollWidth - innerWidth"), 0);
  await click("Show full window");
  await browser(
    "wait",
    "--timeout",
    "12000",
    "--fn",
    `(() => {
    const paths = performance.getEntriesByType("resource").map(entry => new URL(entry.name));
    const overview = paths.find(item => item.pathname === ${JSON.stringify(apiRoutes.timeline)});
    const events = paths.filter(item => item.pathname === ${JSON.stringify(markersPath)});
    return events.length === 2 && events[1].searchParams.get("hours") === overview.searchParams.get("hours") &&
      !events[1].searchParams.has("from") && !events[1].searchParams.has("to");
  })()`
  );
  await click("Close inspector");
  assert.equal(await evaluate("document.documentElement.scrollWidth - innerWidth"), 0);
  await browser("select", windowControl, "168");
  await browser("wait", "--url", "**hours=168");
  await browser("back");
  await browser("wait", "--url", "**hours=24");
  const windowValue = `document.querySelector(${JSON.stringify(windowControl)}).value`;
  assert.equal(await evaluate(windowValue), "24", "Back restores the window picker");
  await browser("forward");
  await browser("wait", "--url", "**hours=168");
  assert.equal(await evaluate(windowValue), "168", "Forward restores the window picker");
  await click("Expand TEST-1");
  await text("Their subagents: unknown.");
  await click("Collapse TEST-1");
  await click("Change scope: TEST-1 + TEST-2");
  await browser("find", "label", "Root issue keys", "fill", "TEST-999");
  await click("Apply scope");
  await text("No issues in this scope");
  assert.equal(await evaluate("document.documentElement.scrollWidth - innerWidth"), 0);
  await browser("back");
  await find(timelineResult);
  await browser("forward");
  await find(timelineEmpty);
  await browser("open", `${origin}/timeline?related=TEST-2&hours=24`);
  await text("Invalid selection");
  assert.equal(
    await evaluate(
      `performance.getEntriesByType("resource").filter(entry => {
        const path = new URL(entry.name).pathname;
        return path === ${JSON.stringify(apiRoutes.timeline)} || ${timelineDetailRoutes}.includes(path);
      }).length`
    ),
    0
  );
  await browser("open", `${origin}/ask${sample}`);
  await text("Page not found");
  await browser("open", `${origin}/timeline?root=TEST-500&hours=24`);
  await text("51 issues");
  assert.equal(await evaluate('document.querySelectorAll(".activity-lane").length < 50'), true);
  await browser("scroll", "down", "900");
  await find('button[aria-label="Inspect TEST-520"]');
  const listPosition = (await evaluate("window.scrollY")) as number;
  assert(listPosition > 0, "The inspector control starts below the first viewport");
  await click("Inspect TEST-520");
  await find("#inspector-title");
  assert.equal(
    await evaluate("window.scrollY"),
    listPosition,
    "Opening phone details does not move the timeline"
  );
  await click("Close inspector");
  await browser(
    "wait",
    "--timeout",
    "12000",
    "--fn",
    'document.activeElement?.getAttribute("aria-label") === "Inspect TEST-520"'
  );
  assert.equal(
    await evaluate("window.scrollY"),
    listPosition,
    "Closing phone details preserves the timeline position"
  );
  await click("Load more issues");
  await text("TEST-551");
  assert.equal(
    await evaluate(
      'performance.getEntriesByType("resource").map(e => new URL(e.name)).some(u => u.searchParams.get("cursor") === "next-issue" && u.searchParams.get("generation") === "fixture-generation")'
    ),
    true
  );
  // The later page has only its rows: the page keeps the first page's totals and coverage.
  await text("51 issues");
  await text("Partial coverage");
  const custom =
    "/timeline?root=TEST-1&related=TEST-2&related=TEST-12345678&related=TEST-98765432" +
    "&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z";
  await browser("open", `${origin}${custom}`);
  await find(timelineResult);
  assert.equal(
    await evaluate("document.documentElement.scrollWidth - innerWidth"),
    0,
    "Scope and date controls fit a phone"
  );
  assert.equal(
    await evaluate(
      'document.querySelector("button[aria-label=\\"Edit custom dates\\"]").getBoundingClientRect().right <= innerWidth'
    ),
    true
  );
  await click("Edit custom dates");
  await find(customWindowForm);
  console.log(
    "PASS /timeline: 390 px layout, custom dates, scope and window history, empty and invalid scope controls, virtual issue pages"
  );

  await browser("open", `${origin}/timeline${sample}`);
  await text("TEST-1");
  await click("Change scope: TEST-1 + TEST-2");
  await browser("select", "form select", "Experiments");
  await browser("find", "label", "Experiment IDs", "fill", "Trial-A");
  await click("Apply scope");
  await text("Experiments: Trial-A");
  assert.deepEqual(await evaluate("[...new URL(location.href).searchParams].sort()"), [
    ["experiment", "Trial-A"],
    ["hours", "24"],
  ]);
  assert.equal(await evaluate("location.pathname"), "/timeline");
  assert.equal(
    await evaluate('document.querySelector(".coverage-toggle").textContent'),
    "Partial coverage"
  );

  const expectExperimentInspector = async (title: string, tabs: string[]) => {
    await find("#inspector-title");
    assert.ok(
      String(await evaluate('document.querySelector(".ins-heading").innerText')).includes(title),
      `Expected ${title} in the inspector heading`
    );
    assert.deepEqual(
      await evaluate(
        '[...document.querySelectorAll(".inspector [role=tab]")].map(tab => tab.textContent)'
      ),
      tabs
    );
    assert.equal(
      await evaluate('document.querySelectorAll(".inspector a[href]").length'),
      0,
      "The experiment inspector must not link to a Dispatch issue"
    );
  };
  await click("Inspect Trial-A");
  await expectExperimentInspector("Trial-A", ["Summary", "Time split"]);
  await click("Close inspector");
  await click("Expand Trial-A");
  await click("Inspect Worker");
  await expectExperimentInspector("Worker", ["Summary", "Time split"]);
  await click("Close inspector");
  await click("Expand Worker for Trial-A");
  await click("Inspect Review experiment evidence");
  await expectExperimentInspector("Review experiment evidence", [
    "Summary",
    "Time split",
    "Transcript",
    "Skills",
  ]);
  await text("experiment-fixture-host");
  await text("experiment-fixture-session");
  await text("Trial folder");
  await click("Transcript", "tab");
  await text("A transcript entry from Trial-A.");
  assert.deepEqual(
    await evaluate(
      `performance.getEntriesByType("resource").map(e => new URL(e.name)).filter(u => ${timelineDetailRoutes}.includes(u.pathname)).map(u => [u.pathname.split("/").pop(), u.searchParams.get("experimentId"), u.searchParams.get("generation")])`
    ),
    [
      ["roles", "Trial-A", "fixture-experiment-generation"],
      ["sessions", "Trial-A", "fixture-experiment-generation"],
      ["transcript", "Trial-A", "fixture-experiment-generation"],
    ]
  );
  await click("Close inspector");
  await click("Change scope: Experiments: Trial-A");
  await browser("find", "label", "Experiment IDs", "fill", "trial-a");
  await click("Apply scope");
  await text("No experiments in this scope");
  await text("Experiments: trial-a");
  assert.deepEqual(await evaluate("[...new URL(location.href).searchParams].sort()"), [
    ["experiment", "trial-a"],
    ["hours", "24"],
  ]);
  console.log(
    "PASS /timeline experiments: case-preserving scope, role and session inspectors, transcript, no issue events or links, labelled empty scope"
  );

  // The overview changes its buckets in the same generation. The lane must redraw in place.
  await browser("set", "viewport", "1280", "900");
  const changing = `TEST-7${Date.now()}`;
  await browser("open", `${origin}/timeline?root=${changing}&hours=24`);
  const peak = `document.querySelector('[aria-label="Inspect events for ${changing}"]').getAttribute("aria-description")`;
  await browser("wait", "--timeout", "12000", "--fn", `${peak}?.startsWith("Peak 2 ")`);
  await click(`Expand ${changing}`);
  await text("The data changed. Reload this view.");
  await click("Reload timeline");
  await browser("wait", "--timeout", "12000", "--fn", `${peak}?.startsWith("Peak 4 ")`);
  assert.equal(
    await evaluate(`document.querySelector('[aria-label="Collapse ${changing}"]') !== null`),
    true,
    "The reload kept the expanded row, so the lane drew again in place"
  );
  await click(`Collapse ${changing}`);
  await click(`Expand ${changing}`);
  await find('section[aria-label="Issue hours"] p');
  const singularIssueHours = String(
    await evaluate(`document.querySelector('section[aria-label="Issue hours"]').innerText`)
  ).replace(/\s+/g, " ");
  assert.equal(
    singularIssueHours,
    "The issue's own agents: 1 h in 1 session. Their subagents: 0.5 h in 1 session."
  );
  const detailsOverhang = await evaluate(`(() => {
    const panel = document.querySelector('section[aria-label="Issue hours"]');
    return panel.getBoundingClientRect().bottom -
      panel.closest('[data-index]').getBoundingClientRect().bottom;
  })()`);
  assert.ok(
    typeof detailsOverhang === "number" && detailsOverhang <= 1,
    `Issue hours extends ${detailsOverhang} px beyond its measured lane`
  );
  console.log("PASS /timeline redraw: a lane draws again when its data changes in place");
} finally {
  await browser("close");
}
