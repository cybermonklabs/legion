/** @stack stub
 *  INFRA-6758 t-header-sidebar's measurements (plan PR 5 rows 1 to 5, 9, 10 and 12; Verification
 *  c-fixes rows 2, 4, 6, 32 and 34), read on today's issue page over one fixed answer: the head's
 *  status, title and pull request; a long title whole; the parent path cut and named whole; the
 *  sidebar beside the body, folded under the head or after the body by width; every property
 *  today's Details showed, reached where it stands now; the design audits on the head and the
 *  sidebar; Blocked by and Blocks with each issue's title; the Review group's Approve and Request
 *  changes in each approval state; and the head's "Waiting on you · N", which opens the
 *  Dashboard at the list it counts. There is one test for each pointer.
 *  Each runs against its recording (packages/dispatch/e2e/stub/README.md, "The stubbed layer");
 *  re-record after a change to the seed or to what the page reads:
 *  `bun run e2e:stub:record -- issue-header-sidebar.stub`. The rows that write stand in
 *  `issue-header-sidebar.e2e.ts`. */
import { expect, type Locator, type Page } from "@playwright/test";
import { expectDesignAudits } from "./design-audits";
import census from "./fixtures/header-details-census.json" with { type: "json" };
import {
  type HeaderSidebarScene,
  REVIEW_STATES,
  type ReviewState,
  seedHeaderSidebar,
} from "./header-sidebar-seed";
import { issueSidebar, issueSidebarFold, openIssueDetails } from "./issue-details";
import { settledState } from "./settled";
import { stubbed } from "./stub/stub-test";

const test = stubbed(seedHeaderSidebar);

const DESKTOP = [1440, 1024] as const;

function head(page: Page): Locator {
  return page.getByTestId("issue-header");
}

async function openAt(page: Page, path: string, width: number, height = 900): Promise<void> {
  await page.setViewportSize({ height, width });
  await page.goto(path);
  await expect(head(page).getByRole("heading", { level: 1 })).toBeVisible();
}

// Row 1 (c-fixes row 2 and row 4's head part): the head draws the status as its icon, whose
// name says it, the title in the design's type (20/28 px, weight 600), and the pull request as
// one link, its repository and number. Control: `main`'s title class.
async function expectHead(page: Page, scene: HeaderSidebarScene, width: number): Promise<void> {
  await openAt(page, `/issues/${scene.issue}`, width);
  const where = `the head at ${width} px`;
  await expect(head(page).getByRole("button", { name: /^Status / }), where).toBeVisible();
  const title = head(page).getByRole("heading", { level: 1, name: scene.title });
  const type = await title.evaluate((heading) => {
    const style = getComputedStyle(heading);
    return { size: style.fontSize, line: style.lineHeight, weight: style.fontWeight };
  });
  expect.soft(type, `${where}: the title's type`).toEqual({
    line: "28px",
    size: "20px",
    weight: "600",
  });
  const pull = page.locator("[data-header-pull-request]");
  await expect(pull, `${where}: one pull request`).toHaveCount(1);
  await expect(pull.locator(`a[href="${scene.pullRequest}"]`), where).toHaveCount(1);
  await expect(pull, where).toContainText("sjawhar/legion#1051");
}

