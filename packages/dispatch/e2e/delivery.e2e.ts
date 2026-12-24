/** @stack real facet counts come from the server; a reconcile error must arrive from the server
 *  mid-gesture; the title says it: the server narrows */
import { CONTROL } from "../web/src/components/control-names";
import { CLEARANCE_PROPERTY, MARK_ATTRIBUTE } from "../web/src/hooks/useFootInset";
import { mintAgentToken } from "./api";
import {
  FIXTURE_WINDOW as MEASURES_WINDOW,
  seedDeliveryFixture,
  seedMeasuresFixture,
  seedSessionGroupsFixture,
  TIMELINE_FIXTURE_QUERY,
} from "./delivery-seed";
import { seedFakeGithub } from "./fake-github-helpers";
import { control, listTrigger, openFilterPanel, pickFromList } from "./filters";
import { expectColumnFills } from "./layout-check";
import { sql } from "./psql";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { settledValue } from "./settled";
import { expect, type Page, test } from "./test";
import { pressFinger } from "./touch";
import { watchTableChunk } from "./traffic";
import { asUser } from "./users";

const DEPLOY_500 = { series: "Deploys", x: 0.15, at: "2024-06-01T01:40:00Z" };
const FAILURE_501 = { series: "Pipeline failures", x: 0.85, at: "2024-06-01T12:20:00Z" };

async function chartReading(
  page: Page,
  shape: { series: string; x?: number; at?: string }
): Promise<{ position: { x: number; y: number } | null; tookItsHost: boolean } | null> {
  return page.evaluate(async ({ series, x, at }) => {
    interface Chart {
      convertToPixel: (finder: { seriesName: string }, value: number[]) => number[];
      getHeight: () => number;
      getOption: () => { series?: { name?: string; data?: { value?: number[] }[] }[] } | undefined;
      getWidth: () => number;
    }
    const host = document.querySelector<HTMLElement>("[data-testid=delivery-chart]");
    if (host === null) return null;
    const chunks = performance
      .getEntriesByType("resource")
      .map((resource) => resource.name)
      .filter((name) => /\/assets\/echarts-parts-[\w-]+\.js$/.test(name));
    let chart: Chart | undefined;
    for (const chunk of chunks) {
      const loaded = (await import(chunk)) as {
        getInstanceByDom?: (element: HTMLElement) => Chart | undefined;
      };
      chart = loaded.getInstanceByDom?.(host);
      if (chart !== undefined) break;
    }
    if (chart === undefined) return null;
    const tookItsHost =
      chart.getWidth() === host.clientWidth && chart.getHeight() === host.clientHeight;
    const painted = chart.getOption()?.series?.find((candidate) => candidate.name === series);
    const first = painted?.data?.[0]?.value;
    if (first === undefined) return { position: null, tookItsHost };
    const value = x !== undefined && at !== undefined ? [x, Date.parse(at)] : first;
    const [px, py] = chart.convertToPixel({ seriesName: series }, value);
    if (px === undefined || py === undefined) return { position: null, tookItsHost };
    const rect = host.getBoundingClientRect();
    return { position: { x: rect.left + px, y: rect.top + py }, tookItsHost };
  }, shape);
}

async function shapePosition(
  page: Page,
  shape: { series: string; x?: number; at?: string }
): Promise<{ x: number; y: number } | null> {
  return (await chartReading(page, shape))?.position ?? null;
}

