/** @stack real every row writes and then reads its own write: parents, ranks, epics and merges
 *  patched through the API and read back through `getIssue`, plus a refused write retried from the
 *  store and an interrupted action finished after a reload */
import type { DispatchServiceErrorShape } from "@legion/contracts";
import { ISSUE_CHECKS_NOT_PASSING } from "@legion/contracts/dispatch-api-constants";
import type { Issue } from "../web/src/api/types";
import { CONTROL } from "../web/src/components/control-names";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { writer } from "./agent-name";
import {
  type FakeSession,
  listedSession,
  seedUnreadReply,
  setLiveSessions,
  setSessionLive,
} from "./agents";
import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  devSignInPath,
  getIssue,
  listIssueMessages,
  listIssues,
  patchIssue,
  putProjectDefaultRepository,
  seedAgentStreamConversations,
} from "./api";
import { setDefaultFont } from "./default-font";
import { pressFaults } from "./design-audits";
import {
  chooseDisplay,
  control,
  controlRow,
  displayChoice,
  filterPicker,
  listOf,
  listTrigger,
  openDisplayMenu,
  pickFromList,
} from "./filters";
import { frameAndTask } from "./focus";
import { blankPlaces, withFontlessPage } from "./fontless";
import {
  discardPending,
  dismissBanner,
  openWithFloats,
  refuseChanges,
  routeFloats,
  seedRefusedMove,
  serveNextBuild,
  updateBanner,
} from "./foot-floats";
import {
  expectFootClear,
  expectNoEndRoom,
  FOOT_NAMES,
  footCellLine,
  navigationProblems,
  readFootEnds,
} from "./foot-probe";
import { nextFrames } from "./frames";
import { inboxPane, selectedRow } from "./inbox-pane";
import { APPROVAL_FOOT, inboxAt, seedApprovalPlace } from "./inbox-pane-scroll";
import {
  distinctKeys,
  dropFirstAnswer,
  pendingWrites,
  watchWrites,
  watchWritesUnder,
} from "./keyed-writes";
import { expectConversationInFront } from "./live-view-cost";
import {
  expectReadWhileHeld,
  holdIssuePatches,
  listRead,
  logReads,
  pagePicker,
  readAnsweredSince,
  savesEnded,
  watchCell,
  watchShown,
} from "./pick-writes";
import { sql } from "./psql";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

// If this test fails because it is brittle, delete it.
test("the project List's View menu offers every grouping it had, and each one bands the table under its heading", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Grouped row" });
  await patchIssue(issue.key, { status: "todo" });
  const table = page.getByRole("table", { name: "Project issues table" });
  await page.goto("/projects/CORE/issues");
  await expect(table.locator(`[data-issue-row="${issue.key}"]`)).toBeVisible();
  const groupings = (await openDisplayMenu(page))
    .getByRole("radiogroup", { exact: true, name: "Group by" })
    .locator('input[type="radio"]');
  await expect(groupings).toHaveCount(9);
  expect(
    await groupings.evaluateAll((inputs) =>
      inputs.map((input) => (input as HTMLInputElement).value)
    ),
    "the View menu's Group by choices"
  ).toEqual([
    "",
    "priority",
    "status",
    "epic",
    "assignee",
    "author",
    "claim",
    "created",
    "updated",
  ]);
  await page.keyboard.press("Escape");
  const headings: readonly [string, string][] = [
    ["priority", "No priority"],
    ["status", "Todo"],
    ["epic", "No epic"],
    ["assignee", issue.assignee ?? "Unassigned"],
    ["author", "\\S.*"],
    ["claim", "Nobody"],
    ["created", "Today"],
    ["updated", "Today"],
  ];
  for (const [grouping, heading] of headings) {
    await page.goto(`/projects/CORE/issues?group=${grouping}`);
    await expect(
      table.getByRole("button", { name: new RegExp(`^(?:Collapse|Expand) ${heading}, 1 issue$`) }),
      `?group=${grouping} bands the issue under its heading`
    ).toBeVisible();
    await expect(
      displayChoice(await openDisplayMenu(page), "Group by", grouping),
      `?group=${grouping} is the View menu's ticked grouping`
    ).toBeChecked();
    await page.keyboard.press("Escape");
  }
});