// Row 2 (Review Focus 1): a title of 1,000 characters wraps whole at 1024 px: no word of it
// outside the head's box or cut, and the status, the pull request, Pin and "⋯" inside the window.
// Control: an ellipsis cut of the title.
async function expectLongTitle(page: Page, scene: HeaderSidebarScene): Promise<void> {
  await openAt(page, `/issues/${scene.long}`, 1024);
  const title = head(page).getByRole("heading", { level: 1 });
  await expect(title).toHaveText(scene.longTitle);
  const read = await title.evaluate((heading) => {
    const header = heading.closest("[data-testid='issue-header']");
    const box = heading.getBoundingClientRect();
    const outer = header?.getBoundingClientRect();
    const style = getComputedStyle(heading);
    return {
      clamped: style.webkitLineClamp !== "none" && style.webkitLineClamp !== "",
      cut:
        heading.scrollWidth > heading.clientWidth + 1 ||
        heading.scrollHeight > heading.clientHeight + 1,
      ellipsis: style.textOverflow === "ellipsis",
      inside:
        outer !== undefined &&
        box.left >= outer.left - 0.5 &&
        box.right <= outer.right + 0.5 &&
        box.bottom <= outer.bottom + 0.5,
    };
  });
  expect.soft(read, "a 1,000-character title wraps whole inside the head").toEqual({
    clamped: false,
    cut: false,
    ellipsis: false,
    inside: true,
  });
  for (const [name, control] of [
    ["the status", head(page).getByRole("button", { name: /^Status / })],
    ["the pull request", page.locator("[data-header-pull-request] a").first()],
    ["Pin", head(page).getByRole("button", { name: "Pin issue" })],
    ["the menu", head(page).getByRole("button", { name: "More" })],
  ] as const) {
    await expect(control, `${name} is drawn beside a long title`).toBeVisible();
    const inside = await control.evaluate((element) => {
      const box = element.getBoundingClientRect();
      return box.x >= 0 && box.right <= 1024;
    });
    expect.soft(inside, `${name} stands inside the window`).toBe(true);
  }
}

// Row 3: the parent path cuts a long parent title after it runs out of room, and its link names
// the parent whole, key and title. Control: let it wrap.
async function expectParentPath(page: Page, scene: HeaderSidebarScene): Promise<void> {
  await openAt(page, `/issues/${scene.issue}`, 1440);
  const parent = page.locator("[data-header-tree]").locator(`a[href="/issues/${scene.parent}"]`);
  await expect(parent).toHaveAttribute("title", `${scene.parent} ${scene.parentTitle}`);
  // The link is inline words; the box around it is what cuts the title on one line.
  const read = await parent.evaluate((link) => {
    const box = link.parentElement ?? link;
    const style = getComputedStyle(box);
    return {
      cut: box.scrollWidth > box.clientWidth,
      ellipsis: style.textOverflow === "ellipsis",
      lines: Math.round(box.getBoundingClientRect().height / Number.parseFloat(style.lineHeight)),
    };
  });
  expect.soft(read, "the parent's title is cut on one line").toEqual({
    cut: true,
    ellipsis: true,
    lines: 1,
  });
}

/** Shows or hides today's page's review margin, whichever it is not yet. */
async function setMargin(page: Page, state: "open" | "shut"): Promise<void> {
  const show = page.getByRole("button", { exact: true, name: "Show margin" });
  const hide = page.getByRole("button", { exact: true, name: "Hide margin" });
  const current = await settledState("review margin", [
    ["open", hide],
    ["shut", show],
  ]);
  if (current !== state) await (state === "open" ? show : hide).click();
  await expect(state === "open" ? hide : show).toBeVisible();
}

// Row 4: from 1280 px, with the review margin collapsed to its rail, the sidebar stands beside the
// body where the page's column is 60rem or more (1440 px here), folds under the head from 761 to
// 1279 px, and stands after the body at 760 px and below. With the margin a column it stands in
// that column (`expectSidebarInMargin`). Control: put `HeaderDetails` back.
async function expectSidebarPlace(
  page: Page,
  scene: HeaderSidebarScene,
  width: number
): Promise<void> {
  await openAt(page, `/issues/${scene.issue}`, width);
  if (width >= 1280) await setMargin(page, "shut");
  const sidebar = issueSidebar(page);
  await expect(sidebar).toBeAttached();
  // The body: the tab's panel the page shows, which the sidebar stands beside or after.
  const body = page.locator("[role='tabpanel']:not([hidden])").first();
  const fold = issueSidebarFold(page);
  if (width >= 1280) {
    // The page's own column, whose width decides the place (`useRoomBesideBody`), said with the
    // reading so a fold here names how much room the page left.
    const room = await page.evaluate(() => {
      const place = document.querySelector("[data-sidebar-fold], [data-issue-sidebar-slot]");
      return { column: place?.parentElement?.clientWidth ?? 0, window: window.innerWidth };
    });
    await expect(fold, `no fold beside the body (${JSON.stringify(room)})`).toHaveCount(0);
    const [side, column] = await Promise.all([sidebar.boundingBox(), body.boundingBox()]);
    expect(side !== null && column !== null && side.x >= column.x + column.width, "beside").toBe(
      true
    );
  } else if (width > 760) {
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await expect(sidebar).toBeHidden();
    const read = await page.evaluate(() => {
      const panel = document.querySelector<HTMLElement>("[role='tabpanel']:not([hidden])");
      const main = document.querySelector<HTMLElement>("main");
      const content =
        main === null
          ? 0
          : main.clientWidth -
            Number.parseFloat(getComputedStyle(main).paddingLeft) -
            Number.parseFloat(getComputedStyle(main).paddingRight);
      return {
        body: Math.round(panel?.getBoundingClientRect().width ?? 0),
        content: Math.round(content),
      };
    });
    expect
      .soft(read.body, `the body takes the content width at ${width} px (${JSON.stringify(read)})`)
      .toBe(read.content);
  } else {
    await expect(fold, "no fold at 760 px and below").toHaveCount(0);
    const [side, column] = await Promise.all([sidebar.boundingBox(), body.boundingBox()]);
    expect(side !== null && column !== null && side.y >= column.y + column.height, "after").toBe(
      true
    );
  }
}