function chartColours(page: Page): Promise<Record<string, string | undefined> | null> {
  return page.evaluate(async () => {
    interface Style {
      borderColor?: string;
      color?: string;
    }
    interface Chart {
      getOption: () =>
        | {
            series?: {
              data?: { itemStyle?: Style }[];
              itemStyle?: Style;
              lineStyle?: Style;
              name?: string;
            }[];
            yAxis?: {
              axisLabel?: Style;
              axisLine?: { lineStyle?: Style };
              splitLine?: { lineStyle?: Style };
            }[];
          }
        | undefined;
    }
    const host = document.querySelector<HTMLElement>("[data-testid=delivery-chart]");
    if (host === null) return null;
    const chunks = performance
      .getEntriesByType("resource")
      .map((resource) => resource.name)
      .filter((name) => /\/assets\/echarts-parts-[\w-]+\.js$/.test(name));
    let chart: Chart | undefined;
    for (const chunk of chunks) {
      const loaded = (await import(chunk)) as {
        getInstanceByDom?: (element: HTMLElement) => Chart | undefined;
      };
      chart = loaded.getInstanceByDom?.(host);
      if (chart !== undefined) break;
    }
    const option = chart?.getOption();
    if (option === undefined) return null;
    const axis = option.yAxis?.[0];
    const series = (name: string) => option.series?.find((candidate) => candidate.name === name);
    const colours = {
      axis: axis?.axisLine?.lineStyle?.color,
      deploy: series("Deploys")?.itemStyle?.color,
      deployOutline: series("Deploys")?.itemStyle?.borderColor,
      failure: series("Pipeline failures")?.itemStyle?.color,
      failureOutline: series("Pipeline failures")?.itemStyle?.borderColor,
      label: axis?.axisLabel?.color,
      merge: series("PR merges")?.data?.[0]?.itemStyle?.color,
      split: axis?.splitLine?.lineStyle?.color,
      waiting: series("Waiting to deploy")?.lineStyle?.color,
    };
    return Object.fromEntries(
      Object.entries(colours).map(([part, colour]) => [
        part,
        colour?.toLowerCase().replace(/^#([0-9a-f])([0-9a-f])([0-9a-f])$/, "#$1$1$2$2$3$3"),
      ])
    );
  });
}

async function openTimeline(page: Page, query = ""): Promise<void> {
  await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}${query}`);
  await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
  await page.getByTestId("delivery-chart").scrollIntoViewIfNeeded();
  await expect
    .poll(async () => {
      const reading = await chartReading(page, DEPLOY_500);
      return { painted: reading?.position != null, tookItsHost: reading?.tookItsHost === true };
    })
    .toEqual({ painted: true, tookItsHost: true });
}

async function clickShape(page: Page, shape: { series: string; x: number; at: string }) {
  const position = await shapePosition(page, shape);
  if (position === null) throw new Error(`no ${shape.series} shape painted at ${shape.at}`);
  await page.mouse.click(position.x, position.y);
}

test("the Delivery sidebar nav entry opens the delivery timeline", async ({ browser }) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.goto("/");
  const deliveryLink = page.getByRole("link", { name: "Delivery" });
  await expect(deliveryLink).toBeVisible();
  await deliveryLink.click();

  await expect(page).toHaveURL(/\/delivery$/);
  await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();

  await context.close();
});

test("Delivery fetches the table only after opening List", async ({ browser }) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const tableChunk = watchTableChunk(page);
  try {
    await openTimeline(page);
    expect(tableChunk.requests, "Timeline requests for the table chunk").toEqual([]);

    await tableChunk.clickList(page.getByRole("button", { name: "List", exact: true }));
    await expect(
      page.getByTestId("delivery-pr-list").getByText("feat: a shipped widget", { exact: true })
    ).toBeVisible();
    await tableChunk.expectAfterListClick();
  } finally {
    await context.close();
  }
});

test("a facet lists each value with its count and narrows the PRs, kept in the URL", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  await expect(page.getByText("2 PRs in current filter/window")).toBeVisible();
  await openFilterPanel(page);
  const priority = page.getByRole("button", { name: /^Priority:/ });
  await expect(priority).toHaveText("Any priority");
  await priority.click();
  const options = page.getByRole("listbox", { name: "Priority options" }).getByRole("option");
  await expect(options).toHaveText([/^P0\s*1$/, /^No issue\s*1$/]);
  await expect(options.first()).toHaveAccessibleName("P0, 1 PR");
  await options.filter({ hasText: "P0" }).click();
  await page.keyboard.press("Escape");

  await expect(page.getByText("1 PR in current filter/window")).toBeVisible();
  await expect(page).toHaveURL(/[?&]priority=P0(&|$)/);
  await context.close();
});

test("colour by priority with swimlanes splits the merges into one column per priority", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  const lanes = page.getByRole("switch", { name: "Swimlanes" });
  await expect(lanes).toHaveAttribute("aria-checked", "false");
  await expect(page.getByTitle("Merges (2)")).toBeVisible();
  await pickFromList(listTrigger(page, "Color merges by"), "Priority");
  await lanes.click();

  await expect(page).toHaveURL(/colorBy=priority/);
  await expect(page).toHaveURL(/lanes=1/);
  await expect(page.getByTitle("P0 (1)")).toBeVisible();
  await expect(page.getByTitle("No issue (1)")).toBeVisible();
  await context.close();
});

test("hovering a deploy names its run, and clicking it lists what it shipped and every job", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  const deploy = await shapePosition(page, DEPLOY_500);
  if (deploy === null) throw new Error("no deploy dot painted");
  await page.mouse.move(deploy.x, deploy.y);
  await expect(page.getByText("Run #500: 1 PR(s) shipped")).toBeVisible();
  await clickShape(page, DEPLOY_500);

  const details = page.getByRole("dialog", { name: "Details" });
  await expect(details.getByRole("heading", { name: "Deploy: run #500" })).toBeVisible();
  await expect(details.getByText("acme/widgets#1 — feat: a shipped widget")).toBeVisible();
  await expect(details.getByText("widgets-release / widgets-release")).toBeVisible();
  await expect(details.getByText("success (8.0m)")).toBeVisible();
  await details.getByRole("button", { name: "Close details" }).click();
  await expect(details).toHaveCount(0);
  await context.close();
});

test("clicking a pipeline failure shows its failed job in red and every job's result", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  const failure = await shapePosition(page, FAILURE_501);
  if (failure === null) throw new Error("no failure triangle painted");
  await page.mouse.move(failure.x, failure.y);
  await expect(page.getByText("Run #501 failed: integration tests")).toBeVisible();
  await clickShape(page, FAILURE_501);

  const details = page.getByRole("dialog", { name: "Details" });
  await expect(details.getByRole("heading", { name: "Pipeline failure: run #501" })).toBeVisible();
  await expect(details.getByText(/^integration tests at /)).toBeVisible();
  await expect(details.getByText("skipped")).toBeVisible();
  await context.close();
});

test("delivery timeline reads theme tokens and updates colours on scheme change", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  const fixed = { deploy: "#22c55e", failure: "#ef4444", waiting: "#f59e0b" };
  const merge = expect.stringMatching(
    /^#(?:38bdf8|f472b6|a3e635|fb923c|c084fc|facc15|2dd4bf|f87171|818cf8|4ade80|64748b|a8a29e)$/
  );
  const light = { axis: "#cbd5e1", label: "#64748b", outline: "#ffffff", split: "#e2e8f0" };
  const dark = { axis: "#334155", label: "#94a3b8", outline: "#0f172a", split: "#1e293b" };
  for (const [scheme, { outline, ...axis }] of [
    ["light", light],
    ["dark", dark],
    ["light", light],
  ] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await expect
      .poll(() => chartColours(page))
      .toEqual({
        ...axis,
        ...fixed,
        deployOutline: outline,
        failureOutline: outline,
        merge,
      });
  }
  await context.close();
});

test("dragging along the time axis sets a brush window, which the header clears", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  const chart = page.getByTestId("delivery-chart");
  const box = await chart.boundingBox();
  if (box === null) throw new Error("no chart");
  const x = box.x + box.width * 0.6;
  await page.mouse.move(x, box.y + box.height * 0.2);
  await page.mouse.down();
  await page.mouse.move(x, box.y + box.height * 0.4, { steps: 6 });
  await expect(page.getByTestId("delivery-brush-band")).toBeVisible();
  await page.mouse.move(x, box.y + box.height * 0.6, { steps: 6 });
  await page.mouse.up();

  await expect(page).toHaveURL(/[?&]ws=.*[?&]we=/);
  const clear = page.getByRole("button", { name: "clear brush window" });
  await expect(clear).toBeVisible();
  await clear.click();
  await expect(page).not.toHaveURL(/[?&]ws=/);
  await expect(clear).toHaveCount(0);
  await context.close();
});

test("dragging the zoom slider zooms without setting a brush window", async ({ browser }) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  const chart = page.getByTestId("delivery-chart");
  const box = await chart.boundingBox();
  if (box === null) throw new Error("no chart");
  const x = box.x + box.width - 10;
  await page.mouse.move(x, box.y + box.height * 0.4);
  await page.mouse.down();
  await page.mouse.move(x, box.y + box.height * 0.5, { steps: 6 });
  await page.mouse.move(x, box.y + box.height * 0.6, { steps: 6 });
  await page.mouse.up();

  await expect(page.getByTestId("delivery-brush-band")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "clear brush window" })).toHaveCount(0);
  await expect(page).not.toHaveURL(/[?&](ws|we)=/);
  await expect(page.getByText("2 PRs in current filter/window")).toBeVisible();
  await context.close();
});

test("on a phone a finger dragged along the chart sets a brush window and moves nothing else @phone @phone-only", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  await sql(
    `UPDATE delivery_settings
       SET last_error = 'the GitHub App is not installed on acme/widgets'
     WHERE singleton`
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);
  await expect(page.locator('[data-source="prs"]')).toHaveText(
    /the GitHub App is not installed on acme\/widgets/
  );

  const box = await page.getByTestId("delivery-chart").boundingBox();
  if (box === null) throw new Error("no chart");
  const dot = await shapePosition(page, { series: "PR merges" });
  if (dot === null) throw new Error("no merge dot painted");
  const layout = () =>
    page.evaluate(() => ({
      scrollY: Math.round(window.scrollY),
      width: document.documentElement.scrollWidth,
    }));
  const before = await layout();
  const finger = await pressFinger(page, dot);
  await expect(page.getByText("acme/widgets#1: feat: a shipped widget")).toBeVisible();
  expect(await layout()).toEqual(before);
  await finger.moveTo({ x: dot.x, y: Math.max(box.y + 20, dot.y - box.height * 0.4) }, 8);
  await expect(page.getByTestId("delivery-brush-band")).toBeVisible();
  expect(await layout()).toEqual(before);
  await finger.lift();

  await expect(page).toHaveURL(/[?&]ws=.*[?&]we=/);
  await expect(page.getByRole("button", { name: "clear brush window" })).toBeVisible();
  await context.close();
});

test("on a phone a reconcile error arriving under the finger widens nothing @phone @phone-only", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  const dot = await shapePosition(page, { series: "PR merges" });
  if (dot === null) throw new Error("no merge dot painted");
  const width = () => page.evaluate(() => document.documentElement.scrollWidth);
  const before = await width();
  const finger = await pressFinger(page, dot);
  await expect(page.getByText("acme/widgets#1: feat: a shipped widget")).toBeVisible();
  await sql(
    `UPDATE delivery_settings
       SET last_reconcile_at = '2024-06-01T01:00:00Z',
           last_error = 'the installation lacks Actions: read on acme/widgets'
     WHERE singleton`
  );
  await expect(page.locator('[data-source="prs"]')).toHaveText(
    /the installation lacks Actions: read on acme\/widgets/
  );
  expect(await width()).toBe(before);
  await finger.lift();
  await context.close();
});

test("the Repository facet narrows the list through the server", async ({ browser }) => {
  await seedDeliveryFixture();
  await sql(
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     ) VALUES
       ('acme/gadgets', 3, 'feat: a gadget', 'https://github.com/acme/gadgets/pull/3', 'octocat',
        '2024-06-01T04:00:00Z', '2024-06-01T05:00:00Z', 2, 1, false, null, ARRAY[]::text[], false)`
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await openTimeline(page);

  await page.getByRole("button", { name: "List", exact: true }).click();
  await expect(page).toHaveURL(/mode=list/);
  const listed = page.locator("tbody tr[data-pr-row]");
  await expect(listed).toHaveCount(3);

  await openFilterPanel(page);
  const repository = page.getByRole("button", { name: /^Repository:/ });
  await repository.click();
  await page.getByRole("option", { name: "acme/widgets, 2 PRs" }).click();
  await page.keyboard.press("Escape");
  await expect(repository).toHaveText("1 selected");
  await expect(page).toHaveURL(/[?&]repo=acme(%2F|\/)widgets(&|$)/);
  await expect(listed).toHaveCount(2);
  await context.close();
});