// If this test fails because it is brittle, delete it.
test("the table sorts, searches facets and fuzzy text, groups, pages and receives a second page's edit live", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Table epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const rows = [];
  for (let index = 0; index < 30; index++) {
    const row = await createIssue({
      project: "CORE",
      parent: epic.key,
      title: `Searchable table work ${String(index).padStart(2, "0")}`,
    });
    rows.push(
      await patchIssue(row.key, {
        status: "todo",
        priority: ([0, 1, 2, 3] as const)[index % 4],
        labels: ["legion", "frontend"],
      })
    );
  }
  const backend = await createIssue({ project: "CORE", title: "Backend unrelated" });
  await patchIssue(backend.key, { labels: ["backend"] });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 1080 });
    await page.goto("/projects/CORE/issues");
    const table = page.getByRole("table", { name: "Project issues table" });
    await expect(table).toBeVisible();
    const titleHeader = table
      .getByRole("columnheader")
      .filter({ has: page.getByRole("button", { name: /^Title(?: ▲| ▼)?$/ }) });
    await titleHeader.getByRole("button", { name: /^Title/ }).click();
    await expect(titleHeader).toHaveAttribute("aria-sort", "ascending");
    await expect(page.locator("[data-issue-row]").first()).toContainText("Backend unrelated");
    await titleHeader.getByRole("button", { name: /^Title/ }).click();
    await expect(titleHeader).toHaveAttribute("aria-sort", "descending");
    await expect(page.locator("[data-issue-row]").first()).toContainText("Table epic");

    await filterPicker(page, "Labels").click();
    await page.getByRole("combobox", { name: "Search Labels" }).fill("front");
    await expect(page.getByRole("option", { name: /^frontend,/ })).toBeVisible();
    await expect(page.getByRole("option", { name: /^backend,/ })).toHaveCount(0);
    await page.getByRole("option", { name: /^frontend,/ }).click();
    await page.keyboard.press("Escape");
    await expect(page.getByText("Backend unrelated", { exact: true })).toHaveCount(0);
    await expect(page.getByText("30 of 32 issues", { exact: true })).toBeVisible();

    const search = page.getByRole("searchbox", { name: "Search issues" });
    await search.fill("searchble work");
    await expect(page.getByText("30 of 32 issues", { exact: true })).toBeVisible();
    await search.fill("searchble impossible");
    await expect(page.getByText("No issues match these filters.")).toBeVisible();
    await search.fill("searchble work");
    await chooseDisplay(page, "Group by", "epic");
    await page.keyboard.press("Escape");
    await expect(page.getByText(new RegExp(`${epic.key} · Table epic`)).first()).toBeVisible();
    await expect(page.getByText(/next in queue #1/)).toBeVisible();
    const perPage = listTrigger(page, "Rows per page");
    await pickFromList(perPage, "25 per page");
    await page.getByRole("button", { name: "Next ›", exact: true }).click();
    await expect(page.getByText("Page 2 of 2", { exact: true })).toBeVisible();
    await expect(page.getByText("(continued)", { exact: true })).toBeVisible();
    await page.reload();
    await expect(page.getByText("Page 2 of 2", { exact: true })).toBeVisible();
    await expect(search).toHaveValue("searchble work");
    await expect(displayChoice(await openDisplayMenu(page), "Group by", "epic")).toBeChecked();
    await page.keyboard.press("Escape");

    const targetKey = await page.locator("[data-issue-row]").first().getAttribute("data-issue-row");
    expect(targetKey).not.toBeNull();
    const target = rows.find((row) => row.key === targetKey);
    if (!target) throw new Error(`Visible issue ${targetKey} was not seeded`);
    const targetSelection = page.getByRole("checkbox", {
      name: `Select ${target.key}`,
      exact: true,
    });
    await targetSelection.check();
    const rowTop = await page
      .locator(`[data-issue-row="${target.key}"]`)
      .evaluate((element) => element.getBoundingClientRect().top);
    const second = await context.newPage();
    await second.goto(`/issues/${target.key}`);
    await expect(second.getByRole("heading", { level: 1, name: target.title })).toBeVisible();
    const priority = listTrigger(second, `Priority of ${target.key}`);
    const before = `P${target.priority}`;
    await expect(priority).toHaveAccessibleName(`Priority of ${target.key} ${before}`);
    const next = before === "P0" ? "P1" : "P0";
    await pickFromList(priority, next);
    await expect
      .poll(() => getIssue(target.key).then((issue) => issue.priority))
      .toBe(Number(next.slice(1)));
    await expect(
      listTrigger(page.locator(`[data-issue-row="${target.key}"]`), `Priority of ${target.key}`)
    ).toHaveAccessibleName(`Priority of ${target.key} ${next}`);
    await expect(page.getByText("Page 2 of 2", { exact: true })).toBeVisible();
    await expect(targetSelection).toBeChecked();
    expect(
      await page
        .locator(`[data-issue-row="${target.key}"]`)
        .evaluate((element) => element.getBoundingClientRect().top)
    ).toBe(rowTop);
    await page.getByRole("button", { name: "Clear selection", exact: true }).click();

    await chooseDisplay(page, "Group by", "");
    await page.keyboard.press("Escape");
    await pickFromList(perPage, "50 per page");
    const selected = rows[25];
    if (!selected) throw new Error("The queue seed did not create 26 issues");
    await page.getByRole("checkbox", { name: `Select ${selected.key}`, exact: true }).check();
    const scrollTop = await page
      .getByTestId("issues-table-scroll")
      .evaluate((element) => element.getBoundingClientRect().top);
    await page
      .getByRole("toolbar")
      .getByRole("button", { name: "Start next", exact: true })
      .click();
    await expect(
      page.getByRole("region", { name: "Project issues", exact: true }).getByRole("status")
    ).toContainText("now starts next");
    await expect
      .poll(() => getIssue(selected.key).then((issue) => issue.rank))
      .not.toBe(selected.rank);
    expect(
      await page
        .getByTestId("issues-table-scroll")
        .evaluate((element) => element.getBoundingClientRect().top)
    ).toBe(scrollTop);
    await expect(page.locator(`[data-issue-row="${selected.key}"]`)).toHaveAttribute(
      "data-moved",
      "true"
    );
    await page.getByRole("button", { name: "Board", exact: true }).click();
    await expect(
      controlRow(page).getByRole("button", { name: "Remove Label: frontend filter" })
    ).toBeVisible();
    await page.getByRole("button", { name: "List", exact: true }).click();
    await expect(filterPicker(page, "Labels")).toHaveAttribute(
      "aria-label",
      "Filter Labels: 1 picked"
    );
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("merging an epic moves open descendants through closed intermediates and preserves closed history", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const source = await createIssue({ project: "CORE", title: "Source epic" });
  const target = await createIssue({ project: "CORE", title: "Target epic" });
  await patchIssue(source.key, { labels: ["epic"] });
  await patchIssue(target.key, { labels: ["epic"] });
  const open = await createIssue({ project: "CORE", parent: source.key, title: "Open child" });
  const closed = await createIssue({
    project: "CORE",
    parent: source.key,
    title: "Completed child",
  });
  const grandchild = await createIssue({
    project: "CORE",
    parent: closed.key,
    title: "Open below completed work",
  });
  await createMessage(closed.key, { body: "Completed this work." });
  const closedBefore = await patchIssue(closed.key, { status: "done" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1600, height: 1000 });
    await page.goto("/projects/CORE/issues?group=epic");
    const group = page
      .getByRole("row")
      .filter({ has: page.getByRole("button", { name: /Source epic/ }) });
    await group.getByRole("button", { name: "Epic actions" }).click();
    await page.getByRole("button", { name: "Merge into another epic" }).click();
    await page.getByRole("option", { name: target.title, exact: true }).click();
    await page.getByRole("button", { name: "Merge…" }).click();
    await page
      .getByRole("dialog", { name: "Merge this epic?" })
      .getByRole("button", { name: "Merge", exact: true })
      .click();
    await expect
      .poll(() => getIssue(source.key).then((issue) => issue.status), {
        message: `the merge into ${target.key} did not close ${source.key} as done`,
        timeout: 0,
      })
      .toBe("done");
    expect((await getIssue(open.key)).parent).toBe(target.key);
    expect((await getIssue(grandchild.key)).parent).toBe(target.key);
    const closedAfter = await getIssue(closed.key);
    expect(closedAfter.parent).toBe(source.key);
    expect(closedAfter.closed_at).toBe(closedBefore.closed_at);
    expect((await listIssueMessages(source.key)).map((read) => read.message.body)).toContain(
      `Merged into ${target.key} (“${target.title}”) from the issues table.`
    );
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("selection actions move, remove and create an epic, whose name can then change", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({ project: "CORE", title: "Existing container" });
  await patchIssue(target.key, { labels: ["epic"] });
  const first = await createIssue({ project: "CORE", title: "Fix authentication cookies" });
  const second = await createIssue({ project: "CORE", title: "Audit CSS backgrounds" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1600, height: 1000 });
    await page.goto("/projects/CORE/issues");
    const select = async (key: string) =>
      page.getByRole("checkbox", { name: `Select ${key}`, exact: true }).check();
    await select(first.key);
    await select(second.key);
    await page.getByRole("button", { name: "Move to epic" }).click();
    await page.getByRole("option", { name: target.title, exact: true }).click();
    await page.getByRole("button", { name: "Move", exact: true }).click();
    await expect
      .poll(async () => [(await getIssue(first.key)).parent, (await getIssue(second.key)).parent])
      .toEqual([target.key, target.key]);
    await expect(page.getByRole("toolbar")).toHaveCount(0);
    await select(first.key);
    await page.getByRole("button", { name: "Take out of epic" }).click();
    await expect.poll(() => getIssue(first.key).then((issue) => issue.parent)).toBeNull();
    await expect(page.getByRole("toolbar")).toHaveCount(0);
    await select(first.key);
    await select(second.key);
    await page.getByRole("button", { name: "New epic from these" }).click();
    await page
      .getByRole("dialog", { name: "Name the new epic" })
      .getByRole("textbox", { name: "Name" })
      .fill("Coordinate onboarding release");
    await page.getByRole("button", { name: "Create epic", exact: true }).click();
    await expect.poll(() => getIssue(first.key).then((issue) => issue.parent)).not.toBeNull();
    const epicKey = (await getIssue(first.key)).parent;
    if (!epicKey) throw new Error("The new epic was not assigned");
    await expect.poll(() => getIssue(second.key).then((issue) => issue.parent)).toBe(epicKey);
    expect((await getIssue(epicKey)).labels).toContain("epic");
    await chooseDisplay(page, "Group by", "epic");
    await page.keyboard.press("Escape");
    const group = page
      .getByRole("row")
      .filter({ has: page.getByRole("button", { name: /Coordinate onboarding release/ }) });
    await group.getByRole("button", { name: "Epic actions" }).click();
    await page.getByRole("button", { name: "Rename", exact: true }).click();
    await page
      .getByRole("dialog", { name: "Rename the epic" })
      .getByRole("textbox", { name: "Name" })
      .fill("Release coordination");
    await page.getByRole("button", { name: "Rename epic", exact: true }).click();
    await expect
      .poll(() => getIssue(epicKey).then((issue) => issue.title))
      .toBe("Release coordination");
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("New epic over an issue in progress asks nothing, and leaves the new epic in Triage with the issue under it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const working = await createIssue({ project: "CORE", title: "Ship the parser" });
  await patchIssue(working.key, { status: "in_progress" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1600, height: 1000 });
    await page.goto("/projects/CORE/issues");
    await page.getByRole("checkbox", { name: `Select ${working.key}`, exact: true }).check();
    await page.getByRole("button", { name: "New epic from these" }).click();
    await page
      .getByRole("dialog", { name: "Name the new epic" })
      .getByRole("textbox", { name: "Name" })
      .fill("Parser rollout");
    await page.getByRole("button", { name: "Create epic", exact: true }).click();
    await expect.poll(() => getIssue(working.key).then((issue) => issue.parent)).not.toBeNull();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    const after = await getIssue(working.key);
    if (!after.parent) throw new Error("The new epic did not take the issue");
    expect(after.status).toBe("in_progress");
    expect(await getIssue(after.parent)).toMatchObject({
      labels: ["epic"],
      parent: null,
      status: "triage",
      title: "Parser rollout",
    });
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("with a refused change pending, New epic from these and Clear selection still take a press @foot", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const refused = await createIssue({ project: "CORE", parent: epic.key, title: "Refused move" });
  const other = await createIssue({ project: "CORE", title: "Ship the parser" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1600, height: 1000 });
    await refuseChanges(page, refused.key);
    await page.goto("/projects/CORE/issues");
    const select = (key: string) =>
      page.getByRole("checkbox", { name: `Select ${key}`, exact: true });
    await select(refused.key).check();
    await page.getByRole("button", { name: "Take out of epic" }).click();
    await expect(page.getByRole("region", { name: "Pending changes" })).toContainText(refused.key);
    await select(refused.key).setChecked(false);
    await select(other.key).check();
    await expectFootClear(page, "issues-table 1600x1000 pending+bar");
    await page.getByRole("button", { name: "New epic from these" }).click({ timeout: 5_000 });
    const naming = page.getByRole("dialog", { name: "Name the new epic" });
    await naming.getByRole("button", { name: "Cancel" }).click();
    await expect(naming).toHaveCount(0);
    await page.getByRole("button", { name: "Clear selection" }).click({ timeout: 5_000 });
    await expect(select(other.key)).not.toBeChecked();
  } finally {
    await context.close();
  }
});

const DESKTOP_SIZES: readonly { width: number; height: number }[] = [
  { width: 1280, height: 720 },
  { width: 1600, height: 1000 },
  { width: 1920, height: 1080 },
];

type NamedControl = { readonly name: string; readonly control: Locator; readonly every?: true };

type NamedElement = {
  readonly name: string;
  readonly box: Locator;
  readonly controls: readonly NamedControl[];
};

function namedButtons(scope: Locator, names: readonly string[]): NamedControl[] {
  return names.map((name) => ({ name, control: scope.getByRole("button", { name, exact: true }) }));
}

function namedFloats(page: Page): { pendingChanges: NamedElement; update: NamedElement } {
  const pending = pendingWrites(page);
  const banner = updateBanner(page);
  return {
    pendingChanges: {
      name: "Pending changes",
      box: pending,
      controls: namedButtons(pending, ["Retry", "Discard"]),
    },
    update: {
      name: "the update banner",
      box: banner,
      controls: namedButtons(banner, ["Reload", "Dismiss update notice"]),
    },
  };
}

async function expectNamedShown(shown: readonly NamedElement[], at: string): Promise<void> {
  const readElement = async (element: NamedElement): Promise<string[]> => {
    const found = await element.box.boundingBox({ timeout: 1_000 }).catch(() => null);
    const controls = (
      await Promise.all(
        element.controls.map(async ({ control: matching, every, name: named }) =>
          every === true
            ? (
                await matching.all()
              ).map((control, index) => ({
                control,
                name: `${named} ${index + 1}`,
              }))
            : [{ control: matching, name: named }]
        )
      )
    ).flat();
    const covered = await Promise.all(
      controls.map(async ({ control, name }) => {
        const problem = await control
          .evaluate(
            (target) => {
              target.scrollIntoView({ block: "nearest", inline: "nearest" });
              const { height, left, top, width } = target.getBoundingClientRect();
              const hit = document.elementFromPoint(left + width / 2, top + height / 2);
              if (hit === null) return "has its centre off the screen";
              if (target.contains(hit)) return null;
              const tag = hit.tagName.toLowerCase();
              const holder = hit.closest("[aria-label], [data-testid]");
              if (holder === null) return `is covered by ${tag}`;
              const called =
                holder.getAttribute("aria-label") ?? holder.getAttribute("data-testid");
              const owner = `${holder.tagName.toLowerCase()} "${called}"`;
              return `is covered by ${holder === hit ? owner : `${tag} in ${owner}`}`;
            },
            undefined,
            { timeout: 1_000 }
          )
          .catch((error: Error) => `cannot be read: ${error.message.split("\n")[0]}`);
        return problem === null ? [] : [`${name} in ${element.name} ${problem} at ${at}`];
      })
    );
    return [...(found === null ? [`${element.name} has no box at ${at}`] : []), ...covered.flat()];
  };
  await expect
    .poll(async () => (await Promise.all(shown.map(readElement))).flat(), {
      message: `the named elements and their controls at ${at}`,
    })
    .toEqual([]);
}

// SLOW(>=2s): the composer's three combinations at seven sizes each, each a settled reading at
// If this test fails because it is brittle, delete it.
test("no two of the broadcast composer, Pending changes and the update banner meet on the Agents page, its ended session's row scrolls clear of the floats, and nothing covers the centre of a control of any of them @phone @foot", async ({
  browser,
}) => {
  const titles = Array.from(
    { length: 14 },
    (_, index) => `Agent ${String(index + 1).padStart(2, "0")}`
  );
  const endedSession = "01a04731-0c07-7000-8000-000000000200";
  const [, refused] = await Promise.all([
    (async () => {
      await setLiveSessions([
        ...titles.map((title, index) =>
          listedSession(
            `01a04731-0c07-7000-8000-0000000001${String(index).padStart(2, "0")}`,
            title
          )
        ),
        listedSession(endedSession, "Ended"),
      ]);
      await seedUnreadReply(endedSession);
      await setSessionLive(endedSession, false);
    })(),
    seedRefusedMove(),
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await routeFloats(page, refused.key);
    await openWithFloats(page, refused.key, "/agents");
    const broadcast = page.getByRole("region", { name: "Broadcast" });
    for (const title of titles.slice(0, 3)) {
      await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
    }
    await expect(
      broadcast.getByRole("heading", { name: "Broadcast to 3 of 3 selected" })
    ).toBeVisible();
    const chosen = broadcast.getByRole("list", { name: "Selected agents" });
    const more = chosen.getByRole("button", { name: "+2, show all 3 agents" });
    if ((await more.count()) > 0) await more.click();
    for (const title of titles.slice(0, 3)) {
      await expect(chosen.getByRole("button", { name: new RegExp(`^${title}\\b`) })).toBeVisible();
    }
    const endedRow = page
      .getByRole("region", { name: "Replied, no longer connected" })
      .getByRole("article")
      .last();
    const { pendingChanges, update } = namedFloats(page);
    const composer: NamedElement = {
      name: "the broadcast composer",
      box: broadcast,
      controls: [
        {
          name: "the message box",
          control: broadcast.getByRole("textbox", { name: "Broadcast message" }),
        },
        {
          name: "Delivery mode",
          control: listTrigger(broadcast, "Delivery mode"),
        },
        ...namedButtons(broadcast, ["Send to 3"]),
        {
          name: "chip",
          control: broadcast.getByRole("list", { name: "Selected agents" }).getByRole("button"),
          every: true,
        },
        { name: "link", control: broadcast.getByRole("link"), every: true },
      ],
    };
    const ended: NamedElement = {
      name: "the ended session's row",
      box: endedRow,
      controls: [{ name: "the session link", control: endedRow.getByRole("link") }],
    };
    const sizes = [
      { width: 800, height: 600 },
      { width: 1024, height: 500 },
      { width: 640, height: 480 },
      { width: 360, height: 640 },
      ...DESKTOP_SIZES,
    ];
    const expectAgentsFootClear = async (floats: string, shown: readonly NamedElement[]) => {
      for (const size of sizes) {
        await page.setViewportSize(size);
        const at = `${size.width}x${size.height}`;
        await expectFootClear(page, `agents ${at} ${floats}`);
        await expect(
          endedRow,
          `the ended session's row at the end of the page at ${at}`
        ).toBeInViewport({ ratio: 1 });
        await expectNamedShown([...shown, ended], at);
      }
    };
    await expectAgentsFootClear("pending+banner", [composer, pendingChanges, update]);

    await discardPending(page);
    await expectAgentsFootClear("banner", [composer, update]);

    await dismissBanner(page);
    await expectAgentsFootClear("composer", [composer]);
    const lastSize = sizes[sizes.length - 1];
    await expectNoEndRoom(page, `agents ${lastSize.width}x${lastSize.height} none`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three pages, each read at three sizes after a change refused on the issues table,
// If this test fails because it is brittle, delete it.
test("the margin column, the live view's transcript and the Inbox reading pane each scroll their last content clear of the floats @foot", async ({
  browser,
}) => {
  const agent = {
    actor: { id: "e2e-foot-clearance", kind: "session" as const },
    as: "agent" as const,
  };
  const live: FakeSession = {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/foot",
    last_seen: Date.now() - 5_000,
    machine_id: "foot-host",
    roles: [],
    session_id: "01a04731-0c07-7000-8000-000000000300",
    title: "Foot",
  };
  const words = [
    "alpha",
    "bravo",
    "charlie",
    "delta",
    "echo",
    "foxtrot",
    "golf",
    "hotel",
    "india",
    "juliet",
    "kilo",
    "lima",
  ];
  const [{ refused, reviewed }, approval] = await Promise.all([
    (async () => {
      const refused = await seedRefusedMove();
      const reviewed = await createIssue({
        project: "CORE",
        spec: `${words.join(" ")}.\n`,
        title: "Margin review",
      });
      for (const word of words) {
        await createAsk(
          reviewed.key,
          {
            anchor: { artifact: "spec", quote: word },
            options: [{ label: "Keep" }, { label: "Drop" }],
            question: `Keep ${word}?`,
          },
          agent
        );
      }
      return { refused, reviewed };
    })(),
    seedApprovalPlace(),
    (async () => {
      await setLiveSessions([live]);
      await seedAgentStreamConversations([live.session_id]);
    })(),
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await routeFloats(page, refused.key);
    const { pendingChanges, update } = namedFloats(page);
    const expectEndClear = async (testid: string, cell: string) => {
      for (const size of DESKTOP_SIZES) {
        await page.setViewportSize(size);
        const at = `${size.width}x${size.height}`;
        const ends = await expectFootClear(page, `${cell} ${at} pending+banner`);
        const scroller = ends.scrollers.find((read) => read.testid === testid);
        expect(
          scroller?.last ?? null,
          `the probe read no last content of ${testid} at ${at}, among the scrollers ` +
            ends.scrollers.map((read) => read.name).join(", ")
        ).not.toBeNull();
        await expectNamedShown(
          [
            { ...update, controls: [] },
            { ...pendingChanges, controls: [] },
          ],
          at
        );
      }
      await dismissBanner(page);
      await discardPending(page);
      const lastSize = DESKTOP_SIZES[DESKTOP_SIZES.length - 1];
      await expectNoEndRoom(page, `${cell} ${lastSize.width}x${lastSize.height} none`);
    };

    await openWithFloats(page, refused.key, `/issues/${reviewed.key}/spec`);
    const margin = page.getByTestId("margin-sheet");
    await expect(margin.locator("[data-margin-item]")).toHaveCount(words.length);
    await expectEndClear("margin-sheet", "margin-column");

    await openWithFloats(page, refused.key, `/agents/${live.session_id}/live`);
    await expectConversationInFront(page, live.session_id);
    await expectEndClear("agent-thread", "live-view-transcript");

    await openWithFloats(page, refused.key, inboxAt(approval.approvalAskId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", approval.approvalAskId);
    await expect(inboxPane(page)).toContainText(APPROVAL_FOOT);
    await expectEndClear("inbox-pane-scroller", "inbox-pane");
  } finally {
    await context.close();
  }
});

for (const width of [390, 1280]) {
  // SLOW(>=2s): a project and two issues seeded, five or six page loads, and eight taps on or beside three boxes.
  test(`by touch at ${width} px a tap beside a 16 px box of the table's header or rows ticks that box alone`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const first = await createIssue({ project: "CORE", title: "Ship the parser" });
    const second = await createIssue({ project: "CORE", title: "Read the parser" });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 844, width },
    });
    try {
      const page = await context.newPage();
      await page.goto("/projects/CORE/issues");
      const every = page.getByRole("checkbox", {
        exact: true,
        name: "Select every row on this page",
      });
      const rowOf = (key: string) =>
        page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
      const [one, two] = [rowOf(first.key), rowOf(second.key)];
      const tapBeside = (box: Locator, x: number, y: number) =>
        box.tap({ position: { x: 7 + x, y: 7 + y } });
      await expect(one).toBeVisible();
      expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
      for (const box of [every, one, two]) {
        expect(await box.boundingBox()).toMatchObject({ height: 16, width: 16 });
      }
      for (const [box, other] of [
        [one, two],
        [two, one],
      ] as const) {
        await tapBeside(box, -21, 0);
        await expect(box).toBeChecked();
        await expect(other).not.toBeChecked();
        await tapBeside(box, 21, 21);
        await expect(box).not.toBeChecked();
      }
      const chosen = page.getByRole("toolbar", { name: "Selected issues" });
      await one.tap();
      await expect(chosen).toContainText("1 selected");
      await expect(every).not.toBeChecked();
      await two.tap();
      await expect(every).toBeChecked();
      await tapBeside(every, 21, 21);
      await expect(one).not.toBeChecked();
      await expect(two).not.toBeChecked();
      await tapBeside(every, -20, -20);
      await expect(every).toBeChecked();
      await expect(one).toBeChecked();
      await expect(two).toBeChecked();
      await expect(chosen).toContainText("2 selected");

      for (const [query, font] of [
        ["", 16],
        ["?group=status", 16],
        ["", 32],
        ["?group=status", 32],
      ] as const) {
        await page.goto(`/projects/CORE/issues${query}`);
        await setDefaultFont(page, font);
        await expect(one).toBeVisible();
        for (const box of [every, one, two]) {
          expect
            .soft(
              await pressFaults(box, "th button, td :is(a, button):not([data-list-group-toggle])"),
              `${await box.getAttribute("aria-label")} at ${query || "no group"}, font ${font} px`
            )
            .toEqual([]);
        }
        for (const box of [one, two]) {
          const down = await box.evaluate((button) => {
            const { height, top } = button.getBoundingClientRect();
            return top + height / 2 - (button.closest("tr")?.getBoundingClientRect().top ?? 0);
          });
          expect
            .soft(down, `the box goes down with the words of its row, font ${font} px`)
            .toBeCloseTo((22 * font) / 16, 0);
        }
        const folds = page.locator("[data-list-group-toggle]");
        await expect(folds).toHaveCount(query === "" ? 0 : 1);
        for (const fold of await folds.all()) {
          const hears = await fold.evaluate((button) => {
            button.scrollIntoView({ block: "center" });
            const { bottom, left, top } = button.getBoundingClientRect();
            return [top + 1, bottom - 1].map((y) =>
              button.contains(document.elementFromPoint(left + 8, y))
            );
          });
          expect
            .soft(hears, `the first and last pixel of the group's button, font ${font} px`)
            .toEqual([true, true]);
        }
      }

      if (width >= 1280) {
        await page.goto("/projects/CORE/issues");
        await setDefaultFont(page, 16);
        await page.getByRole("button", { exact: true, name: "Columns" }).click();
        const columns = page.getByRole("dialog", { name: "Columns" });
        for (const column of await columns.getByRole("checkbox").all()) await column.uncheck();
        await page.keyboard.press("Escape");
        await expect(columns).toHaveCount(0);
        await expect(page.locator("th[data-column]")).toHaveCount(1);
        for (const box of [every, one, two]) {
          expect
            .soft(await pressFaults(box, "td button"), "with every other column hidden")
            .toEqual([]);
        }
      }
    } finally {
      await context.close();
    }
  });
}

// If this test fails because it is brittle, delete it.
test("with the update banner shown, every control of the selection bar takes a press @phone @foot", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const other = await createIssue({ project: "CORE", title: "Ship the parser" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await serveNextBuild(page);
    await page.goto("/projects/CORE/issues");
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await expect(updateBanner(page)).toBeVisible();
    await page.getByRole("checkbox", { name: `Select ${other.key}`, exact: true }).check();
    const bar = page.getByRole("toolbar");
    const epics = listTrigger(bar, "Move to epic");
    await pickFromList(epics, epic.title);
    const controls = [...(await bar.getByRole("button").all()), epics];
    const own = page.viewportSize();
    if (!own) throw new Error("The project gave the page no viewport");
    const atFoot = [
      { width: 1600, height: 1000 },
      { width: 1280, height: 720 },
      { width: 800, height: 600 },
    ];
    for (const size of own.width >= 640 ? [own, ...atFoot] : [own]) {
      await page.setViewportSize(size);
      await expectFootClear(page, `issues-table ${size.width}x${size.height} banner+bar`);
      for (const control of controls) await control.click({ trial: true, timeout: 5_000 });
    }
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a tap just under a button of the wrapped selection bar presses that button, not the one below it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({
    project: "CORE",
    title: "Move every page of the web app to one set of controls",
  });
  await patchIssue(epic.key, { labels: ["epic"] });
  const other = await createIssue({ project: "CORE", title: "Ship the parser" });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 800, width: 1280 },
  });
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE/issues");
    await page.getByRole("checkbox", { name: `Select ${other.key}`, exact: true }).check();
    const bar = page.getByRole("toolbar", { name: "Selected issues" });
    await pickFromList(listTrigger(bar, "Move to epic"), epic.title);
    const upper = await bar.getByRole("button", { name: "Select all 2 matching" }).boundingBox();
    const lower = await bar.getByRole("button", { name: "New epic from these" }).boundingBox();
    if (upper === null || lower === null) throw new Error("A button of the bar is not drawn");
    const foot = upper.y + upper.height;
    const left = Math.max(upper.x, lower.x);
    expect(lower.y, "the bar wraps").toBeGreaterThan(foot);
    expect(left, "the two buttons share a column").toBeLessThan(
      Math.min(upper.x + upper.width, lower.x + lower.width)
    );
    await page.touchscreen.tap(left + 4, foot + 7);
    await expect(bar).toContainText("2 selected");
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("with the bar, the banner and Pending changes shown, the table's last row scrolls clear of the floats @foot", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const refused = await createIssue({ project: "CORE", parent: epic.key, title: "Refused move" });
  const other = await createIssue({ project: "CORE", title: "Ship the parser" });
  for (let index = 0; index < 40; index++) {
    await createIssue({ project: "CORE", title: `Filler issue number ${index}` });
  }
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1600, height: 1000 });
    await page.route(`**/api/v1/issues/${refused.key}`, async (route) => {
      if (route.request().method() === "PATCH")
        await route.fulfill({ status: 403, json: { error: "Move refused" } });
      else await route.continue();
    });
    await serveNextBuild(page);
    await page.goto("/projects/CORE/issues");
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await expect(page.getByRole("status", { name: "A new version is available" })).toBeVisible();
    const select = (key: string) =>
      page.getByRole("checkbox", { name: `Select ${key}`, exact: true });
    await select(refused.key).check();
    await page.getByRole("toolbar").getByRole("button", { name: "Take out of epic" }).click();
    const { pendingChanges } = namedFloats(page);
    await expect(pendingChanges.box).toContainText(refused.key);
    await select(refused.key).setChecked(false);
    await select(other.key).check();
    for (const size of [
      { width: 1600, height: 1000 },
      { width: 1920, height: 1080 },
    ]) {
      await page.setViewportSize(size);
      const at = `${size.width}x${size.height}`;
      const ends = await expectFootClear(page, `issues-table ${at} pending+banner+bar`);
      const box = ends.scrollers.find((scroller) => scroller.testid === "issues-table-scroll");
      expect(
        box?.last?.cell ?? false,
        `the probe read no cell of a table's row as the last content of the table's box at ${at}: ` +
          JSON.stringify(box ?? ends.scrollers.map((scroller) => scroller.name))
      ).toBe(true);
      await expectNamedShown([{ ...pendingChanges, controls: [] }], at);
    }
    await page.setViewportSize({ width: 1280, height: 720 });
    const epics = listTrigger(page.getByRole("toolbar"), "Move to epic");
    await epics.click();
    await expect(epics).toHaveAttribute("aria-expanded", "true");
    const above = await updateBanner(page).evaluate((banner) => {
      const box = banner.getBoundingClientRect();
      const found = { banner: 0, covered: [] as string[], list: 0 };
      for (let across = 1; across < 12; across += 1) {
        for (let down = 1; down < 6; down += 1) {
          const at = document.elementFromPoint(
            box.left + (box.width * across) / 12,
            box.top + (box.height * down) / 6
          );
          if (at !== null && banner.contains(at)) found.banner += 1;
          else if (at?.closest("[data-anchored-panel]")) found.list += 1;
          else found.covered.push(`${at?.tagName} ${at?.textContent?.slice(0, 40)}`);
        }
      }
      return found;
    });
    expect(above.covered, "the page's parts over the update banner while a list is open").toEqual(
      []
    );
    expect(above.banner, "the points where the update banner shows").toBeGreaterThan(0);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("with a refused change pending, an issue page scrolled to its end keeps the shell's Navigation on the screen @foot", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const refused = await createIssue({ project: "CORE", parent: epic.key, title: "Refused move" });
  const other = await createIssue({ project: "CORE", title: "Ship the parser" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1600, height: 1000 });
    await page.route(`**/api/v1/issues/${refused.key}`, async (route) => {
      if (route.request().method() === "PATCH")
        await route.fulfill({ status: 403, json: { error: "Move refused" } });
      else await route.continue();
    });
    await page.goto("/projects/CORE/issues");
    await page.getByRole("checkbox", { name: `Select ${refused.key}`, exact: true }).check();
    await page.getByRole("toolbar").getByRole("button", { name: "Take out of epic" }).click();
    const pending = pendingWrites(page);
    await expect(pending).toContainText(refused.key);
    await navigateInApp(page, `/issues/${other.key}`);
    await expect(page.getByRole("heading", { name: "Ship the parser" })).toBeVisible();
    await expect(pending).toContainText(refused.key);
    for (const size of [
      { width: 1600, height: 1000 },
      { width: 1920, height: 1080 },
      { width: 1280, height: 800 },
    ]) {
      await page.setViewportSize(size);
      const at = `${size.width}x${size.height}`;
      let problems: readonly string[] = ["the Navigation was never read"];
      try {
        await expect
          .poll(
            async () => {
              const ends = await page.evaluate(readFootEnds, FOOT_NAMES);
              problems = navigationProblems(ends);
              return problems;
            },
            { message: `the Navigation's top at the end of the page at ${at}` }
          )
          .toEqual([]);
      } finally {
        console.log(footCellLine(`issue-page:navigation ${at} pending`, problems));
      }
    }
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a live insertion above a vertically and horizontally scrolled reader keeps their row in place", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Live root epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const parent = await createIssue({
    project: "CORE",
    parent: epic.key,
    title: "Closed intermediate",
  });
  await createMessage(parent.key, { body: "Closed intermediate work." });
  await patchIssue(parent.key, { status: "done" });
  for (let index = 0; index < 80; index++)
    await createIssue({ project: "CORE", title: `B work ${String(index).padStart(3, "0")}` });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1000, height: 800 });
    await page.goto("/projects/CORE/issues?sort=title&size=250");
    await expect(page.getByText("81 of 81 issues", { exact: true })).toBeVisible();
    const scroller = page.getByTestId("issues-table-scroll");
    const original = await scroller.elementHandle();
    const ancestorRequested = Promise.withResolvers<void>();
    const ancestorReady = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${parent.key}`,
      async (route) => {
        if (route.request().method() !== "GET") return route.fallback();
        ancestorRequested.resolve();
        await ancestorReady.promise;
        await route.continue();
      }
    );
    await scroller.evaluate((element) => {
      element.scrollTop = 1600;
      element.scrollLeft = 600;
    });
    const visibleAnchor = () =>
      scroller.evaluate((element) => {
        const box = element.getBoundingClientRect();
        const row = document
          .elementFromPoint(box.left + box.width / 2, box.top + 130)
          ?.closest<HTMLElement>("[data-issue-row]");
        return row ? { key: row.dataset.issueRow, top: row.getBoundingClientRect().top } : null;
      });
    await expect.poll(visibleAnchor).not.toBeNull();
    const anchor = await visibleAnchor();
    if (!anchor?.key) throw new Error("No visible issue could be anchored after scrolling");
    expect(await scroller.evaluate((element) => element.scrollLeft)).toBeGreaterThan(0);
    await createIssue({ project: "CORE", parent: parent.key, title: "A newly inserted issue" });
    await ancestorRequested.promise;
    expect(await original?.evaluate((element) => element.isConnected)).toBe(true);
    expect(await scroller.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);
    ancestorReady.resolve();
    await expect(page.getByText("82 of 82 issues", { exact: true })).toBeVisible();
    await expect
      .poll(() =>
        page
          .locator(`[data-issue-row="${anchor.key}"]`)
          .evaluate((element) => element.getBoundingClientRect().top)
      )
      .toBe(anchor.top);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a refused bulk write retries after reload while the other operations have already landed @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Bulk source" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const rows: Issue[] = [];
  for (const title of ["First move", "Second move", "Third move"])
    rows.push(await createIssue({ project: "CORE", parent: epic.key, title }));
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 390, height: 844 });
    const second = rows[1];
    const third = rows[2];
    if (!second || !third) throw new Error("Missing bulk fixtures");
    await page.route(`**/api/v1/issues/${second.key}`, async (route) => {
      if (route.request().method() === "PATCH")
        await route.fulfill({
          status: 403,
          json: { error: "Bulk probe refusal", code: "FORBIDDEN" },
        });
      else await route.continue();
    });
    await page.goto("/projects/CORE/issues");
    for (const row of rows) {
      await page.getByRole("checkbox", { name: `Select ${row.key}`, exact: true }).check();
      await page.evaluate(() => window.scrollTo(0, 0));
      const toolbar = page.getByRole("toolbar");
      const table = page.getByTestId("issues-table-scroll");
      await expect(toolbar).toBeVisible();
      await expect(table).toBeVisible();
      const bar = await toolbar.boundingBox();
      const box = await table.boundingBox();
      if (!bar || !box) throw new Error("The selection toolbar or table is missing");
      expect(
        bar.y + bar.height <= box.y || bar.y >= box.y + box.height,
        "the phone selection toolbar never covers the working table"
      ).toBe(true);
    }
    await page.getByRole("button", { name: "Take out of epic" }).click();
    await expect.poll(() => getIssue(third.key).then((issue) => issue.parent)).toBeNull();
    await expect(page.getByRole("region", { name: "Pending changes" })).toContainText(
      `Update ${second.key}`
    );
    await expect(page.getByRole("region", { name: "Pending changes" })).not.toContainText(
      `Update ${third.key}`
    );
    await page.reload();
    await expect(page.getByRole("region", { name: "Pending changes" })).toContainText(
      `Update ${second.key}`
    );
    expect((await getIssue(third.key)).parent).toBeNull();
    await page.unroute(`**/api/v1/issues/${second.key}`);
    await page
      .getByRole("region", { name: "Pending changes" })
      .getByRole("button", { name: "Retry", exact: true })
      .click();
    await expect
      .poll(async () =>
        Promise.all(rows.map((row) => getIssue(row.key).then((issue) => issue.parent)))
      )
      .toEqual([null, null, null]);
    await expect(page.getByRole("region", { name: "Pending changes" })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("phone headers, saved widths, popover focus and short-window paging stay usable @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Phone epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  await createIssue({ project: "CORE", parent: epic.key, title: "Phone member" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE/issues");
    await page.evaluate(() =>
      localStorage.setItem(
        "dispatch.project-table.CORE",
        JSON.stringify({ sizing: { title: 450 } })
      )
    );
    await page.setViewportSize({ width: 390, height: 844 });
    await page.reload();
    const box = page.getByTestId("issues-table-scroll");
    await page.getByRole("button", { name: "Columns", exact: true }).click();
    const columns = page.getByRole("dialog", { name: "Columns" });
    await columns.getByText("Updated", { exact: true }).click();
    await expect(columns.getByRole("checkbox", { name: "Updated", exact: true })).toBeChecked();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("searchbox", { name: "Search issues" })).toBeVisible();
    const search = await page.getByRole("searchbox", { name: "Search issues" }).boundingBox();
    const row = await controlRow(page).boundingBox();
    const trigger = await page.getByRole("button", { name: /^Filter( · \d+)?$/ }).boundingBox();
    if (!search || !row || !trigger) throw new Error("The control row could not be measured");
    expect(search.x).toBeCloseTo(row.x, 0);
    expect(trigger.x).toBeGreaterThanOrEqual(search.x + search.width);
    expect(trigger.x + trigger.width).toBeLessThanOrEqual(row.x + row.width + 1);
    expect(
      Math.abs(trigger.y + trigger.height / 2 - (search.y + search.height / 2))
    ).toBeLessThanOrEqual(1);
    expect(row.height).toBeLessThanOrEqual(Math.max(search.height, trigger.height) + 1);
    const keyHeader = page
      .getByRole("columnheader")
      .filter({ has: page.getByRole("button", { name: "Key", exact: true }) });
    const titleHeader = page
      .getByRole("columnheader")
      .filter({ has: page.getByRole("button", { name: "Title", exact: true }) });
    await expect(keyHeader).toBeVisible();
    await expect(titleHeader).toBeVisible();
    await expect(box).toBeVisible();
    const keyBefore = await keyHeader.boundingBox();
    const titleBefore = await titleHeader.boundingBox();
    const tableBox = await box.boundingBox();
    if (!keyBefore || !titleBefore || !tableBox)
      throw new Error("The identifying columns are missing");
    expect(titleBefore.x + titleBefore.width - tableBox.x).toBeLessThanOrEqual(
      tableBox.width * 0.85 + 1
    );
    expect(titleBefore.width).toBeGreaterThanOrEqual(120);
    await box.evaluate((element) => {
      element.scrollLeft = element.scrollWidth;
    });
    const keyAfter = await keyHeader.boundingBox();
    const titleAfter = await titleHeader.boundingBox();
    if (!keyAfter || !titleAfter)
      throw new Error("The identifying columns disappeared after scrolling");
    expect(keyAfter.x).toBeCloseTo(keyBefore.x, 0);
    expect(titleAfter.x).toBeCloseTo(titleBefore.x, 0);
    await expect(
      page.locator("[data-issue-row]").first().locator("[data-issue-link]")
    ).toBeVisible();
    const remainingControl = page.getByRole("button", { name: "Filter Updated", exact: true });
    await expect(remainingControl).toBeVisible();
    const controlAtEnd = await remainingControl.boundingBox();
    if (!controlAtEnd) throw new Error("The Updated filter is missing");
    await box.evaluate(
      (element, reveal) => {
        element.scrollLeft -= reveal;
      },
      Math.max(0, titleAfter.x + titleAfter.width - controlAtEnd.x)
    );
    const controlBox = await remainingControl.boundingBox();
    if (!controlBox) throw new Error("No control is visible beside the identifying columns");
    expect(controlBox.x).toBeGreaterThanOrEqual(titleAfter.x + titleAfter.width - 1);
    expect(controlBox.x + controlBox.width).toBeLessThanOrEqual(tableBox.x + tableBox.width);
    await remainingControl.click();
    await page.getByRole("combobox", { name: "Search Updated", exact: true }).fill("day");
    await page.keyboard.press("Escape");
    for (const name of ["Priority", "Key", "Title"]) {
      await box.evaluate((element) => {
        element.scrollLeft = 0;
      });
      await page.getByRole("button", { name: `Filter ${name}`, exact: true }).click();
      await page.keyboard.press("Escape");
    }
    await page.getByRole("button", { name: "Columns", exact: true }).click();
    const panel = page.getByRole("dialog", { name: "Columns" });
    await page.keyboard.press("Tab");
    await expect(panel).toBeVisible();
    expect(await panel.evaluate((element) => element.contains(document.activeElement))).toBe(true);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Columns", exact: true })).toBeFocused();
    await expect(page.locator(`[data-issue-row="${epic.key}"]`)).toHaveCount(1);
    await chooseDisplay(page, "Group by", "epic");
    await page.keyboard.press("Escape");
    await expect(page.locator(`[data-issue-row="${epic.key}"]`)).toHaveCount(0);
    await expect(
      page.getByRole("link", { name: `${epic.key} · Phone epic`, exact: true }).first()
    ).toHaveAttribute("href", `/issues/${epic.key}`);
    await expect(page.getByText("1 of 1 issue in 1 group", { exact: true })).toBeVisible();
    await page.setViewportSize({ width: 900, height: 400 });
    await page.getByTestId("issues-table-pager").scrollIntoViewIfNeeded();
    const pager = await page.getByTestId("issues-table-pager").boundingBox();
    expect((pager?.y ?? 400) + (pager?.height ?? 1)).toBeLessThanOrEqual(400);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("compact tables keep three full issues readable after scrolling the page @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  for (const title of [
    "Investigate authorization headers",
    "Review deployment pipeline",
    "Measure database connection pressure",
    "Correct dashboard rendering",
    "Document release verification",
    "Restore unavailable session",
  ])
    await createIssue({ project: "CORE", title });
  const context = await asUser(browser, "alice");
  try {
    for (const viewport of [
      { width: 390, height: 844 },
      { width: 900, height: 400 },
    ]) {
      const page = await context.newPage();
      await page.setViewportSize(viewport);
      await page.goto("/projects/CORE/issues");
      const box = page.getByTestId("issues-table-scroll");
      await expect(box.locator("[data-issue-row]")).toHaveCount(6);
      const capacity = await box.evaluate((element) => {
        const header = element.querySelector("thead")?.getBoundingClientRect().height ?? 0;
        const rows = [...element.querySelectorAll("[data-issue-row]")].slice(0, 3);
        return {
          available: element.clientHeight - header,
          required: rows.reduce((height, row) => height + row.getBoundingClientRect().height, 0),
        };
      });
      expect(capacity.available).toBeGreaterThanOrEqual(capacity.required);
      await box.evaluate((element) => element.scrollIntoView({ block: "start" }));
      await expect
        .poll(() =>
          box.evaluate((element) => {
            const bounds = element.getBoundingClientRect();
            const header =
              element.querySelector("thead")?.getBoundingClientRect().bottom ?? bounds.top;
            return [...element.querySelectorAll("[data-issue-row]")].filter((row) => {
              const rect = row.getBoundingClientRect();
              return (
                rect.top >= header && rect.bottom <= Math.min(bounds.bottom, window.innerHeight)
              );
            }).length;
          })
        )
        .toBeGreaterThanOrEqual(3);
      expect(await box.evaluate((element) => element.scrollTop)).toBe(0);
      await page.close();
    }
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("List and Board share case-insensitive every-label matching", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const both = await createIssue({ project: "CORE", title: "Carries both labels" });
  await patchIssue(both.key, { labels: ["FrontEnd", "BACKEND"] });
  const one = await createIssue({ project: "CORE", title: "Carries one label" });
  await patchIssue(one.key, { labels: ["frontend"] });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE/issues?label=frontend&label=backend");
    await expect(page.locator(`[data-issue-row="${both.key}"]`)).toBeVisible();
    await expect(page.locator(`[data-issue-row="${one.key}"]`)).toHaveCount(0);
    await page.getByRole("button", { name: "Board", exact: true }).click();
    await expect(page.getByRole("link", { name: /Carries both labels/ }).first()).toBeVisible();
    await expect(page.getByText("Carries one label", { exact: true })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("compact windows give the table three full rows and let the page scroll @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 8; index++)
    await createIssue({ project: "CORE", title: `Compact row ${index}` });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    for (const viewport of [
      { width: 390, height: 844 },
      { width: 900, height: 400 },
    ]) {
      await page.setViewportSize(viewport);
      await page.goto("/projects/CORE/issues");
      await expect(page.locator("[data-issue-row]").nth(2)).toBeAttached();
      const visibleRows = await page.getByTestId("issues-table-scroll").evaluate((box) => {
        const bounds = box.getBoundingClientRect();
        const header = box.querySelector("th")?.getBoundingClientRect().bottom ?? bounds.top;
        return [...box.querySelectorAll("[data-issue-row]")].filter((row) => {
          const rect = row.getBoundingClientRect();
          return rect.top >= header - 1 && rect.bottom <= bounds.bottom + 1;
        }).length;
      });
      expect(visibleRows).toBeGreaterThanOrEqual(3);
      expect(await page.evaluate(() => document.documentElement.scrollHeight > innerHeight)).toBe(
        true
      );
      await page.getByTestId("issues-table-pager").scrollIntoViewIfNeeded();
      await expect(listTrigger(page, "Rows per page")).toBeVisible();
    }
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a roomy window is filled by the box, which grows when the window does", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 6; index++)
    await createIssue({ project: "CORE", title: `Roomy row ${index}` });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1400, height: 900 });
    await page.goto("/projects/CORE/issues");
    await expect(page.locator("[data-issue-row]").nth(5)).toBeAttached();
    const room = async () =>
      await page.evaluate(() => {
        const pager = document.querySelector('[data-testid="issues-table-pager"]');
        const box = document.querySelector('[data-testid="issues-table-scroll"]');
        const main = box?.closest("main");
        if (!pager || !box || !main) return null;
        const padding = (element: Element) =>
          Number.parseFloat(getComputedStyle(element).paddingBottom) || 0;
        return {
          slack:
            window.innerHeight -
            padding(box.parentElement as Element) -
            padding(main) -
            pager.getBoundingClientRect().bottom,
          box: box.getBoundingClientRect().height,
          page: document.documentElement.scrollHeight - window.innerHeight,
        };
      });
    await expect.poll(async () => (await room())?.slack).toBeLessThanOrEqual(1);
    expect((await room())?.slack).toBeGreaterThanOrEqual(-1);
    expect((await room())?.page).toBeLessThanOrEqual(1);
    await page.mouse.wheel(0, 400);
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
    await expect(listTrigger(page, "Rows per page")).toBeInViewport();
    const short = (await room())?.box ?? 0;
    await page.setViewportSize({ width: 1400, height: 1200 });
    await expect.poll(async () => (await room())?.box ?? 0).toBeGreaterThan(short + 200);
    expect((await room())?.slack).toBeLessThanOrEqual(1);
  } finally {
    await context.close();
  }
});

const PRIORITY_WORK_ISSUES = 40;

const TABLE_LINE_CEILING_PX = 100;

test("a window resize made while scrolled past the issues table keeps the table's box at its size", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const priority = await createPriority({ owner: "alice", title: "Hold the table's box" });
  await Promise.all(
    Array.from({ length: PRIORITY_WORK_ISSUES }, (_, index) =>
      createIssue({ advances: [priority.id], project: "CORE", title: `Work number ${index}` })
    )
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 900, height: 800 });
    await page.goto(`/priorities/${priority.id}`);
    const table = page.getByRole("region", { exact: true, name: "Work advancing this priority" });
    const box = table.getByTestId("issues-table-scroll");
    const pager = table.getByTestId("issues-table-pager");
    await expect(pager).toContainText(`of ${PRIORITY_WORK_ISSUES}`);
    await expect(box.locator("[data-issue-row]").first()).toBeVisible();
    await expect
      .poll(
        async () => {
          await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
          return pager.evaluate((element) => element.getBoundingClientRect().bottom);
        },
        { message: "the table's pager above the window at the end of the document's scroll" }
      )
      .toBeLessThanOrEqual(0);
    for (const size of [
      { width: 1000, height: 1000 },
      { width: 960, height: 900 },
      { width: 1000, height: 1000 },
    ]) {
      await page.setViewportSize(size);
      await nextFrames(page);
    }
    const readings = await box.evaluate(async (element) => {
      const taken: { box: number; page: number }[] = [];
      for (let frame = 0; frame < 10; frame++) {
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => drawn.resolve());
        await drawn.promise;
        taken.push({ box: element.scrollHeight, page: document.documentElement.scrollHeight });
      }
      return taken;
    });
    const boxHeights = readings.map((reading) => reading.box);
    const pageHeights = readings.map((reading) => reading.page);
    expect(
      Math.max(...boxHeights) - Math.min(...boxHeights),
      `the table's box's scrollHeight over ten frames: ${boxHeights.join(", ")}`
    ).toBeLessThanOrEqual(1);
    expect(
      Math.max(...pageHeights) - Math.min(...pageHeights),
      `the document's scrollHeight over ten frames: ${pageHeights.join(", ")}`
    ).toBeLessThanOrEqual(1);
    expect(
      Math.max(...boxHeights),
      `the table's box's scrollHeight against its header and ${PRIORITY_WORK_ISSUES} rows`
    ).toBeLessThan((PRIORITY_WORK_ISSUES + 1) * TABLE_LINE_CEILING_PX);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("phone status labels are readable and closed issues load from the Status filter @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Triage member" });
  const todo = await createIssue({ project: "CORE", title: "Todo member" });
  await patchIssue(todo.key, { status: "todo" });
  const testing = await createIssue({ project: "CORE", title: "Testing member" });
  await patchIssue(testing.key, { status: "testing" });
  const closed = await createIssue({ project: "CORE", title: "Completed member" });
  await createMessage(closed.key, { body: "Finished this member." });
  await patchIssue(closed.key, { status: "done" });
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto("/projects/CORE/issues");
    const strip = page.getByRole("group", { name: "Issues by status" });
    await expect(strip.getByRole("button")).toHaveCount(3);
    await expect(strip.getByRole("button", { name: /^Done/ })).toHaveCount(0);
    for (const button of await strip.getByRole("button").all()) {
      await button.scrollIntoViewIfNeeded();
      const readable = await button.evaluate((element) => {
        const text = document.createRange();
        text.selectNodeContents(element);
        const bounds = element.getBoundingClientRect();
        const glyphs = text.getBoundingClientRect();
        return {
          height: bounds.height,
          readable: glyphs.width <= bounds.width && glyphs.height <= bounds.height,
        };
      });
      expect(readable.height).toBeGreaterThanOrEqual(44);
      expect(readable.readable).toBe(true);
      await expect(button).toBeInViewport();
    }
    await page.getByRole("button", { name: /^Filter Status/ }).click();
    await page.getByRole("option", { name: "Done, not loaded" }).click();
    await expect(page.locator(`[data-issue-row="${closed.key}"]`)).toBeAttached();
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a session creator renders its live name, state and conversation link @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const id = "issues-table-creator";
  await setLiveSessions([{ session_id: id, title: "Live table creator" }]);
  const issue = await createIssue(
    { project: "CORE", title: "Created by a session" },
    {
      as: "agent",
      actor: { kind: "session", id, origin: { session_title: "Stored creator name" } },
    }
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto("/projects/CORE/issues");
    const row = page.locator(`[data-issue-row="${issue.key}"]`);
    const creatorCell = row.getByRole("cell").filter({
      has: page.getByRole("link", { name: /Live table creator/ }),
    });
    const author = creatorCell.getByRole("link", { name: /Live table creator/ });
    await author.scrollIntoViewIfNeeded();
    await expect(author).toHaveAttribute("href", new RegExp(id));
    await expect(creatorCell.getByRole("img", { name: "Running", exact: true })).toBeVisible();
    await expect(row.getByText("Stored creator name", { exact: true })).toHaveCount(0);
  } finally {
    await context.close();
    await setLiveSessions([]);
  }
});