// Row 4, the margin: at 1280x720 with the review margin a column, the sidebar stands in that column
// above Comments and Pinned (`[data-margin-sidebar]`; the accepted design at d49eae81, #6383's
// `IssuePage.tsx:325-350`), and the body keeps the page's column: no fold, and nothing beside the
// body. Control: `useMarginSidebarBox` returns null, and the sidebar stands beside the body.
async function expectSidebarInMargin(page: Page, scene: HeaderSidebarScene): Promise<void> {
  await openAt(page, `/issues/${scene.issue}`, 1280, 720);
  await setMargin(page, "open");
  const box = page.locator("[data-margin-sidebar]");
  await expect(
    box.locator("[data-issue-sidebar]"),
    "the sidebar stands in the margin"
  ).toBeVisible();
  await expect(issueSidebarFold(page), "no fold while the margin holds the sidebar").toHaveCount(0);
  const comments = page
    .getByRole("complementary", { name: "Review margin" })
    .getByRole("tab", { name: "Comments" });
  const [side, tab] = await Promise.all([box.boundingBox(), comments.boundingBox()]);
  expect(
    side !== null && tab !== null && side.y + side.height <= tab.y + 0.5,
    "the sidebar stands above Comments and Pinned"
  ).toBe(true);
  const body = await page.locator("[role='tabpanel']:not([hidden])").first().boundingBox();
  expect(
    body !== null && side !== null && body.x + body.width <= side.x + 0.5,
    "the body keeps the page's column, left of the margin"
  ).toBe(true);
}

/** Where each row of today's Details stands now: the sidebar's row of that label, the head's
 *  "⋯" menu (the agents following, the design's 11.1 row 9) or the page's foot (Referenced by,
 *  11.3). */
const CENSUS_PLACES: Readonly<Record<string, string>> = {
  advances: "Advances",
  components: "Components",
  "due-date": "Due date",
  links: "Links",
  "opened-by": "Opened by",
  parent: "Parent",
  "pull-requests": "Pull requests",
  "referenced-by": "the foot",
  repository: "Repository",
  route: "Messages go to",
  subscribers: "the head's menu",
};

// Row 5: every property Details showed at 5fd36169 (`e2e/fixtures/header-details-census.json`)
// still has a place and a control wherever Details drew one. Control: drop the Repository row.
async function expectCensusReached(page: Page, scene: HeaderSidebarScene): Promise<void> {
  await openAt(page, `/issues/${scene.issue}`, 1440);
  const sidebar = await openIssueDetails(page);
  for (const row of census) {
    const place = CENSUS_PLACES[row.id];
    expect.soft(place, `Details' ${row.label} has a place on today's page`).toBeDefined();
    if (place === undefined) continue;
    let reached: Locator;
    if (place === "the foot") {
      reached = page.locator("[data-issue-references]");
    } else if (place === "the head's menu") {
      await head(page).getByRole("button", { name: "More" }).click();
      reached = page.getByRole("button", { name: /^Agents following/ });
    } else {
      reached = sidebar.locator(`[data-sidebar-row="${place}"]`);
    }
    await expect.soft(reached, `Details' ${row.label} stands in ${place}`).toBeVisible();
    if (row.controls.length > 0) {
      const controls =
        place === "the head's menu" ? reached : reached.locator("a[href], button, input");
      expect
        .soft(await controls.count(), `Details' ${row.label} keeps a control in ${place}`)
        .toBeGreaterThan(0);
    }
    if (place === "the head's menu") await page.keyboard.press("Escape");
  }
}