test("the list reaches a deploy's drill-down by keyboard, and Escape hands focus back", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}&mode=list`);

  const rows = page.locator("tbody tr[data-pr-row]");
  await expect(rows).toHaveCount(2);
  await rows.first().focus();
  await page.keyboard.press("ArrowDown");
  await expect(rows.nth(1)).toBeFocused();
  await page.keyboard.press("Home");
  await expect(rows.first()).toBeFocused();

  const deployed = page.getByRole("button", { name: "Open deploy run #500" });
  await deployed.focus();
  await page.keyboard.press("Enter");
  const details = page.getByRole("dialog", { name: "Details" });
  await expect(details.getByRole("heading", { name: "Deploy: run #500" })).toBeVisible();
  await expect(details.getByRole("button", { name: "Close details" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(details).toHaveCount(0);
  await expect(deployed).toBeFocused();
  await context.close();
});

test("the freshness row shows a named reconcile failure, distinct from mere staleness", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  await seedFakeGithub({
    "acme/widgets": { contents: "read", installation_id: 690, pull_requests: "read" },
  });
  await sql(
    `UPDATE delivery_settings
       SET last_reconcile_at = '2024-06-01T01:00:00Z',
           last_error = 'the installation lacks Actions: read on acme/widgets'
       WHERE singleton`
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}`);

  await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
  await expect(
    page.getByText(/^PRs \d+ d ago: the installation lacks Actions: read on acme\/widgets$/)
  ).toBeVisible();
  await expect(page.getByText("PRs never checked")).toHaveCount(0);

  await context.close();
});

