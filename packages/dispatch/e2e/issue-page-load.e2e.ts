/*
 * The first loads of today's issue page, the Board and the label picker on the seeds of
 * INFRA-1196's workload and INFRA's shape (dispatch://INFRA-5939, R1 to R5; checks `c-load-1440`
 * and `c-load-390`). Run only by `chromium-load` and `iphone-load`, one row at a time
 * (`e2e/configurations.ts`, `loadProjectNames`). Each row prints the verdict line of every view
 * it reads and writes the view's request list to `test-results/page-reads/<view>.json`. It holds
 * the bounds of a view `PAGE_READ_BOUNDS_HELD` names; a view another task owns is printed and not
 * held until that task makes it pass. Off CI's runner the times print as advice.
 */
import { type Browser, expect, type Page, type TestInfo, test } from "@playwright/test";

import { ISSUE_TABS, type IssueTab } from "../web/src/features/refs/page-routes";
import { baseUrl } from "./api";
import { type FirstLoadPlan, judgeReading, type PageReading, readFirstLoad } from "./page-reads";
import { SEED_READER, seedIssue1196Workload, seedProjectInfraShape } from "./page-reads-seed";
import { signIn } from "./users";

/** The views whose bounds the rows hold: those that pass at `main`, and each a task brought under
 *  its bounds after (the plan's "View ownership"). */
export const PAGE_READ_BOUNDS_HELD: ReadonlySet<string> = new Set<string>([]);

const TAB_NAMES: Record<IssueTab, string> = {
  activity: "Activity",
  artifacts: "Artifacts",
  children: "Children",
  collaborators: "Collaborators",
  conversation: "Conversation",
  dashboard: "Dashboard",
  decisions: "Decisions",
  plan: "Plan",
  spec: "Spec",
  steps: "Steps",
  verification: "Verification",
};

/** Times hold only on CI's runner, which the merge group's two targets run on. */
const timesAdvisory = process.env.GITHUB_ACTIONS !== "true";

let workload: { key: string };
let shape: { project: string; issueKey: string };

test.beforeAll(async () => {
  test.setTimeout(1_800_000);
  // The workload links to, and is cited from, issues of INFRA's shape, so that project comes first.
  shape = await seedProjectInfraShape();
  workload = await seedIssue1196Workload(shape.project);
});

function cpuRateOf(testInfo: TestInfo): number {
  const { metadata } = testInfo.project;
  return typeof metadata === "object" &&
    metadata !== null &&
    "cpuRate" in metadata &&
    typeof metadata.cpuRate === "number"
    ? metadata.cpuRate
    : 1;
}

function widthOf(testInfo: TestInfo): number {
  return testInfo.project.use.viewport?.width ?? 1440;
}

/** A new context of the row's project, signed in as the seeds' reader, holding `preferences` as
 *  the page stores them (`features/shell/userPreference.ts`). */
function contextOf(browser: Browser, testInfo: TestInfo, preferences: Record<string, string> = {}) {
  return async () => {
    const context = await browser.newContext(testInfo.project.use);
    await signIn(context, SEED_READER);
    await context.addInitScript(
      (stored) => {
        for (const [key, value] of Object.entries(stored)) window.localStorage.setItem(key, value);
      },
      Object.fromEntries(
        Object.entries(preferences).map(([name, value]) => [
          `dispatch.${name}:${SEED_READER}`,
          value,
        ])
      )
    );
    return context;
  };
}

function report(reading: PageReading): void {
  const judged = judgeReading(reading, {
    held: PAGE_READ_BOUNDS_HELD.has(reading.view),
    timesAdvisory,
  });
  console.log(judged.line);
  expect
    .soft(judged.fails, `${judged.line} broke ${judged.broken.join(", ") || "no bound"}`)
    .toBe(false);
}

/** Each tab's own address, `/issues/<key>/<tab>` (`buildIssuePath`). */
function issueUrl(tab: IssueTab): string {
  return new URL(`/issues/${workload.key}/${tab}`, baseUrl).toString();
}

function planOf(browser: Browser, testInfo: TestInfo, tab: IssueTab): FirstLoadPlan {
  return {
    cpuRate: cpuRateOf(testInfo),
    kind: "issue",
    newContext: contextOf(browser, testInfo),
    placeholders: [
      [workload.key, "{key}"],
      [shape.project, "{project}"],
    ],
    url: issueUrl(tab),
    view: tab,
    width: widthOf(testInfo),
  };
}