// Row 9 (c-fixes row 6's head and sidebar parts): the head and the sidebar pass the design
// audits. Control: a 40 px head control.
async function expectAudits(page: Page, scene: HeaderSidebarScene, width: number): Promise<void> {
  await openAt(page, `/issues/${scene.issue}`, width);
  await openIssueDetails(page);
  await expectDesignAudits(
    page,
    "[data-testid='issue-header'], [data-issue-sidebar]",
    "today's head and sidebar"
  );
}

// Row 10, c-fixes row 32's reading: Blocked by and Blocks draw each issue as a link with its
// status, its key, its status word and its title whole, and Blocked by keeps one control that
// opens its editor. Control: each issue by its key alone; a second control takes the editor's
// control out. Its writes stand in `issue-header-sidebar.e2e.ts`.
async function expectBlockers(page: Page, scene: HeaderSidebarScene, width: number): Promise<void> {
  await openAt(page, `/issues/${scene.issue}`, width);
  const sidebar = await openIssueDetails(page);
  const lists = [
    ["Blocked by", scene.blockers, ["The first issue it waits on", "The second issue it waits on"]],
    ["Blocks", [scene.blocked], ["The issue that waits on it"]],
  ] as const;
  for (const [label, keys, titles] of lists) {
    const row = sidebar.locator(`[data-sidebar-row="${label}"]`);
    for (const [index, key] of keys.entries()) {
      // The link is a control of the one height, its status icon and key; its status word and
      // whole title follow it in the line as words, and its name holds them all.
      const link = row.locator(`a[href="/issues/${key}"]`);
      const line = link.locator("xpath=..");
      await expect.soft(link, `${label} at ${width} px links ${key}`).toBeVisible();
      await expect
        .soft(line, `${label} at ${width} px: ${key} with its title whole`)
        .toContainText(titles[index] ?? "");
      await expect
        .soft(line, `${label} at ${width} px: ${key}'s status word`)
        .toContainText(/Backlog|Todo|Triage/);
      await expect
        .soft(link, `${label} at ${width} px: ${key}'s link names the issue whole`)
        .toHaveAccessibleName(new RegExp(`^${key} (Backlog|Todo|Triage) ${titles[index] ?? ""}$`));
    }
  }
  await expect(
    sidebar.locator('[data-sidebar-row="Blocked by"]').getByRole("button", {
      name: `Edit issues ${scene.issue} waits on`,
    }),
    `Blocked by at ${width} px keeps the control that opens its editor`
  ).toHaveCount(1);
}

/** What the Review group draws for each state: its two actions, and whether a chip names it. */
const REVIEW_DRAWS: Readonly<
  Record<ReviewState, { approve: number; changes: number; chip: RegExp | null }>
> = {
  "asks the reader": { approve: 1, changes: 1, chip: /Awaiting/ },
  "asks another person": { approve: 1, changes: 1, chip: /Awaiting/ },
  stale: { approve: 1, changes: 1, chip: /changed|Stale/i },
  "changes requested": { approve: 1, changes: 1, chip: /Changes requested/ },
  approved: { approve: 0, changes: 1, chip: /Approved/ },
  "draft, a request open on another document": { approve: 0, changes: 0, chip: null },
  "draft, no request": { approve: 0, changes: 0, chip: null },
};

// Row 10, c-fixes row 34: the Review group keeps today's Approve and Request changes in each
// approval state, and its chip names the state. Control: show them only while the approval is
// awaiting or stale.
async function expectReview(page: Page, scene: HeaderSidebarScene, width: number): Promise<void> {
  for (const state of REVIEW_STATES) {
    await openAt(page, `/issues/${scene.reviews[state]}`, width);
    const sidebar = await openIssueDetails(page);
    const review = sidebar.getByTestId("issue-review");
    await expect(review.locator("[data-approval-loading]")).toHaveCount(0);
    const want = REVIEW_DRAWS[state];
    const where = `the Review group at ${width} px, ${state}`;
    // A stale approval's Approve names the version it approves, "Approve v2" (`ApprovalChip`).
    await expect
      .soft(review.getByRole("button", { name: /^Approve( v\d+)?$/ }), where)
      .toHaveCount(want.approve);
    await expect
      .soft(review.getByRole("button", { exact: true, name: "Request changes" }), where)
      .toHaveCount(want.changes);
    if (want.chip !== null)
      await expect.soft(review, `${where}: its chip`).toContainText(want.chip);
  }
}