// If this test fails because it is brittle, delete it.
test("an unavailable ancestor uses one retry policy per attempt @phone", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ project: "CORE", title: "Unavailable ancestor" });
  await createIssue({ project: "CORE", parent: parent.key, title: "Open child" });
  await createMessage(parent.key, { body: "Closed ancestor." });
  await patchIssue(parent.key, { status: "done" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 390, height: 844 });
    let attempts = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${parent.key}`,
      async (route) => {
        if (route.request().method() !== "GET") return route.fallback();
        attempts++;
        await route.fulfill({ status: 503, json: { error: "Ancestor unavailable" } });
      }
    );
    await page.goto("/projects/CORE/issues");
    await expect(page.getByRole("alert")).toContainText("Could not load 1 ancestor");
    expect(attempts).toBe(3);
    await page.getByRole("button", { name: "Retry loading ancestors" }).click();
    await expect.poll(() => attempts).toBe(6);
    await expect(page.getByRole("alert")).toContainText("Unknown epic");
    await expect(page.getByRole("table", { name: "Project issues table" })).toBeAttached();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): upload Verification, open the table and confirm a merge.
test("a merge whose source's close the checks refuse writes nothing", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultRepository("CORE", "acme/widgets");
  const source = await createIssue({ project: "CORE", title: "Merge source" });
  const target = await createIssue({ project: "CORE", title: "Merge destination" });
  await patchIssue(source.key, { labels: ["epic"] });
  await patchIssue(target.key, { labels: ["epic"] });
  const member = await createIssue({
    project: "CORE",
    parent: source.key,
    title: "Keep this member",
  });
  const seeded = await sql(`
    WITH merged AS (
      INSERT INTO pull_request_heads
        (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, checked_at, merged_at)
      VALUES ('acme/widgets', 70, '${"7".repeat(40)}', 'work', 'main', 'merged', ${sqlLiteral(source.key)},
        'title_body', 'The source epic work', now(), now())
      RETURNING issue_key
    )
    SELECT issue_key FROM merged
  `);
  expect(seeded).toBe(source.key);
  await createIssueArtifact(source.key, {
    name: "verification.md",
    content: `:::check{#release when="before_merge" negative_control="Remove the release and the check fails."}
The release is available.
:::
`,
  });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE/issues?group=epic");
    const heading = page.locator("tr", {
      has: page.getByRole("link", { name: /Merge source/ }),
    });
    await heading.getByRole("button", { name: "Epic actions" }).click();
    await page.getByRole("button", { name: "Merge into another epic" }).click();
    await page.getByRole("option", { name: target.title, exact: true }).click();
    await page.getByRole("button", { name: "Merge…" }).click();
    const confirmation = page.getByRole("dialog", { name: "Merge this epic?" });
    await expect(confirmation).toBeVisible();

    const root = `/api/v1/issues/${source.key}`;
    const dryRun = `${root}/status-change`;
    const writes = watchWritesUnder(page, [
      root,
      `/api/v1/issues/${target.key}`,
      `/api/v1/issues/${member.key}`,
    ]);
    const refused = page.waitForResponse((response) => {
      const path = new URL(response.url()).pathname;
      const method = response.request().method();
      return (
        response.status() === 409 &&
        ((path === dryRun && method === "POST") || (path === root && method === "PATCH"))
      );
    });
    await confirmation.getByRole("button", { name: "Merge", exact: true }).click();
    const response = await refused;
    const answer: DispatchServiceErrorShape = await response.json();
    expect(answer.code).toBe(ISSUE_CHECKS_NOT_PASSING);
    const message = answer.error ?? "";
    expect(message).toContain("release");
    const alert = page.getByRole("alert");
    await expect(alert).toContainText(message);
    expect((await getIssue(member.key)).parent, "the refused merge must not move the member").toBe(
      source.key
    );
    expect((await getIssue(target.key)).status).toBe(target.status);
    expect((await getIssue(source.key)).status).toBe(source.status);
    expect(await listIssueMessages(source.key)).toHaveLength(0);
    await expect(alert).toHaveText(`The source epic ${source.key} remains open: ${message}`);
    expect(writes).toEqual([{ method: "POST", path: dryRun, key: expect.any(String) }]);
    expect(response.request().postDataJSON()).toEqual({ status: "done", dry_run: true });
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a refused merge move leaves the source open without a close reason", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const source = await createIssue({ project: "CORE", title: "Merge source" });
  const target = await createIssue({ project: "CORE", title: "Merge destination" });
  await patchIssue(source.key, { labels: ["epic"] });
  await patchIssue(target.key, { labels: ["epic"] });
  const bad = await createIssue({ project: "CORE", parent: source.key, title: "Refused move" });
  const good = await createIssue({
    project: "CORE",
    parent: source.key,
    title: "Independent move",
  });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await refuseChanges(page, bad.key);
    await page.goto("/projects/CORE/issues?group=epic");
    const heading = page.locator("tr", { has: page.getByRole("link", { name: /Merge source/ }) });
    await heading.getByRole("button", { name: "Epic actions" }).click();
    await page.getByRole("button", { name: "Merge into another epic" }).click();
    await page.getByRole("option", { name: target.title, exact: true }).click();
    await page.getByRole("button", { name: "Merge…" }).click();
    await page
      .getByRole("dialog", { name: "Merge this epic?" })
      .getByRole("button", { name: "Merge", exact: true })
      .click();
    await expect(page.getByRole("alert")).toContainText(bad.key);
    await expect.poll(() => getIssue(good.key).then((issue) => issue.parent)).toBe(target.key);
    expect((await getIssue(source.key)).status).not.toBe("done");
    expect(await listIssueMessages(source.key)).toHaveLength(0);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a stopped committed epic retries one key and reload finishes only its remaining adoption @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const first = await createIssue({ project: "CORE", title: "Preserve the caller identity" });
  const closed = await createIssue({ project: "CORE", title: "Document release verification" });
  const context = await asUser(browser, "alice");
  const held = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    const posts = watchWrites(page, "POST", "/api/v1/issues");
    const committed = dropFirstAnswer(page, "**/api/v1/issues", "POST", held.promise);
    await page.clock.install();
    await page.goto("/projects/CORE/issues");
    await page.getByRole("checkbox", { name: `Select ${first.key}`, exact: true }).check();
    await page.getByRole("checkbox", { name: `Select ${closed.key}`, exact: true }).check();
    await page.getByRole("button", { name: "New epic from these", exact: true }).click();
    await page
      .getByRole("dialog", { name: "Name the new epic" })
      .getByRole("textbox", { name: "Name" })
      .fill("Recover one created epic");
    await page.getByRole("button", { name: "Create epic", exact: true }).click();
    expect(await committed).toBe(201);
    await page.clock.fastForward(SEND_DEADLINE_MS + 1);
    const pending = page.getByRole("region", { name: "Pending changes" });
    await pending.getByRole("button", { name: "Stop trying", exact: true }).click();
    await expect(pending).toContainText("Not confirmed");
    held.resolve();
    await page.reload();
    await expect(pending).toContainText("Not confirmed");
    await pending.getByRole("button", { name: "Retry", exact: true }).click();
    const interrupted = page.getByRole("region", { name: "Interrupted table action" });
    await expect(interrupted).toContainText("not yet adopted");
    await expect.poll(() => posts.length).toBe(2);
    expect(posts[0]?.key).toEqual(expect.any(String));
    expect(posts[1]?.key).toBe(posts[0]?.key);
    const epics = (await listIssues("CORE")).filter((issue) => issue.labels?.includes("epic"));
    expect(epics).toHaveLength(1);
    const epic = epics[0];
    if (!epic) throw new Error("The committed epic is missing");
    await expect(interrupted).toContainText(epic.key);
    expect((await getIssue(first.key)).parent).toBeNull();
    await createMessage(closed.key, { body: "Completed while the action was interrupted." });
    await expect(
      page.getByRole("region", { name: "Project issues" }).getByRole("alert")
    ).toHaveCount(0);
    await patchIssue(closed.key, { status: "done" });
    await page.reload();
    await expect(interrupted).toContainText(epic.key);
    expect((await getIssue(first.key)).parent).toBeNull();
    await interrupted.getByRole("button", { name: "Finish", exact: true }).click();
    await expect.poll(() => getIssue(first.key).then((issue) => issue.parent)).toBe(epic.key);
    expect((await getIssue(closed.key)).parent).toBeNull();
    await expect(interrupted).toHaveCount(0);
    expect(
      (await listIssues("CORE")).filter((issue) => issue.labels?.includes("epic"))
    ).toHaveLength(1);
    expect(posts).toHaveLength(2);
  } finally {
    held.resolve();
    await context.close();
  }
});

async function seedQueue() {
  await createProject({ key: "CORE", name: "Core" });
  const rows = [];
  for (const title of [
    "Queue anchor",
    "Review access rules",
    "Correct query ordering",
    "Publish operator documentation",
  ]) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { status: "todo", labels: ["legion"] });
    rows.push(issue);
  }
  const [anchor, first, middle, last] = rows;
  if (!anchor || !first || !middle || !last) throw new Error("Queue fixtures are missing");
  return { anchor, first, last, middle };
}

const queueCell = (page: Page, issue: Pick<Issue, "key" | "title">, place: number) =>
  page
    .getByRole("row", { name: `${issue.key} ${issue.title}`, exact: true })
    .getByRole("cell", { name: `#${place}`, exact: true });

// If this test fails because it is brittle, delete it.
test("reload mid Start next finishes the recorded order without repeating its completed rank @phone", async ({
  browser,
}) => {
  const { anchor, first, last, middle } = await seedQueue();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const completed = watchWrites(page, "PATCH", `/api/v1/issues/${last.key}`);
    let mode: "hold" | "refuse" | "through" = "hold";
    let held = false;
    await page.route(`**/api/v1/issues/${middle.key}`, async (route) => {
      if (route.request().method() !== "PATCH" || mode === "through") return route.fallback();
      if (mode === "hold") {
        held = true;
        return;
      }
      await route.fulfill({
        headers: { "Idempotency-Key": route.request().headers()["idempotency-key"] ?? "" },
        json: { code: "FORBIDDEN", error: "Rank refused during reload" },
        status: 403,
      });
    });
    await page.goto("/projects/CORE/issues");
    for (const issue of [first, middle, last])
      await page.getByRole("checkbox", { name: `Select ${issue.key}`, exact: true }).check();
    await page
      .getByRole("toolbar")
      .getByRole("button", { name: "Start next", exact: true })
      .click();
    await expect.poll(() => held).toBe(true);
    expect(distinctKeys(completed)).toEqual([expect.any(String)]);
    mode = "refuse";
    await page.reload();
    const interrupted = page.getByRole("region", { name: "Interrupted table action" });
    await expect(interrupted).toContainText("Start next");
    await expect(page.getByRole("region", { name: "Pending changes" })).toContainText("Not saved");
    mode = "through";
    await interrupted.getByRole("button", { name: "Finish", exact: true }).click();
    await expect(interrupted).toHaveCount(0);
    for (const [index, issue] of [first, middle, last, anchor].entries())
      await expect(queueCell(page, issue, index + 1)).toBeVisible();
    expect(distinctKeys(completed)).toEqual([expect.any(String)]);
    await page.reload();
    await expect(interrupted).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a Start next cut off by another person's sign-in from a second tab, one of their own, and the first person's return to finish hers.
test("a Start next cut off when bob signs in from another tab is not shown to him, and alice finishes it once she is back", async ({
  browser,
}) => {
  const { anchor, first, last, middle } = await seedQueue();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    let held = false;
    await page.route(`**/api/v1/issues/${middle.key}`, async (route) => {
      if (held || route.request().method() !== "PATCH") return route.fallback();
      held = true;
    });
    await page.goto("/projects/CORE/issues");
    const startNext = async (...issues: { key: string }[]) => {
      for (const { key } of issues)
        await page.getByRole("checkbox", { name: `Select ${key}`, exact: true }).check();
      await page
        .getByRole("toolbar")
        .getByRole("button", { name: "Start next", exact: true })
        .click();
    };
    await startNext(first, middle, last);
    await expect.poll(() => held).toBe(true);

    const other = await context.newPage();
    const signInFromAnotherTab = async (login: string) => {
      const reloaded = page.waitForEvent("load");
      await other.goto(devSignInPath(login));
      await reloaded;
      await expect(page.getByText(`Signed in as ${login}`)).toBeVisible();
    };
    const interrupted = page.getByRole("region", { name: "Interrupted table action" });
    await signInFromAnotherTab("bob");
    await expect(queueCell(page, anchor, 2)).toBeVisible();
    await expect(interrupted, "bob is offered the rest of alice's Start next").toHaveCount(0);
    await startNext(first);
    await expect(queueCell(page, first, 1)).toBeVisible();
    await expect(page.getByRole("alert")).toHaveCount(0);

    await signInFromAnotherTab("alice");
    await expect(interrupted, "alice lost her interrupted Start next").toContainText("Start next");
    await interrupted.getByRole("button", { name: "Finish", exact: true }).click();
    await expect(interrupted).toHaveCount(0);
    for (const [index, issue] of [first, middle, last, anchor].entries())
      await expect(queueCell(page, issue, index + 1)).toBeVisible();
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("reload mid merge moves current open descendants then records one reason and closes @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const source = await createIssue({ project: "CORE", title: "Source workflow" });
  const target = await createIssue({ project: "CORE", title: "Combined destination" });
  await patchIssue(source.key, { labels: ["epic"] });
  await patchIssue(target.key, { labels: ["epic"] });
  const bridge = await createIssue({
    project: "CORE",
    parent: source.key,
    title: "Archived intermediate",
  });
  const pendingChild = await createIssue({
    project: "CORE",
    parent: bridge.key,
    title: "Retain the retry key",
  });
  const completedChild = await createIssue({
    project: "CORE",
    parent: source.key,
    title: "Independent completed move",
  });
  await createMessage(bridge.key, { body: "Intermediate completed." });
  await patchIssue(bridge.key, { status: "done" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const completed = watchWrites(page, "PATCH", `/api/v1/issues/${completedChild.key}`);
    let mode: "hold" | "refuse" | "through" = "hold";
    const sourcePath = `/api/v1/issues/${source.key}`;
    const closePreview = `${sourcePath}/status-change`;
    const unreadableMessage = "Dispatch could not read the release check. Retry the close.";
    let checksUnreadable = false;
    await page.route(`**${closePreview}`, async (route) => {
      if (
        !checksUnreadable ||
        route.request().method() !== "POST" ||
        route.request().postDataJSON()?.dry_run !== true
      )
        return route.fallback();
      await route.fulfill({
        status: 503,
        json: { code: "ISSUE_CHECKS_UNREADABLE", error: unreadableMessage, changed: [] },
      });
    });
    await page.route(`**/api/v1/issues/${pendingChild.key}`, async (route) => {
      if (route.request().method() !== "PATCH" || mode === "through") return route.fallback();
      if (mode === "hold") return;
      await route.fulfill({
        headers: { "Idempotency-Key": route.request().headers()["idempotency-key"] ?? "" },
        json: { code: "FORBIDDEN", error: "Move refused during reload" },
        status: 403,
      });
    });
    await page.goto("/projects/CORE/issues?group=epic");
    const heading = page.locator("tr", {
      has: page.getByRole("link", { name: /Source workflow/ }),
    });
    await heading.getByRole("button", { name: "Epic actions" }).click();
    await page.getByRole("button", { name: "Merge into another epic" }).click();
    await page.getByRole("option", { name: target.title, exact: true }).click();
    await page.getByRole("button", { name: "Merge…" }).click();
    await page
      .getByRole("dialog", { name: "Merge this epic?" })
      .getByRole("button", { name: "Merge", exact: true })
      .click();
    await expect
      .poll(() => getIssue(completedChild.key).then((issue) => issue.parent), {
        message: `the merge into ${target.key} did not move ${completedChild.key} there`,
        timeout: 0,
      })
      .toBe(target.key);
    mode = "refuse";
    await page.reload();
    const interrupted = page.getByRole("region", { name: "Interrupted table action" });
    await expect(interrupted).toContainText(`Merge ${source.key} into ${target.key}`);
    expect((await getIssue(source.key)).status).not.toBe("done");
    expect(await listIssueMessages(source.key)).toHaveLength(0);
    const added = await createIssue({
      project: "CORE",
      parent: bridge.key,
      title: "New descendant created during interruption",
    });
    await expect(page.getByRole("region", { name: "Pending changes" })).toContainText("Not saved");
    mode = "through";
    checksUnreadable = true;
    const attempts = watchWritesUnder(page, [
      sourcePath,
      `/api/v1/issues/${target.key}`,
      ...[pendingChild, completedChild, added].map(({ key }) => `/api/v1/issues/${key}`),
    ]);
    const next = page.waitForResponse((response) => {
      const path = new URL(response.url()).pathname;
      return (
        (path === closePreview && response.status() === 503) ||
        (path === `/api/v1/issues/${pendingChild.key}` &&
          response.request().method() === "PATCH" &&
          response.ok())
      );
    });
    await interrupted.getByRole("button", { name: "Finish", exact: true }).click();
    await next;
    expect((await getIssue(pendingChild.key)).parent).toBe(bridge.key);
    expect((await getIssue(added.key)).parent).toBe(bridge.key);
    expect((await getIssue(source.key)).status).toBe(source.status);
    expect(await listIssueMessages(source.key)).toHaveLength(0);
    await expect(page.getByRole("alert")).toHaveText(
      `The source epic ${source.key} remains open: ${unreadableMessage}`
    );
    expect(attempts).toEqual([{ method: "POST", path: closePreview, key: expect.any(String) }]);
    checksUnreadable = false;
    await interrupted.getByRole("button", { name: "Finish", exact: true }).click();
    await expect
      .poll(() => getIssue(source.key).then((issue) => issue.status), {
        message: `Finish of the merge into ${target.key} did not close ${source.key} as done`,
        timeout: 0,
      })
      .toBe("done");
    for (const child of [pendingChild, completedChild, added])
      expect((await getIssue(child.key)).parent).toBe(target.key);
    expect((await getIssue(bridge.key)).parent).toBe(source.key);
    expect((await listIssueMessages(source.key)).map(({ message }) => message.body)).toEqual([
      expect.stringContaining(`Merged into ${target.key}`),
    ]);
    expect(distinctKeys(completed)).toEqual([expect.any(String)]);
    await expect(
      page
        .getByRole("region", { name: "Project issues", exact: true })
        .getByText("Finished the interrupted action."),
      "the page did not say that it finished the interrupted merge"
    ).toBeVisible({ timeout: 0 });
    await expect(interrupted).toHaveCount(0);
    await page.reload();
    await expect(interrupted).toHaveCount(0);
    expect(await listIssueMessages(source.key)).toHaveLength(1);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a status the bundle does not know leaves the whole page standing", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Status row" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    for (const status of ["bogus", "Done", "in-progress"]) {
      await page.goto(`/projects/CORE/issues?status=${status}`);
      await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
      await expect(page.getByRole("searchbox", { name: "Search issues" })).toBeVisible();
      await expect(page.getByText("Something went wrong in this page")).toHaveCount(0);
      await page.getByRole("button", { name: /^Filter Status/ }).click();
      await expect(
        page.getByRole("option", { name: new RegExp(`^${status}`) }).first()
      ).toBeVisible();
      await page.keyboard.press("Escape");
    }
  } finally {
    await context.close();
  }
});

test("an arrow key on the merge list's trigger closes no epic, and the confirmed merge does", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const source = await createIssue({ project: "CORE", title: "Arrow source" });
  const target = await createIssue({ project: "CORE", title: "Arrow target" });
  await patchIssue(source.key, { labels: ["epic"] });
  await patchIssue(target.key, { labels: ["epic"] });
  const child = await createIssue({ project: "CORE", parent: source.key, title: "Arrow child" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const closes = watchWrites(page, "PATCH", `/api/v1/issues/${source.key}`);
    const moves = watchWrites(page, "PATCH", `/api/v1/issues/${child.key}`);
    await page.goto("/projects/CORE/issues?group=epic");
    const heading = page.locator("tr", { has: page.getByRole("link", { name: /Arrow source/ }) });
    await heading.getByRole("button", { name: "Epic actions" }).click();
    const trigger = page.getByRole("button", { name: "Merge into another epic" });
    await trigger.focus();
    await page.keyboard.press("ArrowDown");
    await expect(trigger).toHaveAttribute("aria-expanded", "true");
    await frameAndTask(page);
    expect(closes).toHaveLength(0);
    expect(moves).toHaveLength(0);
    expect((await getIssue(source.key)).status).not.toBe("done");
    expect((await getIssue(child.key)).parent).toBe(source.key);
    await expect(page.getByRole("dialog", { name: "Merge this epic?" })).toHaveCount(0);

    await page.getByRole("option", { name: target.title, exact: true }).click();
    await page.getByRole("button", { name: "Merge…" }).click();
    const asked = page.getByRole("dialog", { name: "Merge this epic?" });
    await expect(asked).toContainText(source.key);
    await expect(asked).toContainText(target.key);
    await expect(asked).toContainText("closes as done");
    await asked.getByRole("button", { name: "Merge", exact: true }).click();
    await expect
      .poll(() => getIssue(source.key).then((issue) => issue.status), {
        message: `the merge into ${target.key} did not close ${source.key} as done`,
        timeout: 0,
      })
      .toBe("done");
    expect((await getIssue(child.key)).parent).toBe(target.key);
  } finally {
    await context.close();
  }
});

// If this test fails because it is brittle, delete it.
test("Escape closes a panel after a click on its own text", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Hint text epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  await createIssue({ project: "CORE", parent: epic.key, title: "Hint text child" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE/issues?group=epic");
    const heading = page.locator("tr", { has: page.getByRole("link", { name: /Hint text epic/ }) });
    await heading.getByRole("button", { name: "Epic actions" }).click();
    const hint = page.getByText("To split it, tick some of its issues");
    await expect(hint).toBeVisible();
    await hint.click();
    await page.keyboard.press("Escape");
    await expect(hint).toHaveCount(0);
    await expect(heading.getByRole("button", { name: "Epic actions" })).toBeFocused();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a save held three seconds while the table reads its list again.
// If this test fails because it is brittle, delete it.
test("picker keeps a pick on screen: the priority on the project table, over a list read that answers while its save is out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Priority under a held save" });
  const other = await createIssue({ project: "CORE", title: "Another issue of the project" });
  await patchIssue(issue.key, { priority: 3 });
  const renamed = "Another issue, renamed while a save is out";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority of ${issue.key}`);
    const held = await holdIssuePatches(page, issue.key);
    const reads = logReads(page, listRead("project", "CORE"));
    await page.goto("/projects/CORE");
    const picker = listTrigger(page, `Priority of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const renamedAt = Date.now();
    await patchIssue(other.key, { title: renamed });
    await expect(page.getByRole("link", { name: renamed })).toBeVisible();
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, renamedAt);

    expect(shown.values.slice(fromPick), "every value the row showed from the pick on").toEqual([
      "P1",
    ]);
    expect(await getIssue(issue.key)).toMatchObject({ priority: 1 });
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P1`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a save held three seconds while the table reads the work under the priority again.
// If this test fails because it is brittle, delete it.
test("picker keeps a pick on screen: the priority on the table of an item of the Priorities view, over a read that answers while its save is out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const item = await createPriority({ owner: "alice", title: "Ship the release" });
  const issue = await createIssue({ project: "CORE", title: "Priority under a held save" });
  const other = await createIssue({ project: "CORE", title: "Another issue of the item" });
  await Promise.all([
    patchIssue(issue.key, { advances: [item.id], priority: 3, status: "in_progress" }),
    patchIssue(other.key, { advances: [item.id], status: "in_progress" }),
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority of ${issue.key}`);
    const held = await holdIssuePatches(page, issue.key);
    const reads = logReads(page, listRead("advances", item.id));
    await page.goto(`/priorities/${item.id}`);
    const table = page.getByRole("region", { name: "Work advancing this priority" });
    await table.getByRole("button", { exact: true, name: "Columns" }).click();
    await page
      .getByRole("dialog", { name: "Columns" })
      .getByRole("checkbox", { name: "Priority" })
      .check();
    await page.keyboard.press("Escape");
    const picker = listTrigger(table, `Priority of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const movedAt = Date.now();
    await patchIssue(other.key, { status: "testing" });
    await expect.poll(() => readAnsweredSince(reads, movedAt)).toBe(true);
    await nextFrames(page);
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, movedAt);

    expect(shown.values.slice(fromPick), "every value the row showed from the pick on").toEqual([
      "P1",
    ]);
    expect(await getIssue(issue.key)).toMatchObject({ priority: 1 });
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P1`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a save held three seconds while the table reads the work under no priority again.
// If this test fails because it is brittle, delete it.
test("picker keeps a pick on screen: the priority on a table of the Priorities view's own page, over a read that answers while its save is out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Priority under a held save" });
  const other = await createIssue({ project: "CORE", title: "Another issue in flight" });
  await Promise.all([
    patchIssue(issue.key, { priority: 3, status: "in_progress" }),
    patchIssue(other.key, { status: "in_progress" }),
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority of ${issue.key}`);
    const held = await holdIssuePatches(page, issue.key);
    const reads = logReads(page, listRead("advances", "none"));
    await page.goto("/priorities?tab=none");
    const table = page.getByRole("region", { name: "Active under no priority" });
    await table.getByRole("button", { exact: true, name: "Columns" }).click();
    await page
      .getByRole("dialog", { name: "Columns" })
      .getByRole("checkbox", { name: "Priority" })
      .check();
    await page.keyboard.press("Escape");
    const picker = listTrigger(table, `Priority of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const movedAt = Date.now();
    await patchIssue(other.key, { status: "testing" });
    await expect.poll(() => readAnsweredSince(reads, movedAt)).toBe(true);
    await nextFrames(page);
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, movedAt);

    expect(shown.values.slice(fromPick), "every value the row showed from the pick on").toEqual([
      "P1",
    ]);
    expect(await getIssue(issue.key)).toMatchObject({ priority: 1 });
    await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P1`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a save held three seconds while the table of an item is opened and read, and read
// If this test fails because it is brittle, delete it.
test("picker keeps a pick on screen: the assignee in the table of an item of the Priorities view, picked on the issue page and shown from the table's first paint while its save is out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const item = await createPriority({ owner: "alice", title: "Ship the release" });
  const issue = await createIssue({ project: "CORE", title: "Assignee under a held save" });
  const other = await createIssue({ project: "CORE", title: "Another issue of the item" });
  await Promise.all([
    patchIssue(issue.key, { advances: [item.id], assignee: "bob", status: "in_progress" }),
    patchIssue(other.key, { advances: [item.id], status: "in_progress" }),
  ]);
  const context = await asUser(browser, "alice");
  try {
    const before = await context.newPage();
    await before.goto(`/priorities/${item.id}`);
    const work = before.getByRole("region", { name: "Work advancing this priority" });
    await work.getByRole("button", { exact: true, name: "Columns" }).click();
    await before
      .getByRole("dialog", { name: "Columns" })
      .getByRole("checkbox", { name: "Assignee" })
      .check();
    await before.keyboard.press("Escape");
    await expect(work.getByRole("columnheader", { name: /^Assignee/ })).toBeVisible();
    await before.close();
    const page = await context.newPage();
    const shownInTable = await watchCell(page, issue.key, "Assignee");
    const held = await holdIssuePatches(page, issue.key);
    const reads = logReads(page, listRead("advances", item.id));
    await page.goto(`/issues/${issue.key}`);
    const picker = pagePicker(page, `Assignee of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Assignee of ${issue.key} bob`);

    await picker.focus();
    await picker.click();
    await listOf(picker).getByRole("option", { exact: true, name: "alice" }).click();
    await expect(picker).toHaveAccessibleName(`Assignee of ${issue.key} alice`);
    await expect.poll(() => held.sent.length).toBe(1);
    const openedAt = Date.now();
    await navigateInApp(page, `/priorities/${item.id}`);
    await expect(page.getByRole("columnheader", { name: /^Assignee/ })).toBeVisible();
    await expect(page.locator(`tr[data-issue-row="${issue.key}"]`)).toBeVisible();
    await expect.poll(() => readAnsweredSince(reads, openedAt)).toBe(true);
    const movedAt = Date.now();
    await patchIssue(other.key, { status: "testing" });
    await expect.poll(() => readAnsweredSince(reads, movedAt)).toBe(true);
    await nextFrames(page);
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, openedAt);
    expectReadWhileHeld(reads, held, movedAt);

    expect(
      [...new Set(shownInTable.values.filter((value) => value !== "(none)"))],
      `every assignee the table's row showed: ${JSON.stringify(shownInTable.values)}`
    ).toEqual(["alice"]);
    expect(await getIssue(issue.key)).toMatchObject({ assignee: "alice" });
    await expect.poll(() => shownInTable.values.at(-1)).toBe("alice");
    await expect(page.locator(`tr[data-issue-row="${issue.key}"]`)).toContainText("alice");
  } finally {
    await context.close();
  }
});
// SLOW(>=2s): seeding eighteen issues, loading the project List and walking every Tab stop on it.
// If this test fails because it is brittle, delete it.
test("the issues table box makes no unnamed Tab stop @firefox", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  await Promise.all(
    Array.from({ length: 18 }, (_unused, index) =>
      createIssue({ project: "CORE", title: `Table scroll issue ${index + 1}` })
    )
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 720, width: 1280 });
    await page.goto("/projects/CORE/issues");
    const box = control(page, CONTROL.dataTable).and(page.getByTestId("issues-table-scroll"));
    await expect(box, "the issues table box is not drawn").toBeVisible();
    await expect(box.locator("tbody tr[data-issue-row]").first()).toBeVisible();
    await expect(
      box.locator("thead button").first(),
      "the issues table box holds no header control"
    ).toBeVisible();
    await expect(
      box.getByRole("checkbox").first(),
      "the issues table box holds no row checkbox"
    ).toBeVisible();
    await expectRunsPast(box, "the issues table box", { axis: "either" });

    const stops = await walkTabStops(page, { bound: 500 });
    expectNoUnnamedScrollStop({ "project issues table at 1280": stops });
  } finally {
    await context.close();
  }
});