test("an unfetchable pull request shows on the freshness row by count", async ({ browser }) => {
  await seedDeliveryFixture();
  await sql(
    `UPDATE delivery_pull_requests
       SET unfetchable_at = '2024-06-01T05:00:00Z', unfetchable_reason = 'pull request not found or gone (status 404)'
       WHERE repo = 'acme/widgets' AND number = 2`
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}`);

  await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
  await expect(
    page.getByText(/1 pull request can no longer be fetched from GitHub/i)
  ).toBeVisible();

  await context.close();
});

test("an unconfigured Delivery page sets itself up from its form and then shows the timeline", async ({
  browser,
}, testInfo) => {
  await seedFakeGithub({
    "acme/widgets": {
      actions: "read",
      contents: "read",
      installation_id: 301,
      workflows: [".github/workflows/deploy.yml", ".github/workflows/pr-checks.yml"],
    },
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}`);
    await expect(page.getByRole("heading", { name: "Set up the delivery timeline" })).toBeVisible();
    await expect(page.getByLabel("Deploy repository")).toHaveValue("");
    await expect(page.getByLabel("Deploy repository")).toHaveAttribute("placeholder", "owner/repo");
    await expectColumnFills(page);
    const heightOf = async (label: string) => {
      const box = await page.getByLabel(label, { exact: true }).boundingBox();
      expect(box, `the ${label} field draws a box`).not.toBeNull();
      return Math.round(box?.height ?? 0);
    };
    await expect
      .poll(() => heightOf("PR checks workflow"))
      .toBe(await heightOf("Deploy repository"));

    await page.getByLabel("Deploy repository").fill("acme/unseen");
    await page.getByLabel("Deploy workflow").fill(".github/workflows/deploy.yml");
    await page
      .getByLabel("Production jobs")
      .fill("widgets-release / widgets-release\nrelease / release");
    await page.getByLabel("Production apply step").fill("Run ./.github/actions/apply");
    await page.getByLabel("PR checks workflow").fill(".github/workflows/pr-checks.yml");
    await page.getByLabel("Population authors").fill("octocat\noctocat-agent[bot]");
    await page.getByLabel("Excluded repositories").fill("acme/dojo");
    await page.getByRole("button", { name: "Save delivery settings" }).click();
    await expect(
      page.getByRole("alert").filter({ hasText: "the GitHub App is not installed on acme/unseen" })
    ).toBeVisible();
    await expect(page.getByRole("heading", { name: "Set up the delivery timeline" })).toBeVisible();
    expect(await sql("SELECT count(*) FROM delivery_settings")).toBe("0");
    await page.screenshot({
      path: testInfo.outputPath("delivery-setup-refused.png"),
      fullPage: true,
    });

    await page.getByLabel("Deploy repository").fill("acme/widgets");
    const saved = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith("/api/v1/settings/delivery") &&
        response.ok()
    );
    await page.getByRole("button", { name: "Save delivery settings" }).click();
    await saved;

    await expect(page.getByRole("heading", { name: "Set up the delivery timeline" })).toHaveCount(
      0
    );
    await expect(page.getByText("PRs never checked")).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath("delivery-after-save.png"),
      fullPage: true,
    });
    await page.getByRole("button", { name: "List", exact: true }).click();
    await expect(page.getByText("No PRs in the current filter/window.")).toBeVisible();
    expect(
      await sql(
        `SELECT deploy_repo || ' ' || array_to_string(population_authors, ',') || ' ' || array_to_string(excluded_repos, ',') || ' ' || array_to_string(production_job_names, ',') || ' ' || production_apply_step_name FROM delivery_settings`
      )
    ).toBe(
      "acme/widgets octocat,octocat-agent[bot] acme/dojo widgets-release / widgets-release,release / release Run ./.github/actions/apply"
    );

    await page.goto("/settings");
    await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
    await expect(page.getByLabel("Deploy repository")).toHaveValue("acme/widgets");
    await expect(page.getByLabel("Population authors")).toHaveValue("octocat\noctocat-agent[bot]");
    await page.screenshot({
      path: testInfo.outputPath("delivery-settings.png"),
      fullPage: true,
    });
  } finally {
    await context.close();
  }
});