// Row 12 (plan v144): a press on the head's "Waiting on you · N" opens the issue's Dashboard with
// its list of what waits on the reader in view, and N is that list's count (`useWaitingItems`), 2
// on this issue, where its open questions that wait on a person count 1. Controls: plain words,
// and the row fails on the press; N counted from those questions, and the row fails on N.
async function expectWaitingPress(
  page: Page,
  scene: HeaderSidebarScene,
  width: number
): Promise<void> {
  // The issue overview owns the full count; an explicit Spec visit does not start those reads.
  await openAt(page, `/issues/${scene.issue}`, width);
  const waiting = head(page).getByRole("link", { name: /^Waiting on you · \d+$/ });
  await expect(waiting, `Waiting on you at ${width} px is a link`).toBeVisible();
  await expect(waiting).toHaveText("Waiting on you · 2");
  await waiting.click();
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.issue}/dashboard$`));
  const list = page.getByRole("region", { name: "Waiting on you" });
  await expect(list.getByTestId("dashboard-waiting-count")).toHaveText("2");
  await expect(list, `the list at ${width} px is in view after the press`).toBeInViewport();
}

test("today's head and sidebar draw, place, keep and audit every property at 1440 and 1024 px, and Waiting on you opens the list it counts", async ({
  page,
  scene,
}) => {
  test.setTimeout(240_000);
  await test.step("row 1: the head draws status, title and pull request", async () => {
    for (const width of DESKTOP) await expectHead(page, scene, width);
  });
  await test.step("row 2: a long title wraps whole and keeps status and pull request", () =>
    expectLongTitle(page, scene));
  await test.step("row 3: the parent path cuts a long parent title and names it whole", () =>
    expectParentPath(page, scene));
  await test.step("row 4: the sidebar stands beside, folded or after by width", async () => {
    for (const width of DESKTOP) await expectSidebarPlace(page, scene, width);
  });
  await test.step("row 4: at 1280x720 the sidebar stands in the margin's column above Comments", () =>
    expectSidebarInMargin(page, scene));
  await test.step("row 5: every property Details showed is reachable", () =>
    expectCensusReached(page, scene));
  await test.step("row 9: the head and sidebar pass the design audits", async () => {
    for (const width of DESKTOP) await expectAudits(page, scene, width);
  });
  await test.step("row 10: c-fixes row 32, Blocked by and Blocks with titles and the editor", async () => {
    for (const width of DESKTOP) await expectBlockers(page, scene, width);
  });
  await test.step("row 10: c-fixes row 34, the Review group's actions in each state", () =>
    expectReview(page, scene, 1440));
  await test.step("row 12: Waiting on you opens the Dashboard at the list it counts", () =>
    expectWaitingPress(page, scene, 1440));
});

test("today's head and sidebar draw, place and audit every property with a finger at 390 px, and Waiting on you opens the list in view @phone @phone-only", async ({
  page,
  scene,
}) => {
  test.setTimeout(180_000);
  await test.step("row 1: the head draws status, title and pull request", () =>
    expectHead(page, scene, 390));
  await test.step("row 4: the sidebar stands after the body", () =>
    expectSidebarPlace(page, scene, 390));
  await test.step("row 9: the head and sidebar pass the design audits", () =>
    expectAudits(page, scene, 390));
  await test.step("row 10: c-fixes row 32, Blocked by and Blocks with titles and the editor", () =>
    expectBlockers(page, scene, 390));
  await test.step("row 10: c-fixes row 34, the Review group's actions in each state", () =>
    expectReview(page, scene, 390));
  await test.step("row 12: Waiting on you opens the Dashboard with the list in view", () =>
    expectWaitingPress(page, scene, 390));
});