const QUEUED_AUTHOR =
  "Dispatch list migration agent for headings, tables and the controls a reader presses on the project List";
const PLAIN_AUTHOR =
  "Dispatch table migration agent for the project List, its group headings and their counts";
const LEAST_CONTRAST = 3;

function headingWords(control: Element) {
  const box = control.getBoundingClientRect();
  const row = control.closest("tr")?.getBoundingClientRect();
  if (row === undefined) throw new Error("the heading stands in no row");
  const walker = document.createTreeWalker(control, NodeFilter.SHOW_TEXT);
  const range = document.createRange();
  const outside: string[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    range.selectNodeContents(node);
    const words = range.getBoundingClientRect();
    if (
      words.left < box.left - 0.5 ||
      words.right > Math.min(box.right, innerWidth) + 0.5 ||
      words.top < Math.max(box.top, row.top) - 0.5 ||
      words.bottom > Math.min(box.bottom, row.bottom) + 0.5
    ) {
      outside.push(node.textContent ?? "");
    }
  }
  const cut = [...control.querySelectorAll("span")]
    .filter((part) => part.scrollWidth > part.clientWidth)
    .map((part) => part.textContent ?? "");
  return { cut, height: Math.round(box.height), outside, text: control.textContent ?? "" };
}

function triangleContrast(control: Element): number {
  const pen = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
  const triangle = control.querySelector("svg");
  if (pen === null || triangle === null) throw new Error("no canvas, or no triangle to read");
  let paper: Element | null = control;
  while (paper !== null && getComputedStyle(paper).backgroundColor === "rgba(0, 0, 0, 0)") {
    paper = paper.parentElement;
  }
  if (paper === null) throw new Error("nothing is painted behind the heading");
  const light = (colour: string) => {
    if (!CSS.supports("color", colour)) throw new Error(`no colour: "${colour}"`);
    pen.fillStyle = colour;
    pen.fillRect(0, 0, 1, 1);
    const [red = 0, green = 0, blue = 0] = [...pen.getImageData(0, 0, 1, 1).data].map((value) => {
      const part = value / 255;
      return part <= 0.04045 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
  };
  const ink = light(getComputedStyle(triangle).color);
  const ground = light(getComputedStyle(paper).backgroundColor);
  return (Math.max(ink, ground) + 0.05) / (Math.min(ink, ground) + 0.05);
}

// SLOW(>=2s): thirty-one issues seeded, read at three widths, two groupings and both schemes.
test("a group heading shows every word of its name and its count, on more lines where one is too short, and its fold triangle stands out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const queued = await Promise.all(
    Array.from({ length: 28 }, (_unused, index) =>
      createIssue(
        { project: "CORE", title: `Queued ${index}` },
        writer("e2e-queued", QUEUED_AUTHOR)
      )
    )
  );
  await Promise.all(
    queued.map((issue) => patchIssue(issue.key, { labels: ["legion"], status: "todo" }))
  );
  await Promise.all(
    Array.from({ length: 3 }, (_unused, index) =>
      createIssue({ project: "CORE", title: `Plain ${index}` }, writer("e2e-plain", PLAIN_AUTHOR))
    )
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const headingOf = (name: string) =>
      page.locator("[data-list-group-toggle]").filter({ hasText: name });
    await page.goto("/projects/CORE/issues?group=author&nofilter=1&size=25&page=2");
    for (const width of [1920, 390, 360]) {
      await page.setViewportSize({ height: 844, width });
      for (const [name, count] of [
        [QUEUED_AUTHOR, "4 of 28 issues · next in queue #1"],
        [PLAIN_AUTHOR, "3 issues"],
      ] as const) {
        const read = await headingOf(name).evaluate(headingWords);
        const at = `at ${width} px: ${JSON.stringify(read)}`;
        expect(read.text, `the name and the count ${at}`).toContain(name);
        expect(read.text, `the name and the count ${at}`).toContain(count);
        expect(read.cut, `words cut short ${at}`).toEqual([]);
        expect(read.outside, `words outside the heading or its row ${at}`).toEqual([]);
        if (width === 1920) expect(read.height, `one line ${at}`).toBe(28);
        else expect(read.height, `more than one line ${at}`).toBeGreaterThan(28);
      }
    }

    await page.goto("/projects/CORE/issues?group=status&nofilter=1");
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await page.reload();
      await expect(headingOf("Todo")).toBeVisible();
      expect(
        await headingOf("Todo").evaluate(triangleContrast),
        `the triangle's contrast on its line in ${colorScheme}`
      ).toBeGreaterThanOrEqual(LEAST_CONTRAST);
    }
  } finally {
    await context.close();
  }
});