const MEASURES_QUERY = `from=${encodeURIComponent(MEASURES_WINDOW.from)}&to=${encodeURIComponent(MEASURES_WINDOW.to)}`;

test("the measures API gives an agent the window's measures", async ({ browser }) => {
  await seedMeasuresFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const token = await mintAgentToken("measures-e2e", "alice");
  const response = await page.request.get(`/api/v1/delivery/measures?${MEASURES_QUERY}`, {
    headers: { Authorization: `Bearer ${token}` },
  });
  expect(response.status()).toBe(200);
  const body = await response.json();
  expect(body.measures.deploy_frequency.successful_deploys).toBe(5);
  expect(body.status.unowned_p0).toBe(false);
  await context.close();
});

// SLOW(>=2s): loading the Delivery page at 1280 px and walking every Tab stop on it.
test("the Delivery page at 1280 px makes no unnamed Tab stop @firefox", async ({ browser }) => {
  await seedSessionGroupsFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 480, width: 1280 });
    await page.goto("/delivery");
    await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
    await expect(page.getByTestId("delivery-chart").locator("canvas").first()).toBeVisible();
    const section = page.locator("main > section");
    await expect(section, "the Delivery page section is not drawn").toBeVisible();
    await expect(
      section.getByRole("button").first(),
      "the Delivery page section holds no control"
    ).toBeVisible();
    await expectRunsPast(section, "the Delivery page section at 1280 by 480", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 300 });
    expectNoUnnamedScrollStop({ "Delivery page at 1280": stops });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeding thirty PRs in the Delivery list and walking every Tab stop on the page.
