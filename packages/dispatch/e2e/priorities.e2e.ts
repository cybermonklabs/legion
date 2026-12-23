/** The priority, read and written in a browser against the real stack: the list page and its two
 *  fault lists, a priority's own page and its margin, the line an issue's header carries, and the
 *  rail's count. Five checks of dispatch://INFRA-2947 are this one file - the page's order, the
 *  writes a person makes, the margin, the issue's line and the two absences - so a row that fails
 *  fails all five, and each row below is one of their sentences.
 *
 *  The pages' own components are read by `web/src/features/priorities/*.test.tsx`; what is here is
 *  what only a browser against a server can say: that a write lands in the store and comes back
 *  after a reload, that a count moves with no reload at all, and that two pages agree about one
 *  relation.
 *
 *  @stack real every row reads what the server decides about a priority: the two faults are its own
 *  queries over statuses and the `advances` tuples, a priority a child inherits is its walk down
 *  the parent chain, each write is read back out of the store after a reload, the margin is the
 *  history the server answers, the rail's count falls under an open page with no reload, and
 *  another person's write of a priority reaches that open page as the server's event
 */
import { readFileSync } from "node:fs";

import { PRIORITY_ID_MAX } from "@legion/contracts";
import { devices } from "@playwright/test";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";

import {
  claimIssue,
  createIssue,
  createPriority,
  createProject,
  dashboardOrigin,
  endPriority,
  getIssue,
  getPriorityHistory,
  listPriorities,
  patchIssue,
  patchPriority,
} from "./api";
import { actionBar, expectParagraphReadings, placeCaretAtEnd, placeCaretIn } from "./editor";
import { barAction, controlRow } from "./filters";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { issueDetailsRow, openIssueDetails } from "./issue-details";
import { onBody } from "./keyboard-issue";
import { pendingWrites } from "./keyed-writes";
import { pauseClock } from "./page-clock";
import { spendPageClock } from "./round-trips";
import { settledValue } from "./settled";
import { expectControlSizes, readBar } from "./table-controls";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { asUser } from "./users";

const PRIORITIES_PATH = "/priorities";

interface IdCase {
  readonly title: string;
  readonly id: string;
}

const idFixture: { readonly cases: readonly IdCase[] } = JSON.parse(
  readFileSync(new URL("../../contracts/fixtures/priority-ids.json", import.meta.url), "utf8")
);

const HASHED_ID = /^priority-[0-9a-f]{12}$/;

const LONG_CASE = idFixture.cases
  .filter((one) => !HASHED_ID.test(one.id))
  .reduce((longest, one) => (one.title.length > longest.title.length ? one : longest));

const NO_PRIORITY_TABLE = "Active under no priority table";
const BACKLOG_TABLE = "Priority work in backlog or icebox table";

const NONE_LIVE =
  "No priority is live now, so the list is empty. Write one, then say which work advances it.";

const FAULT_COLUMNS = ["Key", "Title", "Status", "Claimed by", "Updated", "Project"] as const;
const BACKLOG_COLUMNS = ["Advances", "Moved there"] as const;
const HIDDEN_COLUMNS = [
  "Priority",
  "Queue",
  "Epic",
  "Assignee",
  "Created by",
  "Labels",
  "Open asks",
  "Created",
  "Advances",
] as const;

interface Seeded {
  readonly ids: readonly [string, string, string];
  readonly titles: readonly [string, string, string];
  readonly description: string;
  readonly rollout: string;
  readonly smoke: string;
  readonly queue: string;
  readonly ledger: string;
  readonly cutover: string;
  readonly child: string;
  readonly archive: string;
  readonly clock: string;
  readonly lease: string;
}

const FIRST_DESCRIPTION =
  "Every machine of the fleet runs the daemon, or the rollout is not done.\n\n" +
  "The work under this priority is the rollout itself, the smoke suite that proves a machine " +
  "took the build, and the roll-back a machine that refused it needs.\n\n" +
  "It is finished when no machine is left on the old build and nothing is waiting on one.";

const NESTED = `${"*a ".repeat(4_000)}b${" c*".repeat(4_000)}`;

const BREAK_BEFORE_HTML = fixture("hard-break-before-inline-html-then-a-paragraph");

function aroundBreak(paragraph: Locator): Promise<readonly string[] | null> {
  return paragraph.evaluate((drawn) => {
    const nodes = [...drawn.childNodes];
    const at = nodes.findIndex(
      (node) => node instanceof HTMLBRElement && node.dataset.type === "hardbreak"
    );
    if (at < 0) return null;
    const text = (some: readonly ChildNode[]) => some.map((node) => node.textContent).join("");
    return [text(nodes.slice(0, at)), text(nodes.slice(at + 1))];
  });
}

async function seedPriorities(): Promise<Seeded> {
  await Promise.all([
    createProject({ key: "CORE", name: "Core" }),
    createProject({ key: "OPS", name: "Ops" }),
    createProject({ key: "WEB", name: "Web" }),
  ]);

  const first = await createPriority({
    description: FIRST_DESCRIPTION,
    owner: "alice",
    title: "Ship the daemon everywhere",
  });
  const second = await createPriority({ owner: "bob", title: "Cut the review queue" });
  const third = await createPriority({ owner: "alice", title: "Retire the old ledger" });

  const rollout = await createIssue({ project: "CORE", title: "Daemon rollout to the fleet" });
  const smoke = await createIssue({ project: "CORE", title: "Daemon smoke suite" });
  const queue = await createIssue({ project: "OPS", title: "Review queue triage" });
  const ledger = await createIssue({ project: "WEB", title: "Ledger read path" });
  const cutover = await createIssue({ project: "WEB", title: "Ledger cut-over" });
  const child = await createIssue({
    parent: cutover.key,
    project: "WEB",
    title: "Ledger client migration",
  });
  const archive = await createIssue({ project: "WEB", title: "Ledger archive" });
  const clock = await createIssue({ project: "CORE", title: "Audit the clock" });
  const lease = await createIssue({ project: "CORE", title: "Lease handover" });
  const mirror = await createIssue({ project: "OPS", title: "Mirror retries" });
  const sweep = await createIssue({ project: "WEB", title: "Phone layout sweep" });

  await Promise.all([
    patchIssue(rollout.key, { advances: [first.id], status: "in_progress" }),
    patchIssue(smoke.key, { advances: [first.id], status: "todo" }),
    patchIssue(queue.key, { advances: [second.id], status: "testing" }),
    patchIssue(ledger.key, { advances: [third.id], status: "needs_review" }),
    patchIssue(cutover.key, { advances: [third.id], status: "todo" }),
    patchIssue(child.key, { status: "backlog" }),
    patchIssue(archive.key, { advances: [third.id], status: "backlog" }),
    patchIssue(clock.key, { status: "in_progress" }),
    patchIssue(lease.key, { status: "retro" }),
    patchIssue(mirror.key, { status: "testing" }),
    patchIssue(sweep.key, { status: "needs_review" }),
  ]);
  await claimIssue(clock.key, { as: "user", login: "alice" });

  return {
    archive: archive.key,
    child: child.key,
    clock: clock.key,
    cutover: cutover.key,
    description: FIRST_DESCRIPTION,
    ids: [first.id, second.id, third.id],
    ledger: ledger.key,
    lease: lease.key,
    queue: queue.key,
    rollout: rollout.key,
    smoke: smoke.key,
    titles: [first.title, second.title, third.title],
  };
}

async function priorityPage(page: Page): Promise<void> {
  await page.setViewportSize(WIDE);
}

const WIDE = { height: 900, width: 1440 } as const;

const PHONE = { height: 844, width: 390 } as const;

const DESKTOP = { height: 800, width: 1280 } as const;

const BACKLOG_ADVANCES_CAP = 180;

const section = (page: Page, label: string): Locator =>
  page.locator(`section[aria-label="${label}"]`);

const titleHeading = (page: Page): Locator =>
  page.getByTestId("priority-header").getByRole("heading", { level: 1 });

async function openTitle(page: Page): Promise<Locator> {
  await titleHeading(page).click();
  return page.getByRole("textbox", { name: "Title" });
}

async function topOf(locator: Locator): Promise<number> {
  await expect(locator).toBeVisible();
  // The wait above drew the section, and a drawn element has a box, so the box is there.
  const box = await locator.boundingBox();
  if (box === null) throw new Error("the section this row reads is not on the page");
  return box.y;
}

const TABS = {
  order: /^Priorities \d+$/,
  none: /^Active under no priority \d+$/,
  backlog: /^Priority work in backlog or icebox \d+$/,
} as const;

async function chooseTab(page: Page, tab: keyof typeof TABS): Promise<void> {
  const control = page.getByRole("tab", { name: TABS[tab] });
  await control.click();
  await expect(control).toHaveAttribute("aria-selected", "true");
  await expect(page).toHaveURL(
    (url) =>
      url.searchParams.get("tab") === tab || (tab === "order" && !url.searchParams.has("tab"))
  );
}

function pagerBelowWindow(page: Page): Promise<number> {
  return page
    .locator('[data-testid$="-table-pager"]')
    .evaluate((pager) => pager.getBoundingClientRect().bottom - window.innerHeight);
}

function tablesOverflow(page: Page): Promise<Record<string, number>> {
  return page.locator("table").evaluateAll((tables) =>
    Object.fromEntries(
      tables.map((table) => {
        const box = table.closest('[data-testid$="-table-scroll"]');
        if (box === null) throw new Error("a table on the page stands in no scroll box");
        return [table.getAttribute("aria-label") ?? "", box.scrollWidth - box.clientWidth];
      })
    )
  );
}

function documentOverflow(page: Page): Promise<number> {
  return page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
}

function cutHeaders(table: Locator): Promise<string[]> {
  return table
    .locator('thead th button[title^="Sort"]')
    .evaluateAll((buttons) =>
      buttons
        .filter((button) =>
          [button, ...button.querySelectorAll("*")].some(
            (part) => part.scrollWidth > part.clientWidth
          )
        )
        .map((button) => button.textContent ?? "")
    );
}

function textRight(locator: Locator): Promise<number> {
  return locator.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    return range.getBoundingClientRect().right;
  });
}

async function expectNoForecast(page: Page): Promise<void> {
  const future = await page
    .locator("time[datetime]")
    .evaluateAll(
      (nodes, now) =>
        nodes
          .map((node) => node.getAttribute("datetime") ?? "")
          .filter((at) => Date.parse(at) > now),
      Date.now()
    );
  expect(future).toEqual([]);
  const drawn = await page.locator("body").innerText();
  expect(drawn).not.toMatch(/\bin \d+ (second|minute|hour|day|week|month|year)s?\b/);
  expect(drawn).not.toMatch(/\d\s?%/);
  expect(drawn).not.toMatch(/\b(on track|at risk|off track|behind schedule|ahead of schedule)\b/i);
}

function rowNames(scope: Locator): Promise<string[]> {
  return scope
    .locator("tr[data-issue-row], tr[data-priority-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("aria-label") ?? ""));
}

async function expectRowNames(scope: Locator, names: readonly string[]): Promise<void> {
  await expect.poll(async () => (await rowNames(scope)).sort()).toEqual([...names].sort());
}

async function expectRowOrder(scope: Locator, names: readonly string[]): Promise<void> {
  await expect.poll(() => rowNames(scope)).toEqual([...names]);
}

async function columnIndex(table: Locator, header: string): Promise<number> {
  const headers = await table.getByRole("columnheader").allTextContents();
  const at = headers.findIndex((text) => text.trim().startsWith(header));
  if (at === -1) throw new Error(`the table draws no ${header} column`);
  return at;
}

async function cellUnder(table: Locator, row: Locator, header: string): Promise<Locator> {
  return row.getByRole("cell").nth(await columnIndex(table, header));
}

async function columnTexts(table: Locator, header: string): Promise<string[]> {
  const at = await columnIndex(table, header);
  return table
    .locator("tr[data-issue-row], tr[data-priority-row]")
    .evaluateAll(
      (rows, index) =>
        rows.map((row) => row.querySelectorAll("td")[index]?.textContent?.trim() ?? ""),
      at
    );
}

async function expectColumns(
  table: Locator,
  shown: readonly string[],
  hidden: readonly string[]
): Promise<void> {
  const headers = (await table.getByRole("columnheader").allTextContents()).map((text) =>
    text.trim()
  );
  for (const name of shown)
    expect(
      headers.some((text) => text.startsWith(name)),
      name
    ).toBe(true);
  for (const name of hidden)
    expect(
      headers.some((text) => text.startsWith(name)),
      name
    ).toBe(false);
}

async function chooseTabAndReload(page: Page, tab: "none" | "backlog"): Promise<void> {
  await chooseTab(page, tab);
  await page.reload();
  await expect(page).toHaveURL(new RegExp(`[?&]tab=${tab}(&|$)`));
  await expect(page.getByRole("tab", { name: TABS[tab] })).toHaveAttribute("aria-selected", "true");
}

const railEntry = (page: Page): Locator => page.getByRole("link", { name: /^Priorities/ });

const chipsLine = (page: Page): Locator =>
  issueDetailsRow(page, "advances").getByTestId("issue-advances");

// SLOW(>=2s): three projects, three priorities and ten issues, then the whole page read cell by
test("the priorities page opens on the order, and each fault list is a tab of its own", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(PRIORITIES_PATH);
    const main = page.getByTestId("main-content");

    await expect(main.getByRole("heading", { level: 1, name: "Priorities" })).toBeVisible();
    await expect(main.getByRole("heading")).toHaveCount(1);
    await expect(page.locator("h1 + p")).toHaveCount(0);
    await expect(main.getByText(/read now|their owner drags/)).toHaveCount(0);
    const tabs = page.getByRole("tab");
    await expect(tabs).toHaveCount(3);
    await expect(tabs.nth(0)).toHaveAccessibleName(TABS.order);
    await expect(tabs.nth(1)).toHaveAccessibleName(TABS.none);
    await expect(tabs.nth(2)).toHaveAccessibleName(TABS.backlog);
    await expect(page.getByRole("tab", { name: TABS.order })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const priorities = section(page, "Priorities");
    const prioritiesTable = page.getByRole("table", { exact: true, name: "Priorities table" });
    await expect(prioritiesTable).toBeVisible();
    await expect(page.getByRole("table")).toHaveCount(1);

    await expectRowOrder(priorities, [
      `#1 ${seed.titles[0]}`,
      `#2 ${seed.titles[1]}`,
      `#3 ${seed.titles[2]}`,
    ]);
    const rows = [
      { counts: ["1", "1", "0"], owner: "alice" },
      { counts: ["1", "0", "0"], owner: "bob" },
      { counts: ["1", "1", "2"], owner: "alice" },
    ];
    for (const [place, { counts, owner }] of rows.entries()) {
      const row = priorities.getByRole("row", {
        exact: true,
        name: `#${place + 1} ${seed.titles[place]}`,
      });
      await expect(
        row.getByRole("link", { exact: true, name: seed.titles[place] })
      ).toHaveAttribute("href", `/priorities/${seed.ids[place]}`);
      const cell = (header: string) => cellUnder(prioritiesTable, row, header);
      await expect(await cell("Owner")).toHaveText(owner);
      await expect(await cell("Active")).toHaveText(counts[0] ?? "");
      await expect(await cell("Triage, Todo")).toHaveText(counts[1] ?? "");
      await expect(await cell("Backlog, icebox")).toHaveText(counts[2] ?? "");
      await expect((await cell("Newest event")).locator("time")).toHaveCount(1);
    }
    const firstRow = priorities.getByRole("row", { name: `#1 ${seed.titles[0]}` });
    await expect(firstRow).toContainText(
      "Every machine of the fleet runs the daemon, or the rollout is not done."
    );
    await expect
      .poll(() =>
        firstRow.getByText(/^Every machine of the fleet/).evaluate((excerpt) => {
          const style = getComputedStyle(excerpt);
          const lines =
            excerpt.getBoundingClientRect().height / Number.parseFloat(style.lineHeight);
          return {
            atMostTwoLines: Math.round(lines) <= 2,
            clamp: style.webkitLineClamp,
            holdsMore: excerpt.scrollHeight > excerpt.clientHeight,
          };
        })
      )
      .toEqual({ atMostTwoLines: true, clamp: "2", holdsMore: true });

    await expect.poll(() => tablesOverflow(page)).toEqual({ "Priorities table": 0 });
    await expect.poll(() => documentOverflow(page)).toBeLessThanOrEqual(0);
    await expect.poll(() => pagerBelowWindow(page)).toBeLessThanOrEqual(0);

    await priorities.getByRole("button", { exact: true, name: "View" }).click();
    await expect(
      page
        .getByRole("dialog", { name: "View" })
        .getByRole("group", { exact: true, name: "Group by" })
    ).toBeVisible();
    await page.keyboard.press("Escape");

    const closed = prioritiesTable.getByRole("columnheader", { name: /^Closed, 7 days/ });
    await expect(closed).toHaveCount(0);
    await priorities.getByRole("button", { exact: true, name: "Columns" }).click();
    await page
      .getByRole("dialog", { name: "Columns" })
      .getByRole("checkbox", { name: "Closed, 7 days" })
      .check();
    await expect(closed).toBeVisible();
    await page.keyboard.press("Escape");
    // Each column reads in at most 16 characters (INFRA-3221, R13): the counts read "Active",
    // "Triage, Todo" and "Backlog, icebox".
    // Each header's words are its text less its filter control's word ("Filter") and its sort
    // arrow.
    const headers = (await prioritiesTable.locator("thead th").allTextContents())
      .map((text) =>
        text
          .replace(/Filter$/, "")
          .replace(/[▲▼]/g, "")
          .trim()
      )
      .filter((text) => text !== "");
    expect(headers).toEqual(expect.arrayContaining(["Active", "Triage, Todo", "Backlog, icebox"]));
    for (const header of headers) expect(header.length, header).toBeLessThanOrEqual(16);

    expect(await cutHeaders(prioritiesTable)).toEqual([]);
    for (const header of ["Active", "Triage, Todo", "Backlog, icebox", "Closed, 7 days"]) {
      const column = prioritiesTable.getByRole("columnheader", { name: new RegExp(`^${header}`) });
      await expect(column.getByRole("button", { name: /^Filter/ })).toHaveCount(0);
      const words = await textRight(column.locator('button[title^="Sort"]'));
      const count = await textRight(
        (await cellUnder(prioritiesTable, firstRow, header)).locator("span")
      );
      expect(Math.abs(words - count), header).toBeLessThan(1);
    }

    await expect
      .poll(() =>
        page.getByTestId("priorities-table-scroll").evaluate((box) => {
          const last = [...box.querySelectorAll("tr[data-priority-row]")].at(-1);
          if (last === undefined) return Number.NaN;
          return box.getBoundingClientRect().bottom - last.getBoundingClientRect().bottom;
        })
      )
      .toBeLessThanOrEqual(2);

    await page.setViewportSize(DESKTOP);
    await expect.poll(() => tablesOverflow(page)).toEqual({ "Priorities table": 0 });
    expect(await cutHeaders(prioritiesTable)).toEqual([]);
    expect(
      await firstRow
        .getByTitle("Every machine of the fleet runs the daemon, or the rollout is not done.")
        .evaluate((line) => ({
          cut: line.scrollWidth > line.clientWidth,
          overflow: getComputedStyle(line).textOverflow,
        }))
    ).toEqual({ cut: false, overflow: "clip" });
    await priorityPage(page);

    await priorities.getByRole("button", { name: `Open #1 ${seed.titles[0]}` }).click();
    const description = page.getByRole("textbox", { exact: true, name: "Description of #1" });
    for (const paragraph of seed.description.split("\n\n"))
      await expect(description).toContainText(paragraph);
    await expect(description.locator("p")).toHaveCount(3);
    await priorities.getByRole("button", { name: `Close #1 ${seed.titles[0]}` }).click();

    await chooseTabAndReload(page, "none");
    const unplaced = section(page, "Active under no priority");
    await expect(page.getByRole("tab", { name: "Active under no priority 4" })).toBeVisible();
    await expect(main.getByText(/advance no priority|\d+ issues? · /)).toHaveCount(0);
    await expect(prioritiesTable).toHaveCount(0);
    const unplacedTable = page
      .getByTestId("issues-table-scroll")
      .getByRole("table", { exact: true, name: NO_PRIORITY_TABLE });
    await expect(page.getByRole("table")).toHaveCount(1);
    await expect(unplaced.getByRole("table")).toHaveAccessibleName(NO_PRIORITY_TABLE);

    const clockRow = unplacedTable.getByRole("row", {
      exact: true,
      name: `${seed.clock} Audit the clock`,
    });
    await expect(clockRow).toBeVisible();
    await expect
      .poll(async () => (await columnTexts(unplacedTable, "Status")).sort())
      .toEqual(["In progress", "Needs review", "Retro", "Testing"]);
    await expectColumns(unplacedTable, FAULT_COLUMNS, [...BACKLOG_COLUMNS, ...HIDDEN_COLUMNS]);
    await expect.poll(() => tablesOverflow(page)).toEqual({ [NO_PRIORITY_TABLE]: 0 });
    await expect.poll(() => documentOverflow(page)).toBeLessThanOrEqual(0);
    await expect.poll(() => pagerBelowWindow(page)).toBeLessThanOrEqual(0);
    await page.setViewportSize(DESKTOP);
    await expect.poll(() => tablesOverflow(page)).toEqual({ [NO_PRIORITY_TABLE]: 0 });
    await priorityPage(page);
    const statusAt = await columnIndex(unplacedTable, "Status");
    expect(
      await unplacedTable.locator("tr[data-issue-row]").evaluateAll(
        (rows, at) =>
          rows.flatMap((row) => {
            const cell = row.querySelectorAll("td")[at];
            const pill = cell?.firstElementChild;
            if (cell === undefined || pill === null || pill === undefined) return ["no pill"];
            const cut =
              pill.scrollWidth > pill.clientWidth ||
              cell.scrollWidth > cell.clientWidth ||
              pill.getBoundingClientRect().right > cell.getBoundingClientRect().right;
            return cut ? [pill.textContent ?? ""] : [];
          }),
        statusAt
      )
    ).toEqual([]);
    const clockCell = (header: string) => cellUnder(unplacedTable, clockRow, header);
    await expect((await clockCell("Key")).getByRole("link")).toHaveText(seed.clock);
    await expect(
      (await clockCell("Title")).getByRole("link", {
        exact: true,
        name: `${seed.clock} Audit the clock`,
      })
    ).toHaveText("Audit the clock");
    await expect(await clockCell("Status")).toHaveText("In progress");
    await expect(await clockCell("Project")).toHaveText("CORE");
    await expect((await clockCell("Claimed by")).getByTestId("issue-claim")).toContainText("alice");
    await expect((await clockCell("Updated")).locator("time")).toHaveCount(1);
    await (await clockCell("Key")).getByRole("link").click();
    await expect(page).toHaveURL(`/issues/${seed.clock}`);
    await page.goBack();
    await expect(page).toHaveURL(/[?&]tab=none(&|$)/);
    await expect(clockRow).toBeVisible();

    await chooseTabAndReload(page, "backlog");
    const backlog = section(page, "Priority work in backlog or icebox");
    await expect(
      page.getByRole("tab", { name: "Priority work in backlog or icebox 1" })
    ).toBeVisible();
    await expect(main.getByText(/backlog or the icebox|\d+ issues? · /)).toHaveCount(0);
    const backlogTable = page
      .getByTestId("issues-table-scroll")
      .getByRole("table", { exact: true, name: BACKLOG_TABLE });
    await expect(backlog.getByRole("table")).toHaveAccessibleName(BACKLOG_TABLE);
    await expect(page.getByRole("table")).toHaveCount(1);
    await expectRowOrder(backlogTable, [`${seed.archive} Ledger archive`]);
    await expectColumns(
      backlogTable,
      [...FAULT_COLUMNS.filter((name) => name !== "Updated"), ...BACKLOG_COLUMNS],
      [...HIDDEN_COLUMNS.filter((name) => name !== "Advances"), "Updated", "Reason"]
    );
    await expect.poll(() => tablesOverflow(page)).toEqual({ [BACKLOG_TABLE]: 0 });
    await expect.poll(() => documentOverflow(page)).toBeLessThanOrEqual(0);
    await page.setViewportSize(DESKTOP);
    await expect.poll(() => tablesOverflow(page)).toEqual({ [BACKLOG_TABLE]: 0 });
    expect(
      await backlogTable
        .getByRole("columnheader", { exact: true, name: "Advances" })
        .evaluate((header) => header.getBoundingClientRect().width)
    ).toBeLessThanOrEqual(BACKLOG_ADVANCES_CAP);
    await priorityPage(page);
    const childRow = backlogTable.getByRole("row", {
      exact: true,
      name: `${seed.archive} Ledger archive`,
    });
    const childCell = (header: string) => cellUnder(backlogTable, childRow, header);
    await expect((await childCell("Key")).getByRole("link")).toHaveAttribute(
      "href",
      `/issues/${seed.archive}`
    );
    await expect(await childCell("Project")).toHaveText("WEB");
    await expect(await childCell("Status")).toHaveText("Backlog");
    await expect(await childCell("Claimed by")).toHaveText("");
    await backlog.getByRole("button", { name: "Columns" }).click();
    await expect(
      page.getByRole("dialog", { name: "Columns" }).getByRole("checkbox", { name: "Updated" })
    ).not.toBeChecked();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: "Columns" })).toHaveCount(0);
    const moved = await childCell("Moved there");
    await expect(moved.locator("time")).toHaveCount(1);
    await expect(moved).toContainText("alice");
    const advancesCell = await childCell("Advances");
    const advances = advancesCell.getByRole("link");
    await expect(advances.locator("span").first()).toHaveText("#3");
    await expect(advances).toHaveAccessibleName(`#3 ${seed.titles[2]}`);
    await expect(advances).toHaveAttribute("title", seed.titles[2]);
    await expect(advances).toHaveAttribute("href", `/priorities/${seed.ids[2]}`);
    const drawnTitle = advancesCell.getByText(seed.titles[2], { exact: true });
    await expect(drawnTitle).toBeVisible();
    expect(
      await drawnTitle.evaluate((title) => {
        const style = getComputedStyle(title);
        const box = title.getBoundingClientRect();
        const cell = title.closest("td")?.getBoundingClientRect();
        return {
          clamp: style.webkitLineClamp,
          cut: title.scrollWidth > title.clientWidth || title.scrollHeight > title.clientHeight,
          inside: cell !== undefined && box.right <= cell.right && box.bottom <= cell.bottom,
          overflow: style.textOverflow,
          wrap: style.whiteSpace,
        };
      })
    ).toEqual({ clamp: "none", cut: false, inside: true, overflow: "clip", wrap: "normal" });

    await page.setViewportSize(PHONE);
    for (const tab of ["order", "none", "backlog"] as const) {
      await chooseTab(page, tab);
      await expect(page.getByRole("table")).toHaveCount(1);
      await expect(page.getByRole("table")).toBeVisible();
      await expect.poll(() => documentOverflow(page)).toBeLessThanOrEqual(0);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): fifty-one issues written and moved into flight, and the tab's two pages read.