const ISSUE_HEADINGS = [
  "priority",
  "key",
  "title",
  "queue",
  "status",
  "epic",
  "assignee",
  "author",
  "labels",
  "claim",
  "asks",
  "created",
];
const HEADING_WIDTHS = [1280, 1279, 1024, 768, 767, 700, 390];
const HEADING_PHONE_WIDTH = 390;
const SORTED_NAME_LACKS: Readonly<Record<string, number>> = { backlog: 8 };
const TABLES_WITH_HEADINGS = [
  {
    columns: ["order", "title", "owner", "in-flight", "waiting", "backlog", "newest"],
    funnels: ["order", "title", "owner", "newest"],
    path: "/priorities",
    phone: { columns: ["order", "title"], funnels: ["title"] },
    row: "Heading row",
    sort: "p.sort",
  },
  {
    columns: ISSUE_HEADINGS,
    funnels: ISSUE_HEADINGS,
    path: "/projects/CORE/issues",
    phone: { columns: ["title"], funnels: ["title"] },
    row: "Heading issue",
    sort: "sort",
  },
];

function headingFaults(
  page: Page,
  asked: {
    readonly columns: readonly string[];
    readonly funnels: readonly string[];
    readonly lacks: Readonly<Record<string, number>>;
    readonly touch: boolean;
  }
): Promise<string[]> {
  return page.evaluate(({ columns, funnels, lacks, touch }) => {
    const faults: string[] = [];
    const middle = ({ left, right }: { left: number; right: number }) => (left + right) / 2;
    const show = (control: Element) => {
      const heading = control.closest("th");
      const box = control.closest('[data-testid$="table-scroll"]');
      if (heading === null || box === null) throw new Error("a heading outside a table's box");
      const free = { left: box.getBoundingClientRect().left, right: 0 };
      free.right = free.left + box.clientWidth;
      for (const other of heading.parentElement?.children ?? []) {
        const { left, right } = getComputedStyle(other);
        if (left !== "auto") free.left = Math.max(free.left, other.getBoundingClientRect().right);
        if (right !== "auto") free.right = Math.min(free.right, other.getBoundingClientRect().left);
      }
      if (getComputedStyle(heading).left === "auto")
        box.scrollLeft += middle(control.getBoundingClientRect()) - middle(free);
    };
    for (const column of columns) {
      const heading = document.querySelector(`th[data-column="${column}"]`);
      const sort = heading?.querySelector('button[title^="Sort"]');
      const words = [...(sort?.children ?? [])].find((part) => !/^[▲▼]?$/.test(part.textContent));
      if (!sort || !words) {
        faults.push(`${column}: no name to sort by`);
        continue;
      }
      const short = words.scrollWidth - words.clientWidth;
      if (short > (lacks[column] ?? 0)) faults.push(`${column}: its name lacks ${short} px`);
      const reach = (control: Element, points: readonly (readonly [number, number])[]) =>
        points.every(([x, y]) => control.contains(document.elementFromPoint(x, y)));
      const finger = (control: Element) => {
        const { height, left, right, top, width } = control.getBoundingClientRect();
        const [x, y] = [left + width / 2, top + height / 2];
        return reach(control, [
          [left + 1, y],
          [right - 1, y],
          [x - 21, y],
          [x + 21, y],
          [x, y - 21],
          [x, y + 21],
        ]);
      };
      show(sort);
      if (touch && !finger(sort)) faults.push(`${column}: a finger misses its sort button`);
      if (!funnels.includes(column)) continue;
      const funnel = heading?.querySelector('[aria-label^="Filter "]');
      const icon = funnel?.querySelector("svg");
      if (!funnel || !icon) {
        faults.push(`${column}: no funnel`);
        continue;
      }
      show(funnel);
      const { bottom, left, right, top } = icon.getBoundingClientRect();
      const corners = [left + 1, right - 1].flatMap((x) =>
        [top + 1, bottom - 1].map((y) => [x, y] as const)
      );
      if (!reach(funnel, corners)) faults.push(`${column}: its funnel is not whole`);
      if (touch && !finger(funnel)) faults.push(`${column}: a finger misses its funnel`);
    }
    return faults;
  }, asked);
}