/** A press on `tab`'s own control: its tab, or at 390 px the menu of the tabs where the tab is not
 *  in view. */
async function pressTab(page: Page, tab: IssueTab): Promise<void> {
  const control = page.getByRole("tab", { exact: true, name: TAB_NAMES[tab] });
  if (await control.isVisible()) {
    await control.click();
    return;
  }
  await page
    .getByRole("button", { name: /more tabs|tabs/i })
    .first()
    .click();
  await page.getByRole("menuitem", { exact: true, name: TAB_NAMES[tab] }).click();
}

/** Holds every answer whose path `held` matches `ms` before it lets it through. */
function holding(held: RegExp, ms: number) {
  return async (page: Page) => {
    await page.route(
      (url) => held.test(url.pathname),
      async (route) => {
        const { promise, resolve } = Promise.withResolvers<void>();
        setTimeout(resolve, ms);
        await promise;
        await route.continue();
      }
    );
  };
}

test("Row 1: each view's first load receives at most 2,000,000 bytes and draws its first screen within 2.5 s", async ({
  browser,
}, testInfo) => {
  test.setTimeout(3_600_000);
  const common = {
    cpuRate: cpuRateOf(testInfo),
    placeholders: [
      [workload.key, "{key}"],
      [shape.project, "{project}"],
    ] as const,
    width: widthOf(testInfo),
  };
  for (const tab of ISSUE_TABS) {
    const plan = planOf(browser, testInfo, tab);
    report(await readFirstLoad(plan, testInfo.outputDir));
    if (tab === "dashboard") continue;
    report(
      await readFirstLoad(
        {
          ...plan,
          press: (page) => pressTab(page, tab),
          url: issueUrl("dashboard"),
          view: `${tab}-press`,
        },
        testInfo.outputDir
      )
    );
  }
  // The label picker's opening press, from a settled Dashboard: its reads are the press's (at
  // most 100,000 bytes once `t-labels` owns it); it opens a popover and no panel.
  report(
    await readFirstLoad(
      {
        ...planOf(browser, testInfo, "dashboard"),
        drawsPanel: false,
        press: (page) =>
          page.getByRole("button", { exact: true, name: "Edit labels" }).first().click(),
        view: "label-picker",
      },
      testInfo.outputDir
    )
  );
  for (const lanes of [false, true]) {
    report(
      await readFirstLoad(
        {
          ...common,
          kind: "board",
          newContext: contextOf(browser, testInfo, {
            "project.board-lanes": lanes ? "shown" : "hidden",
            "project.issue-view": "board",
          }),
          url: new URL(`/projects/${shape.project}/issues`, baseUrl).toString(),
          view: lanes ? "board-lanes" : "board",
        },
        testInfo.outputDir
      )
    );
  }
});

test("Row 3: Dashboard and Conversation shift at most 0.1 with the typeface's file 3 s late", async ({
  browser,
}, testInfo) => {
  test.setTimeout(1_800_000);
  for (const tab of ["dashboard", "conversation"] as const) {
    report(
      await readFirstLoad(
        {
          ...planOf(browser, testInfo, tab),
          prepare: holding(/\.(woff2?|ttf|otf)$/, 3_000),
          view: `${tab}-font-late`,
        },
        testInfo.outputDir
      )
    );
  }
});

test("Row 4: a press on each tab during the load shows its result within 200 ms", async ({
  browser,
}, testInfo) => {
  test.setTimeout(3_600_000);
  for (const tab of ISSUE_TABS) {
    if (tab === "dashboard") continue;
    report(
      await readFirstLoad(
        {
          ...planOf(browser, testInfo, tab),
          press: (page) => pressTab(page, tab),
          pressDuringLoad: true,
          url: issueUrl("dashboard"),
          view: `${tab}-press-loading`,
        },
        testInfo.outputDir
      )
    );
  }
});

test("Row 7: an answer that comes 3 s late moves no drawn box on any tab", async ({
  browser,
}, testInfo) => {
  test.setTimeout(3_600_000);
  // The reads a tab draws below its first screen: each one's late answer is drawn into a page that
  // has drawn already.
  const late =
    /\/api\/v1\/(issues\/[^/]+\/(results|coverage|decisions|references|events|messages)|reference-targets)/;
  for (const tab of ISSUE_TABS) {
    report(
      await readFirstLoad(
        {
          ...planOf(browser, testInfo, tab),
          prepare: holding(late, 3_000),
          view: `${tab}-late-answer`,
        },
        testInfo.outputDir
      )
    );
  }
});