test("the PR list box makes no unnamed Tab stop @firefox", async ({ browser }) => {
  await seedSessionGroupsFixture();
  await sql(
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, first_commit_at,
       additions, deletions, rework, issue_key, sessions, partial
     )
     SELECT
       'acme/widgets', 200 + i, 'feat: scroll PR ' || i,
       'https://github.com/acme/widgets/pull/' || (200 + i), 'octocat',
       now() - ((i + 1) || ' hours')::interval,
       now() - (i || ' hours')::interval,
       now() - ((i + 2) || ' hours')::interval,
       20, 4, false, 'ACME-7', ARRAY[]::text[], false
     FROM generate_series(1, 28) AS i`
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 720, width: 1280 });
    await page.goto("/delivery?mode=list");
    const box = control(page, CONTROL.dataTable).and(page.getByTestId("delivery-pr-list"));
    await expect(box, "the PR list box is not drawn").toBeVisible();
    await expect(box.locator("tbody tr[data-pr-row]").first()).toBeVisible();
    await expect(
      box.locator("thead button").first(),
      "the PR list box holds no header control"
    ).toBeVisible();
    await expectRunsPast(box, "the PR list box", { axis: "either" });

    const stops = await walkTabStops(page, { bound: 400 });
    expectNoUnnamedScrollStop({ "Delivery PR list at 1280": stops });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seeded timeline painted at four sizes.
test("end room in the Delivery section lies below its chart at the end of the section's scroll, at every desktop size", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const problems: string[] = [];
    for (const size of [
      { height: 720, width: 1280 },
      { height: 800, width: 1280 },
      { height: 1000, width: 1600 },
      { height: 1080, width: 1920 },
    ]) {
      await page.setViewportSize(size);
      await openTimeline(page);
      const reading = await settledValue(`the chart's end and its room at ${size.width}px`, () =>
        page.evaluate(
          ({ mark, property, room }) => {
            const chart = document.querySelector("[data-testid=delivery-chart]");
            const section = chart?.closest("section");
            if (chart == null || section == null) return null;
            section.setAttribute(mark, "after");
            section.style.setProperty(property, `${room}px`);
            section.scrollTop = section.scrollHeight;
            const bottom = Math.round(chart.getBoundingClientRect().bottom);
            const roomTop = Math.round(section.getBoundingClientRect().bottom - room);
            section.removeAttribute(mark);
            section.style.removeProperty(property);
            return { bottom, roomTop };
          },
          { mark: MARK_ATTRIBUTE, property: CLEARANCE_PROPERTY, room: 140 }
        )
      );
      const at = `${size.width}x${size.height}`;
      if (reading === null) problems.push(`${at}: no chart in a section`);
      else if (reading.bottom > reading.roomTop + 1) {
        problems.push(
          `${at}: the chart ends at y ${reading.bottom}, in the room from y ${reading.roomTop}`
        );
      }
    }
    expect(problems).toEqual([]);
  } finally {
    await context.close();
  }
});