for (const touch of [true, false]) {
  // SLOW(>=2s): four page loads, each read in seven widths.
  test(`${touch ? "by touch" : "with a mouse"}, from 390 to 1280 px, sorted or not, each heading of Priorities and of the issues table shows its whole name and its whole funnel${touch ? ", and a finger has 44 px of its own on each of its buttons" : ""}`, async ({
    browser,
  }) => {
    await createPriority({ owner: "alice", title: "Heading row" });
    await createProject({ key: "CORE", name: "Core" });
    await createIssue({ project: "CORE", title: "Heading issue" });
    const context = await asUser(browser, "alice", { hasTouch: touch });
    try {
      const page = await context.newPage();
      for (const { columns, funnels, path, phone, row, sort } of TABLES_WITH_HEADINGS)
        for (const by of [[], columns]) {
          await page.setViewportSize({ height: 844, width: 1280 });
          await page.goto(`${path}?${sort}=${by.join(",")}`);
          await expect(page.getByRole("link", { name: row }).first()).toBeVisible();
          await expect(page.locator("th[aria-sort]")).toHaveCount(by.length);
          for (const width of HEADING_WIDTHS) {
            await page.setViewportSize({ height: 844, width });
            await nextFrames(page);
            const faults = await headingFaults(page, {
              ...(width === HEADING_PHONE_WIDTH ? phone : { columns, funnels }),
              lacks: by.length === 0 ? {} : SORTED_NAME_LACKS,
              touch,
            });
            expect.soft(faults, `${path} at ${width} px, sorted by [${by.join(", ")}]`).toEqual([]);
          }
        }
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): an epic and its issue seeded through the server, in a second Chromium launched with no font, where text has no size, so its clicks are dispatched.
test("a group's fold arrow, Epic actions and the chosen row of a priority list draw their signs in a browser that has no font installed", async ({
  baseURL,
  browserName,
  channel,
  headless,
  launchOptions,
  playwright,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Drawn sign epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const child = await createIssue({ parent: epic.key, project: "CORE", title: "Drawn sign child" });
  await patchIssue(child.key, { priority: 3 });
  const launch = { baseURL, browserName, channel, headless, launchOptions, playwright };
  await withFontlessPage(launch, testInfo, { height: 900, width: 1440 }, async (page) => {
    await page.goto("/projects/CORE/issues?group=epic");
    const fold = page
      .locator("tr", { has: page.getByRole("link", { name: /Drawn sign epic/ }) })
      .locator("[data-list-group-toggle]");
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    const epicActions = await blankPlaces([
      ["the fold arrow of an open group", fold],
      [
        "Epic actions",
        page
          .locator("tr", { has: page.getByRole("link", { name: /Drawn sign epic/ }) })
          .getByRole("button", { name: /^Epic actions/ }),
      ],
    ]);
    await fold.dispatchEvent("click");
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    const folded = await blankPlaces([["the fold arrow of a folded group", fold]]);
    await page.goto("/projects/CORE");
    const priority = listTrigger(page, `Priority of ${child.key}`);
    await priority.dispatchEvent("click");
    await expect(priority).toHaveAttribute("aria-expanded", "true");
    const chosen = await blankPlaces([
      [
        "the chosen row of a priority list",
        listOf(priority).locator('[role="option"][aria-selected="true"] > span').first(),
      ],
    ]);
    expect(
      [...epicActions, ...folded, ...chosen],
      "the controls whose sign draws nothing without a system font"
    ).toEqual([]);
  });
});