test("a fault tab of more than one page counts every row, keeps its status strip, and pages to the last", async ({
  browser,
}) => {
  await createProject({ key: "BULK", name: "Bulk" });
  const keys = await Promise.all(
    Array.from({ length: 51 }, async (_, at) => {
      const created = await createIssue({ project: "BULK", title: `Active issue ${at + 1}` });
      await patchIssue(created.key, { status: "in_progress" });
      return created.key;
    })
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(`${PRIORITIES_PATH}?tab=none`);
    await expect(page.getByRole("tab", { name: "Active under no priority 51" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const unplaced = section(page, "Active under no priority");
    await expect(unplaced.getByRole("group", { name: "Issues by status" })).toBeVisible();
    const table = page.getByRole("table", { exact: true, name: NO_PRIORITY_TABLE });
    await expect(table.locator("tr[data-issue-row]").first()).toBeVisible();
    const pager = page.getByTestId("issues-table-pager");
    await expect(pager).toContainText("51");
    await pager.getByRole("button", { name: "Next ›" }).click();
    await expect
      .poll(async () =>
        (await rowNames(table)).map((name) => keys.includes(name.split(" ", 1).join("")))
      )
      .toEqual([true]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): twenty priorities written one after another, and the box scrolled.
test("more priorities than the window holds scroll inside the table, under a header that stays", async ({
  browser,
}) => {
  for (let place = 1; place <= 20; place += 1)
    await createPriority({
      description: `What priority ${place} is for.`,
      owner: "alice",
      title: `Priority number ${place}`,
    });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(PRIORITIES_PATH);
    const box = page.getByTestId("priorities-table-scroll");
    await expect(box.getByRole("row", { name: "#1 Priority number 1" })).toBeVisible();

    await expect.poll(() => tablesOverflow(page)).toEqual({ "Priorities table": 0 });
    await expect.poll(() => pagerBelowWindow(page)).toBeLessThanOrEqual(0);
    await expect
      .poll(() =>
        page.evaluate(
          () => document.documentElement.scrollHeight - document.documentElement.clientHeight
        )
      )
      .toBeLessThanOrEqual(0);
    expect(
      await box.evaluate((element) => element.scrollHeight - element.clientHeight)
    ).toBeGreaterThan(0);

    const headerTop = () =>
      box.evaluate(
        (element) =>
          (element.querySelector("thead th")?.getBoundingClientRect().top ?? Number.NaN) -
          element.getBoundingClientRect().top
      );
    const before = await headerTop();
    await box.evaluate((element) => {
      element.scrollTop = 300;
    });
    await expect.poll(() => box.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);
    expect(await headerTop()).toBe(before);
    await expect(box.getByRole("columnheader", { name: /^Priority/ })).toBeInViewport();
    await expect(box.getByRole("row", { name: "#1 Priority number 1" })).not.toBeInViewport();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an empty page, the first priority written through it, and a reload that reads it.
test("with no priority the page reads the server's sentence, and writes the first one", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(PRIORITIES_PATH);
    await expect(page.getByRole("heading", { level: 1, name: "Priorities" })).toBeVisible();

    await expect(page.getByText(NONE_LIVE, { exact: true })).toBeVisible();
    await expect(page.getByRole("table", { exact: true, name: "Priorities table" })).toHaveCount(0);
    await expect(railEntry(page)).toBeVisible();
    await expect(railEntry(page)).not.toHaveText(/\d/);

    const added = "Ship the daemon everywhere";
    await page.getByRole("button", { exact: true, name: "New priority" }).click();
    await page.getByLabel("Title of the new priority").fill(added);
    await page
      .locator('form[aria-label="New priority"]')
      .getByRole("button", { name: "Add priority" })
      .click();
    await expectRowOrder(section(page, "Priorities"), [`#1 ${added}`]);
    await expect(page.getByText(NONE_LIVE, { exact: true })).toHaveCount(0);

    await expect
      .poll(async () => (await listPriorities()).priorities?.map((row) => row.title))
      .toEqual([added]);
    await page.reload();
    await expectRowOrder(section(page, "Priorities"), [`#1 ${added}`]);
    await expect(page.getByText(NONE_LIVE, { exact: true })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a priority written through the page's form, its row read, and a refused create.
test("a long title through the New priority form lands under its cut id", async ({ browser }) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(PRIORITIES_PATH);

    await page.getByRole("button", { exact: true, name: "New priority" }).click();
    await page.getByLabel("Title of the new priority").fill(LONG_CASE.title);
    await page
      .locator('form[aria-label="New priority"]')
      .getByRole("button", { name: "Add priority" })
      .click();

    await expectRowOrder(section(page, "Priorities"), [`#1 ${LONG_CASE.title}`]);
    const row = page.getByRole("row", { exact: true, name: `#1 ${LONG_CASE.title}` });
    await expect(row.getByRole("link", { exact: true, name: LONG_CASE.title })).toHaveAttribute(
      "href",
      `/priorities/${LONG_CASE.id}`
    );

    const refused = await page.request.post("/api/v1/priorities", {
      data: { id: "n".repeat(PRIORITY_ID_MAX + 1), title: "Name the id by hand" },
      headers: { Origin: dashboardOrigin },
    });
    expect(refused.status()).toBe(400);
    const body = await refused.json();
    expect(body.code).toBe("PRIORITY_INPUT");
    expect(body.error).toContain(String(PRIORITY_ID_MAX));
    expect((await listPriorities()).priorities?.map((stored) => stored.id)).toEqual([LONG_CASE.id]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, three writes a person makes on a priority's page and on a row, and a
test("a priority row opens its description, its title its page, and what is written there reads back on the row after a reload", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(PRIORITIES_PATH);

    await page.getByRole("button", { name: `Open #3 ${seed.titles[2]}` }).click();
    await expect(
      page.getByRole("textbox", { exact: true, name: "Description of #3" })
    ).toBeVisible();
    await expect(page.getByRole("table")).toHaveCount(1);
    await expect(page.locator('section[aria-label^="Work advancing"]')).toHaveCount(0);
    await page.locator(`tr[data-priority-row="${seed.ids[1]}"]`).focus();
    await page.keyboard.press("j");
    await expect(page.locator(`tr[data-priority-row="${seed.ids[2]}"]`)).toBeFocused();
    await page.getByRole("button", { name: `Close #3 ${seed.titles[2]}` }).click();

    await page.getByRole("link", { exact: true, name: seed.titles[2] }).click();
    await expect(page).toHaveURL(`/priorities/${seed.ids[2]}`);
    const work = section(page, "Work advancing this priority");
    await expectRowNames(work, [
      `${seed.archive} Ledger archive`,
      `${seed.child} Ledger client migration`,
      `${seed.cutover} Ledger cut-over`,
      `${seed.ledger} Ledger read path`,
    ]);
    const workRows = work.locator("tr[data-issue-row]");
    const firstKey = await workRows.first().getAttribute("data-issue-row");
    const secondKey = await workRows.nth(1).getAttribute("data-issue-row");
    await workRows.first().focus();
    await page.keyboard.press("j");
    await expect(work.locator(`tr[data-issue-row="${secondKey}"]`)).toBeFocused();
    await page.keyboard.press("k");
    await expect(work.locator(`tr[data-issue-row="${firstKey}"]`)).toBeFocused();
    await page.getByRole("link", { name: "‹ Priorities" }).click();
    await expect(page.getByRole("table", { name: "Priorities table" })).toBeVisible();

    const renamed = "Cut the review queue in half";
    const explained = "Every review is answered within a day.";
    await page.getByRole("link", { exact: true, name: seed.titles[1] }).click();
    await expect(page).toHaveURL(`/priorities/${seed.ids[1]}`);
    const ownTitle = await openTitle(page);
    await ownTitle.fill(renamed);
    await ownTitle.blur();
    await expect(titleHeading(page)).toHaveText(renamed);
    const ownEditor = page.getByRole("textbox", { exact: true, name: "Description" });
    await ownEditor.click();
    await page.keyboard.type(explained);
    await ownEditor.blur();
    await page.getByRole("link", { name: "‹ Priorities" }).click();
    await expect(page.getByRole("row", { name: `#2 ${renamed}` })).toBeVisible();

    const described = "The fleet is one build, or the rollout is not done.";
    const editor = page.getByRole("textbox", { exact: true, name: "Description of #1" });
    const finished = "It is finished when no machine is left on the old build";
    await page.getByRole("button", { name: `Open #1 ${seed.titles[0]}` }).click();
    await expect(editor).toContainText(finished);
    await expect(editor).toHaveClass(/\bProseMirror\b/);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    await expect(async () => {
      await editor.getByText(finished).click();
      await page.keyboard.press("End");
      await page.keyboard.press("Shift+Home");
      expect(
        await page.evaluate(() => String(window.getSelection()).trim().length)
      ).toBeGreaterThan(0);
    }).toPass({ timeout: 5_000 });
    const paragraph =
      "It is finished when no machine is left on the old build and nothing is waiting on one.";
    expect(paragraph).toContain((await page.evaluate(() => String(window.getSelection()))).trim());
    await expect(actionBar(page)).toHaveCount(0);
    await expect(page.getByRole("button", { name: /^(Comment|Suggest|Ask)$/ })).toHaveCount(0);
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type(described);
    await editor.blur();
    await expect(editor).toHaveText(described);

    const stored = async (id: string) =>
      (await listPriorities()).priorities?.find((row) => row.id === id);
    await expect
      .poll(async () => {
        const second = await stored(seed.ids[1]);
        return [second?.title, second?.description, (await stored(seed.ids[0]))?.description];
      })
      .toEqual([renamed, `${explained}\n`, `${described}\n`]);
    await page.reload();
    await expectRowOrder(section(page, "Priorities"), [
      `#1 ${seed.titles[0]}`,
      `#2 ${renamed}`,
      `#3 ${seed.titles[2]}`,
    ]);
    await page.getByRole("button", { name: `Open #2 ${renamed}` }).click();
    await expect(page.getByRole("textbox", { exact: true, name: "Description of #2" })).toHaveText(
      explained
    );
    await page.getByRole("button", { name: `Open #1 ${seed.titles[0]}` }).click();
    await expect(editor).toHaveText(described);
    expect((await stored(seed.ids[0]))?.description).not.toContain("data-proof");

    await expectNoForecast(page);
    await chooseTab(page, "none");
    await expect(
      page
        .getByRole("table", { exact: true, name: NO_PRIORITY_TABLE })
        .locator("tr[data-issue-row]")
    ).toHaveCount(4);
    await expectNoForecast(page);
    await chooseTab(page, "backlog");
    await expectRowOrder(page.getByRole("table", { exact: true, name: BACKLOG_TABLE }), [
      `${seed.archive} Ledger archive`,
    ]);
    await expectNoForecast(page);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, a priority added, a row dragged, and a reload that reads the order back.
test("a priority added through the form and a row dragged write the order, which reads back after a reload @firefox @webkit", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(PRIORITIES_PATH);
    const priorities = section(page, "Priorities");
    await expectRowOrder(priorities, [
      `#1 ${seed.titles[0]}`,
      `#2 ${seed.titles[1]}`,
      `#3 ${seed.titles[2]}`,
    ]);

    const added = "Keep the fleet on one build";
    await page.getByRole("button", { exact: true, name: "New priority" }).click();
    await page.getByLabel("Title of the new priority").fill(added);
    await page
      .locator('form[aria-label="New priority"]')
      .getByRole("button", { name: "Add priority" })
      .click();
    await expect(page.getByRole("row", { name: `#4 ${added}` })).toBeVisible();

    const handle = page.getByRole("button", {
      name: `Move #3 ${seed.titles[2]}: drag it, or press the up and down arrows`,
    });
    await expect(handle).toBeVisible();
    await handle.dragTo(page.locator(`tr[data-priority-row="${seed.ids[1]}"]`));
    await expect(page.getByRole("row", { name: `#2 ${seed.titles[2]}` })).toBeVisible();

    await expect
      .poll(async () => (await listPriorities()).priorities?.map((row) => row.title))
      .toEqual([seed.titles[0], seed.titles[2], seed.titles[1], added]);
    await page.reload();
    await expectRowOrder(priorities, [
      `#1 ${seed.titles[0]}`,
      `#2 ${seed.titles[2]}`,
      `#3 ${seed.titles[1]}`,
      `#4 ${added}`,
    ]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, the rail's entry followed and held open across two writes, and a third
test("the rail's Priorities count falls as work leaves flight and as a parent link moves", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(`/issues/${seed.rollout}`);
    const entry = railEntry(page);
    await expect(entry).toBeVisible();
    await expect(entry.locator("span").last()).toHaveText("5");

    await entry.click();
    await expect(page).toHaveURL(PRIORITIES_PATH);
    await expect(page.getByRole("heading", { level: 1, name: "Priorities" })).toBeVisible();
    await expect(page.getByRole("tab", { name: TABS.order })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await page.evaluate(() => {
      document.documentElement.dataset.heldOpen = "yes";
    });

    await patchIssue(seed.clock, { status: "done" });
    await expect(entry.locator("span").last()).toHaveText("4");

    await patchIssue(seed.lease, { parent: seed.rollout });
    await expect(entry.locator("span").last()).toHaveText("3");
    expect(await page.evaluate(() => document.documentElement.dataset.heldOpen)).toBe("yes");

    for (const id of seed.ids) await endPriority(id);
    await page.reload();
    await expect(railEntry(page)).toBeVisible();
    await expect(railEntry(page)).not.toHaveText(/\d/);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, two people's pages, a rename made on one and a delete beside it, each
test("another person's rename and delete of a priority redraw an open page with no reload", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  await patchIssue(seed.ledger, { status: "todo" });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const reader = await alice.newPage();
    await priorityPage(reader);
    await reader.goto(PRIORITIES_PATH);
    await reader.evaluate(() => {
      document.documentElement.dataset.heldOpen = "yes";
    });
    const priorities = section(reader, "Priorities");
    const backlogTable = reader.getByRole("table", { exact: true, name: BACKLOG_TABLE });
    const childRow = backlogTable.getByRole("row", {
      exact: true,
      name: `${seed.archive} Ledger archive`,
    });
    const badge = railEntry(reader).locator("span").last();
    await expectRowOrder(priorities, [
      `#1 ${seed.titles[0]}`,
      `#2 ${seed.titles[1]}`,
      `#3 ${seed.titles[2]}`,
    ]);
    await expect(badge).toHaveText("5");

    const renamed = "Retire the old ledger for good";
    const writer = await bob.newPage();
    await writer.goto(`/priorities/${seed.ids[2]}`);
    const writersTitle = await openTitle(writer);
    await writersTitle.fill(renamed);
    await writersTitle.blur();
    await expectRowOrder(priorities, [
      `#1 ${seed.titles[0]}`,
      `#2 ${seed.titles[1]}`,
      `#3 ${renamed}`,
    ]);
    await chooseTab(reader, "backlog");
    await expect(childRow).toBeVisible();
    const backlogUnder = await cellUnder(backlogTable, childRow, "Advances");
    await expect(backlogUnder.getByRole("link")).toHaveAccessibleName(`#3 ${renamed}`);
    await expect(backlogUnder.getByText(renamed, { exact: true })).toBeVisible();

    await endPriority(seed.ids[2], { login: "bob" });
    await expectRowNames(backlogTable, []);
    await expect(
      reader.getByRole("tab", { name: "Priority work in backlog or icebox 0" })
    ).toBeVisible();
    await expect(badge).toHaveText("4");
    await chooseTab(reader, "order");
    await expectRowOrder(priorities, [`#1 ${seed.titles[0]}`, `#2 ${seed.titles[1]}`]);

    expect(await reader.evaluate(() => document.documentElement.dataset.heldOpen)).toBe("yes");
  } finally {
    await Promise.all([alice.close(), bob.close()]);
  }
});

// SLOW(>=2s): the seed, two writes read back from the server, and a reload.
test("a priority's own page writes its title and description and lists only its work", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const outline = "# Why\n\n- Every machine runs the daemon\n- Nothing waits on the old build";
  await patchPriority(seed.ids[0], { description: outline });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(`/priorities/${seed.ids[0]}`);

    await expect(page.getByRole("link", { name: "‹ Priorities" })).toBeVisible();
    await expect(titleHeading(page)).toHaveText(seed.titles[0]);
    await expect(page.getByRole("textbox", { name: "Title" })).toHaveCount(0);
    await page.getByRole("button", { name: "Owner alice" }).click();
    const owner = page.getByRole("combobox", { name: "Owner" });
    await expect(owner).toHaveValue("alice");
    await owner.blur();
    await expect(owner).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Owner alice" })).toBeVisible();
    await expect(page.getByRole("tablist")).toHaveCount(0);
    await expect(page.getByRole("tab")).toHaveCount(0);

    const retitled = "Ship the daemon to every machine";
    const title = await openTitle(page);
    await title.fill(retitled);
    await title.blur();

    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor).toHaveClass(/\bProseMirror\b/);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    await expect(editor.getByRole("heading", { name: "Why" })).toBeVisible();
    await expect(editor.getByRole("listitem")).toHaveText([
      "Every machine runs the daemon",
      "Nothing waits on the old build",
    ]);

    await expect(async () => {
      await editor.getByText("Nothing waits on the old build").click();
      await page.keyboard.press("End");
      await page.keyboard.press("Shift+Home");
      expect(await page.evaluate(() => String(window.getSelection()))).toBe(
        "Nothing waits on the old build"
      );
    }).toPass({ timeout: 5_000 });
    await expect(actionBar(page)).toHaveCount(0);
    await expect(page.getByRole("button", { name: /^(Comment|Suggest|Ask)$/ })).toHaveCount(0);

    const line = "The roll-back is written down";
    const item = editor.getByRole("listitem").last();
    await expect(async () => {
      await item.click();
      await page.keyboard.press("End");
      expect(
        await item.evaluate((node) => {
          const selection = window.getSelection();
          return selection?.isCollapsed === true && node.contains(selection.anchorNode);
        })
      ).toBe(true);
    }).toPass({ timeout: 5_000 });
    await page.keyboard.press("Enter");
    await page.keyboard.type("The ");
    await page.keyboard.press("ControlOrMeta+b");
    await page.keyboard.type("roll-back");
    await page.keyboard.press("ControlOrMeta+b");
    await page.keyboard.type(" is written down");
    await expect(editor.getByRole("listitem").last()).toHaveText(line);
    await expect(editor.getByRole("listitem").last().locator("strong")).toHaveText("roll-back");
    await editor.blur();

    const described =
      "# Why\n\n* Every machine runs the daemon\n* Nothing waits on the old build\n" +
      "* The **roll-back** is written down\n";
    const stored = async () =>
      (await listPriorities()).priorities?.find((one) => one.id === seed.ids[0]);
    await expect.poll(async () => (await stored())?.description ?? "").toContain("written down");
    await page.reload();
    await expect(titleHeading(page)).toHaveText(retitled);
    await expect(editor.getByRole("listitem").last()).toHaveText(line);
    await expect(editor.getByRole("listitem").last().locator("strong")).toHaveText("roll-back");
    const row = await stored();
    expect(row?.description).not.toContain("data-proof");
    expect([row?.title, row?.description]).toEqual([retitled, described]);

    const description = section(page, "Description");
    await description.getByRole("button", { exact: true, name: "Description" }).focus();
    await page.keyboard.press("Tab");
    await expect(editor).toBeFocused();
    await editor.blur();

    const work = section(page, "Work advancing this priority");
    await expectRowNames(work, [
      `${seed.rollout} Daemon rollout to the fleet`,
      `${seed.smoke} Daemon smoke suite`,
    ]);

    const open = await topOf(work);
    await description.getByRole("button", { exact: true, name: "Description" }).click();
    await expect(editor).toHaveCount(0);
    await expect.poll(() => topOf(work)).toBeLessThan(open);
    await description.getByRole("button", { exact: true, name: "Description, closed" }).click();
    await expect(editor.getByRole("listitem").last()).toHaveText(line);
    await expect.poll(() => topOf(work)).toBe(open);

    await page.setViewportSize(DESKTOP);
    await expect.poll(() => tablesOverflow(page)).toEqual({ "Priority issues table": 0 });
    expect(
      await work.getByRole("columnheader", { name: /^Title/ }).evaluate((header) => {
        const name = header.querySelector('button[title^="Sort"]')?.getBoundingClientRect();
        const filter = header.querySelector('[aria-label="Filter Title"]')?.getBoundingClientRect();
        const cell = header.getBoundingClientRect();
        const padding = Number.parseFloat(getComputedStyle(header).paddingLeft);
        return {
          left: name !== undefined && Math.abs(name.left - cell.left - padding) < 1,
          oneLine:
            name !== undefined &&
            filter !== undefined &&
            filter.top < name.bottom &&
            name.top < filter.bottom,
        };
      })
    ).toEqual({ left: true, oneLine: true });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, six more issues, and three tables read at the desktop's size.
test("at 1280 by 800 a priority's work table leaves no empty room at its right, and it and each fault tab read a 190-character title whole", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const title =
    "Daemon rollout to every build host, every developer laptop and every review machine, with " +
    "the smoke suite proving each took the build and the roll-back ready for any machine that " +
    "refused it.";
  expect(title).toHaveLength(190);
  const longTitle = `${"The rollout moves every machine of the fleet onto the new daemon and proves that each one took the build. ".repeat(12).slice(0, 899)}.`;
  expect(longTitle).toHaveLength(900);
  const work = await createIssue({ project: "CORE", title });
  const none = await createIssue({ project: "OPS", title });
  const inBacklog = await createIssue({ project: "WEB", title });
  const workLong = await createIssue({ project: "CORE", title: longTitle });
  const noneLong = await createIssue({ project: "OPS", title: longTitle });
  const backlogLong = await createIssue({ project: "WEB", title: longTitle });
  await Promise.all([
    patchIssue(work.key, { advances: [seed.ids[0]], status: "in_progress" }),
    patchIssue(none.key, { status: "in_progress" }),
    patchIssue(inBacklog.key, { advances: [seed.ids[0]], status: "backlog" }),
    patchIssue(workLong.key, { advances: [seed.ids[0]], status: "in_progress" }),
    patchIssue(noneLong.key, { status: "in_progress" }),
    patchIssue(backlogLong.key, { advances: [seed.ids[0]], status: "backlog" }),
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(DESKTOP);
    const soft = expect.configure({ soft: true });
    const expectWhole = async (table: Locator, key: string, where: string) => {
      const row = table.getByRole("row", { exact: true, name: `${key} ${title}` });
      await expect(row).toBeVisible();
      const text = (await cellUnder(table, row, "Title")).getByText(title, { exact: true });
      await expect(text).toBeVisible();
      await soft
        .poll(
          () =>
            text.evaluate((element) => {
              const cut: string[] = [];
              const cell = element.closest("td");
              for (let node: Element | null = element; node !== null; node = node.parentElement) {
                if (node.scrollWidth > node.clientWidth || node.scrollHeight > node.clientHeight)
                  cut.push(
                    `${node.tagName.toLowerCase()} ${node.clientWidth}x${node.clientHeight}`
                  );
                if (node === cell) break;
              }
              return cut;
            }),
          { message: `${where}: the 190-character title reads whole` }
        )
        .toEqual([]);
    };
    const expectEightLines = async (table: Locator, key: string, where: string) => {
      const row = table.getByRole("row", { exact: true, name: `${key} ${longTitle}` });
      await expect(row).toBeVisible();
      const text = (await cellUnder(table, row, "Title")).getByText(longTitle, { exact: true });
      await expect(text).toBeVisible();
      const drawn = await settledValue(`${where}: the 900-character title`, () =>
        text.evaluate((element) => {
          const style = getComputedStyle(element);
          const lines = Math.round(
            element.getBoundingClientRect().height / Number.parseFloat(style.lineHeight)
          );
          const cell = element.closest("td");
          let tooltip = "";
          for (let node: Element | null = element; node !== null; node = node.parentElement) {
            const own = node.getAttribute("title");
            if (own !== null && own !== "") {
              tooltip = own;
              break;
            }
            if (node === cell) break;
          }
          return {
            endsInEllipsis:
              style.webkitLineClamp === "8" && element.scrollHeight > element.clientHeight,
            lines,
            tooltip,
          };
        })
      );
      soft(
        { endsInEllipsis: drawn.endsInEllipsis, lines: drawn.lines },
        `${where}: the 900-character title is drawn in eight lines ending in '…'`
      ).toEqual({ endsInEllipsis: true, lines: 8 });
      soft(drawn.tooltip, `${where}: the 900-character title's whole text is in its tooltip`).toBe(
        longTitle
      );
    };

    await page.goto(`/priorities/${seed.ids[0]}`);
    const workTable = section(page, "Work advancing this priority");
    await expectRowNames(workTable, [
      `${seed.rollout} Daemon rollout to the fleet`,
      `${seed.smoke} Daemon smoke suite`,
      `${work.key} ${title}`,
      `${workLong.key} ${longTitle}`,
      `${inBacklog.key} ${title}`,
      `${backlogLong.key} ${longTitle}`,
    ]);
    await expect.poll(() => tablesOverflow(page)).toEqual({ "Priority issues table": 0 });

    const emptyRoom = () =>
      workTable.locator('[data-testid$="-table-scroll"]').evaluate((box) => {
        const drawn = (element: Element) =>
          [element, ...element.querySelectorAll("*")].some((node) => {
            const style = getComputedStyle(node);
            const rect = node.getBoundingClientRect();
            return (
              rect.width > 0 &&
              rect.height > 0 &&
              style.visibility !== "hidden" &&
              style.opacity !== "0" &&
              ((node.textContent ?? "").trim() !== "" || node.matches("input, button, svg, img"))
            );
          });
        const headers = [...box.querySelectorAll("thead th")];
        const rows = [...box.querySelectorAll("tbody tr[data-issue-row]")];
        let last = -1;
        headers.forEach((header, at) => {
          const cells = rows.map((row) => row.querySelectorAll("td")[at]);
          if (drawn(header) || cells.some((cell) => cell !== undefined && drawn(cell))) last = at;
        });
        const inner = box.getBoundingClientRect().left + box.clientLeft + box.clientWidth;
        const right =
          headers[last]?.getBoundingClientRect().right ?? box.getBoundingClientRect().left;
        return Math.round(inner - right);
      });
    await soft.poll(emptyRoom).toBeLessThanOrEqual(20);
    await expectWhole(workTable, work.key, "a priority's page");
    await expectEightLines(workTable, workLong.key, "a priority's page");

    await page.goto(PRIORITIES_PATH);
    await chooseTab(page, "none");
    const noneTable = page.getByRole("table", { exact: true, name: NO_PRIORITY_TABLE });
    await expectWhole(noneTable, none.key, "the none tab");
    await expectEightLines(noneTable, noneLong.key, "the none tab");
    await chooseTab(page, "backlog");
    const backlogTable = page.getByRole("table", { exact: true, name: BACKLOG_TABLE });
    await expectWhole(backlogTable, inBacklog.key, "the backlog-or-icebox tab");
    await expectEightLines(backlogTable, backlogLong.key, "the backlog-or-icebox tab");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, one more priority, and the three tabs and one priority's page read.
test("at 1280 by 800 the priorities pages draw production's owners and descriptions, reach their boxes' right borders, keep each toolbar at one height, and list no visibility in the margin", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const owner = "The INFRA controller, for its human sponsor";
  expect(owner).toHaveLength(43);
  const reference = `dispatch://${seed.rollout}`;
  const firstLine = `Start with ${reference}.`;
  const rest =
    "Every reader of this deployment reaches the same corpus in one command, on any developer " +
    "machine, and the pages both review layers read are the ones a person opens. The work under " +
    "it is the seeding, the sign-in, the pages and the checks that read them, and it is finished " +
    "when a reader who has never run the stack can start it, sign in and read the same " +
    "priorities page the visual review reads, from one command, with nothing to install by hand " +
    "and nothing to ask anybody for.";
  const description = `${firstLine}\n\n${rest}`;
  const long = await createPriority({ description, owner, title: "Local testing is one command" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(DESKTOP);
    const soft = expect.configure({ soft: true });

    const cutBoxes = (locator: Locator) =>
      locator.evaluate((element) => {
        const cut: string[] = [];
        const cell = element.closest("td");
        for (let node: Element | null = element; node !== null; node = node.parentElement) {
          if (node.scrollWidth > node.clientWidth || node.scrollHeight > node.clientHeight)
            cut.push(`${node.tagName.toLowerCase()} ${node.clientWidth}x${node.clientHeight}`);
          if (node === cell) break;
        }
        return cut;
      });
    const linesShort = () =>
      page.locator("table").evaluateAll((tables) =>
        Object.fromEntries(
          tables.map((table) => {
            const box = table.closest('[data-testid$="-table-scroll"]');
            if (box === null) throw new Error("a table on the page stands in no scroll box");
            const inner = box.getBoundingClientRect().left + box.clientLeft + box.clientWidth;
            const right = (cells: Element[]) =>
              Math.max(...cells.map((cell) => cell.getBoundingClientRect().right));
            const header = right([...table.querySelectorAll("thead th")]);
            const rows = [...table.querySelectorAll("tbody tr")]
              .map((row) => [...row.querySelectorAll("td")])
              .filter((cells) => cells.length > 0)
              .map(right);
            return [
              table.getAttribute("aria-label") ?? "",
              {
                header: Math.max(0, Math.round(inner - header)),
                rows: rows.length === 0 ? 0 : Math.max(0, Math.round(inner - Math.min(...rows))),
              },
            ];
          })
        )
      );
    const toolbarHeights = () =>
      page.locator('[data-control="control-row"]').evaluateAll((rows) =>
        rows
          .filter((row) => row.getBoundingClientRect().height > 0)
          .map((row) =>
            [...row.querySelectorAll("input, select, button")]
              .filter((control) => control.getBoundingClientRect().height > 0)
              .map((control) => ({
                height: control.getBoundingClientRect().height,
                name: (
                  control.getAttribute("aria-label") ??
                  (control.tagName === "SELECT"
                    ? control.closest("label")?.firstChild?.textContent
                    : control.textContent) ??
                  ""
                )
                  .trim()
                  .slice(0, 20),
              }))
          )
      );
    const oneHeight = (controls: readonly { height: number }[]) =>
      Math.max(...controls.map((c) => c.height)) - Math.min(...controls.map((c) => c.height)) <= 1;
    const expectTablesAndToolbars = async (where: string) => {
      const short = await settledValue(`${where}: the tables' lines`, linesShort);
      for (const [table, gap] of Object.entries(short)) {
        soft(
          gap.header <= 1 && gap.rows <= 1,
          `${where}: the ${table}'s header line and row lines reach its box's right border (short by ${JSON.stringify(gap)} px)`
        ).toBe(true);
      }
      for (const controls of await settledValue(`${where}: the toolbars`, toolbarHeights)) {
        const heights = controls.map((c) => `${c.name} ${Math.round(c.height)}`).join(", ");
        soft(
          oneHeight(controls),
          `${where}: every control of the toolbar at one height: ${heights}`
        ).toBe(true);
      }
    };

    await page.goto(PRIORITIES_PATH);
    const table = page.getByRole("table", { exact: true, name: "Priorities table" });
    const row = table.getByRole("row", { exact: true, name: `#4 ${long.title}` });
    await expect(row).toBeVisible();
    await expect.poll(() => tablesOverflow(page)).toEqual({ "Priorities table": 0 });
    const ownerText = (await cellUnder(table, row, "Owner")).getByText(owner, { exact: true });
    await expect(ownerText).toBeVisible();
    soft(await cutBoxes(ownerText), "the 43-character owner is drawn whole").toEqual([]);
    const summary = (await cellUnder(table, row, "Priority")).getByText(/^Start with/).first();
    await expect(summary).toBeVisible();
    const closed = await settledValue("the closed row's excerpt", () =>
      summary.evaluate((element) => {
        const style = getComputedStyle(element);
        const lines = Math.round(
          element.getBoundingClientRect().height / Number.parseFloat(style.lineHeight)
        );
        const clamped =
          style.webkitLineClamp === "2" && element.scrollHeight > element.clientHeight;
        const text = (element.textContent ?? "").trim();
        return { atMostTwoLines: lines <= 2, endsInEllipsis: clamped || text.endsWith("…"), text };
      })
    );
    soft(
      { atMostTwoLines: closed.atMostTwoLines, endsInEllipsis: closed.endsInEllipsis },
      "a closed row draws the description in at most two lines ending in '…'"
    ).toEqual({ atMostTwoLines: true, endsInEllipsis: true });
    soft(
      closed.text,
      "a closed row runs the paragraphs together: the second follows the short first line"
    ).toContain("Every reader of this deployment");
    soft(
      {
        address: closed.text.includes("dispatch://"),
        key: closed.text.includes(seed.rollout),
        title: closed.text.includes("Daemon rollout to the fleet"),
      },
      `a closed row reads the reference by its short name, its key alone (${closed.text.slice(0, 80)})`
    ).toEqual({ address: false, key: true, title: false });
    await row.getByRole("button", { name: new RegExp(`^Open #4 ${long.title}$`) }).click();
    const opened = page.getByRole("textbox", { exact: true, name: "Description of #4" });
    await soft(opened).toContainText("Start with");
    await soft(opened).toContainText(rest);
    await expectTablesAndToolbars("the Priorities tab");

    for (const tab of ["none", "backlog"] as const) {
      await chooseTab(page, tab);
      await expect(page.getByRole("table")).toHaveCount(1);
      await expect(page.locator("tbody tr[data-issue-row]").first()).toBeVisible();
      await expectTablesAndToolbars(`the ${tab} tab`);
    }

    await page.goto(`/priorities/${seed.ids[0]}`);
    const work = section(page, "Work advancing this priority");
    await expectRowNames(work, [
      `${seed.rollout} Daemon rollout to the fleet`,
      `${seed.smoke} Daemon smoke suite`,
    ]);
    await expectTablesAndToolbars("a priority's page");

    const acts = await getPriorityHistory(long.id);
    expect(acts.some((act) => act.field === "visibility")).toBe(true);
    const fields = acts.map((act) => act.field);
    expect(new Set(fields).size).toBe(fields.length);
    await page.goto(`/priorities/${long.id}`);
    const entries = page.getByRole("complementary", { name: "Margin" }).getByRole("listitem");
    await expect(entries.first()).toBeVisible();
    const shown = await settledValue("the margin's entries", () => entries.count());
    soft(
      shown,
      `the margin lists one entry for each act but the visibility (${acts.length} acts: ${fields.join(", ")})`
    ).toBe(acts.filter((act) => act.field !== "visibility").length);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two priorities written, and the page loaded and its form opened at three sizes.
test("with the New priority form below the priorities control row neither scrolls sideways at 700, 720 and 1280 px, and Cancel fits the same width", async ({
  browser,
}) => {
  const first = await createPriority({ owner: "alice", title: "Ship the daemon everywhere" });
  const second = await createPriority({ owner: "bob", title: "Cut the review queue" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const soft = expect.configure({ soft: true });
    const cancel = page
      .locator('form[aria-label="New priority"]')
      .getByRole("button", { exact: true, name: "Cancel" });
    const fit = () =>
      cancel.evaluate((button) => {
        const form = button.closest("form");
        const row = form?.previousElementSibling;
        if (form === null || !row?.matches('[data-control="control-row"]')) {
          throw new Error("The form does not stand immediately below the control row");
        }
        const box = row.getBoundingClientRect();
        const own = button.getBoundingClientRect();
        return {
          cancelInside: own.left >= box.left - 0.5 && own.right <= box.right + 0.5,
          formBelow: form.getBoundingClientRect().top >= box.bottom - 0.5,
          formPast: form.scrollWidth - form.clientWidth,
          past: row.scrollWidth - row.clientWidth,
        };
      });
    for (const size of [{ height: 900, width: 700 }, { height: 900, width: 720 }, DESKTOP]) {
      await page.setViewportSize(size);
      await page.goto(PRIORITIES_PATH);
      await expectRowOrder(page.getByRole("table", { exact: true, name: "Priorities table" }), [
        `#1 ${first.title}`,
        `#2 ${second.title}`,
      ]);
      await (await barAction(page, "New priority")).click();
      await expect(cancel).toBeVisible();
      soft(
        await settledValue(`at ${size.width} px: the control row with the form open`, fit),
        `at ${size.width} px the form stands below the bar, neither scrolls sideways, and Cancel fits`
      ).toEqual({ cancelInside: true, formBelow: true, formPast: 0, past: 0 });
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the first priority written through the empty page and a second through the API, and
test("the empty page's first Add puts the keyboard focus on the table's New priority or More, and Cancel and Add priority return it there at 390, 600, 640, 680, 720 and 1280 px", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const soft = expect.configure({ soft: true });
    const opener = page.getByRole("button", { exact: true, name: "New priority" });
    const form = page.locator('form[aria-label="New priority"]');
    const cancel = form.getByRole("button", { exact: true, name: "Cancel" });
    const title = form.getByRole("textbox", { exact: true, name: "Title of the new priority" });
    const table = page.getByRole("table", { exact: true, name: "Priorities table" });
    const bar = controlRow(section(page, "Priorities"));
    const more = bar.getByRole("button", { exact: true, name: "More" });
    const inline = bar.getByRole("button", { exact: true, name: "New priority" });
    const inMenu = page.getByRole("menuitem", { exact: true, name: "New priority" });
    const expectedOpener = async () => {
      await expect(bar).toBeVisible();
      const width = await bar.evaluate((node) => node.getBoundingClientRect().width);
      const narrow = width < 640;
      await expect(inline, `New priority in the line of the ${width}px bar`).toHaveCount(
        narrow ? 0 : 1
      );
      return narrow ? more : inline;
    };
    const openForm = async () => {
      const returnTo = await expectedOpener();
      await returnTo.click();
      if (returnTo === more) await inMenu.click();
      return returnTo;
    };

    const first = "Ship the daemon everywhere";
    await page.setViewportSize(PHONE);
    await page.goto(PRIORITIES_PATH);
    await expect(page.getByText(NONE_LIVE, { exact: true })).toBeVisible();
    await opener.click();
    await title.fill(first);
    await title.press("Enter");
    await expectRowOrder(table, [`#1 ${first}`]);
    await soft(
      await expectedOpener(),
      `at ${PHONE.width} px the empty page's first Add puts focus on the table's More trigger`
    ).toBeFocused();

    const second = await createPriority({ owner: "bob", title: "Cut the review queue" });
    const listed = [`#1 ${first}`, `#2 ${second.title}`];
    for (const size of [
      PHONE,
      { height: 900, width: 600 },
      { height: 900, width: 640 },
      { height: 900, width: 680 },
      { height: 900, width: 720 },
      DESKTOP,
    ]) {
      await page.setViewportSize(size);
      await page.goto(PRIORITIES_PATH);
      await expectRowOrder(table, listed);
      const afterCancel = await openForm();
      await cancel.focus();
      await expect(cancel).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(form).toHaveCount(0);
      await soft(
        afterCancel,
        `at ${size.width} px Cancel returns focus to New priority or its More trigger`
      ).toBeFocused();

      const added = `Added at ${size.width} px`;
      const afterAdd = await openForm();
      await title.fill(added);
      await title.press("Enter");
      await expect(form).toHaveCount(0);
      await soft(
        afterAdd,
        `at ${size.width} px Add priority returns focus to New priority or its More trigger`
      ).toBeFocused();
      listed.push(`#${listed.length + 1} ${added}`);
      await expectRowOrder(table, listed);
      await soft(
        afterAdd,
        `at ${size.width} px the keyboard focus is still on New priority or its More trigger once the added priority is listed`
      ).toBeFocused();
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two priorities written, the page loaded, a delete read from the live feed, and the
test("a focus a live update left on the page's body stays there as a narrower window moves the priorities bar's New priority into More", async ({
  browser,
}) => {
  const first = await createPriority({ owner: "alice", title: "Ship the daemon everywhere" });
  const second = await createPriority({ owner: "bob", title: "Cut the review queue" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(WIDE);
    await page.goto(PRIORITIES_PATH);
    const table = page.getByRole("table", { exact: true, name: "Priorities table" });
    await expectRowOrder(table, [`#1 ${first.title}`, `#2 ${second.title}`]);
    const bar = controlRow(section(page, "Priorities"));
    const newPriority = bar.getByRole("button", { exact: true, name: "New priority" });
    const more = bar.getByRole("button", { exact: true, name: "More" });
    await expect(newPriority).toBeVisible();
    await expect(more).toHaveCount(0);

    await newPriority.focus();
    await expect(newPriority).toBeFocused();
    const title = table.getByRole("link", { exact: true, name: second.title });
    await title.focus();
    await expect(title).toBeFocused();
    await endPriority(second.id, { login: "bob" });
    await expectRowOrder(table, [`#1 ${first.title}`]);
    await expect(title).toHaveCount(0);
    await expect
      .poll(() => onBody(page), "the title went and the focus did not fall to the body")
      .toBe(true);

    const offsets = await scrollOffsets(page);
    const before = await offsets();
    await page.setViewportSize({ height: WIDE.height, width: 600 });
    await expect(more).toBeVisible();
    await expect(newPriority).toHaveCount(0);
    await expectStillOnBody(page, offsets, before, "the bar narrowed");
    await more.click();
    await expect(page.getByRole("menuitem", { exact: true, name: "New priority" })).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed and one page read at a phone's size.
test("on a phone the priorities tab keeps each place and title together as wide as the box, under headers on one line", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    await page.setViewportSize(PHONE);
    await page.goto(PRIORITIES_PATH);
    const table = page.getByRole("table", { exact: true, name: "Priorities table" });
    await expectRowOrder(table, [
      `#1 ${seed.titles[0]}`,
      `#2 ${seed.titles[1]}`,
      `#3 ${seed.titles[2]}`,
    ]);
    const soft = expect.configure({ soft: true });

    const headersOnTwoLines = () =>
      table.locator("thead th").evaluateAll((headers) =>
        headers.flatMap((header) => {
          const parts: DOMRect[] = [];
          for (const part of header.querySelectorAll(
            'button[title^="Sort"], [aria-label^="Filter"]'
          )) {
            const range = document.createRange();
            range.selectNodeContents(part);
            parts.push(part.getBoundingClientRect(), ...range.getClientRects());
          }
          const drawn = parts.filter((rect) => rect.width > 0 && rect.height > 0);
          if (drawn.length === 0) return [];
          const top = Math.max(...drawn.map((rect) => rect.top));
          const bottom = Math.min(...drawn.map((rect) => rect.bottom));
          return top < bottom ? [] : [(header.textContent ?? "").trim()];
        })
      );
    soft(
      await settledValue("the headers' lines", headersOnTwoLines),
      "each header's label and controls stand on one line"
    ).toEqual([]);

    const row = table.getByRole("row", { exact: true, name: `#1 ${seed.titles[0]}` });
    const disclosure = row.getByRole("button", { name: `Open #1 ${seed.titles[0]}` });
    const placeWidth = async () => {
      const grip = await row.getByRole("button", { name: /^Move #1 / }).evaluate((element) => {
        const cell = element.closest("td")?.getBoundingClientRect();
        return { left: cell?.left ?? 0, right: cell?.right ?? 0 };
      });
      const opener = await disclosure.evaluate((element) => element.getBoundingClientRect().right);
      return Math.round(Math.max(grip.right, opener) - grip.left);
    };
    const place = await settledValue("the place's room", placeWidth);
    soft(
      place,
      `the grip, the place and the disclosure take no more than 80 px (${place} px)`
    ).toBeLessThanOrEqual(80);

    const owners = ["alice", "bob", "alice"];
    const rowsInBox = () =>
      table.evaluate((element, owned) => {
        const box = element.closest('[data-testid$="-table-scroll"]');
        if (box === null) throw new Error("the priorities table stands in no scroll box");
        box.scrollLeft = 0;
        const outer = box.getBoundingClientRect();
        const left = outer.left + box.clientLeft;
        const right = left + box.clientWidth;
        const inside = (node: Element) => {
          const rect = node.getBoundingClientRect();
          return rect.left >= left - 0.5 && rect.right <= right + 0.5;
        };
        const shown = (node: Element) => {
          const rect = node.getBoundingClientRect();
          const style = getComputedStyle(node);
          return rect.width > 0 && rect.height > 0 && style.visibility !== "hidden";
        };
        return [...element.querySelectorAll("tbody tr[data-priority-row]")].map((row, at) => {
          const leaves = [...row.querySelectorAll("*")].filter(
            (node) =>
              shown(node) && node.children.length === 0 && (node.textContent ?? "").trim() !== ""
          );
          const named = (words: string) =>
            leaves.some((node) => (node.textContent ?? "").trim() === words && inside(node));
          const times = [...row.querySelectorAll("time")].filter(shown);
          return {
            row: at + 1,
            owner: named(owned[at] ?? ""),
            counts: ["Active", "Triage, Todo", "Backlog, icebox"].every((name) =>
              leaves.some(
                (node) => (node.textContent ?? "").trim().startsWith(name) && inside(node)
              )
            ),
            newestEvent: times.length > 0 && times.every(inside),
            outside: leaves
              .filter((node) => !inside(node))
              .map((node) => (node.textContent ?? "").trim().slice(0, 20)),
          };
        });
      }, owners);
    const rows = await settledValue("each row's parts in the box", rowsInBox);
    soft(
      rows,
      "each row's owner, its three counts under their names and its newest event are drawn inside the box"
    ).toEqual(
      owners.map((_, at) => ({
        counts: true,
        newestEvent: true,
        outside: [],
        owner: true,
        row: at + 1,
      }))
    );
    const sideways = () =>
      table.evaluate((element) => {
        const box = element.closest('[data-testid$="-table-scroll"]');
        return box === null ? Number.POSITIVE_INFINITY : box.scrollWidth - box.clientWidth;
      });
    soft(
      await settledValue("the box's scroll width", sideways),
      "the table's scroll width is its client width"
    ).toBe(0);
    await soft(
      page.getByRole("tabpanel").getByRole("button", { exact: true, name: "Columns" }),
      "the priorities tab offers no Columns control on a phone"
    ).toHaveCount(0);
    const rightLines = () =>
      table.evaluate((element) => {
        const cells = [...element.querySelectorAll("th, td")].filter(
          (cell) => cell.getBoundingClientRect().width > 0
        );
        const right = Math.max(...cells.map((cell) => cell.getBoundingClientRect().right));
        return cells
          .filter((cell) => {
            const style = getComputedStyle(cell);
            return (
              cell.getBoundingClientRect().right >= right - 0.5 &&
              Number.parseFloat(style.borderRightWidth) > 0 &&
              style.borderRightStyle !== "none" &&
              !/rgba\(.*,\s*0\)$/.test(style.borderRightColor) &&
              style.borderRightColor !== "transparent"
            );
          })
          .map(
            (cell) =>
              `${cell.tagName.toLowerCase()} ${(cell.textContent ?? "").trim().slice(0, 16)}`
          );
      });
    soft(
      await settledValue("the last column's right borders", rightLines),
      "one line at the box's right border: no cell of the last column draws its own"
    ).toEqual([]);

    const headerTargets = () =>
      table.locator("thead").evaluate((head) => {
        const controls = [
          ...head.querySelectorAll("button, input, select, a[href], [role='button']"),
        ]
          .map((control) => ({ control, rect: control.getBoundingClientRect() }))
          .filter(({ rect }) => rect.width > 0 && rect.height > 0);
        const targets = controls.map(({ control, rect }) => {
          const width = Math.max(44, rect.width);
          const height = Math.max(44, rect.height);
          const x = rect.left + rect.width / 2 - width / 2;
          const y = rect.top + rect.height / 2 - height / 2;
          const header = (control.closest("th")?.textContent ?? "").trim().slice(0, 16);
          const name = (
            control.getAttribute("aria-label") ??
            control.getAttribute("title") ??
            control.textContent ??
            ""
          )
            .trim()
            .slice(0, 16);
          return {
            header,
            name,
            x,
            y,
            right: x + width,
            bottom: y + height,
            sort: control.matches('button[title^="Sort"]'),
          };
        });
        const overlaps: string[] = [];
        for (const [at, one] of targets.entries()) {
          for (const other of targets.slice(at + 1)) {
            const across = Math.min(one.right, other.right) - Math.max(one.x, other.x);
            const down = Math.min(one.bottom, other.bottom) - Math.max(one.y, other.y);
            if (across > 0.5 && down > 0.5)
              overlaps.push(
                `${one.header}/${one.name} and ${other.header}/${other.name} by ${Math.round(across)} px`
              );
          }
        }
        const place = targets.filter((target) => target.header.startsWith("#"));
        return {
          overlaps,
          placeControls: place.map((target) => `${target.sort ? "sort" : "other"} ${target.name}`),
        };
      });
    const targets = await settledValue("the header row's touch targets", headerTargets);
    soft(
      targets.overlaps,
      "no two controls' 44 px touch targets in the header row overlap"
    ).toEqual([]);
    soft(
      targets.placeControls.map((control) => control.split(" ")[0]),
      `the # column's sort is the only control of its header (${targets.placeControls.join(", ")})`
    ).toEqual(["sort"]);
    await expect.poll(() => documentOverflow(page)).toBeLessThanOrEqual(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, twenty-four more issues, six claims, each header sorted, and three pages
test("the fault tabs draw a holder's claim whole, and no status bar of these pages cuts a status's name", async ({
  browser,
}) => {
  test.slow();
  const seed = await seedPriorities();
  const statuses = ["triage", "testing", "needs_review", "retro", "backlog", "icebox"] as const;
  for (const status of statuses) {
    const issue = await createIssue({ project: "CORE", title: `Under #1 in ${status}` });
    await patchIssue(issue.key, { advances: [seed.ids[0]], status });
  }
  const emoji = "🚀 Legion implementer · INFRA-2947 · build host, rack 42";
  expect([...emoji]).toHaveLength(55);
  const holders = [
    {
      id: "019a1c0f-6d4b-7e80-bf39-4a1b5c8d9e0f",
      kind: "session" as const,
      origin: { session_title: "Legion implementer · INFRA-2947 · build host" },
    },
    {
      id: "019a1c10-7e5c-7f91-8a4b-5b2c6d9e0f10",
      kind: "session" as const,
      origin: { session_title: emoji },
    },
    { id: "019a1c11-8f6d-7aa2-9b5c-6c3d7e0f1a11", kind: "session" as const },
  ];
  const claimed: { holder: string; backlog: string; unplaced: string }[] = [];
  for (const [at, holder] of holders.entries()) {
    const unplaced = await createIssue({
      project: "OPS",
      title: `Claimed under no priority ${at + 1}`,
    });
    const inBacklog = await createIssue({
      project: "WEB",
      title: `Claimed and in backlog under #1 ${at + 1}`,
    });
    await patchIssue(unplaced.key, { status: "in_progress" });
    await patchIssue(inBacklog.key, { advances: [seed.ids[0]], status: "backlog" });
    for (const key of [unplaced.key, inBacklog.key]) {
      await claimIssue(key, { actor: holder, as: "agent" });
    }
    claimed.push({
      holder: holder.origin?.session_title ?? holder.id,
      backlog: inBacklog.key,
      unplaced: unplaced.key,
    });
  }
  const writeWideKeys = async () => {
    await createProject({ key: "INFRAWIDE", name: "Infra wide" });
    const words = [
      "Alpha",
      "Bravo",
      "Charlie",
      "Delta",
      "Echo",
      "Foxtrot",
      "Golf",
      "Hotel",
      "India",
      "Juliet",
      "Kilo",
      "Lima",
    ];
    const keys: string[] = [];
    for (const word of words) {
      keys.push((await createIssue({ project: "INFRAWIDE", title: word })).key);
    }
    const [backlog, active] = [keys[10] ?? "", keys[11] ?? ""];
    expect([backlog, active]).toEqual(["INFRAWIDE-11", "INFRAWIDE-12"]);
    await patchIssue(backlog, { advances: [seed.ids[0]], status: "backlog" });
    await patchIssue(active, { status: "in_progress" });
    return { active, backlog };
  };
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const soft = expect.configure({ soft: true });

    const cutNames = (scope: Locator) =>
      scope.locator('fieldset[aria-label="Issues by status"]').evaluate((bar) => {
        const edge = bar.getBoundingClientRect();
        const left = edge.left + bar.clientLeft;
        const right = left + bar.clientWidth;
        const whole = (element: Element) =>
          element.scrollWidth <= element.clientWidth &&
          element.scrollHeight <= element.clientHeight;
        const legend = [...(bar.parentElement?.querySelectorAll("*") ?? [])].filter(
          (element) =>
            !bar.contains(element) &&
            (bar.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 &&
            element.getBoundingClientRect().width > 0 &&
            getComputedStyle(element).visibility !== "hidden" &&
            element.closest('[aria-hidden="true"]') === null &&
            whole(element)
        );
        return [...bar.querySelectorAll("button")].flatMap((segment) => {
          const name =
            (segment.getAttribute("title") ?? segment.textContent ?? "").split(":")[0]?.trim() ??
            "";
          const rect = segment.getBoundingClientRect();
          const inView = rect.left >= left - 0.5 && rect.right <= right + 0.5;
          if (inView && whole(segment)) return [];
          return legend.some((element) => (element.textContent ?? "").includes(name)) ? [] : [name];
        });
      });
    const countsOutside = (scope: Locator) =>
      scope.locator('fieldset[aria-label="Issues by status"]').evaluate((bar) => {
        bar.scrollLeft = 0;
        const edge = bar.getBoundingClientRect();
        const left = edge.left + bar.clientLeft;
        const right = left + bar.clientWidth;
        return [...bar.querySelectorAll("button")].flatMap((segment) => {
          const label = segment.getAttribute("title") ?? "";
          const count = label.split(":")[1]?.trim() ?? "";
          const box = segment.getBoundingClientRect();
          const walker = document.createTreeWalker(segment, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            const text = node.textContent ?? "";
            const at = text.lastIndexOf(count);
            if (count === "" || at === -1) continue;
            const range = document.createRange();
            range.setStart(node, at);
            range.setEnd(node, at + count.length);
            const rect = range.getBoundingClientRect();
            const inside =
              rect.left >= Math.max(left, box.left) - 0.5 &&
              rect.right <= Math.min(right, box.right) + 0.5;
            return inside ? [] : [label];
          }
          return [`${label} (no count drawn)`];
        });
      });
    const columnFit = (table: Locator) =>
      table.evaluate((element) => {
        const need = (cell: Element) => {
          const probe = document.createElement("div");
          probe.style.cssText =
            "position:absolute;left:0;top:0;visibility:hidden;width:max-content;";
          for (const child of cell.childNodes) probe.append(child.cloneNode(true));
          cell.append(probe);
          const width = probe.getBoundingClientRect().width;
          probe.remove();
          const style = getComputedStyle(cell);
          return (
            width +
            Number.parseFloat(style.paddingLeft) +
            Number.parseFloat(style.paddingRight) +
            Number.parseFloat(style.borderLeftWidth) +
            Number.parseFloat(style.borderRightWidth)
          );
        };
        const headers = [...element.querySelectorAll("thead th")];
        const rows = [...element.querySelectorAll("tbody tr[data-issue-row]")];
        let title = 0;
        const wide: string[] = [];
        headers.forEach((header, at) => {
          const name = (header.querySelector('button[title^="Sort"]')?.textContent ?? "").trim();
          const width = header.getBoundingClientRect().width;
          if (name.startsWith("Title")) {
            title = Math.round(width);
            return;
          }
          if (name === "") return;
          const cells = rows.flatMap((row) => {
            const cell = row.querySelectorAll("td")[at];
            return cell === undefined ? [] : [cell];
          });
          const needed = Math.max(need(header), ...cells.map(need));
          if (width > Math.ceil(needed) + 1)
            wide.push(`${name} ${width.toFixed(1)} px, needs ${needed.toFixed(1)}`);
        });
        return { title, wide };
      });

    const sortingColumns = (table: Locator) =>
      table.locator("thead th").evaluateAll((headers) =>
        headers
          .filter((header) => header.querySelector('button[title^="Sort"]') !== null)
          .map((header) => ({
            filters: header.querySelectorAll("button").length > 1,
            id: header.getAttribute("data-column") ?? "",
            words: (header.querySelector('button[title^="Sort"]')?.textContent ?? "").trim(),
          }))
      );
    const sortBy = async (table: Locator, column: string) => {
      const header = table.locator(`thead th[data-column="${column}"]`);
      const sort = header.locator('button[title^="Sort"]');
      const isSorted = async () =>
        /ascending|descending/.test((await header.getAttribute("aria-sort")) ?? "");
      await sort.click();
      await expect
        .poll(isSorted, { timeout: 2000 })
        .toBe(true)
        .catch(() => sort.click());
      await expect(header).toHaveAttribute("aria-sort", /ascending|descending/);
      return header;
    };
    const readFloors = async (least: { backlog: number; none: number }, keys: string) => {
      await page.goto(PRIORITIES_PATH);
      for (const [tab, name] of [
        ["none", NO_PRIORITY_TABLE],
        ["backlog", BACKLOG_TABLE],
      ] as const) {
        await chooseTab(page, tab);
        const table = page.getByRole("table", { exact: true, name });
        await expect(table.locator("tr[data-issue-row]").first()).toBeVisible();
        await expect(table.locator("th[aria-sort]")).toHaveCount(0);
        const narrow: string[] = [];
        const unsorted = await settledValue(`the ${tab} tab's columns`, () => columnFit(table));
        if (unsorted.title < least[tab]) narrow.push(`unsorted ${unsorted.title}`);
        // The headers are the column definitions', drawn with the first row awaited above.
        const columns = await sortingColumns(table);
        expect(columns.map((column) => column.words)).toContain("Claimed by");
        for (const column of columns) {
          await sortBy(table, column.id);
          const fit = await settledValue(`the ${tab} tab sorted by ${column.words}`, () =>
            columnFit(table)
          );
          if (fit.title < least[tab]) narrow.push(`sorted by ${column.words} ${fit.title}`);
        }
        soft(
          narrow,
          `at 1280 with ${keys}, unsorted and sorted by each of ${columns.length} columns, Title is at least ${least[tab]} px wide on the ${tab} tab`
        ).toEqual([]);
      }
    };
    const arrowsOverFilters = async (table: Locator) => {
      // The headers are the column definitions', drawn with the rows the caller awaited.
      const columns = (await sortingColumns(table)).filter((column) => column.filters);
      const overlaps: string[] = [];
      for (const { id: column } of columns) {
        const header = await sortBy(table, column);
        const read = await settledValue(`the ${column} header's sort arrow`, () =>
          header.evaluate((element) => {
            const button = element.querySelector('button[title^="Sort"]');
            const filter = [...element.querySelectorAll("button")].find((b) => b !== button);
            const arrow = [...(button?.querySelectorAll("span") ?? [])].find((span) =>
              /^[▲▼]$/.test((span.textContent ?? "").trim())
            );
            if (button === null || filter === undefined || arrow === undefined) return "no arrow";
            const a = arrow.getBoundingClientRect();
            const s = button.getBoundingClientRect();
            const f = filter.getBoundingClientRect();
            const words = (button.textContent ?? "").trim();
            if (a.width === 0 || a.right > s.right + 0.5)
              return `${words}: arrow cut by its button`;
            const meet =
              a.left < f.right - 0.5 &&
              a.right > f.left + 0.5 &&
              a.top < f.bottom - 0.5 &&
              a.bottom > f.top + 0.5;
            return meet ? `${words}: arrow ${Math.round(a.right - f.left)} px over its filter` : "";
          })
        );
        if (read !== "") overlaps.push(read);
      }
      return overlaps;
    };

    await page.setViewportSize(DESKTOP);
    await readFloors({ backlog: 200, none: 260 }, "the seed's own keys");

    const wide = await writeWideKeys();
    await readFloors({ backlog: 155, none: 240 }, "a 12-character key");
    await page.goto(PRIORITIES_PATH);
    for (const [tab, name] of [
      ["none", NO_PRIORITY_TABLE],
      ["backlog", BACKLOG_TABLE],
    ] as const) {
      await chooseTab(page, tab);
      const table = page.getByRole("table", { exact: true, name });
      const rowOf = (key: string) => table.locator(`tr[data-issue-row][aria-label^="${key} "]`);
      const first = claimed[0];
      if (first === undefined) throw new Error("no claimed issue was written");
      await expect(rowOf(tab === "none" ? first.unplaced : first.backlog)).toBeVisible();
      await expect(rowOf(tab === "none" ? wide.active : wide.backlog)).toBeVisible();
      const fit = await settledValue(`the ${tab} tab's columns`, () => columnFit(table));
      soft(
        fit.wide,
        `at 1280 no column of the ${tab} tab but Title is wider than its widest header or cell needs`
      ).toEqual([]);
      let wrapped = 0;
      for (const one of claimed) {
        const chip = rowOf(tab === "none" ? one.unplaced : one.backlog).getByTestId("issue-claim");
        await expect(chip).toBeVisible();
        const read = await settledValue(`the ${tab} tab's claim chip of ${one.holder}`, () =>
          chip.evaluate((element) => {
            const cell = element.closest("td")?.getBoundingClientRect();
            const parts = [element, ...element.querySelectorAll("*")].filter(
              (part) =>
                part.getBoundingClientRect().width > 0 &&
                (part.scrollWidth > part.clientWidth || part.scrollHeight > part.clientHeight)
            );
            const box = element.getBoundingClientRect();
            const range = document.createRange();
            range.selectNodeContents(element);
            const half = Number.parseFloat(getComputedStyle(element).lineHeight) / 2 || 8;
            const sorted = [...range.getClientRects()]
              .filter((rect) => rect.width > 0 && rect.height > 0)
              .map((rect) => rect.top)
              .sort((a, b) => a - b);
            const tops = sorted.filter(
              (top, at) => at === 0 || top - (sorted[at - 1] ?? top) > half
            );
            return {
              cut: parts.map(
                (part) =>
                  `${part.tagName.toLowerCase()} ${(part.textContent ?? "").trim().slice(0, 24)}`
              ),
              insideCell: cell !== undefined && box.right <= cell.right + 0.5,
              lines: tops.length,
              radius: Number.parseFloat(getComputedStyle(element).borderTopLeftRadius),
            };
          })
        );
        soft(
          { cut: read.cut, insideCell: read.insideCell },
          `the ${tab} tab draws the claim chip of ${one.holder} whole`
        ).toEqual({ cut: [], insideCell: true });
        if (read.lines > 1) {
          wrapped += 1;
          soft(
            read.radius,
            `the ${tab} tab's claim chip of ${one.holder}, on ${read.lines} lines, has a corner radius of at most 8 px`
          ).toBeLessThanOrEqual(8);
        }
      }
      if (tab === "backlog") {
        soft(
          wrapped,
          "at least one claim chip of the backlog-or-icebox tab takes more than one line"
        ).toBeGreaterThan(0);
      }
      soft(
        await arrowsOverFilters(table),
        `at 1280 each header's sort arrow on the ${tab} tab stands clear of its filter`
      ).toEqual([]);
    }
    await page.goto(PRIORITIES_PATH);
    const order = page.getByRole("table", { exact: true, name: "Priorities table" });
    await expect(order.getByRole("row").nth(1)).toBeVisible();
    soft(
      await arrowsOverFilters(order),
      "at 1280 each header's sort arrow on the Priorities tab stands clear of its filter"
    ).toEqual([]);
    await page.goto(`/priorities/${seed.ids[0]}`);
    const work = section(page, "Work advancing this priority");
    await expect(work.getByRole("row", { name: /Under #1 in retro$/ })).toBeVisible();
    soft(
      await settledValue("the bar over #1's work at 1280", () => cutNames(work)),
      "at 1280 the bar over a priority's work cuts no status's name"
    ).toEqual([]);

    await page.setViewportSize(PHONE);
    await page.reload();
    await expect(work.getByRole("row", { name: /Under #1 in retro$/ })).toBeVisible();
    soft(
      await settledValue("the bar over #1's work at 390", () => cutNames(work)),
      "at 390 the bar over a priority's work cuts no status's name"
    ).toEqual([]);
    soft(
      await settledValue("the counts of the bar over #1's work at 390", () => countsOutside(work)),
      "at 390 the bar over a priority's work draws every count inside the bar"
    ).toEqual([]);
    await page.goto(PRIORITIES_PATH);
    for (const tab of ["none", "backlog"] as const) {
      await chooseTab(page, tab);
      const panel = page.getByRole("tabpanel");
      await expect(panel.locator("tbody tr[data-issue-row]").first()).toBeVisible();
      soft(
        await settledValue(`the ${tab} tab's bar at 390`, () => cutNames(panel)),
        `at 390 the ${tab} tab's bar cuts no status's name`
      ).toEqual([]);
      soft(
        await settledValue(`the counts of the ${tab} tab's bar at 390`, () => countsOutside(panel)),
        `at 390 the ${tab} tab's bar draws every count inside the bar`
      ).toEqual([]);
    }
  } finally {
    await context.close();
  }
});

test("on a phone 360 px wide the status strip under a priority's work draws every status's name whole in its legend", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const priority = await createPriority({ owner: "alice", title: "Work in every open status" });
  const statuses = [
    "triage",
    "icebox",
    "backlog",
    "todo",
    "in_progress",
    "testing",
    "needs_review",
    "retro",
  ] as const;
  for (const status of statuses) {
    const issue = await createIssue({
      advances: [priority.id],
      force: true,
      project: "CORE",
      title: `Work standing in ${status}`,
    });
    if (status !== "triage") await patchIssue(issue.key, { status });
  }
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 800, width: 360 });
    await page.goto(`/priorities/${priority.id}`);
    const work = page
      .getByTestId("main-content")
      .getByRole("region", { name: "Work advancing this priority" });
    const bar = work.getByRole("group", { name: "Issues by status" });
    await expect(bar.getByRole("button")).toHaveCount(statuses.length);
    const legend = await settledValue("the status strip's legend at 360 px", () =>
      bar.evaluate((fieldset) => {
        const strip = fieldset.closest('[data-testid="issues-table-status"]');
        const drawn = [...(fieldset.nextElementSibling?.querySelectorAll("li") ?? [])].filter(
          (item) => getComputedStyle(item).visibility !== "hidden"
        );
        const cut = drawn.flatMap((item) => {
          const name = item.lastElementChild;
          const box = item.getBoundingClientRect();
          const clips: Element[] = strip === null ? [] : [strip];
          for (let up = item.parentElement; up !== null && up !== strip; up = up.parentElement) {
            if (getComputedStyle(up).overflowY !== "visible") clips.push(up);
          }
          const outside = clips.some((clip) => {
            const edge = clip.getBoundingClientRect();
            return box.top < edge.top - 0.5 || box.bottom > edge.bottom + 0.5;
          });
          const whole = name !== null && name.scrollWidth <= name.clientWidth;
          return outside || !whole ? [item.textContent ?? ""] : [];
        });
        return {
          cut,
          lines: new Set(drawn.map((item) => Math.round(item.getBoundingClientRect().top))).size,
          names: drawn.map((item) => item.textContent ?? ""),
        };
      })
    );
    expect(legend.names, "the names the legend draws, in the bar's order").toEqual([
      "Triage",
      "Icebox",
      "Backlog",
      "Todo",
      "In progress",
      "Testing",
      "Needs review",
      "Retro",
    ]);
    expect(legend.lines, "the lines the legend's names take at 360 px").toBe(3);
    expect(legend.cut, "the names the legend cuts off or draws past its box").toEqual([]);
    await expect.poll(() => documentOverflow(page)).toBeLessThanOrEqual(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a project and one issue written, and the tab read at three sizes.
test("a project's Issues tab draws 28 px controls at 1280, one line at 900, and 36 px controls with 44×44 px touch areas on a phone", async ({
  browser,
}) => {
  await createProject({ key: "TOOLS", name: "Tools" });
  await createIssue({ project: "TOOLS", title: "An issue the table draws" });
  const toolbar = (page: Page) =>
    page.getByRole("searchbox", { exact: true, name: "Search issues" }).evaluate((box) =>
      [
        ...(box
          .closest('[data-control="control-row"]')
          ?.querySelectorAll("input, select, button") ?? []),
      ]
        .filter((control) => control.getBoundingClientRect().height > 0)
        .map((control) => {
          const rect = control.getBoundingClientRect();
          return {
            bottom: rect.bottom,
            height: rect.height,
            name: (
              control.getAttribute("aria-label") ??
              (control.tagName === "SELECT"
                ? control.closest("label")?.firstChild?.textContent
                : control.textContent) ??
              ""
            ).trim(),
            top: rect.top,
          };
        })
    );
  const named = ["Search issues", "View", "Columns", "Filter"];
  const soft = expect.configure({ soft: true });
  const assertNamed = (controls: readonly { name: string }[], where: string) => {
    soft(
      named.filter((name) => !controls.some((control) => control.name.startsWith(name))),
      `${where}: the toolbar draws ${named.join(", ")}`
    ).toEqual([]);
  };
  const open = async (page: Page, size: { height: number; width: number }) => {
    await page.setViewportSize(size);
    await page.goto("/projects/TOOLS/issues");
    await expect(page.getByRole("searchbox", { exact: true, name: "Search issues" })).toBeVisible();
  };
  const readSizes = async (page: Page, where: string, coarse: boolean) => {
    const pointer = coarse ? "coarse" : "fine";
    expect(
      await page.evaluate((kind) => matchMedia(`(pointer: ${kind})`).matches, pointer),
      `${where}: primary pointer is not ${pointer}`
    ).toBe(true);
    const bar = controlRow(page.getByTestId("main-content")).filter({
      has: page.getByRole("searchbox", { exact: true, name: "Search issues" }),
    });
    const controls = await settledValue(
      `${where}: the Issues tab's controls`,
      async () => (await readBar(bar, coarse)).controls
    );
    assertNamed(controls, where);
    expectControlSizes(controls, `${where}: the Issues tab's toolbar`, coarse);
  };
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await open(page, DESKTOP);
    await readSizes(page, "at 1280", false);

    await open(page, { height: 800, width: 900 });
    const narrow = await settledValue("at 900: the Issues tab's toolbar", () => toolbar(page));
    assertNamed(narrow, "at 900");
    const box = narrow.find((control) => control.name === "Search issues");
    if (box === undefined) throw new Error("at 900 the toolbar draws no search box");
    const centre = (box.top + box.bottom) / 2;
    soft(
      narrow
        .filter((control) => Math.abs((control.top + control.bottom) / 2 - centre) > 1)
        .map((control) => control.name.slice(0, 20)),
      "at 900 every control shares the search box's line"
    ).toEqual([]);
  } finally {
    await context.close();
  }

  const phoneContext = await asUser(browser, "alice", devices["iPhone 13"]);
  try {
    const page = await phoneContext.newPage();
    await open(page, PHONE);
    await readSizes(page, "at 390", true);
  } finally {
    await phoneContext.close();
  }
});

// SLOW(>=2s): the seed, and five pages read at two sizes.
test("no tab of the priorities page, no priority's page and no issue header uses the word the person refused", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const refused = "(?<![sS])p[a]rk";
  const holding = (page: Page) =>
    page.evaluate((source) => {
      const word = new RegExp(source, "i");
      const text = document.body.innerText.split("\n").filter((line) => word.test(line));
      const attributes = [...document.querySelectorAll("[title], [aria-label]")].flatMap(
        (element) =>
          ["title", "aria-label"]
            .map((name) => element.getAttribute(name) ?? "")
            .filter((value) => word.test(value))
            .map((value) => `${element.tagName.toLowerCase()} ${value}`)
      );
      const where = [document.title, window.location.href].filter((value) => word.test(value));
      return [...text, ...attributes, ...where].map((value) => value.trim().slice(0, 120));
    }, refused);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const soft = expect.configure({ soft: true });
    for (const [size, where] of [
      [DESKTOP, "at 1280"],
      [PHONE, "at 390"],
    ] as const) {
      await page.setViewportSize(size);
      await page.goto(PRIORITIES_PATH);
      for (const tab of ["order", "none", "backlog"] as const) {
        await chooseTab(page, tab);
        await expect(page.getByRole("table")).toBeVisible();
        soft(
          await settledValue(`${where}: the ${tab} tab`, () => holding(page)),
          `${where}: the ${tab} tab holds no line, title, label or address with the word`
        ).toEqual([]);
      }
      await page.goto(`/priorities/${seed.ids[2]}`);
      await expect(titleHeading(page)).toHaveText(seed.titles[2] ?? "");
      await expect(
        section(page, "Work advancing this priority").getByRole("row").nth(1)
      ).toBeVisible();
      soft(
        await settledValue(`${where}: #3's page`, () => holding(page)),
        `${where}: a priority's page holds no line, title, label or address with the word`
      ).toEqual([]);
      await page.goto(`/issues/${seed.archive}`);
      await expect(page.getByText("Ledger archive").first()).toBeVisible();
      await openIssueDetails(page);
      soft(
        await settledValue(`${where}: the archive's page`, () => holding(page)),
        `${where}: an issue's header holds no line, title, label or address with the word`
      ).toEqual([]);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, two reloads, and two writes read back from the server.
test("what a reader types into a priority survives a reload made before the typing rests", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.clock.install();
    await page.goto(`/priorities/${seed.ids[0]}`);
    const stored = async () =>
      (await listPriorities()).priorities?.find((one) => one.id === seed.ids[0]);

    const title = titleHeading(page);
    await expect(title).toHaveText(seed.titles[0]);
    await pauseClock(page);
    await title.click();
    await expect(page.getByRole("textbox", { name: "Title" })).toBeFocused();
    await page.keyboard.press("End");
    await page.keyboard.type(" now");
    await page.reload();
    await page.clock.resume();
    await expect.poll(async () => (await stored())?.title).toBe(`${seed.titles[0]} now`);

    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor).toContainText("nothing is waiting on one");
    await pauseClock(page);
    await editor.click();
    await page.keyboard.press("ControlOrMeta+End");
    await page.keyboard.type(" Typed before the reload.");
    await page.reload();
    await page.clock.resume();
    await expect
      .poll(async () => (await stored())?.description ?? "")
      .toContain("Typed before the reload.");
    await expect(editor).toContainText("Typed before the reload.");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a priority written, and two pages read.
test("a person reads a description nested 4,000 deep on its priority's page and in its open row", async ({
  browser,
}) => {
  const deep = await createPriority({ description: NESTED, owner: "alice", title: "Nested deep" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const soft = expect.configure({ soft: true });
    const drawnWhole = async (editor: Locator, where: string) => {
      await soft(editor, `${where} draws the description`).toBeVisible({ timeout: 30_000 });
      soft(
        (await editor.allTextContents()).join("").length,
        `${where} draws every character of the server's reading of it`
      ).toBe(NESTED.length);
      await soft(
        page.getByText(/could not be drawn/),
        `${where} says nothing of a description it could not draw`
      ).toHaveCount(0);
    };
    await page.goto(`/priorities/${deep.id}`);
    await drawnWhole(
      page.getByRole("textbox", { exact: true, name: "Description" }),
      "the priority's own page"
    );
    await page.goto(PRIORITIES_PATH);
    await page.getByRole("button", { name: "Open #1 Nested deep" }).click();
    await drawnWhole(
      page.getByRole("textbox", { exact: true, name: "Description of #1" }),
      "its open row"
    );
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three priorities written, three pages read, and two writes awaited.
test("a writer's keystroke on a description the editor cannot keep whole writes nothing, and a one-word edit keeps the rest", async ({
  browser,
}) => {
  const withHtml = "## Plan\n\n<div>held as HTML</div>\n\n- first host\n- second host";
  const plain = "## Plan\n\n- first host\n- second host\n\nShip **every** host, *then* check.";
  const deep = await createPriority({ description: NESTED, owner: "alice", title: "Nested deep" });
  const held = await createPriority({ description: withHtml, owner: "alice", title: "Holds HTML" });
  const kept = await createPriority({ description: plain, owner: "alice", title: "Plain plan" });
  const stored = async (id: string) =>
    (await listPriorities()).priorities?.find((row) => row.id === id)?.description;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const soft = expect.configure({ soft: true });
    const readOnly = async (words: string, where: string) => {
      await expect(page.getByText(words, { exact: false }).first()).toBeVisible({
        timeout: 30_000,
      });
      await soft(
        page.locator('[contenteditable="true"]', { hasText: words }),
        `${where} offers its description to no keystroke`
      ).toHaveCount(0);
    };
    const typeInto = async (words: string) => {
      await page.getByText(words, { exact: false }).first().click();
      await page.keyboard.press("End");
      await page.keyboard.type("x");
      await page.keyboard.press("Tab");
    };

    await page.clock.install();

    await page.goto(`/priorities/${kept.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor).toBeVisible();
    await placeCaretAtEnd(editor);
    await page.keyboard.type(" Done.");
    await editor.blur();
    await expect.poll(() => stored(kept.id), { timeout: 15_000 }).not.toBe(plain);
    const written = (await stored(kept.id)) ?? "";
    soft(written, "the edit escapes no character").not.toContain("\\");
    soft(written, "the heading is still a heading").toMatch(/^## Plan$/m);
    soft(written, "the list's items are still a list's").toMatch(
      /^[-*] first host\n[-*] second host$/m
    );
    soft(written, "the stars are still stars").toContain(
      "Ship **every** host, *then* check. Done."
    );

    const writesOut = new Set<Request>();
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      if (request.method() !== "GET" && pathname.startsWith("/api/v1/priorities/")) {
        writesOut.add(request);
      }
    });
    page.on("requestfinished", (request) => writesOut.delete(request));
    page.on("requestfailed", (request) => writesOut.delete(request));
    for (const [priority, text, words, where] of [
      [deep, NESTED, "*a *a *a", "a description nested 4,000 deep"],
      [held, withHtml, "first host", "a description holding a block of HTML"],
    ] as const) {
      await page.goto(`/priorities/${priority.id}`);
      await expect(editor).toBeVisible({ timeout: 30_000 });
      await readOnly(words, where);
      await typeInto(words);
      await spendPageClock(
        page,
        5_000,
        () => writesOut.size,
        0,
        `a write after a keystroke in ${where} never ended`
      );
      soft(await stored(priority.id), `a keystroke in ${where} writes nothing`).toBe(text);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a priority written, its page read twice, and a write awaited.
test("a person's edit of a description keeps a hard break before inline HTML, stored and drawn as a line break", async ({
  browser,
}) => {
  const { markdown, reading } = BREAK_BEFORE_HTML;
  const breakParagraph = markdown.split("\n\n")[0];
  const sides = breakParagraph.split("\\\n");
  const [word, typed] = ["here", "changed"];
  const priority = await createPriority({
    description: markdown,
    owner: "alice",
    title: "Hard break before HTML",
  });
  const stored = async () =>
    (await listPriorities()).priorities?.find((one) => one.id === priority.id)?.description ?? "";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const soft = expect.configure({ soft: true });
    await priorityPage(page);
    await page.goto(`/priorities/${priority.id}`);

    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    const paragraphs = editor.locator("p");
    await expectParagraphReadings(editor, reading.paragraphs);
    expect(await aroundBreak(paragraphs.first()), "the break as the page opens").toEqual(sides);

    await placeCaretIn(editor, "after", word);
    for (let at = 0; at < word.length; at += 1) await page.keyboard.press("Backspace");
    await page.keyboard.type(typed);
    const edited = reading.paragraphs[1].text.replace(word, typed);
    await expect(paragraphs.last()).toHaveText(edited);
    await editor.blur();

    await expect.poll(stored).toContain(typed);
    const written = await stored();
    soft(written, "the break stored before the HTML").toContain(breakParagraph);
    soft(written, "a space stored for the break's line ending").not.toContain(
      breakParagraph.replace("\n", " ")
    );

    await page.reload();
    await expect(paragraphs.last()).toHaveText(edited);
    soft(await aroundBreak(paragraphs.first()), "the break drawn after a reload").toEqual(sides);
    await soft(paragraphs.first(), "a backslash drawn after a reload").not.toContainText("\\");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a priority written, her typing held, his write, and the page's answer awaited.
test("another person's description the editor cannot keep whole, landing while the reader types, is not written over", async ({
  browser,
}) => {
  const plain = "## Plan\n\n- first host\n- second host";
  const withHtml = "## Plan\n\n<div>held as HTML</div>\n\n- first host\n- second host";
  const raced = await createPriority({ description: plain, owner: "alice", title: "Raced plan" });
  const stored = async () =>
    (await listPriorities()).priorities?.find((row) => row.id === raced.id)?.description;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    await page.goto(`/priorities/${raced.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor).toContainText("second host");
    await pauseClock(page);
    await editor.click();
    await page.keyboard.press("ControlOrMeta+End");
    await page.keyboard.type(" typed");
    await patchPriority(raced.id, { description: withHtml }, { login: "bob" });
    await page.clock.resume();
    await expect(page.getByText("held as HTML").first()).toBeVisible();
    await expect(
      page.getByRole("alert", { name: "Description, changed by another person" })
    ).toContainText("second host typed");
    expect(await stored()).toBe(withHtml);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, a description typed and the tab closed at once, and the server read.
test("what a reader types into a priority's description is written as the tab closes", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.clock.install();
    await page.goto(`/priorities/${seed.ids[0]}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor).toContainText("nothing is waiting on one");
    await pauseClock(page);
    await editor.click();
    await page.keyboard.press("ControlOrMeta+End");
    await page.keyboard.type(" Typed before the tab closed.");
    await page.close();
    await expect
      .poll(
        async () =>
          (await listPriorities()).priorities?.find((one) => one.id === seed.ids[0])?.description ??
          ""
      )
      .toContain("Typed before the tab closed.");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, a write held until another person's lands, and a reload that resumes one.
test("a priority write another person's change refused leaves no 'Not saved' line and no Retry of the refused text", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    const refused: string[] = [];
    page.on("response", (answer) => {
      const sent = answer.request();
      if (sent.method() === "PATCH" && sent.url().endsWith(`/api/v1/priorities/${seed.ids[0]}`)) {
        if (answer.status() === 409) refused.push(sent.postData() ?? "");
      }
    });
    const heading = titleHeading(page);
    const title = page.getByRole("textbox", { name: "Title" });
    const notice = page.getByRole("alert", { name: "Title, changed by another person" });

    let first = true;
    await page.route(`**/api/v1/priorities/${seed.ids[0]}`, async (route) => {
      if (route.request().method() === "PATCH" && first) {
        first = false;
        await patchPriority(seed.ids[0], { title: "Bob's rename" }, { login: "bob" });
      }
      await route.continue();
    });
    await page.goto(`/priorities/${seed.ids[0]}`);
    await expect(heading).toHaveText(seed.titles[0]);
    await heading.click();
    await page.keyboard.press("End");
    await page.keyboard.type(" first");
    await title.blur();
    await expect(notice).toContainText(`${seed.titles[0]} first`);
    await expect.poll(() => refused.length).toBe(1);
    const used = page.waitForResponse(
      (answer) =>
        answer.request().method() === "PATCH" &&
        answer.url().endsWith(`/api/v1/priorities/${seed.ids[0]}`)
    );
    await notice.getByRole("button", { name: "Use my text" }).click();
    await used;
    await expect
      .poll(
        async () =>
          (await listPriorities()).priorities?.find((one) => one.id === seed.ids[0])?.title
      )
      .toBe(`${seed.titles[0]} first`);
    await expect(page.getByTestId("pending-writes")).toHaveCount(0);
    await expect(page.getByText(/^Not saved/)).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(0);
    await page.unroute(`**/api/v1/priorities/${seed.ids[0]}`);

    let hold = true;
    await page.route(`**/api/v1/priorities/${seed.ids[0]}`, async (route) => {
      if (route.request().method() === "PATCH" && hold) {
        hold = false;
        return;
      }
      await route.continue();
    });
    await heading.click();
    await page.keyboard.press("End");
    await page.keyboard.type(" second");
    await title.blur();
    await patchPriority(seed.ids[0], { title: "Bob's second rename" }, { login: "bob" });
    await page.reload();
    await expect(heading).toHaveText("Bob's second rename");
    await expect.poll(() => refused.length).toBe(2);
    await expect(notice).toContainText(`${seed.titles[0]} first second`);
    await expect(page.getByText(/^Not saved/)).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(0);
    expect(new Set(refused).size).toBe(refused.length);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed and three issue pages.
test("an issue's header names the priorities it advances and links to each", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(`/issues/${seed.rollout}`);
    await openIssueDetails(page);
    const header = page.getByTestId("issue-header");
    const stateRow = header.getByTestId("issue-state-actions");
    const advancesRow = issueDetailsRow(page, "advances");
    const line = chipsLine(page);
    const link = line.getByRole("link", { name: `#1 ${seed.titles[0]}` });
    await expect(link).toBeVisible();
    await expect(link).toHaveText("#1");
    await expect(link).toHaveAttribute("title", seed.titles[0]);
    await expect(link.locator("span")).toHaveCSS("border-top-style", "solid");
    await expect(advancesRow).toContainText("Advances");
    await expect(line).not.toContainText("Advances");
    await expect(stateRow.getByTestId("issue-advances")).toHaveCount(0);
    for (const size of [WIDE, PHONE]) {
      await page.setViewportSize(size);
      await expect
        .poll(() =>
          stateRow.evaluate((row) => {
            const style = getComputedStyle(row);
            return {
              overflow: style.overflowX,
              past: row.scrollWidth - row.clientWidth,
              wrap: style.flexWrap,
            };
          })
        )
        .toEqual({ overflow: "visible", past: 0, wrap: "wrap" });
      const rowBox = await advancesRow.boundingBox();
      const chipsBox = await line.boundingBox();
      const right = (chipsBox?.x ?? Number.NaN) + (chipsBox?.width ?? 0);
      expect(chipsBox?.x ?? Number.NaN).toBeGreaterThanOrEqual(0);
      expect(right).toBeLessThanOrEqual((rowBox?.x ?? Number.NaN) + (rowBox?.width ?? 0));
      expect(right).toBeLessThanOrEqual(size.width);
      await expect.poll(() => documentOverflow(page)).toBeLessThanOrEqual(0);
      if (size === PHONE) {
        const gap = await line.evaluate((element) => {
          const chips = element.querySelectorAll('[data-layout-group="advances"] > a > span');
          const chip = chips.item(chips.length - 1)?.getBoundingClientRect();
          const square = element
            .querySelector('button[aria-label="Edit priorities"] > span')
            ?.getBoundingClientRect();
          return chip === undefined || square === undefined ? null : square.left - chip.right;
        });
        expect(gap).not.toBeNull();
        expect(Math.abs((gap ?? Number.NaN) - 8)).toBeLessThanOrEqual(1);
      }
    }
    await priorityPage(page);
    await link.click();
    await expect(page).toHaveURL(`/priorities/${seed.ids[0]}`);
    await expect(titleHeading(page)).toHaveText(seed.titles[0]);

    await page.goto(`/issues/${seed.clock}`);
    await openIssueDetails(page);
    await expect(chipsLine(page).getByRole("link")).toHaveCount(0);
    await expect(chipsLine(page)).not.toContainText("Advances");
    await expect(page.getByRole("button", { name: "Edit priorities" })).toBeVisible();

    await page.goto(`/issues/${seed.child}`);
    await openIssueDetails(page);
    const inherited = chipsLine(page);
    const inheritedChip = inherited.getByRole("link", { name: `#3 ${seed.titles[2]}` });
    await expect(inheritedChip).toBeVisible();
    await expect(inheritedChip).toHaveText("#3");
    await expect(inheritedChip).toHaveAccessibleName(`#3 ${seed.titles[2]}, inherited`);
    await expect(inheritedChip).toHaveAttribute(
      "title",
      `${seed.titles[2]}, inherited from an issue above`
    );
    await expect(inheritedChip.locator("span")).toHaveCSS("border-top-style", "dashed");
    await page.getByRole("button", { name: "Edit priorities" }).click();
    const offered = page.getByRole("listbox", { name: "Priorities options" });
    await expect(
      offered.getByRole("option", { exact: true, name: `#1 ${seed.titles[0]}` })
    ).toBeVisible();
    await expect(offered.getByRole("option", { name: `#3 ${seed.titles[2]}` })).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(offered).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, five writes, and the margin read for its history and for what it lacks.
test("a priority's margin is its history alone, newest first, each act with who made it and when", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  await patchPriority(seed.ids[0], { owner: "bob" });
  const retitled = "Ship the daemon everywhere, and prove it";
  await patchPriority(seed.ids[0], { title: retitled });
  for (const text of ["Every machine.", "Every machine runs it.", "Every machine runs the daemon."])
    await patchPriority(seed.ids[0], { description: text });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(`/priorities/${seed.ids[0]}`);
    const margin = page.getByRole("complementary", { name: "Margin" });
    const entries = margin.getByRole("listitem");
    await expect(margin).toContainText(`wrote the title “${retitled}”`);

    await expect(page.getByRole("tablist")).toHaveCount(0);
    await expect(page.getByRole("tab")).toHaveCount(0);

    await expect(margin.getByRole("combobox")).toHaveCount(0);
    await expect(margin.getByRole("listbox")).toHaveCount(0);
    await expect(margin.locator("select")).toHaveCount(0);
    for (const word of ["Words anyone wrote", "Questions", "Pinned"]) {
      await expect(margin).not.toContainText(word);
    }
    await expect(margin.getByRole("button", { name: /pin/i })).toHaveCount(0);
    await expect(margin.getByRole("link", { name: /pin|document/i })).toHaveCount(0);
    await expect(margin).not.toContainText(/document/i);

    const acts = await getPriorityHistory(seed.ids[0]);
    expect(acts.slice(0, 5).map((act) => act.field)).toEqual([
      "description",
      "description",
      "description",
      "title",
      "owner",
    ]);
    expect(acts[3]?.value).toBe(retitled);
    expect(acts[4]?.value).toBe("bob");
    const shown = acts.filter((act) => act.field !== "visibility");
    const listed = shown.filter((act, at) => {
      const newer = shown[at - 1];
      return (
        newer === undefined ||
        act.field === "advances" ||
        newer.field !== act.field ||
        newer.actor.kind !== act.actor.kind ||
        newer.actor.id !== act.actor.id
      );
    });
    expect(listed.slice(0, 3)).toEqual([acts[0], acts[3], acts[4]]);
    await expect(entries).toHaveCount(listed.length);
    for (const [place, act] of listed.entries()) {
      const entry = entries.nth(place);
      await expect(entry).toContainText(act.actor.id);
      await expect(entry.locator("time")).toHaveAttribute("datetime", act.at);
    }
    await expect(entries.nth(0)).toContainText("wrote the description");
    await expect(entries.nth(1)).toContainText(`wrote the title “${retitled}”`);
    await expect(entries.nth(2)).toContainText("wrote the owner “bob”");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, a relation written and retracted from an issue, and three pages that
test("a person places an issue under a priority from the issue and takes it off again", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(`/issues/${seed.clock}`);
    await openIssueDetails(page);

    const picker = chipsLine(page).getByRole("button", { name: "Edit priorities" });
    const option = page
      .getByRole("listbox", { name: "Priorities options" })
      .getByRole("option", { exact: true, name: `#2 ${seed.titles[1]}` });
    await picker.click();
    await option.click();
    await expect(option).toHaveAttribute("aria-selected", "true");
    await picker.click();
    const named = chipsLine(page).getByRole("link", { name: `#2 ${seed.titles[1]}` });
    await expect(named).toBeVisible();
    await page.reload();
    await expect(named).toBeVisible();

    await page.goto(`/priorities/${seed.ids[1]}`);
    const work = section(page, "Work advancing this priority");
    await expectRowNames(work, [
      `${seed.clock} Audit the clock`,
      `${seed.queue} Review queue triage`,
    ]);

    await page.goto(`/issues/${seed.clock}`);
    await openIssueDetails(page);
    await expect(named).toBeVisible();
    await picker.click();
    await expect(option).toHaveAttribute("aria-selected", "true");
    await option.click();
    await picker.click();
    await expect(chipsLine(page).getByRole("link")).toHaveCount(0);
    await page.reload();
    await expect(chipsLine(page).getByRole("link")).toHaveCount(0);
    await page.goto(`/priorities/${seed.ids[1]}`);
    await expectRowNames(section(page, "Work advancing this priority"), [
      `${seed.queue} Review queue triage`,
    ]);

    const entries = page.getByRole("complementary", { name: "Margin" }).getByRole("listitem");
    await expect
      .poll(() => entries.nth(0).innerText())
      .toContain(`retracted the relation to the issue ${seed.clock}`);
    await expect.poll(() => entries.nth(0).innerText()).toContain("alice");
    await expect
      .poll(() => entries.nth(1).innerText())
      .toContain(`related the issue ${seed.clock}`);
    await expect.poll(() => entries.nth(1).innerText()).toContain("alice");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the seed, an issue page held open across another person's delete, a write from its
test("another person's delete of a priority leaves an open issue page, whose next write lands", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  await patchIssue(seed.smoke, { advances: [seed.ids[0], seed.ids[2]] });
  const alice = await asUser(browser, "alice");
  try {
    const reader = await alice.newPage();
    await priorityPage(reader);
    await reader.goto(`/issues/${seed.smoke}`);
    await reader.evaluate(() => {
      document.documentElement.dataset.heldOpen = "yes";
    });
    await openIssueDetails(reader);
    const line = reader.getByTestId("issue-advances");
    const kept = line.getByRole("link", { name: `#1 ${seed.titles[0]}` });
    const deleted = line.locator(`a[href="/priorities/${seed.ids[2]}"]`);
    await expect(kept).toBeVisible();
    await expect(deleted).toHaveText("#3");
    await expect(deleted).toHaveAccessibleName(`#3 ${seed.titles[2]}`);

    await endPriority(seed.ids[2], { login: "bob" });
    await expect(deleted).toHaveCount(0);
    await expect(kept).toBeVisible();

    const picker = reader.getByRole("button", { name: "Edit priorities" });
    const offered = reader.getByRole("listbox", { name: "Priorities options" });
    await picker.click();
    await expect(
      offered.getByRole("option", { exact: true, name: `#1 ${seed.titles[0]}` })
    ).toHaveAttribute("aria-selected", "true");
    await offered.getByRole("option", { exact: true, name: `#2 ${seed.titles[1]}` }).click();
    await picker.click();
    const added = line.getByRole("link", { name: `#2 ${seed.titles[1]}` });
    await expect(added).toBeVisible();
    expect(await reader.evaluate(() => document.documentElement.dataset.heldOpen)).toBe("yes");

    await expect
      .poll(async () =>
        ((await getIssue(seed.smoke)).advances ?? []).map((entry) => entry.id).sort()
      )
      .toEqual([seed.ids[0], seed.ids[1]].sort());
    await reader.reload();
    await expect(kept).toBeVisible();
    await expect(added).toBeVisible();
    await expect(deleted).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the seed and one page read for what it does not draw.
test("a priority's page offers no versions and no delete, and carries no line about its order", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await priorityPage(page);
    await page.goto(`/priorities/${seed.ids[0]}`);
    const main = page.getByTestId("main-content");
    await expect(titleHeading(page)).toHaveText(seed.titles[0]);

    await expect(main.getByRole("button", { name: /version/i })).toHaveCount(0);
    await expect(main.getByRole("link", { name: /version/i })).toHaveCount(0);
    await expect(main.getByText(/\bv\d+\b/)).toHaveCount(0);
    await expect(main.getByRole("button", { name: /delete/i })).toHaveCount(0);
    await expect(main.getByRole("link", { name: /delete/i })).toHaveCount(0);

    await expect(main.getByText(/in the order/)).toHaveCount(0);
    await expect(main.getByText(/^#\d+$/)).toHaveCount(0);
    await expect(
      main.getByText(/\b(Active|In flight|Triage, Todo|Backlog, icebox) \d/)
    ).toHaveCount(0);
    await expect(main.getByRole("link", { exact: true, name: "Open in CORE" })).toHaveAttribute(
      "href",
      /^\/projects\/CORE\/issues\?/
    );
  } finally {
    await context.close();
  }
});

const TABLE_START = "## Plan\n\n- first host\n- second host";
const BOB_EXACT = "## Bob's plan\n\n- third host";
const BOB_HTML = "## Plan\n\n<div>bob's block</div>\n\n- first host";
const TITLE_START = "Raced title";
const BOB_TITLE = "Bob's rename";

type TableField = "description" | "title";

interface LoggedWrite {
  readonly expected: readonly string[];
  readonly text: string | undefined;
  readonly use: boolean;
  status?: number;
  answeredAt?: number;
}

interface LoggedRead {
  readonly sentAt: number;
  answeredAt?: number;
}

interface TableCell {
  readonly id: string;
  readonly field: TableField;
  readonly page: Page;
  readonly writes: LoggedWrite[];
  readonly reads: LoggedRead[];
  readonly others: string[];
  readonly taken: string[];
  using: boolean;
}

async function tableCell(page: Page, field: TableField, title: string): Promise<TableCell> {
  const made = await createPriority({
    description: TABLE_START,
    owner: "alice",
    title: field === "title" ? TITLE_START : title,
  });
  const cell: TableCell = {
    field,
    id: made.id,
    others: [],
    page,
    reads: [],
    taken: [],
    using: false,
    writes: [],
  };
  const sent = new Map<object, LoggedWrite>();
  const read = new Map<object, LoggedRead>();
  page.on("request", (request) => {
    if (request.method() !== "GET" || new URL(request.url()).pathname !== "/api/v1/priorities")
      return;
    const one: LoggedRead = { sentAt: Date.now() };
    cell.reads.push(one);
    read.set(request, one);
  });
  page.on("request", (request) => {
    if (request.method() !== "PATCH" || !request.url().endsWith(`/api/v1/priorities/${made.id}`))
      return;
    const body = request.postDataJSON() as Record<string, unknown>;
    const named = (body.expected as Record<string, string | string[]> | undefined)?.[field];
    const write: LoggedWrite = {
      expected: named === undefined ? [] : typeof named === "string" ? [named] : named,
      text: body[field] as string | undefined,
      use: cell.using,
    };
    cell.writes.push(write);
    sent.set(request, write);
  });
  page.on("response", (response) => {
    const write = sent.get(response.request());
    if (write !== undefined) {
      write.status = response.status();
      write.answeredAt = Date.now();
    }
    const one = read.get(response.request());
    if (one !== undefined) one.answeredAt = Date.now();
  });
  await page.goto(`/priorities/${made.id}`);
  await expect(page.getByRole("textbox", { exact: true, name: "Description" })).toContainText(
    "second host"
  );
  return cell;
}

async function openTableField(cell: TableCell, editor?: Locator): Promise<Locator> {
  if (editor !== undefined || cell.field === "description") {
    const control = editor ?? cell.page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(async () => {
      await control.click();
      await cell.page.keyboard.press("ControlOrMeta+End");
      expect(await control.evaluate(caretAtEnd), "the caret stands at the editor's end").toBe(true);
    }).toPass({ timeout: 5_000 });
    return control;
  }
  await titleHeading(cell.page).click();
  const box = cell.page.getByRole("textbox", { name: "Title" });
  await expect(box).toBeFocused();
  await cell.page.keyboard.press("End");
  return box;
}

function caretAtEnd(node: Element): boolean {
  const selection = window.getSelection();
  const anchor = selection?.anchorNode ?? null;
  if (selection?.isCollapsed !== true || anchor === null || !node.contains(anchor)) return false;
  const after = document.createRange();
  after.setStart(anchor, selection.anchorOffset);
  after.setEnd(node, node.childNodes.length);
  return after.toString() === "";
}

async function typeAndLeave(cell: TableCell, suffix: string, editor?: Locator): Promise<void> {
  const field = await openTableField(cell, editor);
  await cell.page.keyboard.type(suffix);
  await field.blur();
}

async function tableStored(cell: TableCell): Promise<string> {
  const row = (await listPriorities()).priorities?.find((one) => one.id === cell.id);
  return (cell.field === "title" ? row?.title : row?.description) ?? "";
}

async function otherWrites(cell: TableCell, text: string): Promise<void> {
  cell.others.push(text);
  await patchPriority(cell.id, cell.field === "title" ? { title: text } : { description: text }, {
    login: "bob",
  });
}

function tableNotice(cell: TableCell): Locator {
  const name = cell.field === "title" ? "Title" : "Description";
  return cell.page.getByRole("alert", { name: `${name}, changed by another person` });
}

async function useMyText(cell: TableCell): Promise<void> {
  cell.using = true;
  await tableNotice(cell)
    .getByRole("button", { name: /^Use (my|this) text$/ })
    .first()
    .click();
}

function checkWrites(cell: TableCell): void {
  const soft = expect.configure({ soft: true });
  const overwrote = cell.writes.filter(
    (write) =>
      write.status === 200 &&
      !write.use &&
      write.expected.some((text) => cell.others.includes(text) && !cell.taken.includes(text))
  );
  soft(overwrote, "no write of hers but Use my text replaced another person's text").toEqual([]);
  soft(
    cell.writes.filter((write) => /\\[<#*-]/.test(write.text ?? "")),
    "no write carries a reading's escapes"
  ).toEqual([]);
}

async function checkClean(cell: TableCell, suffix: string): Promise<void> {
  const soft = expect.configure({ soft: true });
  await soft
    .poll(() => tableStored(cell), { message: "her last text landed", timeout: 15_000 })
    .toContain(suffix);
  soft(
    cell.writes.filter((write) => write.status === 409).length,
    "no write of hers was refused"
  ).toBe(0);
  const landed = Math.max(0, ...cell.writes.map((write) => write.answeredAt ?? 0));
  await expect
    .poll(() => cell.reads.some((one) => one.sentAt > landed && one.answeredAt !== undefined), {
      message: "the page read the priorities after her last write's answer",
      timeout: 15_000,
    })
    .toBe(true);
  await cell.page.evaluate(
    () => new Promise((drawn) => requestAnimationFrame(() => requestAnimationFrame(drawn)))
  );
  await soft(tableNotice(cell), "no notice of another person's text").toHaveCount(0);
  checkWrites(cell);
}

async function checkLetGo(cell: TableCell, newer: string): Promise<void> {
  const soft = expect.configure({ soft: true });
  const field =
    cell.field === "title"
      ? titleHeading(cell.page)
      : cell.page.getByRole("textbox", { exact: true, name: "Description" });
  const landed = Math.max(0, ...cell.writes.map((write) => write.answeredAt ?? 0));
  await expect
    .poll(() => cell.reads.some((one) => one.sentAt > landed && one.answeredAt !== undefined), {
      message: "the page read the priorities after the Retry's answer",
      timeout: 15_000,
    })
    .toBe(true);
  await cell.page.evaluate(
    () => new Promise((drawn) => requestAnimationFrame(() => requestAnimationFrame(drawn)))
  );
  soft(await tableStored(cell), "the server holds her newer text").toContain(newer);
  await soft(field, "the field shows her newer text").toContainText(newer.trim());
  await soft(tableNotice(cell), "no notice of another person's text").toHaveCount(0);
  checkWrites(cell);
  await cell.page.reload();
  await expect(field).toContainText(newer.trim());
  soft(await tableStored(cell), "after a reload the server holds her newer text").toContain(newer);
  await soft(tableNotice(cell), "after a reload no notice of another person's text").toHaveCount(0);
}

function escapedForRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

async function checkStoppedKept(cell: TableCell, suffix: string): Promise<void> {
  checkWrites(cell);
  if ((await tableStored(cell)).includes(suffix)) return;
  const retry = pendingWrites(cell.page).getByRole("button", { exact: true, name: "Retry" });
  await expect(retry.first(), "her stopped write is still on the shell's line").toBeVisible();
  await retry.first().click();
  await expect
    .poll(
      () =>
        cell.writes.some((write) => write.status === 409 && (write.text ?? "").includes(suffix)),
      { message: "her stopped write's Retry was sent and refused 409", timeout: 15_000 }
    )
    .toBe(true);
  await expect(
    cell.page
      .getByRole("alert", { name: /changed by another person$/ })
      .filter({ hasText: suffix.trim() }),
    "one notice holds her stopped text"
  ).toHaveCount(1, { timeout: 15_000 });
  checkWrites(cell);
}

async function checkKept(cell: TableCell, suffix: string, theirs: string): Promise<void> {
  const soft = expect.configure({ soft: true });
  await expect(tableNotice(cell)).toHaveCount(1);
  await expect(tableNotice(cell)).toContainText(suffix.trim());
  soft(await tableStored(cell), "the server holds the other person's text").toBe(theirs);
  checkWrites(cell);
  await cell.page.reload();
  await soft(
    tableNotice(cell),
    "after a reload her text is still kept with the notice"
  ).toContainText(suffix.trim());
}

async function checkNotLost(cell: TableCell, suffix: string): Promise<void> {
  await cell.page.reload();
  const retry = pendingWrites(cell.page).getByRole("button", { exact: true, name: "Retry" });
  await expect
    .poll(async () => (await tableStored(cell)).includes(suffix) || (await retry.count()) > 0, {
      message: "her text is stored, or the shell offers its Retry, after a reload",
      timeout: 15_000,
    })
    .toBe(true);
  if (!(await tableStored(cell)).includes(suffix)) await retry.first().click();
  await expect
    .poll(
      async () =>
        (await tableStored(cell)).includes(suffix) ||
        (await tableNotice(cell).filter({ hasText: suffix.trim() }).count()) > 0,
      { message: "her text landed, or is kept in the field's notice", timeout: 15_000 }
    )
    .toBe(true);
}

async function holdTableWrites(cell: TableCell) {
  const release = Promise.withResolvers<void>();
  let held = 0;
  await cell.page.route(`**/api/v1/priorities/${cell.id}`, async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    held += 1;
    await release.promise;
    await route.fallback();
  });
  return { held: () => held, release: () => release.resolve() };
}

async function refuseTableWrites(cell: TableCell, reaches: boolean) {
  let first = true;
  let tried = 0;
  await cell.page.route(`**/api/v1/priorities/${cell.id}`, async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    if (first && reaches) {
      first = false;
      await route.fetch();
    }
    await route.fulfill({
      headers: { "Retry-After": "1" },
      json: { code: "DATABASE_BUSY", error: "the database is too busy to take this request" },
      status: 503,
    });
    tried += 1;
  });
  return {
    stop: async () => {
      await lateThenStop(cell, () => tried);
      await cell.page.unroute(`**/api/v1/priorities/${cell.id}`);
    },
  };
}

async function lateThenStop(cell: TableCell, tried: () => number): Promise<void> {
  await expect.poll(tried, { message: "the store tried the write" }).toBeGreaterThan(0);
  await cell.page.clock.fastForward(SEND_DEADLINE_MS + 1);
  const stop = pendingWrites(cell.page).getByRole("button", { exact: true, name: "Stop trying" });
  await expect(stop.first()).toBeVisible();
  await stop.first().click();
}

async function spendFiveSecondsAfterLeave(cell: TableCell): Promise<void> {
  await spendPageClock(
    cell.page,
    5_000,
    () => cell.writes.every((write) => write.status !== undefined),
    true,
    "a write of the field the page sent was never answered"
  );
}

async function holdTableReads(cell: TableCell) {
  let armed = false;
  let stopped = false;
  const release = Promise.withResolvers<void>();
  await cell.page.route("**/api/v1/priorities", async (route) => {
    if (armed && route.request().method() === "GET") await release.promise;
    return route.fallback();
  });
  cell.page.on("request", (request) => {
    if (request.method() !== "PATCH" || !request.url().endsWith(`/api/v1/priorities/${cell.id}`))
      return;
    if (stopped) release.resolve();
    else armed = true;
  });
  cell.page.once("close", () => release.resolve());
  return {
    stopped: () => {
      stopped = true;
    },
  };
}

async function olderDispatch(cell: TableCell): Promise<void> {
  await cell.page.route(
    (url) => url.pathname === `/api/v1/priorities/${cell.id}`,
    async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      const body = route.request().postDataJSON() as Record<string, unknown>;
      const named = (body.expected as Record<string, unknown> | undefined)?.[cell.field];
      if (!Array.isArray(named)) return route.fallback();
      return route.fulfill({
        json: {
          code: "INVALID_JSON",
          error: `invalid JSON body: json: cannot unmarshal array into Go struct field patchPriorityInput.expected.${cell.field} of type string`,
        },
        status: 400,
      });
    }
  );
}

async function retryEach(cell: TableCell, most: number): Promise<void> {
  const retry = pendingWrites(cell.page).getByRole("button", { exact: true, name: "Retry" });
  for (let pressed = 0; pressed < most; pressed++) {
    const offered = await settledValue("the Retries the shell offers", () => retry.count());
    if (offered === 0) break;
    const answered = cell.writes.filter((write) => write.status !== undefined).length;
    await retry.last().click();
    await expect
      .poll(
        async () =>
          cell.writes.filter((write) => write.status !== undefined).length > answered ||
          (await retry.count()) < offered,
        { message: "the Retry's write was answered or let go", timeout: 15_000 }
      )
      .toBe(true);
  }
}

const tableCells: {
  readonly name: string;
  readonly field: TableField;
  readonly slow?: boolean;
  readonly run: (cell: TableCell) => Promise<void>;
}[] = [
  {
    field: "description",
    name: "nothing out, another person's exact text arrives, then she edits",
    run: async (cell) => {
      await otherWrites(cell, BOB_EXACT);
      await expect(cell.page.getByText("third host").first()).toBeVisible();
      cell.taken.push(BOB_EXACT);
      await typeAndLeave(cell, " zero-a");
      await checkClean(cell, " zero-a");
    },
  },
  {
    field: "description",
    name: "nothing out, another person's inexact text arrives, then she presses a key",
    run: async (cell) => {
      await otherWrites(cell, BOB_HTML);
      await expect(cell.page.getByText("bob's block").first()).toBeVisible();
      await cell.page.getByText("first host").first().click();
      await cell.page.keyboard.type("x");
      await cell.page.keyboard.press("Tab");
      await spendFiveSecondsAfterLeave(cell);
      expect(await tableStored(cell)).toBe(BOB_HTML);
      expect(cell.writes).toEqual([]);
    },
  },
  {
    field: "title",
    name: "nothing out, another person renames the title, then she edits it",
    run: async (cell) => {
      await otherWrites(cell, BOB_TITLE);
      await expect(titleHeading(cell.page)).toHaveText(BOB_TITLE);
      cell.taken.push(BOB_TITLE);
      await typeAndLeave(cell, " zero-t");
      await checkClean(cell, " zero-t");
    },
  },
  {
    field: "description",
    name: "typing unwritten, she rests",
    run: async (cell) => {
      await openTableField(cell);
      await cell.page.keyboard.type(" one-a");
      await checkClean(cell, " one-a");
    },
  },
  {
    field: "description",
    name: "typing unwritten, another person's exact text arrives",
    run: async (cell) => {
      await pauseClock(cell.page);
      await openTableField(cell);
      await cell.page.keyboard.type(" one-b");
      await otherWrites(cell, BOB_EXACT);
      await cell.page.clock.resume();
      await checkKept(cell, " one-b", BOB_EXACT);
    },
  },
  {
    field: "description",
    name: "typing unwritten, another person's inexact text arrives",
    run: async (cell) => {
      await pauseClock(cell.page);
      await openTableField(cell);
      await cell.page.keyboard.type(" one-c");
      await otherWrites(cell, BOB_HTML);
      await cell.page.clock.resume();
      await checkKept(cell, " one-c", BOB_HTML);
    },
  },
  {
    field: "title",
    name: "typing unwritten, another person renames the title",
    run: async (cell) => {
      await pauseClock(cell.page);
      await openTableField(cell);
      await cell.page.keyboard.type(" one-t");
      await otherWrites(cell, BOB_TITLE);
      await cell.page.clock.resume();
      await checkKept(cell, " one-t", BOB_TITLE);
    },
  },
  {
    field: "description",
    name: "a write out, she types again and rests",
    run: async (cell) => {
      const held = await holdTableWrites(cell);
      await typeAndLeave(cell, " two-a");
      await expect.poll(held.held).toBe(1);
      await typeAndLeave(cell, " two-b");
      held.release();
      await checkClean(cell, " two-a two-b");
    },
  },
  {
    field: "description",
    name: "a write out, another person's exact text lands before it",
    run: async (cell) => {
      const held = await holdTableWrites(cell);
      await typeAndLeave(cell, " two-c");
      await expect.poll(held.held).toBe(1);
      await otherWrites(cell, BOB_EXACT);
      held.release();
      await checkKept(cell, " two-c", BOB_EXACT);
    },
  },
  {
    field: "description",
    name: "a write out, another person's inexact text lands before it",
    run: async (cell) => {
      const held = await holdTableWrites(cell);
      await typeAndLeave(cell, " two-d");
      await expect.poll(held.held).toBe(1);
      await otherWrites(cell, BOB_HTML);
      held.release();
      await checkKept(cell, " two-d", BOB_HTML);
    },
  },
  {
    field: "title",
    name: "a write out, another person's rename lands before it",
    run: async (cell) => {
      const held = await holdTableWrites(cell);
      await typeAndLeave(cell, " two-t");
      await expect.poll(held.held).toBe(1);
      await otherWrites(cell, BOB_TITLE);
      held.release();
      await checkKept(cell, " two-t", BOB_TITLE);
    },
  },
  {
    field: "description",
    name: "the last write landed, she edits again",
    run: async (cell) => {
      await typeAndLeave(cell, " three-a");
      await expect.poll(() => tableStored(cell)).toContain(" three-a");
      await typeAndLeave(cell, " three-b");
      await checkClean(cell, " three-a three-b");
    },
  },
  {
    field: "description",
    name: "the last write landed, another person's exact text arrives, then she edits",
    run: async (cell) => {
      await typeAndLeave(cell, " three-c");
      await expect.poll(() => tableStored(cell)).toContain(" three-c");
      await otherWrites(cell, BOB_EXACT);
      await expect(cell.page.getByText("third host").first()).toBeVisible();
      cell.taken.push(BOB_EXACT);
      await typeAndLeave(cell, " three-d");
      await checkClean(cell, " three-d");
    },
  },
  {
    field: "description",
    name: "the last write landed, another person's inexact text arrives, then she presses a key",
    run: async (cell) => {
      await typeAndLeave(cell, " three-e");
      await expect.poll(() => tableStored(cell)).toContain(" three-e");
      await otherWrites(cell, BOB_HTML);
      await expect(cell.page.getByText("bob's block").first()).toBeVisible();
      const before = cell.writes.length;
      await cell.page.getByText("first host").first().click();
      await cell.page.keyboard.type("x");
      await cell.page.keyboard.press("Tab");
      await spendFiveSecondsAfterLeave(cell);
      expect(await tableStored(cell)).toBe(BOB_HTML);
      expect(cell.writes.length).toBe(before);
    },
  },
  {
    field: "description",
    name: "refused and kept, she presses Use my text",
    run: async (cell) => {
      await pauseClock(cell.page);
      await openTableField(cell);
      await cell.page.keyboard.type(" four-a");
      await otherWrites(cell, BOB_EXACT);
      await cell.page.clock.resume();
      await expect(tableNotice(cell)).toContainText("four-a");
      await useMyText(cell);
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" four-a");
      await expect(tableNotice(cell)).toHaveCount(0);
      checkWrites(cell);
    },
  },
  {
    field: "description",
    name: "refused and kept over an inexact text, she presses Use my text",
    run: async (cell) => {
      await pauseClock(cell.page);
      await openTableField(cell);
      await cell.page.keyboard.type(" four-b");
      await otherWrites(cell, BOB_HTML);
      await cell.page.clock.resume();
      await expect(tableNotice(cell)).toContainText("four-b");
      await useMyText(cell);
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" four-b");
      expect(await tableStored(cell)).not.toContain("bob's block");
      checkWrites(cell);
    },
  },
  {
    field: "description",
    name: "refused and kept, another person writes again, then she presses Use my text",
    run: async (cell) => {
      await pauseClock(cell.page);
      await openTableField(cell);
      await cell.page.keyboard.type(" four-c");
      await otherWrites(cell, BOB_EXACT);
      await cell.page.clock.resume();
      await expect(tableNotice(cell)).toContainText("four-c");
      await otherWrites(cell, `${BOB_EXACT}\n- fourth host`);
      await useMyText(cell);
      await expect
        .poll(
          async () =>
            (await tableStored(cell)).includes(" four-c") ||
            ((await tableNotice(cell).count()) === 1 &&
              (await tableNotice(cell).innerText()).includes("four-c")),
          { timeout: 15_000 }
        )
        .toBe(true);
      checkWrites(cell);
    },
  },
  {
    field: "title",
    name: "refused and kept, she presses Use my text on the title",
    run: async (cell) => {
      await pauseClock(cell.page);
      await openTableField(cell);
      await cell.page.keyboard.type(" four-t");
      await otherWrites(cell, BOB_TITLE);
      await cell.page.clock.resume();
      await expect(tableNotice(cell)).toContainText("four-t");
      await useMyText(cell);
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" four-t");
      checkWrites(cell);
    },
  },
  {
    field: "description",
    name: "a write that never reached the server stopped, she edits again",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " five-a");
      await busy.stop();
      await typeAndLeave(cell, " five-b");
      await checkClean(cell, " five-a five-b");
    },
  },
  {
    field: "description",
    name: "a write whose answer was lost stopped, she edits again",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, true);
      await typeAndLeave(cell, " five-c");
      await busy.stop();
      await typeAndLeave(cell, " five-d");
      await checkClean(cell, " five-c five-d");
    },
  },
  {
    field: "description",
    name: "a write whose answer was lost stopped, she edits again before the page reads the priorities",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, true);
      const reads = await holdTableReads(cell);
      await typeAndLeave(cell, " five-j");
      await busy.stop();
      reads.stopped();
      await typeAndLeave(cell, " five-k");
      await checkClean(cell, " five-j five-k");
    },
  },
  {
    field: "title",
    name: "a title write that never reached the server stopped, she edits again",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " five-t");
      await busy.stop();
      await typeAndLeave(cell, " five-u");
      await checkClean(cell, " five-t five-u");
    },
  },
  {
    field: "description",
    name: "a write that never reached the server stopped, she reloads",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " five-e");
      await busy.stop();
      await checkNotLost(cell, " five-e");
    },
  },
  {
    field: "description",
    name: "a write that never reached the server stopped, another person's exact text arrives",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " five-f");
      await busy.stop();
      await otherWrites(cell, BOB_EXACT);
      await expect(cell.page.getByText("third host").first()).toBeVisible();
      checkWrites(cell);
      await checkNotLost(cell, " five-f");
    },
  },
  {
    field: "description",
    name: "a write that never reached the server stopped, she edits again and it lands, then she presses its Retry",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " five-h");
      await busy.stop();
      await typeAndLeave(cell, " five-i");
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" five-h five-i");
      const retry = pendingWrites(cell.page).getByRole("button", { exact: true, name: "Retry" });
      await expect(retry.first()).toBeVisible();
      await retry.first().click();
      await expect.soft(retry, "the stopped write's line is gone").toHaveCount(0);
      await checkLetGo(cell, " five-h five-i");
    },
  },
  {
    field: "description",
    name: "a write that never reached the server stopped, another person's text arrives, she edits his text and it lands: her stopped text is not lost",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " eight-a");
      await busy.stop();
      await otherWrites(cell, BOB_EXACT);
      await expect(cell.page.getByText("third host").first()).toBeVisible();
      cell.taken.push(BOB_EXACT);
      await typeAndLeave(cell, " eight-b");
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" eight-b");
      checkWrites(cell);
      await checkNotLost(cell, " eight-a");
    },
  },
  {
    field: "title",
    name: "a title write that never reached the server stopped, another person renames, she edits his title and it lands: her stopped title is not lost",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " eight-t");
      await busy.stop();
      await otherWrites(cell, BOB_TITLE);
      await expect(titleHeading(cell.page)).toHaveText(BOB_TITLE);
      cell.taken.push(BOB_TITLE);
      await typeAndLeave(cell, " eight-u");
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" eight-u");
      checkWrites(cell);
      await checkNotLost(cell, " eight-t");
    },
  },
  {
    field: "title",
    name: "a title write that never reached the server stopped, she edits the description and it lands, then she presses the title's Retry: her title lands",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " eight-x");
      await busy.stop();
      await typeAndLeave(
        cell,
        " eight-y",
        cell.page.getByRole("textbox", { exact: true, name: "Description" })
      );
      await expect
        .poll(
          async () =>
            (await listPriorities()).priorities?.find((one) => one.id === cell.id)?.description ??
            "",
          { message: "her description landed", timeout: 15_000 }
        )
        .toContain(" eight-y");
      const retry = pendingWrites(cell.page).getByRole("button", { exact: true, name: "Retry" });
      await expect(retry.first()).toBeVisible();
      await retry.first().click();
      await checkClean(cell, " eight-x");
    },
  },
  {
    field: "description",
    name: "a write stopped in a row of the list, the row closed and opened again, she edits and it lands: her stopped text is kept",
    slow: true,
    run: async (cell) => {
      await cell.page.goto(PRIORITIES_PATH);
      const title = (await listPriorities()).priorities?.find((one) => one.id === cell.id)?.title;
      const named = (verb: string) =>
        cell.page.getByRole("button", {
          name: new RegExp(`^${verb} #\\d+ ${escapedForRegExp(title ?? "")}$`),
        });
      const editor = cell.page.getByRole("textbox", { name: /^Description of #\d+$/ });
      await named("Open").click();
      await expect(editor).toBeVisible();
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " ten-a", editor);
      await busy.stop();
      await named("Close").click();
      await expect(editor).toHaveCount(0);
      await named("Open").click();
      await expect(editor).toBeVisible();
      await typeAndLeave(cell, " ten-b", editor);
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" ten-b");
      await checkStoppedKept(cell, " ten-a");
    },
  },
  {
    field: "description",
    name: "a write stopped, the page reloaded, she edits and it lands: her stopped text is kept",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " ten-c");
      await busy.stop();
      await cell.page.reload();
      await expect(cell.page.getByText("second host").first()).toBeVisible();
      await typeAndLeave(cell, " ten-d");
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" ten-d");
      await checkStoppedKept(cell, " ten-c");
    },
  },
  {
    field: "title",
    name: "a title write stopped, the page reloaded, she edits the title and it lands: her stopped title is kept",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " ten-t");
      await busy.stop();
      await cell.page.reload();
      await expect(titleHeading(cell.page)).toBeVisible();
      await typeAndLeave(cell, " ten-u");
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" ten-u");
      await checkStoppedKept(cell, " ten-t");
    },
  },
  {
    field: "title",
    name: "a title write stopped, she goes to the list and back, edits the title and it lands: her stopped title is kept",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " ten-v");
      await busy.stop();
      await cell.page.getByRole("link", { name: "‹ Priorities" }).click();
      await expect(cell.page.getByRole("table", { name: "Priorities table" })).toBeVisible();
      await cell.page.goBack();
      await expect(titleHeading(cell.page)).toBeVisible();
      await typeAndLeave(cell, " ten-w");
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" ten-w");
      await checkStoppedKept(cell, " ten-v");
    },
  },
  {
    field: "description",
    name: "a write stopped, another person writes and then writes back the text it went over, she edits and it lands: her stopped text is kept",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " ten-e");
      await busy.stop();
      await otherWrites(cell, BOB_EXACT);
      await expect(cell.page.getByText("third host").first()).toBeVisible();
      await otherWrites(cell, TABLE_START);
      await expect(cell.page.getByText("third host")).toHaveCount(0);
      cell.taken.push(BOB_EXACT, TABLE_START);
      await typeAndLeave(cell, " ten-f");
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" ten-f");
      await checkStoppedKept(cell, " ten-e");
    },
  },
  {
    field: "title",
    name: "a title write stopped, another person renames and then renames back, she edits the title and it lands: her stopped title is kept",
    slow: true,
    run: async (cell) => {
      const busy = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " ten-g");
      await busy.stop();
      await otherWrites(cell, BOB_TITLE);
      await expect(titleHeading(cell.page)).toHaveText(BOB_TITLE);
      await otherWrites(cell, TITLE_START);
      await expect(titleHeading(cell.page)).toHaveText(TITLE_START);
      cell.taken.push(BOB_TITLE, TITLE_START);
      await typeAndLeave(cell, " ten-h");
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" ten-h");
      await checkStoppedKept(cell, " ten-g");
    },
  },
  {
    field: "description",
    name: "a write stopped while out lands late, then she edits again",
    slow: true,
    run: async (cell) => {
      const late = Promise.withResolvers<void>();
      let tried = 0;
      await cell.page.route(`**/api/v1/priorities/${cell.id}`, async (route) => {
        if (route.request().method() !== "PATCH") return route.fallback();
        tried += 1;
        await late.promise;
        await route.fetch().catch(() => undefined);
        await route.abort().catch(() => undefined);
      });
      await typeAndLeave(cell, " five-g");
      await lateThenStop(cell, () => tried);
      late.resolve();
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" five-g");
      await cell.page.unroute(`**/api/v1/priorities/${cell.id}`);
      await typeAndLeave(cell, " five-h");
      await checkClean(cell, " five-g five-h");
    },
  },
  {
    field: "description",
    name: "a write stopped while out lands late, she edits again before the page reads the priorities",
    slow: true,
    run: async (cell) => {
      const late = Promise.withResolvers<void>();
      let tried = 0;
      await cell.page.route(`**/api/v1/priorities/${cell.id}`, async (route) => {
        if (route.request().method() !== "PATCH") return route.fallback();
        tried += 1;
        await late.promise;
        await route.fetch().catch(() => undefined);
        await route.abort().catch(() => undefined);
      });
      const reads = await holdTableReads(cell);
      await typeAndLeave(cell, " five-l");
      await lateThenStop(cell, () => tried);
      late.resolve();
      await expect.poll(() => tableStored(cell), { timeout: 15_000 }).toContain(" five-l");
      await cell.page.unroute(`**/api/v1/priorities/${cell.id}`);
      reads.stopped();
      await typeAndLeave(cell, " five-m");
      await checkClean(cell, " five-l five-m");
    },
  },
  {
    field: "description",
    name: "an older Dispatch serves: her second write names a list and stops, then she presses its Retry",
    slow: true,
    run: async (cell) => {
      await olderDispatch(cell);
      const first = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " six-a");
      await first.stop();
      const second = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " six-b");
      await second.stop();
      expect(
        cell.writes.some(
          (write) => write.expected.length > 1 && (write.text ?? "").includes(" six-b")
        ),
        "her second write named a list"
      ).toBe(true);
      await expect(
        pendingWrites(cell.page).getByRole("button", { exact: true, name: "Retry" }).first(),
        "the shell offers her stopped writes' Retry"
      ).toBeVisible();
      await retryEach(cell, 4);
      await expect
        .poll(() => tableStored(cell), { message: "her last text landed", timeout: 15_000 })
        .toContain(" six-a six-b");
      checkWrites(cell);
    },
  },
  {
    field: "description",
    name: "an older Dispatch serves: her second write names a list and stops, she reloads and presses its Retry",
    slow: true,
    run: async (cell) => {
      await olderDispatch(cell);
      const first = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " six-c");
      await first.stop();
      const second = await refuseTableWrites(cell, false);
      await typeAndLeave(cell, " six-d");
      await second.stop();
      await cell.page.reload();
      await expect(
        pendingWrites(cell.page).getByRole("button", { exact: true, name: "Retry" }).first(),
        "the shell offers her stopped writes' Retry after a reload"
      ).toBeVisible();
      await retryEach(cell, 4);
      await expect
        .poll(() => tableStored(cell), { message: "her last text landed", timeout: 15_000 })
        .toContain(" six-c six-d");
      checkWrites(cell);
    },
  },
];

for (const { field, name, run, slow } of tableCells) {
  // SLOW(>=2s): a priority written, a page read, and the cell's writes and reads awaited.
  test(`state table, ${field}: ${name}`, async ({ browser }) => {
    test.setTimeout(slow === true ? 150_000 : 60_000);
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.clock.install();
      const cell = await tableCell(page, field, `Table ${name}`.slice(0, 120));
      try {
        await run(cell);
      } finally {
        await test.info().attach("writes", {
          body: JSON.stringify(cell.writes, null, 1),
          contentType: "application/json",
        });
      }
    } finally {
      await context.close();
    }
  });
}
