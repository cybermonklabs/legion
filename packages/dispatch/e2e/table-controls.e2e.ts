/** The shared search, sort and filter controls where proving them needs a server: seeded counts,
 *  writes, reloads, the keyboard, and the two pages a recording cannot answer - the Agents page,
 *  whose groups are a session's last-seen time against the clock, and the Delivery page, whose
 *  window is a range of dates. The rows that read only what a page draws over one fixed answer
 *  are in `table-controls.stub.e2e.ts`. The interaction rows added alongside these are in
 *  `table-controls-interactions.e2e.ts`.
 *
 *  @stack real the Agents page folds a session by its last_seen against the clock and the
 *  Delivery page reads a window of dates, both of which a recording freezes; the rest count
 *  seeded rows against each other - a filter's count beside each of its values, the number
 *  waiting on the reader, the pager's total - and write before they read: a column resize, a
 *  reorder and a visibility kept for the reader, a Board disclosure and an Artifacts narrowing
 *  read back after a reload, and Mark all read
 */

import type { APIResponse, Locator, Route } from "@playwright/test";
import { AGENT_LIST_REFILLING, REQUEST_DEADLINE_MS } from "../web/src/api/client";
import { CONTROL } from "../web/src/components/control-names";
import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
import * as theme from "../web/src/theme/classes";
import { textSecondaryOnSurface } from "../web/src/theme/shell-classes";
import {
  agentFilter,
  agentGroupToggle,
  agentRow,
  type FakeSession,
  getSentMessages,
  issueSearchIn,
  pickAgentFilter,
  plannerSession,
  reviewerSession,
  seedAgents,
  setInterests,
  setLiveSessions,
  shownAgentRows,
  toggleAgentGroup,
} from "./agents";
import {
  changeIssueStatus,
  claimIssue,
  createAgentMessage,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  createProjectDocument,
  editArtifact,
  getArtifact,
  getInbox,
  listIssueArtifacts,
  listMyReplies,
  mintAgentToken,
  patchIssue,
  putAgentState,
  putArchitectureSource,
  putProjectDefaultRepository,
  putStep,
  replyToMessageDelivery,
} from "./api";
import { openAskRecipients } from "./ask-card";
import { recordClipboard } from "./clipboard";
import {
  seedDeliveryFixture,
  seedSessionGroupsFixture,
  TIMELINE_FIXTURE_QUERY,
} from "./delivery-seed";
import { seedDismissedThreads } from "./dismissed-seed";
import { documentEditor, placeCaret } from "./editor";
import {
  setCredentialGrants,
  setLauncherCredentials,
  setPendingCredentialRequests,
  setSignIns,
} from "./fake-broker-helpers";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  barAction,
  control,
  controlRow,
  displayChoice,
  filterPicker,
  listOf,
  listTrigger,
  openDisplayMenu,
  openFilterPanel,
  pickFilterOption,
  pickFromList,
  shutDisplayMenu,
} from "./filters";
import { focusHolder } from "./focus";
import { nextFrames, settledScrollTop } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import {
  assigneeFilter,
  assigneeOptions,
  closeAssigneeFilter,
  doneControl,
  inboxSearchBox,
  pickAssignee,
  pressDone,
} from "./inbox-filter";
import {
  askCard,
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  readingViewOf,
} from "./inbox-pane";
import { holdReadMarks, seedAgentThread, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import {
  bandHeadings,
  bandLabel,
  countsOf,
  drawnIds,
  lastActivity,
  seedEveryField,
  sortedIds,
  type ViewRow,
  valueLabel,
  valuesOf,
} from "./inbox-view";
import { openIssueDetails } from "./issue-details";
import { modKey } from "./keyboard-palette";
import { seedLegionDaemon } from "./legion-seed";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { searchable } from "./search";
import { sessionIds } from "./session-ids";
import { expandedState, settledState, settledValue } from "./settled";
import {
  barChips,
  closeControlPanel,
  drawnControlNames,
  expectBarDesign,
  expectNoGrowth,
  expectOneBarOn,
  expectPhoneInboxBar,
  expectPhoneInboxOneRow,
  INBOX_TOP,
  isPhoneProject,
  MORE_CHIPS,
  openIssuesTab,
  openSurface,
  pickInboxField,
  REAL_STACK_SURFACES,
  REMOVE_CHIP,
  resetScroll,
  SURFACE_CONTROLS,
  SURFACE_SESSION,
  seedPhoneBar,
  seedSurfaces,
  topOf,
  widthsOf,
} from "./table-controls";
import {
  chipNames,
  DELIVERY_WINDOW,
  focusedRowOf,
  focusOutcome,
  focusPlace,
  seedRealStackSurfaces,
  WHEEL_STILL_FRAMES,
} from "./table-controls-real";
import { expect, type Page, test } from "./test";
import { watchApiRequests } from "./traffic";
import { assertPageFits } from "./unclipped";

// SLOW(>=2s): two pages at each of this project's widths over two seeded fixtures, each read with
test("k-one-row: the Agents page and the Delivery page each draw one bar of one line above their list, its search box first and its placeholder whole, and nothing else between the title and the first row @phone", async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000);
  const scene = await seedRealStackSurfaces();
  const phone = isPhoneProject(testInfo);
  for (const size of widthsOf(page, testInfo)) {
    if (!phone) await page.setViewportSize(size);
    for (const name of REAL_STACK_SURFACES) await expectOneBarOn(page, name, scene, size, phone);
  }
});

// SLOW(>=2s): a list longer than two screens, then a question opened, marked and focused.
test("k-one-row: on a phone one 44px bar leads to one 44px reading strip, replaced while a row is marked @phone @phone-only", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await expectPhoneInboxOneRow(page, await seedPhoneBar(26), true);

  await setPendingCredentialRequests([
    {
      approver: "alice",
      dispatch_scopes: null,
      identifiers: ["ANTHROPIC_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-phone-table-controls",
      requested_at: "2026-09-27T00:00:00Z",
      session: { enrollment: null, request: null },
    },
  ]);
  await page.goto("/?group=none&section=needs-you");
  const credentials = page.getByRole("region", { name: "Credential requests" });
  await expect(credentials.getByRole("listitem")).toHaveCount(1);
  const first = inboxList(page).locator("[data-inbox-row]").first();
  await expect(first).toBeVisible();
  const before = await topOf(first);
  await first.getByRole("checkbox").check();
  await expect(page.getByRole("toolbar", { name: "Selected rows" })).toContainText("1 selected");
  await expect
    .soft(credentials, "marking must leave the credential requests visible")
    .toBeVisible();
  expect(
    Math.abs((await topOf(first)) - before),
    "marking must not move the first row"
  ).toBeLessThanOrEqual(1);
});

// SLOW(>=2s): asks and an unread thread seeded, then the list's New message and Options read.
test("k-bar: the phone Inbox puts its switch, Filter, View and Mark all read in Options, whose badge counts the narrowings @phone @phone-only", async ({
  page,
}) => {
  await expectPhoneInboxBar(page, await seedPhoneBar(4));
});

// SLOW(>=2s): two pages over two seeded fixtures, each read at rest and under one, three or six
test("k-bar: the Agents page and the Delivery page draw the search box, Filter and the chips and no other control, quiet at rest, with Filter's count, its chips and its panel's list @phone", async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000);
  const scene = await seedRealStackSurfaces();
  const phone = isPhoneProject(testInfo);
  for (const size of widthsOf(page, testInfo)) {
    if (!phone) await page.setViewportSize(size);
    for (const name of REAL_STACK_SURFACES) await expectBarDesign(page, name, scene, size, phone);
  }
});

// SLOW(>=2s): the same two pages, each narrowed, opened and - on the Agents page - selected at
test("k-no-growth: no narrowing, panel or selection on the Agents page or the Delivery page moves the first row, in the layout its bar's width gives @phone", async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000);
  const scene = await seedRealStackSurfaces();
  const phone = isPhoneProject(testInfo);
  for (const size of widthsOf(page, testInfo)) {
    if (!phone) await page.setViewportSize(size);
    for (const name of REAL_STACK_SURFACES) await expectNoGrowth(page, name, scene, size, phone);
  }
});

test("the Agents page and the Delivery page draw every shared control their design gives them, and no other", async ({
  page,
}) => {
  const scene = await seedRealStackSurfaces();
  await page.setViewportSize({ height: 900, width: 1440 });
  for (const name of REAL_STACK_SURFACES) {
    const surface = await openSurface(page, name, scene);
    await surface.narrow();
    const expected = [...SURFACE_CONTROLS[name]].sort();
    for (const wanted of expected) {
      await expect(control(surface.root, wanted), `${name} draws no ${wanted}`).not.toHaveCount(0);
    }
    const drawn = await drawnControlNames(surface.root);
    const unexpected = drawn.filter((value) => !(expected as string[]).includes(value)).sort();
    expect(
      unexpected,
      `${name} draws ${unexpected.join(", ")}, which the design does not give it`
    ).toEqual([]);
  }
});

async function seedInboxHeight(count: number): Promise<void> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < count; index++) {
    if (index % 6 === 4) {
      await seedAgentThread({ body: `Is mirror ${index} warm?`, replies: ["Warming it."] });
      continue;
    }
    const issue = await createIssue({
      priority: 0,
      project: "CORE",
      title: `Height check ${index}`,
    });
    if (index % 6 === 5) {
      await seedCommentThread(issue.key, "When is the rollout?", "Tomorrow.");
    } else {
      await createAsk(
        issue.key,
        { question: `Ready for item ${index}?`, urgency: "blocking" },
        SURFACE_SESSION
      );
    }
  }
}

// SLOW(>=2s): twenty-four seeded asks and threads, read at two widths through five states each.
test("k-inbox-height: the Inbox's first item starts within 203 px of the window at 1440x900 and 1280x800, whatever is narrowed, open or selected", async ({
  page,
}) => {
  const count = 24;
  await seedInboxHeight(count);
  const rows = page.locator("[data-inbox-row]");
  const firstRow = rows.first();
  const main = page.getByTestId("main-content");
  for (const size of [
    { height: 900, width: 1440 },
    { height: 800, width: 1280 },
  ]) {
    await page.setViewportSize(size);
    const at = `${size.width}x${size.height}`;
    const within = async (state: string) => {
      await resetScroll(page, firstRow);
      const top = await topOf(firstRow);
      expect(top, `${at}: ${state}, the first item starts ${top}px down`).toBeLessThanOrEqual(
        INBOX_TOP
      );
    };
    await page.goto("/");
    await expect(firstRow).toBeVisible();
    await expect(rows).toHaveCount(count);
    const drawn = await rows.evaluateAll((nodes) =>
      nodes.map((node) => ({
        id: node.getAttribute("data-inbox-row") ?? "",
        kind: node.querySelector("[data-inbox-kind]")?.getAttribute("data-inbox-kind") ?? null,
      }))
    );
    expect(
      drawn.filter(({ kind }) => kind === null).map(({ id }) => id),
      `${at}: the Inbox rows drawn with no kind mark`
    ).toEqual([]);
    const kinds = [...new Set(drawn.flatMap(({ kind }) => kind ?? []))].sort();
    expect(
      kinds.length,
      `${at}: the Inbox draws its ${count} items in ${kinds.length} kinds (${kinds.join(", ")}), want three at least`
    ).toBeGreaterThanOrEqual(3);
    await resetScroll(page, firstRow);
    const lastBottom = await rows.last().evaluate((node) => node.getBoundingClientRect().bottom);
    expect(lastBottom, `${at}: the Inbox list is not longer than the window`).toBeGreaterThan(
      size.height
    );
    await within("with no narrowing on");

    await openFilterPanel(page, main);
    await within("with the filter panel open");
    await closeControlPanel(main);

    await openDisplayMenu(page, "View", main);
    await within("with the display menu open");
    await page.keyboard.press("Escape");

    await page.goto("/?priority=P0&urgency=blocking&type=question");
    await expect(firstRow).toBeVisible();
    await expect(control(controlRow(main), CONTROL.panelTrigger)).toHaveAccessibleName(
      "Filter · 3"
    );
    await within("with three narrowings on");

    await page.goto("/");
    await firstRow.getByRole("checkbox").first().click();
    await expect(control(main, CONTROL.selectionBar)).toBeVisible();
    await within("with one row selected");
  }
});

// SLOW(>=2s): three pages' own controls, each pressed from the keyboard at two widths.
test("the Agents page, the Delivery page and the project List keep the keyboard focus when a press takes its own control away, at 1440 and 390", async ({
  page,
}) => {
  await seedAgents();
  await setLiveSessions([plannerSession, reviewerSession]);
  await seedDeliveryFixture();
  const first = await createIssue({ project: "CORE", title: "Preserve the caller identity" });
  const second = await createIssue({ project: "CORE", title: "Document release verification" });
  const adopted = await createIssue({ project: "CORE", title: "Adopt the interrupted member" });
  const epic = await createIssue({ project: "CORE", title: "The interrupted action's epic" });
  await createIssue({ project: "CORE", title: "Recover one created epic" });
  const main = page.getByTestId("main-content");
  const lost: string[] = [];
  const after = async (where: string, press: string) => {
    await expect
      .poll(async () => (await focusOutcome(page)).lost, { timeout: 2_000 })
      .toBe(false)
      .catch(() => undefined);
    // The poll above waited up to two seconds for the focus to land, so this is where it settled.
    const outcome = await focusOutcome(page);
    if (outcome.lost) lost.push(`${where}: after ${press} the focus is on ${outcome.label}`);
    else if (!outcome.inView) {
      lost.push(`${where}: after ${press} the focused "${outcome.label}" is out of view`);
    }
  };
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const at = `${size.width}x${size.height}`;

    await page.goto("/agents");
    await main
      .getByRole("checkbox", { name: /^Select .* for broadcast$/ })
      .first()
      .check();
    const clear = main.getByRole("button", { exact: true, name: "Clear selection" });
    await clear.focus();
    await page.keyboard.press("Enter");
    await expect(clear).toHaveCount(0);
    await after(`Agents page at ${at}`, "Enter on Clear selection");

    await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list`);
    const windowList = listTrigger(main, "Window");
    await windowList.focus();
    await page.keyboard.press("ArrowUp");
    await page.keyboard.press("ArrowUp");
    await page.keyboard.press("Enter");
    await expect(page).not.toHaveURL(/from=2024-06-01/);
    await after(`Delivery page at ${at}`, "Enter on the Window list's last preset");

    await page.goto(
      `/delivery?${DELIVERY_WINDOW}&mode=list&ws=2024-06-01T06%3A00%3A00Z&we=2024-06-01T18%3A00%3A00Z`
    );
    const brush = main.getByRole("button", { exact: true, name: "clear brush window" });
    await brush.focus();
    await page.keyboard.press("Enter");
    await expect(brush).toHaveCount(0);
    await after(`Delivery page at ${at}`, "Enter on clear brush window");

    const tableRecord = "dispatch.project-table.CORE";
    const interruptedNotice = async (id: string) => {
      await page.goto("/projects/CORE/issues");
      await page.evaluate(
        ({ action, key }) => {
          localStorage.setItem(
            key,
            JSON.stringify({ action: { ...action, startedAt: Date.now() } })
          );
        },
        {
          action: {
            id,
            keys: [adopted.key],
            kind: "newEpic",
            project: "CORE",
            target: epic.key,
            writes: {},
          },
          key: tableRecord,
        }
      );
      await page.reload();
      const notice = page.getByRole("region", { name: "Interrupted table action" });
      await expect(notice).toHaveCount(1);
      return notice;
    };
    for (const press of ["Dismiss", "Finish"]) {
      const notice = await interruptedNotice(`interrupted-${press}-${at}`);
      await notice.getByRole("button", { exact: true, name: press }).focus();
      await page.keyboard.press("Enter");
      await expect(notice).toHaveCount(0);
      await after(`project List at ${at}`, `Enter on the interrupted action's ${press}`);
      await expect
        .poll(
          () =>
            page.evaluate((key) => {
              const record: unknown = JSON.parse(localStorage.getItem(key) ?? "{}");
              return typeof record === "object" && record !== null && "action" in record
                ? (record.action ?? null)
                : null;
            }, tableRecord),
          { message: `project List at ${at}: the interrupted action's ${press} never ended` }
        )
        .toBeNull();
    }

    for (const press of ["Cancel new epic", "Create anyway"]) {
      await page.goto("/projects/CORE/issues");
      await main.getByRole("checkbox", { exact: true, name: `Select ${first.key}` }).check();
      await main.getByRole("checkbox", { exact: true, name: `Select ${second.key}` }).check();
      await page.getByRole("button", { exact: true, name: "New epic from these" }).click();
      await page
        .getByRole("dialog", { name: "Name the new epic" })
        .getByRole("textbox", { name: "Name" })
        .fill("Recover one created epic");
      await page.getByRole("button", { exact: true, name: "Create epic" }).click();
      const button = main.getByRole("button", { exact: true, name: press });
      await expect(button, `project List at ${at}: no possible-duplicate notice`).toHaveCount(1);
      await button.focus();
      await page.keyboard.press("Enter");
      await expect(button).toHaveCount(0);
      await after(`project List at ${at}`, `Enter on ${press}`);
    }
  }
  expect(lost, lost.join("; ")).toEqual([]);
});

const LIST_COLUMN_FILTERS: Record<string, "picks" | "text"> = {
  Assignee: "picks",
  "Claimed by": "picks",
  Created: "picks",
  "Created by": "picks",
  Epic: "picks",
  Key: "text",
  Labels: "picks",
  "Open asks": "picks",
  Priority: "picks",
  Queue: "picks",
  Status: "picks",
  Title: "text",
};

const DELIVERY_COLUMN_FILTERS: Record<string, "picks" | "text"> = {
  Author: "picks",
  Deployed: "picks",
  Issue: "picks",
  "Parent agent": "picks",
  Rework: "picks",
};

async function readColumnFilters(
  page: Page,
  table: string,
  expected: Record<string, "picks" | "text">
): Promise<void> {
  const headers = page.getByRole("columnheader");
  // Each caller waited for the table's first row, so its header row is drawn, and the assertion
  // below fails a read that missed a filter.
  const named = await headers.evaluateAll((cells) =>
    cells.map((cell) => ({
      control: cell.querySelector('[data-control="column-filter"]') !== null,
      name: (cell.querySelector("button")?.textContent ?? cell.textContent ?? "")
        .replace(/[▲▼]/g, "")
        .trim(),
      right: cell.getBoundingClientRect().right,
      filterRight: cell.querySelector('[data-control="column-filter"]')?.getBoundingClientRect()
        .right,
    }))
  );
  const carrying = named.filter((cell) => cell.control).map((cell) => cell.name);
  expect(
    [...carrying].sort(),
    `${table}: the headers carrying a filter are ${carrying.join(", ")}`
  ).toEqual(Object.keys(expected).sort());

  for (const cell of named) {
    if (!cell.control) continue;
    expect(
      (cell.filterRight ?? 0) - cell.right,
      `${table}: the ${cell.name} filter is not at the right end of its own header`
    ).toBeGreaterThanOrEqual(-24);
    expect((cell.filterRight ?? 0) - cell.right).toBeLessThanOrEqual(1);
  }

  for (const [name, kind] of Object.entries(expected)) {
    const trigger = page.getByRole("button", {
      name: new RegExp(`^Filter ${name}(: \\d+ picked)?$`),
    });
    await expect(trigger, `${table}: no filter control on ${name}`).toHaveCount(1);
    await expect(async () => {
      if ((await trigger.getAttribute("aria-expanded")) !== "true") await trigger.click();
      expect(await trigger.getAttribute("aria-expanded")).toBe("true");
    }).toPass({ timeout: 10_000 });
    await expect(
      page.locator('[role="listbox"], [role="dialog"]'),
      `${table}: pressing the ${name} filter opened more than one panel`
    ).toHaveCount(1);
    if (kind === "text") {
      await expect(
        page.getByRole("dialog").getByRole("textbox", { name: `Filter ${name}` }),
        `${table}: the ${name} panel holds no text box`
      ).toHaveCount(1);
    } else {
      await expect(
        page.getByRole("combobox", { exact: true, name: `Search ${name}` }),
        `${table}: the ${name} panel holds no text box over its own options`
      ).toHaveCount(1);
    }
    await trigger.click();
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
  }

  const stray = await page.evaluate(() =>
    [...document.querySelectorAll('[data-control="column-filter"]')]
      .filter((element) => element.closest("th") === null)
      .map((element) => element.getAttribute("aria-label") ?? "")
  );
  expect(stray, `${table}: ${stray.join(", ")} is drawn outside a column header`).toEqual([]);
}

// SLOW(>=2s): two tables, every narrowable column of each opened and read.
test("every column that narrows does it from its own header, and no page draws a filter field under one", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1600 });
  const scene = await seedSurfaces();
  const list = await openSurface(page, "project List", scene);
  await expect(list.firstRow).toBeVisible();
  await readColumnFilters(page, "the project List", LIST_COLUMN_FILTERS);

  const status = page.getByRole("button", { name: /^Filter Status(: \d+ picked)?$/ });
  await status.click();
  const options = page.getByRole("listbox", { name: "Status options" }).getByRole("option");
  const before = await options.count();
  await page.getByRole("combobox", { exact: true, name: "Search Status" }).fill("tod");
  await expect(options).toHaveCount(1);
  expect(before, "the Status filter offered only the one option before any text").toBeGreaterThan(
    1
  );
  await expect(options.first()).toHaveAccessibleName(/^Todo/);
  await status.click();

  await seedDeliveryFixture();
  const delivery = await openSurface(page, "Delivery page", {
    ...scene,
    deliveryQuery: DELIVERY_WINDOW,
  });
  await expect(delivery.firstRow).toBeVisible();
  await readColumnFilters(page, "the Delivery list", DELIVERY_COLUMN_FILTERS);
});

// SLOW(>=2s): eleven seeded rows read through each of the Inbox's own parameters.
test("each page's own parameters open the rows they name", async ({ page }) => {
  const { rows } = await seedEveryField();
  const at = await lastActivity();
  const idsWhere = (match: (row: (typeof rows)[number]) => boolean) =>
    rows.filter(match).map((row) => row.id);
  const expectRows = async (address: string, expected: readonly string[], why: string) => {
    await page.goto(address);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(expected.length);
    expect([...(await drawnIds(page))].sort(), why).toEqual([...expected].sort());
  };

  await expectRows(
    "/?assignee=everyone&type=question",
    idsWhere((row) => row.type === "question"),
    "?type= lists the questions"
  );
  await expectRows(
    "/?assignee=everyone&priority=P0",
    idsWhere((row) => row.priority === "P0"),
    "?priority= lists the P0 rows"
  );
  await expectRows(
    "/?assignee=everyone&urgency=blocking",
    idsWhere((row) => row.urgency === "blocking"),
    "?urgency= lists the blocking rows"
  );
  await expectRows(
    "/?assignee=everyone&project=MIRROR",
    idsWhere((row) => row.project === "MIRROR"),
    "?project= lists the Mirror rows"
  );
  await expectRows(
    "/?assignee=bob",
    idsWhere((row) => row.assignee === "bob"),
    "?assignee= lists one person's rows"
  );
  await expectRows(
    "/?assignee=everyone&q=Lease handover",
    idsWhere((row) => row.id === rows[2]?.id),
    "?q= lists the one row whose question holds those words"
  );
  await page.goto("/?assignee=everyone&show=done");
  await expect(doneControl(page), "?show=done does not press the Done control").toHaveAttribute(
    "aria-pressed",
    "true"
  );
  await expect(page.locator("[data-inbox-row]")).toHaveCount(0);
  await page.goto("/?assignee=everyone&sort=priority&group=none");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows.length);
  expect(await drawnIds(page), "?sort=priority orders by priority").toEqual(
    sortedIds(rows, "priority", at)
  );
  await page.goto("/?assignee=everyone&group=type");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows.length);
  expect(await bandHeadings(page), "?group=type bands by type").toEqual(
    valuesOf(rows, "type").map((value) => {
      const plural = {
        agent: "Agent messages",
        approval: "Approvals",
        comment: "Comments",
        decision: "Decisions",
        message: "Messages",
        question: "Questions",
      }[value];
      return `${plural} (${rows.filter((row) => row.type === value).length})`;
    })
  );
  await page.goto("/?section=needs-you");
  await expect(
    page.locator("[data-inbox-row]").first(),
    "?section=needs-you lists the asks waiting on the reader"
  ).toBeVisible();
  const waiting = await drawnIds(page);
  expect(
    waiting,
    "?section=needs-you drops the one question handed back to its agent"
  ).not.toContain(rows[2]?.id);
  expect(waiting.length, "?section=needs-you lists the asks waiting on the reader").toBeGreaterThan(
    0
  );
  await page.goto(`/?assignee=everyone&agent=${encodeURIComponent("e2e-inbox-view")}`);
  await expect(page.locator("[data-inbox-row]")).toHaveCount(0);
});

test("the project List, the Board and the Agents page open the rows their parameters name", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1600 });
  await seedSurfaces();
  const listed = async (address: string): Promise<string[]> => {
    await page.goto(address);
    await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
    return page
      .locator("[data-issue-row]")
      .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-issue-row") ?? ""));
  };
  const every = ["CORE-1", "CORE-2", "CORE-3", "CORE-4", "CORE-5", "CORE-6"];
  expect(await listed("/projects/CORE/issues?sort=-key"), "?sort= orders by a column").toEqual(
    [...every].reverse()
  );
  expect(await listed("/projects/CORE/issues?q=Rollout"), "?q= searches the rows").toEqual([
    "CORE-1",
    "CORE-2",
  ]);
  expect(await listed("/projects/CORE/issues?label=frontend"), "?label= picks a label").toEqual([
    "CORE-1",
    "CORE-3",
    "CORE-5",
  ]);
  expect(await listed("/projects/CORE/issues?status=todo"), "?status= picks a status").toEqual(
    every
  );
  expect(
    await listed("/projects/CORE/issues?f.assignee=alice"),
    "?f.<column>= picks another column's value"
  ).toEqual(every);
  expect(await listed("/projects/CORE/issues?needs-you=1"), "?needs-you=1 keeps the asked").toEqual(
    every
  );
  expect(await listed("/projects/CORE/issues?unread=1"), "?unread=1 keeps the unread").toEqual(
    every
  );
  expect(
    await listed("/projects/CORE/issues?unclaimed=1"),
    "?unclaimed=1 keeps the unclaimed"
  ).toEqual(every);
  expect(
    await listed("/projects/CORE/issues?nofilter=1&size=10&page=1"),
    "?nofilter=, ?size= and ?page= page the whole list"
  ).toEqual(every);
  await page.goto("/projects/CORE/issues?group=status");
  await expect(
    page
      .getByRole("table", { name: "Project issues table" })
      .getByRole("row")
      .filter({ has: page.getByRole("button", { exact: true, name: "Collapse Todo, 6 issues" }) }),
    "?group= bands the table"
  ).toBeVisible();

  const carded = async (address: string): Promise<string[]> => {
    await page.goto(address);
    await expect(page.getByRole("region", { name: "Project board" })).toBeVisible();
    return page
      .locator("[data-board-card]")
      .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-board-card") ?? ""));
  };
  await openIssuesTab(page, "CORE", "Board");
  expect(await carded("/projects/CORE/issues?label=backend"), "the Board's ?label=").toEqual([
    "CORE-2",
    "CORE-4",
    "CORE-6",
  ]);
  expect(await carded("/projects/CORE/issues?q=Ledger"), "the Board's ?q=").toEqual(["CORE-3"]);
  expect(await carded("/projects/CORE/issues?needs-you=1"), "the Board's ?needs-you=").toEqual(
    every
  );
  expect(await carded("/projects/CORE/issues?unread=1"), "the Board's ?unread=").toEqual(every);
  expect(await carded("/projects/CORE/issues?unclaimed=1"), "the Board's ?unclaimed=").toEqual(
    every
  );

  await setLiveSessions([plannerSession, reviewerSession]);
  await page.goto("/agents?q=Reviewer");
  await expect(page.locator(`[data-agent-row="${sessionIds.reviewer}"]`)).toBeVisible();
  await expect(page.locator(`[data-agent-row="${sessionIds.planner}"]`)).toHaveCount(0);
  await page.goto("/agents?machine=box-1");
  await expect(page.locator(`[data-agent-row="${sessionIds.reviewer}"]`)).toBeVisible();
  await expect(page.locator(`[data-agent-row="${sessionIds.planner}"]`)).toBeVisible();
  await page.goto("/agents?machine=nowhere");
  await expect(page.locator("[data-agent-row]")).toHaveCount(0);
});

test("the Delivery page's facet parameters open the pull requests they name", async ({ page }) => {
  await page.setViewportSize({ height: 900, width: 1600 });
  await seedDeliveryFixture();
  const listed = async (query: string): Promise<string[]> => {
    await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list&${query}`);
    await expect(page.getByRole("heading", { level: 1, name: "Delivery timeline" })).toBeVisible();
    await expect(page.locator("table")).not.toHaveCount(0);
    return page
      .locator("[data-pr-row]")
      .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-pr-row") ?? ""));
  };
  const both = ["acme/widgets#2", "acme/widgets#1"];
  expect(await listed("repo=acme%2Fwidgets"), "?repo=").toEqual(both);
  expect(await listed("author=octocat"), "?author=").toEqual(both);
  expect(await listed("issue=ACME-1"), "?issue=").toEqual(["acme/widgets#1"]);
  expect(await listed("rework=rework"), "?rework=").toEqual(["acme/widgets#2"]);
  expect(await listed("deployed=deployed"), "?deployed=").toEqual(["acme/widgets#1"]);
  expect(await listed("parentAgent=__no_session__"), "?parentAgent=").toEqual(both);
  expect(await listed("session=__no_session__"), "?session=").toEqual([]);
  expect(await listed("priority=0"), "?priority=").toEqual(["acme/widgets#1"]);
  const knownChips = await chipNames(page.locator("main"));
  expect(knownChips, "?priority=: the known value's chip").not.toEqual([]);
  expect(await listed("priority=P9&priority=0"), "?priority= beside an unknown value").toEqual([
    "acme/widgets#1",
  ]);
  expect(
    await chipNames(page.locator("main")),
    "?priority= beside an unknown value: the control row's chips"
  ).toEqual(["Remove Priority: P9 filter", ...knownChips]);
  for (const [query, chip] of [
    ["priority=P9", "Remove Priority: P9 filter"],
    ["rework=constructor", "Remove Rework: constructor filter"],
    ["deployed=bogus", "Remove Deployed: bogus filter"],
  ] as const) {
    await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list&${query}`);
    await expect(page.getByText("0 PRs in current filter/window"), `?${query} alone`).toBeVisible();
    await expect(page.locator("[data-pr-row]"), `?${query} alone`).toHaveCount(0);
    expect(await chipNames(page.locator("main")), `?${query} alone: its chip`).toEqual([chip]);
  }
  expect(await listed("component=__no_component__"), "?component=").toEqual(["acme/widgets#1"]);
  await page.goto(`/delivery?window=7d&mode=list`);
  await expect(page.getByRole("heading", { level: 1, name: "Delivery timeline" })).toBeVisible();
  await expect(page.locator("[data-pr-row]")).toHaveCount(0);
  await page.goto(`/delivery?${DELIVERY_WINDOW}`);
  await expect(page.getByRole("heading", { level: 1, name: "Delivery timeline" })).toBeVisible();
  await expect(page.locator("[data-pr-row]")).toHaveCount(0);
});

// SLOW(>=2s): four parameters, each set, read in the address and found again after a reload.
test("the four parameters this change adds ride in the address and survive a reload, and the drawer writes none", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await seedAgents();
  const scene = await seedSurfaces();
  await seedDeliveryFixture();

  await page.goto("/agents");
  await expect(page).not.toHaveURL(/[?&]group=/);
  await expect(page).not.toHaveURL(/[?&]role=/);
  const agents = page.getByTestId("main-content");
  await openFilterPanel(page, agents);
  for (const [name, option] of [
    ["group", "Needs you"],
    ["role", "planner"],
  ] as const) {
    const trigger = page.getByRole("button", { name: `Filter by ${name}` });
    if ((await expandedState(`the ${name} filter`, trigger)) === "shut") await trigger.click();
    await page.getByRole("option", { exact: true, name: option }).click();
    await trigger.click();
  }
  await closeControlPanel(agents);
  await expect(page).toHaveURL(/[?&]group=/);
  await expect(page).toHaveURL(/[?&]role=planner/);
  const agentsAddress = new URL(page.url()).search;
  await page.reload();
  expect(new URL(page.url()).search, "the Agents page's narrowing is gone after a reload").toBe(
    agentsAddress
  );
  await expect(control(controlRow(agents), CONTROL.chip)).not.toHaveCount(0);

  await page.goto(`/issues/${scene.issue}/artifacts`);
  await expect(page).not.toHaveURL(/[?&]q=/);
  const tab = page.getByTestId("main-content");
  await control(controlRow(tab), CONTROL.searchBox).fill("plan");
  await expect(page).toHaveURL(/[?&]q=plan/);
  await page.reload();
  await expect(page, "the Artifacts tab's narrowing is gone after a reload").toHaveURL(
    /[?&]q=plan/
  );
  await expect(control(controlRow(tab), CONTROL.searchBox)).toHaveValue("plan");
  await expect(page.locator('[data-testid^="artifact-"]')).toHaveCount(1);

  await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list`);
  await expect(page.locator("[data-pr-row]").first()).toBeVisible();
  await expect(page).not.toHaveURL(/[?&]sort=/);
  await page.getByRole("button", { exact: true, name: "Author" }).click();
  await expect(page).toHaveURL(/[?&]sort=author/);
  await page.reload();
  await expect(page, "the Delivery page's sort is gone after a reload").toHaveURL(
    /[?&]sort=author/
  );

  await openIssuesTab(page, scene.project, "List");
  await expect(page.locator("[data-issue-row]").first()).toBeVisible();
  const before = page.url();
  await peekTrigger(page).click();
  const peek = drawer(page);
  await expect(peek.locator("[data-inbox-row]").first()).toBeVisible();
  await pickInboxField(page, "type", /^Question,/, peek);
  const peekBar = controlRow(peek);
  await expect(control(peekBar, CONTROL.panelTrigger)).toHaveAccessibleName("Filter · 1");
  await expect(control(peekBar, CONTROL.chip), "a chip stands in the drawer's line").toHaveCount(0);
  await expect(
    (await openFilterPanel(page, peek)).getByRole("button", { name: REMOVE_CHIP }),
    "the drawer's Filter panel does not list its narrowing"
  ).toHaveCount(1);
  await closeControlPanel(peek);
  expect(page.url(), "the drawer wrote its narrowing into the page's address").toBe(before);
});

async function walkRowRange(
  page: Page,
  rowOf: (id: string) => Locator,
  order: readonly string[],
  marks: Locator
): Promise<void> {
  const first = rowOf(order[0] ?? "");
  await first.focus();
  await page.keyboard.press("x");
  await expect(marks, "the x key").toContainText("1 selected");
  await page.keyboard.press("Shift+J");
  await expect(rowOf(order[1] ?? ""), "the Shift+J key").toBeFocused();
  await expect(marks, "the Shift+J key").toContainText("2 selected");
  await page.keyboard.press("Shift+K");
  await expect(first, "the Shift+K key").toBeFocused();
  await page.keyboard.press("j");
  await page.keyboard.press("j");
  await expect(rowOf(order[2] ?? "")).toBeFocused();
  await page.keyboard.press("Shift+X");
  await expect(marks, "the Shift+X key").toContainText("3 selected");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await expect(marks, "the Escape key that clears the marks").toHaveCount(0);
}

async function barChip(
  page: Page,
  row: Locator,
  pick: (chips: Locator) => Locator
): Promise<Locator> {
  const { line, more } = barChips(row);
  const inLine = pick(line);
  if (
    (await settledState("the chip", [
      ["line", inLine],
      ["more", more],
    ])) === "line"
  ) {
    return inLine;
  }
  await more.click();
  return pick(
    page.getByRole("dialog", { name: MORE_CHIPS }).getByRole("button", { name: REMOVE_CHIP })
  );
}

const INBOX_FIELD_OPTIONS = {
  assignee: ["unassigned", "alice", "bob", "carol"],
  priority: ["P0", "P1", "P2", "P3", "none"],
  project: ["CORE", "MIRROR", "none"],
  type: ["question", "decision", "approval", "comment", "message", "agent"],
  urgency: ["blocking", "high", "med", "low", "none"],
} as const;

async function expectInboxFacetCounts(
  page: Page,
  main: Locator,
  applied: keyof typeof INBOX_FIELD_OPTIONS,
  narrowed: readonly ViewRow[]
): Promise<void> {
  const panel = await openFilterPanel(page, main);
  for (const field of Object.keys(INBOX_FIELD_OPTIONS) as (keyof typeof INBOX_FIELD_OPTIONS)[]) {
    if (field === applied) continue;
    const trigger = panel.getByRole("button", { name: `Filter by ${field}` });
    await trigger.click();
    const label = field[0]?.toUpperCase() + field.slice(1);
    const options = page.getByRole("listbox", { name: `${label} options` }).getByRole("option");
    const counts = countsOf(narrowed, field);
    for (const value of INBOX_FIELD_OPTIONS[field]) {
      const name = value === "unassigned" ? "Unassigned" : valueLabel(field, value);
      const detail = field === "assignee" && value === "alice" ? "you, " : "";
      await expect(
        options.filter({ has: page.getByText(name, { exact: true }) }),
        `with ${applied} narrowed: ${label} option ${name} has the wrong row count`
      ).toHaveAccessibleName(`${name}, ${detail}${counts.get(value) ?? 0} rows`);
    }
    await expect(options, `with ${applied} narrowed: all ${label} options`).toHaveCount(
      INBOX_FIELD_OPTIONS[field].length
    );
    await trigger.click();
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
  }
  await closeControlPanel(main);
}

// SLOW(>=2s): eleven seeded rows worked through every field, sort, grouping and view.
test("k-keep: the Inbox keeps every field, sort, grouping, view, Mark all read and clear it had, and Clear filters keeps Blocked on you", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  const { rows } = await seedEveryField();
  const at = await lastActivity();
  const main = page.getByTestId("main-content");
  const chips = control(controlRow(main), CONTROL.chip);
  await page.goto("/?assignee=everyone");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows.length);

  for (const [field, value, matches] of [
    ["type", /^Question,/, (row: (typeof rows)[number]) => row.type === "question"],
    ["priority", /^P0,/, (row: (typeof rows)[number]) => row.priority === "P0"],
    ["urgency", /^Blocking,/, (row: (typeof rows)[number]) => row.urgency === "blocking"],
    ["project", /^CORE,/, (row: (typeof rows)[number]) => row.project === "CORE"],
  ] as const) {
    await page.goto("/?assignee=everyone");
    await pickInboxField(page, field, value, main);
    const narrowed = rows.filter(matches);
    const expectedIds = narrowed.map((row) => row.id).sort();
    await expect(page.locator("[data-inbox-row]"), `the ${field} field`).toHaveCount(
      expectedIds.length
    );
    expect([...(await drawnIds(page))].sort(), `the ${field} field`).toEqual(expectedIds);
    await expect(chips.filter({ hasText: new RegExp(`^${field}`, "i") })).not.toHaveCount(0);
    await expectInboxFacetCounts(page, main, field, narrowed);
  }

  await page.goto("/?assignee=everyone");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows.length);
  await pickAssignee(page, "bob");
  await closeAssigneeFilter(page);
  await expect(
    chips.and(
      controlRow(main).getByRole("button", { exact: true, name: "Remove Assignee: bob filter" })
    ),
    "picking Bob draws no Assignee: bob chip in the Inbox bar"
  ).toBeVisible();
  const bobs = rows.filter((row) => row.assignee === "bob");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(bobs.length);
  expect([...(await drawnIds(page))].sort(), "the assignee control").toEqual(
    bobs.map((row) => row.id).sort()
  );
  await expectInboxFacetCounts(page, main, "assignee", bobs);

  await page.goto("/?assignee=everyone&group=none");
  for (const sort of ["newest", "priority", "urgency", "type", "project", "assignee"] as const) {
    const menu = await openDisplayMenu(page, "View", main);
    await menu.getByRole("group", { name: "Sort by" }).locator(`input[value="${sort}"]`).click();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(rows.length);
    expect(await drawnIds(page), `the ${sort} sort`).toEqual(sortedIds(rows, sort, at));
  }
  await page.keyboard.press("Escape");
  for (const group of [
    "priority",
    "urgency",
    "type",
    "project",
    "assignee",
    "waiting-on",
    "none",
  ] as const) {
    const menu = await openDisplayMenu(page, "View", main);
    await menu.getByRole("group", { name: "Group by" }).locator(`input[value="${group}"]`).click();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(rows.length);
    const expected =
      group === "none"
        ? []
        : group === "waiting-on"
          ? [`Waiting on a person (${rows.length - 1})`, "Waiting on agents (1)"]
          : valuesOf(rows, group).map(
              (value) => `${bandLabel(group, value)} (${countsOf(rows, group).get(value)})`
            );
    expect(await bandHeadings(page), `the ${group} grouping`).toEqual(expected);
  }
  await page.keyboard.press("Escape");

  await pressDone(page, "done");
  await expect(page).toHaveURL(/[?&]show=done(&|$)/);
  await pressDone(page, "inbox");
  await expect(page).not.toHaveURL(/[?&]show=/);
  const menu = await openDisplayMenu(page, "View", main);
  await menu.getByRole("group", { name: "Thread order" }).locator("input").last().click();
  await expect(
    menu.getByRole("group", { name: "Thread order" }).locator("input").last()
  ).toBeChecked();
  await page.keyboard.press("Escape");

  await page.goto("/?assignee=everyone&group=type");
  const more = controlRow(main).getByRole("button", { exact: true, name: "More" });
  await more.click();
  const markAll = page
    .getByRole("menu", { name: "More" })
    .getByRole("menuitem", { exact: true, name: "Mark all read" });
  await markAll.click();
  await expect(more).toHaveCount(0);
  const band = page.getByTestId("inbox-list").locator("h2 button").first();
  await band.click();
  await expect(band).toHaveAttribute("aria-expanded", "false");

  await page.goto(
    `/?assignee=bob&type=question&priority=P0&urgency=blocking&project=CORE&agent=${encodeURIComponent(THREAD_SESSION.session_id)}&q=rule&sort=priority&group=type&show=done`
  );
  await expect(controlRow(main).getByRole("button", { name: /^Remove Asks from / })).toBeVisible();
  await controlRow(main).getByRole("button", { exact: true, name: "Clear filters" }).click();
  await expect(page).not.toHaveURL(/[?&]agent=/);
  const address = new URL(page.url());
  for (const gone of ["assignee", "type", "priority", "urgency", "project", "agent"]) {
    expect(address.searchParams.has(gone), `Clear filters left ?${gone}=`).toBe(false);
  }
  expect(address.searchParams.get("q"), "Clear filters took the text").toBe("rule");
  expect(address.searchParams.get("sort"), "Clear filters took the sort").toBe("priority");
  expect(address.searchParams.get("group"), "Clear filters took the grouping").toBe("type");
  expect(address.searchParams.get("show"), "Clear filters took the view").toBe("done");

  await page.goto("/?assignee=everyone");
  await controlRow(main)
    .getByRole("button", { name: /^Blocked on you\b/ })
    .click();
  await expect(page).toHaveURL(/[?&]section=needs-you(&|$)/);
  await pickInboxField(page, "type", /^Question,/, main);
  await expect(page).toHaveURL(/[?&]type=question(&|$)/);
  await expect(page, "a field's narrowing took the section off").toHaveURL(
    /[?&]section=needs-you(&|$)/
  );
  await controlRow(main).getByRole("button", { exact: true, name: "Clear filters" }).click();
  await expect(page).not.toHaveURL(/[?&]type=/);
  await expect(page, "Clear filters took the section off").toHaveURL(/[?&]section=needs-you(&|$)/);

  const copied = await recordClipboard(page);
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto("/?assignee=everyone&group=none");
  const listed = main.locator("[data-inbox-row]");
  await expect(listed).toHaveCount(rows.length);
  const rowOf = (id: string) => main.locator(`[data-inbox-row="${id}"]`);
  const seeded = (match: (row: ViewRow) => boolean): ViewRow => {
    const found = rows.find(match);
    if (found === undefined) throw new Error("the seed holds no such row");
    return found;
  };
  const order = await drawnIds(page);
  const search = inboxSearchBox(page);
  await page.locator("body").focus();
  await page.keyboard.press("f");
  await expect(search, "the f key").toBeFocused();
  await page.keyboard.press("Escape");
  await expect(rowOf(order[0] ?? ""), "the Escape key, out of the search box").toBeFocused();
  await page.keyboard.press("j");
  await expect(rowOf(order[1] ?? ""), "the j key").toBeFocused();
  await page.keyboard.press("k");
  await expect(rowOf(order[0] ?? ""), "the k key").toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(rowOf(order[1] ?? ""), "the ArrowDown key").toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(rowOf(order[0] ?? ""), "the ArrowUp key").toBeFocused();
  const ledger = seeded((row) => row.type === "question" && row.priority === "P0");
  const ask = rowOf(ledger.id);
  const view = readingView(page);
  const escapeToRow = async (row: Locator, message?: string) => {
    await paneScroller(page).focus();
    await page.keyboard.press("Escape");
    await expect(row, message).toBeFocused();
  };
  await ask.focus();
  await page.keyboard.press("Enter");
  await expect(readingViewOf(page, ledger.id), "the Enter key, which opens the row").toBeVisible();
  await expect(
    paneScroller(page),
    "the Enter key, which leaves the focus on the view"
  ).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    view.locator("[data-ask-answer]"),
    "the Enter key, into the answer box"
  ).toBeFocused();
  await escapeToRow(ask, "the Escape key, back to the row");
  await page.keyboard.press("h");
  await expect(
    readingViewOf(page, ledger.id).locator("[data-inbox-snooze]"),
    "the h key"
  ).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(ask).toBeFocused();
  await page.keyboard.press("y");
  await expect
    .poll(async () => (await copied()).join(" "), { message: "the y key" })
    .toContain(ledger.issueKey ?? "");
  await expect(readingViewOf(page, ledger.id), "the y key opens the row").toBeVisible();
  await escapeToRow(ask);
  const decisionRow = seeded((row) => row.type === "decision");
  const decision = rowOf(decisionRow.id);
  await decision.focus();
  await page.keyboard.press("1");
  await expect(
    readingViewOf(page, decisionRow.id).locator("[data-ask-option]").first(),
    "the 1 key"
  ).toBeChecked();
  await escapeToRow(decision);
  await walkRowRange(page, rowOf, order, control(page, CONTROL.selectionBar));
  const thread = rowOf(seeded((row) => row.type === "comment").id);
  await thread.focus();
  await page.keyboard.press("e");
  await expect(thread, "the e key").toHaveCount(0);
  await page.locator("body").focus();
  await page.keyboard.press("n");
  const compose = page.getByRole("dialog", { name: "New message" });
  await expect(compose, "the n key").toBeVisible();
  await page.keyboard.press("Escape");
  await expect(compose).toHaveCount(0);
  await ask.focus();
  await page.keyboard.press("o");
  await expect(page, "the o key").toHaveURL(new RegExp(`/issues/${ledger.issueKey ?? ""}`));
  await page.locator("body").focus();
  await page.keyboard.press("g");
  await page.keyboard.press("i");
  await expect(page, "the g i keys").toHaveURL(/\/$/);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/?assignee=everyone&group=none");
  await rowOf(order[0] ?? "")
    .locator("time")
    .first()
    .click();
  await expect(inboxPane(page)).toBeVisible();
  await rowOf(order[0] ?? "").focus();
  await page.keyboard.press("l");
  await expect(page.getByTestId("inbox-pane-scroller"), "the l key").toBeFocused();
});

// SLOW(>=2s): the List's whole layout worked and then read back after a reload, and the Board's
test("k-keep: the project List keeps its grouping, columns, pager, layout and keys, and the Board its filters' disclosure and its keys", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1600 });
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 60; index++) {
    const issue = await createIssue({ project: "CORE", title: `Listed work ${index}` });
    await patchIssue(issue.key, { labels: ["legion"], status: "todo" });
  }
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("g");
  await page.keyboard.press("p");
  await page.getByRole("combobox", { name: "Search" }).fill("Core");
  await expect(
    page.getByRole("dialog", { name: "Search" }).getByRole("group", { name: "Projects" })
  ).toBeVisible();
  await page.getByRole("combobox", { name: "Search" }).press("Enter");
  await expect(page).toHaveURL(/\/projects\/CORE\/issues/);
  await openIssuesTab(page, "CORE", "List");
  const table = page.getByRole("table", { name: "Project issues table" });
  await expect(table).toBeVisible();
  const main = page.getByTestId("main-content");

  await expect(page.getByRole("button", { name: /^Todo/ }).first()).toBeVisible();

  const rows = page.locator("[data-issue-row]");
  const drawn = await rows.count();
  expect(drawn, "the table drew every row of the page at once").toBeLessThan(50);
  expect(drawn, "the table drew no rows").toBeGreaterThan(0);

  const pager = control(main, CONTROL.pager);
  await expect(pager).toContainText("60 of 60 issues");
  await pager.getByRole("button", { name: "Next" }).click();
  await expect(page).toHaveURL(/[?&]page=2/);
  const perPage = listTrigger(pager, "Rows per page");
  await pickFromList(perPage, "100 per page");
  await expect(page).toHaveURL(/[?&]size=100/);

  const menu = await openDisplayMenu(page, "View", main);
  await menu.getByRole("group", { name: "Group by" }).locator('input[value="status"]').click();
  await expect(page).toHaveURL(/[?&]group=status/);
  await page.keyboard.press("Escape");

  await control(controlRow(main), CONTROL.columnsMenu).click();
  await page
    .getByRole("dialog", { name: "Columns" })
    .getByRole("checkbox", { exact: true, name: "Updated" })
    .check();
  await page.keyboard.press("Escape");
  const updated = page
    .getByRole("columnheader")
    .filter({ has: page.getByRole("button", { exact: true, name: /^Updated/ }) });
  await expect(updated).toHaveCount(1);

  const header = page
    .getByRole("columnheader")
    .filter({ has: page.getByRole("button", { exact: true, name: /^Epic/ }) });
  // The Updated header was waited for above, and the Epic header stands in that same header
  // row, so its box is drawn.
  const before = await header.boundingBox();
  if (before === null) throw new Error("the Epic column has no box");
  await page.mouse.move(before.x + before.width - 2, before.y + before.height / 2);
  await page.mouse.down();
  await page.mouse.move(before.x + before.width + 60, before.y + before.height / 2, { steps: 8 });
  await page.mouse.up();
  const after = await header.boundingBox();
  expect(after?.width ?? 0, "the Epic column did not resize").toBeGreaterThan(before.width + 20);

  const order = async () =>
    page
      .getByRole("columnheader")
      .evaluateAll((cells) =>
        cells.map((cell) => (cell.querySelector("button")?.textContent ?? "").replace(/[▲▼]/g, ""))
      );
  const orderBefore = await order();
  await page.evaluate(async () => {
    const headerOf = (label: string): HTMLElement | undefined =>
      [...document.querySelectorAll<HTMLElement>("th")].find((cell) =>
        (cell.querySelector("button")?.textContent ?? "").startsWith(label)
      );
    const handle = headerOf("Epic")?.querySelector("button");
    const to = headerOf("Labels");
    if (handle === null || handle === undefined || to === undefined) {
      throw new Error("the Epic and Labels headers are not both drawn");
    }
    const dataTransfer = new DataTransfer();
    handle.dispatchEvent(new DragEvent("dragstart", { bubbles: true, dataTransfer }));
    for (let frame = 0; frame < 3; frame++) {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      await drawn.promise;
    }
    to.dispatchEvent(new DragEvent("dragover", { bubbles: true, cancelable: true, dataTransfer }));
    to.dispatchEvent(new DragEvent("drop", { bubbles: true, dataTransfer }));
    handle.dispatchEvent(new DragEvent("dragend", { bubbles: true, dataTransfer }));
  });
  await expect.poll(order, { message: "the columns did not reorder" }).not.toEqual(orderBefore);

  const widths = await page
    .getByRole("columnheader")
    .evaluateAll((cells) => cells.map((cell) => Math.round(cell.getBoundingClientRect().width)));
  const kept = await order();
  await page.reload();
  await expect(table).toBeVisible();
  await expect
    .poll(order, { message: "the stored column order is not as it was left" })
    .toEqual(kept);
  expect(
    await page
      .getByRole("columnheader")
      .evaluateAll((cells) => cells.map((cell) => Math.round(cell.getBoundingClientRect().width))),
    "the stored column widths are not as they were left"
  ).toEqual(widths);

  await page.locator("body").focus();
  await page.keyboard.press("j");
  await page.keyboard.press("x");
  await expect(control(main, CONTROL.selectionBar), "j then x marked no row").toBeVisible();
  await page.keyboard.press("x");
  await expect(control(main, CONTROL.selectionBar), "x again left the row marked").toHaveCount(0);
  await page.keyboard.press("o");
  await expect(page, "o opened no issue from the List").toHaveURL(/\/issues\/CORE-\d+/);
  await page.goBack();
  await expect(table).toBeVisible();

  const board = page.getByRole("button", { exact: true, name: "Board" });
  await board.click();
  await expect(page.getByRole("region", { name: "Project board" })).toBeVisible();
  await page.goto("/projects/CORE/issues?needs-you=1&unread=1");
  const boardChips = control(controlRow(main), CONTROL.chip);
  const boardTrigger = control(controlRow(main), CONTROL.panelTrigger);
  await expect(boardChips).toHaveCount(2);
  await closeControlPanel(main);
  const filters = await openFilterPanel(page, main);
  await filters.getByRole("button", { name: REMOVE_CHIP }).last().click();
  await expect(boardChips).toHaveCount(1);
  await expect(boardTrigger, "the last chip's removal shut the panel").toHaveAttribute(
    "aria-expanded",
    "true"
  );
  await page.reload();
  await expect(
    boardTrigger,
    "the Board's filter panel, left open, is not open after a reload"
  ).toHaveAttribute("aria-expanded", "true");
  await closeControlPanel(main);
  await page.reload();
  await expect(boardChips).toHaveCount(1);
  await expect(
    boardTrigger,
    "the Board's filter panel, left shut, is not shut after a reload"
  ).toHaveAttribute("aria-expanded", "false");
  const edges = page.getByRole("button", { name: /Icebox and Done$/ });
  const edgesLabel = await edges.textContent();
  await edges.click();
  await page.reload();
  await expect(
    page.getByRole("button", { name: /Icebox and Done$/ }),
    "the Board's Icebox and Done is not as it was left"
  ).not.toHaveText(edgesLabel ?? "");
  await page.goto("/projects/CORE/issues");
  const card = page.locator("[data-board-card]").first();
  await card.focus();
  await page.keyboard.press("o");
  await expect(page, "o opened no issue from the Board").toHaveURL(/\/issues\/CORE-\d+/);
});

// SLOW(>=2s): three priorities and their work seeded, and both pages worked through.
test("k-keep: the priorities page keeps its search, column filter and chip, grouping, columns, New priority and keys, and a priority's own page its issues table's", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "BOOKS", name: "Books" });
  const ids: string[] = [];
  for (const [owner, title] of [
    ["alice", "Keep the books whole"],
    ["bob", "Ship the ledger"],
    ["alice", "Close the quarter"],
  ] as const) {
    ids.push((await createPriority({ owner, title })).id);
  }
  for (const title of ["Audit the books", "Reconcile the books"]) {
    const issue = await createIssue({ project: "BOOKS", title });
    await patchIssue(issue.key, { advances: [ids[0] ?? ""], status: "in_progress" });
  }
  const main = page.getByTestId("main-content");
  await page.goto("/priorities");
  const table = main.getByRole("region", { exact: true, name: "Priorities" });
  const bar = controlRow(table);
  const rows = table.locator("tr[data-priority-row]");
  await expect(rows).toHaveCount(3);

  await control(bar, CONTROL.searchBox).fill("ledger");
  await expect(rows, "the search left another number of priorities").toHaveCount(1);
  await control(bar, CONTROL.searchBox).fill("");
  await expect(rows).toHaveCount(3);

  await table.getByRole("button", { name: /^Filter Owner/ }).click();
  await page.getByRole("option", { name: /^bob\b/ }).click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await expect(rows, "the Owner filter left another number of priorities").toHaveCount(1);
  const chip = bar.getByRole("button", { exact: true, name: "Remove Owner: bob filter" });
  await expect(chip, "the Owner filter has no chip in the bar").toBeVisible();
  await chip.click();
  await expect(rows).toHaveCount(3);

  const menu = await openDisplayMenu(page, "View", table);
  await menu.getByRole("group", { name: "Group by" }).locator('input[value="owner"]').click();
  await expect(page).toHaveURL(/[?&]p\.group=owner/);
  await page.keyboard.press("Escape");
  await expect(
    table.getByRole("button", { name: /^Collapse .+, \d+ priorit(y|ies)$/ }),
    "no group per owner"
  ).toHaveCount(2);

  const triageTodo = table
    .getByRole("table", { exact: true, name: "Priorities table" })
    .getByRole("columnheader", { name: /^Triage, Todo/ });
  await expect(triageTodo, "the table draws no Triage, Todo column to hide").toBeVisible();
  await control(bar, CONTROL.columnsMenu).click();
  await page
    .getByRole("dialog", { name: "Columns" })
    .getByRole("checkbox", { exact: true, name: "Triage, Todo" })
    .uncheck();
  await page.keyboard.press("Escape");
  await expect(triageTodo, "the columns menu left Triage, Todo shown").toHaveCount(0);

  await bar.getByRole("button", { exact: true, name: "New priority" }).click();
  const form = table.locator('form[aria-label="New priority"]');
  await form.getByLabel("Title of the new priority").fill("Retire the old ledger");
  await form.getByRole("button", { name: "Add priority" }).click();
  await expect(form).toHaveCount(0);
  await expect(table.getByRole("row", { name: /Retire the old ledger$/ })).toHaveCount(1);

  await page.locator("body").focus();
  await page.keyboard.press("j");
  await page.keyboard.press("o");
  await expect(page, "j then o opened no priority's page").toHaveURL(/\/priorities\/[^/?]+/);

  await page.goto(`/priorities/${ids[0]}`);
  const work = controlRow(main);
  const issueRows = main.locator("[data-issue-row]");
  await expect(issueRows).toHaveCount(2);
  await control(work, CONTROL.searchBox).fill("Audit");
  await expect(issueRows, "the search left another number of issues").toHaveCount(1);
  await control(work, CONTROL.searchBox).fill("");
  await expect(issueRows).toHaveCount(2);
  await pickFilterOption(page, "Status", "Todo");
  const workChips = control(work, CONTROL.chip);
  await expect(workChips, "the Status filter has no chip in the bar").toHaveCount(1);
  await expect(issueRows).toHaveCount(2);
  const statusChip = await barChip(page, work, (chips) => chips.filter({ hasText: /^Status: / }));
  await statusChip.click();
  await expect(statusChip).toHaveCount(0);
  await expect(workChips, "the Status filter's chip stayed in the bar").toHaveCount(0);
  const workMenu = await openDisplayMenu(page, "View", main);
  await workMenu.getByRole("group", { name: "Group by" }).locator('input[value="status"]').click();
  await expect(page).toHaveURL(/[?&]w\.group=status/);
  await page.keyboard.press("Escape");
  await control(work, CONTROL.columnsMenu).click();
  await page
    .getByRole("dialog", { name: "Columns" })
    .getByRole("checkbox", { exact: true, name: "Updated" })
    .check();
  await page.keyboard.press("Escape");
  await expect(
    main
      .getByRole("columnheader")
      .filter({ has: page.getByRole("button", { exact: true, name: /^Updated/ }) }),
    "the columns menu left Updated hidden"
  ).toHaveCount(1);
  await page.locator("body").focus();
  await page.keyboard.press("j");
  await page.keyboard.press("x");
  await expect(control(main, CONTROL.selectionBar), "j then x marked no issue").toBeVisible();
  await page.keyboard.press("x");
  await expect(control(main, CONTROL.selectionBar), "x again left it marked").toHaveCount(0);
});

test("k-keep: the Delivery list still answers the keyboard and stays windowed, and each page's own bindings still run", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1600 });
  await seedDeliveryFixture();
  const extra = 120;
  const seeded = extra + 2;
  await sql(
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     )
     SELECT 'acme/widgets', 100 + n, 'feat: windowed widget ' || n,
            'https://github.com/acme/widgets/pull/' || (100 + n), 'octocat',
            timestamptz '2024-06-01T04:00:00Z' + n * interval '1 minute',
            timestamptz '2024-06-01T06:00:00Z' + n * interval '1 minute',
            1, 1, false, null, ARRAY[]::text[], false
       FROM generate_series(1, ${extra}) AS n`
  );
  await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list`);
  const box = control(page.getByTestId("main-content"), CONTROL.dataTable);
  const prs = box.locator("tbody tr[data-pr-row]");
  const first = prs.and(box.locator('[data-index="0"]'));
  const last = prs.and(box.locator(`[data-index="${seeded - 1}"]`));
  await expect(first).toBeVisible();
  expect(await prs.count(), "the Delivery list draws all seeded pull requests").toBeLessThan(
    seeded
  );
  await expect(last, "the last pull request is drawn before scrolling").toHaveCount(0);
  await box.evaluate((node) => {
    node.scrollTop = node.scrollHeight;
  });
  await expect(
    last,
    "scrolling the Delivery list does not draw its last pull request"
  ).toBeVisible();
  await box.evaluate((node) => {
    node.scrollTop = 0;
  });
  await first.focus();
  await page.keyboard.press("ArrowDown");
  await expect(prs.nth(1)).toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(first).toBeFocused();
  await page.keyboard.press("End");
  await expect(last, "End did not focus the last pull request").toBeFocused();
  await page.keyboard.press("Home");
  await expect(first, "Home did not focus the first pull request").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog", { name: "Details" })).toBeVisible();
  await page.keyboard.press("Escape");

  await seedAgents();
  await seedSurfaces();
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("g");
  await page.keyboard.press("a");
  await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
  await page.keyboard.press("g");
  await page.keyboard.press("i");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("j");
  await page.keyboard.press("x");
  await expect(control(page.getByTestId("main-content"), CONTROL.selectionBar)).toBeVisible();
  await page.goto("/projects/CORE/issues");
  await page.locator("body").focus();
  const boardBefore = await page
    .getByRole("button", { exact: true, name: "Board" })
    .getAttribute("aria-pressed");
  await page.keyboard.press("v");
  await expect(page.getByRole("button", { exact: true, name: "Board" })).not.toHaveAttribute(
    "aria-pressed",
    boardBefore ?? "false"
  );
});

const KEPT_AGENT = {
  auditor: "01a0e812-3135-7000-8000-000000000003",
  planner: "01a0e812-3135-7000-8000-000000000001",
  reviewer: "01a0e812-3135-7000-8000-000000000002",
  sleeper: "01a0e812-3135-7000-8000-000000000005",
  tester: "01a0e812-3135-7000-8000-000000000004",
} as const;

const AGENT_GROUP_ORDER = ["needs-you", "active", "idle", "quiet"] as const;

function keptAgent(
  sessionID: string,
  title: string,
  machine: string,
  role: string,
  silentFor = 5_000
): FakeSession {
  return {
    capabilities: ["aside", "btw"],
    dir: `/srv/${title.toLowerCase()}`,
    last_seen: Date.now() - silentFor,
    machine_id: machine,
    roles: [role],
    session_id: sessionID,
    title,
  };
}

const ONE = "01a0e812-6243-7000-8000-000000000001";
const TWO = "01a0e812-6243-7000-8000-000000000002";
const THREE = "01a0e812-6243-7000-8000-000000000003";

function live(
  id: string,
  title: string,
  machine: string,
  role: string,
  silentFor = 5_000
): FakeSession {
  return {
    capabilities: ["aside", "btw"],
    dir: `/srv/${title.toLowerCase()}`,
    last_seen: Date.now() - silentFor,
    machine_id: machine,
    roles: [role],
    session_id: id,
    title,
  };
}

async function seedKeptAgents(): Promise<string> {
  await setLiveSessions([
    keptAgent(KEPT_AGENT.planner, "Planner", "box-1", "planner"),
    keptAgent(KEPT_AGENT.reviewer, "Reviewer", "box-1", "reviewer"),
    keptAgent(KEPT_AGENT.auditor, "Auditor", "box-2", "tester"),
    keptAgent(KEPT_AGENT.tester, "Tester", "box-2", "tester"),
    keptAgent(KEPT_AGENT.sleeper, "Sleeper", "box-2", "tester", 60 * 60_000),
  ]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Agents kept" });
  const asPlanner = {
    actor: { id: KEPT_AGENT.planner, kind: "session" as const },
    as: "agent" as const,
  };
  await createAsk(issue.key, { question: "Which release?" }, asPlanner);
  const answered = await createAsk(issue.key, { question: "Which branch?" }, asPlanner);
  await createComment(issue.key, { ask_id: answered.id, body: "Which one do you mean?" });
  await createComment(
    issue.key,
    { body: "Reviewing the diff." },
    { actor: { id: KEPT_AGENT.reviewer, kind: "session" }, as: "agent" }
  );
  const asked = await createAgentMessage(KEPT_AGENT.planner, {
    body: "How far along?",
    delivery: "aside",
  });
  await replyToMessageDelivery(
    asked.id,
    { attempt: 1, body: "Nearly there." },
    { id: KEPT_AGENT.planner, kind: "session" }
  );
  return issue.key;
}

async function expectAgentGroups(
  page: Page,
  headings: readonly [string, string, string, string],
  what: string
): Promise<void> {
  for (const [index, group] of AGENT_GROUP_ORDER.entries()) {
    await expect(
      agentGroupToggle(page, group),
      `${what}: the ${group} group's heading and count`
    ).toHaveAccessibleName(headings[index] ?? "");
  }
}

// SLOW(>=2s): five seeded sessions worked through every narrowing, count, key, pin and a send.
test("k-keep: the Agents page keeps every narrowing, grouping, count, key, pin and broadcast it had @phone", async ({
  page,
}, testInfo) => {
  const phone = isPhoneProject(testInfo);
  if (!phone) await page.setViewportSize({ height: 900, width: 1440 });
  const issue = await seedKeptAgents();
  const main = page.getByTestId("main-content");
  const titles = shownAgentRows(page).locator("h2");
  const planner = agentRow(page, KEPT_AGENT.planner);
  const plannerToggle = planner.getByRole("button", { exact: true, name: "Planner" });
  const reviewer = agentRow(page, KEPT_AGENT.reviewer);
  const tester = agentRow(page, KEPT_AGENT.tester);
  const everyRow = ["Planner", "Reviewer", "Auditor", "Tester", "Sleeper"];
  const opened = ["Needs you (1)", "Active (1)", "Idle (2)", "Quiet (1)"] as const;

  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("g");
  await page.keyboard.press("a");
  await expect(
    page.getByRole("heading", { level: 1, name: "Agents" }),
    "the g a key opened no Agents page"
  ).toBeVisible();
  await expect(planner).toBeVisible();
  if (phone) await assertPageFits(page);

  await expectAgentGroups(page, opened, "the page as it opens");
  await expect(titles, "the rows' order").toHaveText(everyRow);
  await expect(
    main.getByText("5 matching", { exact: true }),
    "the select-all header's count"
  ).toBeVisible();
  await expect(
    planner.getByRole("link", { exact: true, name: "Needs you 1" }),
    "the row's Needs you count"
  ).toBeVisible();
  await expect(
    planner.getByRole("link", { exact: true, name: "Waiting on agent 1" }),
    "the row's Waiting on agent count"
  ).toBeVisible();
  const unread = planner.getByRole("button", { exact: true, name: "New reply 1 from Planner" });
  await expect(unread, "the row's count of replies not read").toBeVisible();

  await toggleAgentGroup(page, "idle");
  await expect(titles, "the Idle group's fold").toHaveText(["Planner", "Reviewer", "Sleeper"]);
  await toggleAgentGroup(page, "idle");
  await expect(titles).toHaveText(everyRow);

  const search = control(controlRow(main), CONTROL.searchBox);
  await search.fill("reviewer");
  await expect(titles, "the search box, by a title").toHaveText(["Reviewer"]);
  await expectAgentGroups(
    page,
    ["Needs you (0)", "Active (1)", "Idle (0)", "Quiet (0)"],
    "the search box"
  );
  await expect(
    main.getByText("1 matching", { exact: true }),
    "the select-all header's count under the search box"
  ).toBeVisible();
  await search.fill(issue);
  await expect(titles, "the search box, by an open ask's issue").toHaveText(["Planner"]);
  await search.fill("");
  await expect(titles).toHaveText(everyRow);

  const chips = control(controlRow(main), CONTROL.chip);
  for (const [field, option, shown, headings] of [
    ["group", "Quiet", ["Sleeper"], ["Needs you (0)", "Active (0)", "Idle (0)", "Quiet (1)"]],
    [
      "machine",
      "box-2",
      ["Auditor", "Tester", "Sleeper"],
      ["Needs you (0)", "Active (0)", "Idle (2)", "Quiet (1)"],
    ],
    ["role", "reviewer", ["Reviewer"], ["Needs you (0)", "Active (1)", "Idle (0)", "Quiet (0)"]],
  ] as const) {
    await openFilterPanel(page, main);
    await expect(agentFilter(page, field), `the ${field} narrowing`).toBeVisible();
    await pickAgentFilter(page, field, option);
    await expect(titles, `the ${field} narrowing`).toHaveText(shown);
    await expectAgentGroups(page, headings, `the ${field} narrowing`);
    const chip = phone
      ? (await openFilterPanel(page, main)).getByRole("button", { name: REMOVE_CHIP })
      : chips;
    await expect(chip, `the ${field} narrowing's chip`).toHaveCount(1);
    await chip.click();
    await expect(titles, `the ${field} narrowing's chip taken off`).toHaveText(everyRow);
    if (phone) await closeControlPanel(main);
  }

  await unread.click();
  await expect(unread, "opening the row left its replies unread").toHaveCount(0);
  await plannerToggle.click();

  await page.keyboard.press("/");
  await expect(search, "the / key").toBeFocused();
  await expect(page.getByRole("dialog", { name: "Search" })).toHaveCount(0);
  await search.blur();
  await page.keyboard.press("j");
  await expect(planner, "the j key").toBeFocused();
  await page.keyboard.press("j");
  await expect(reviewer, "the j key, again").toBeFocused();
  await page.keyboard.press("k");
  await expect(planner, "the k key").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    planner.getByRole("textbox", { name: "Comment" }),
    "the Enter key, into the row's composer"
  ).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(planner, "the Escape key, out of the composer").toBeFocused();
  const plannerMark = planner.getByRole("checkbox", { name: "Select Planner for broadcast" });
  await page.keyboard.press("x");
  await expect(plannerMark, "the x key").toBeChecked();
  await page.keyboard.press("x");
  await expect(plannerMark).not.toBeChecked();
  await page.keyboard.press("j");
  await expect(reviewer).toBeFocused();
  await page.keyboard.press("i");
  const picker = reviewer.getByRole("button", { name: "Choose issue" });
  await expect(picker, "the i key").toHaveAttribute("aria-expanded", "true");
  await expect(issueSearchIn(reviewer)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(picker, "the Escape key, out of the Issue list").toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await expect(reviewer).toBeFocused();
  await page.keyboard.press("j");
  await page.keyboard.press("j");
  await expect(tester).toBeFocused();
  await page.keyboard.press("Shift+P");
  await expect(
    tester.getByRole("button", { name: "Unpin Tester" }),
    "the Shift+P key"
  ).toBeVisible();
  const pinned = ["Planner", "Reviewer", "Tester", "Auditor", "Sleeper"];
  await expect(titles, "the pin's place at the head of its group").toHaveText(pinned);

  await plannerToggle.click();
  await expect(plannerToggle, "the Planner's row did not shut").toHaveAttribute(
    "aria-expanded",
    "false"
  );
  const askedAgain = await createAgentMessage(KEPT_AGENT.planner, {
    body: "And the tests?",
    delivery: "aside",
  });
  await replyToMessageDelivery(
    askedAgain.id,
    { attempt: 1, body: "Green." },
    { id: KEPT_AGENT.planner, kind: "session" }
  );
  const plannerBadge = planner.getByRole("button", { name: /^New repl/ });
  await expect(plannerBadge, "the Planner's reply to a shut row").toHaveAccessibleName(
    "New reply 1 from Planner"
  );

  await page.reload();
  await expect(
    tester.getByRole("button", { name: "Unpin Tester" }),
    "the pin, after a reload"
  ).toBeVisible();
  await expect(titles, "the pinned order, after a reload").toHaveText(pinned);
  await expect(plannerBadge, "the read mark, after a reload").toHaveAccessibleName(
    "New reply 1 from Planner"
  );

  await pickAgentFilter(page, "role", "tester");
  await main.getByRole("checkbox", { exact: true, name: "Select all matching agents" }).check();
  await expect(
    main.getByText("3 of 3 matching selected", { exact: true }),
    "select-all"
  ).toBeVisible();
  await expectAgentGroups(
    page,
    ["Needs you (0)", "Active (0)", "Idle (2, 2 selected)", "Quiet (1, 1 selected)"],
    "select-all"
  );
  const composer = page.getByRole("region", { name: "Broadcast" });
  await expect(composer, "select-all drew no broadcast composer").toBeVisible();
  await main.getByRole("button", { exact: true, name: "Clear selection" }).click();
  await expect(composer, "Clear selection").toHaveCount(0);
  if (phone) {
    await (await openFilterPanel(page, main)).getByRole("button", { name: REMOVE_CHIP }).click();
    await closeControlPanel(main);
  } else {
    await chips.click();
  }
  await expect(titles).toHaveText(pinned);
  await reviewer.getByRole("checkbox", { name: "Select Reviewer for broadcast" }).check();
  await tester.getByRole("checkbox", { name: "Select Tester for broadcast" }).check();
  await expect(
    main.getByText("2 of 5 matching selected", { exact: true }),
    "two rows' checkboxes"
  ).toBeVisible();
  await expect(
    composer.getByRole("heading", { name: "Broadcast to 2 of 2 selected" }),
    "the composer's count"
  ).toBeVisible();
  await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Report status.");
  await composer.getByRole("button", { name: "Send to 2" }).click();
  await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
  await expect
    .poll(
      async () =>
        (await getSentMessages())
          .filter((sent) => sent.message === "Report status.")
          .map((sent) => String(sent.target_session))
          .sort(),
      { message: "the broadcast sent no message to each selected session" }
    )
    .toEqual([KEPT_AGENT.reviewer, KEPT_AGENT.tester].sort());
});

// SLOW(>=2s): three seeded live sessions, the page reloaded once and opened twice more.
test("the Agents page's group, machine and role round-trip through the address, a reload, a chip and Back", async ({
  page,
}) => {
  await setLiveSessions([
    live(ONE, "Alpha", "box-1", "planner"),
    live(TWO, "Bravo", "box-2", "tester"),
    live(THREE, "Charlie", "box-2", "tester", 60 * 60_000),
  ]);
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await page.goto("/agents");
  const main = page.getByTestId("main-content");
  const titles = shownAgentRows(page).locator("h2");
  await expect(titles).toHaveText(["Alpha", "Bravo", "Charlie"]);
  const params = () => new URL(page.url()).searchParams;
  const chips = page
    .getByRole("dialog", { exact: true, name: "Filter" })
    .getByRole("button", { name: REMOVE_CHIP });

  await pickAgentFilter(page, "group", "Quiet");
  await expect(titles, "group Quiet").toHaveText(["Charlie"]);
  expect(params().get("group"), "?group=").toBe("quiet");
  await pickAgentFilter(page, "role", "tester");
  expect(params().get("role"), "?role=").toBe("tester");
  await pickAgentFilter(page, "machine", "box-2");
  expect(params().get("machine"), "?machine=").toBe("box-2");
  await expect(titles).toHaveText(["Charlie"]);
  await openFilterPanel(page, main);
  await expect(chips).toHaveCount(3);

  await page.reload();
  await expect(titles, "the narrowing after a reload").toHaveText(["Charlie"]);
  await openFilterPanel(page, main);
  await expect(chips, "the chips after a reload").toHaveCount(3);
  await expect(chips.nth(0)).toContainText("Group: Quiet");
  await expect(chips.nth(1)).toContainText("Machine: box-2");
  await expect(chips.nth(2)).toContainText("Role: tester");

  await chips.nth(0).click();
  await expect(titles, "the group chip taken off").toHaveText(["Bravo", "Charlie"]);
  expect(params().get("group"), "the group chip leaves the address").toBeNull();
  expect(params().get("role")).toBe("tester");
  expect(params().get("machine")).toBe("box-2");

  await page.goBack();
  await expect(page, "Back after the picks leaves the page").toHaveURL(/\/$/);

  await page.goto("/agents?group=bogus,quiet,needs-you");
  await openFilterPanel(page, main);
  await expect(chips, "an unknown group is dropped").toHaveCount(2);
  await expect(chips.nth(0), "the groups in the page's order").toContainText("Group: Needs you");
  await expect(chips.nth(1)).toContainText("Group: Quiet");
  await expect(titles).toHaveText(["Charlie"]);
});

// SLOW(>=2s): four seeded documents, an upload and a new document, read in the tab.
test("k-keep: an issue's Artifacts tab keeps its narrowing, its order, its counts, its actions and its key @phone", async ({
  page,
}, testInfo) => {
  const phone = isPhoneProject(testInfo);
  if (!phone) await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const home = await createIssue({ project: "CORE", title: "Runbook home" });
  const runbook = await createIssueArtifact(home.key, {
    content: "# Runbook\n\nThe steps, in order.\n",
    name: "runbook.md",
  });
  const issue = await createIssue({
    project: "CORE",
    spec: `# Kept spec\n\nThe steps are dispatch://${home.key}/artifact/${runbook.artifact.slug}.\n`,
    title: "Artifacts kept",
  });
  const plan = await createIssueArtifact(issue.key, {
    content: "# Plan\n\nThe first draft.\n",
    name: "plan.md",
  });
  const notes = await createIssueArtifact(issue.key, {
    content: "# Notes\n\nKept as written.\n",
    name: "notes.md",
  });
  await editArtifact(
    plan.artifact.id,
    { ops: [{ find: "first draft", op: "replace", with: "second draft" }] },
    { as: "agent" }
  );
  await expect
    .poll(async () => ((await getArtifact(plan.artifact.id)).versions ?? []).length)
    .toBe(2);
  const spec = (await listIssueArtifacts(issue.key)).find((artifact) => artifact.primary);
  if (spec === undefined) throw new Error("the issue holds no primary document");

  await page.goto(`/issues/${issue.key}`);
  await expect(page.getByTestId("issue-header")).toBeVisible();
  if (phone) {
    const reviewPanel = page.getByRole("button", { name: /review panel/i });
    if ((await expandedState("the review panel", reviewPanel)) === "open") {
      await reviewPanel.click();
    }
  }
  await page.locator("body").focus();
  await page.keyboard.press("t");
  await page.keyboard.press("a");
  await expect(page, "the t a key").toHaveURL(new RegExp(`/issues/${issue.key}/artifacts$`));
  const main = page.getByTestId("main-content");
  const rows = main.locator('[data-testid^="artifact-"]');
  const order = () =>
    rows.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-testid") ?? ""));
  await expect(rows).toHaveCount(3);
  if (phone) await assertPageFits(page);

  expect(await order(), "the order: the primary document, then the newest written").toEqual([
    `artifact-${spec.slug}`,
    `artifact-${plan.artifact.slug}`,
    `artifact-${notes.artifact.slug}`,
  ]);
  await expect(rows.first().getByText("Primary", { exact: true })).toBeVisible();
  await expect(
    main.getByTestId(`artifact-${plan.artifact.slug}`),
    "a row's count of versions"
  ).toContainText("doc · 2 versions");
  await expect(main.getByTestId(`artifact-${notes.artifact.slug}`)).toContainText(
    "doc · 1 version"
  );

  const references = main.getByText(/^References \(\d+\)$/);
  await expect(references, "the references' count").toBeVisible();
  const counted = Number(/\((\d+)\)/.exec((await references.textContent()) ?? "")?.[1]);
  await references.click();
  const referenced = main.getByRole("region", { name: "References" });
  await expect(referenced.getByRole("listitem"), "the references' count").toHaveCount(counted);
  await expect(referenced.getByRole("link", { exact: true, name: "runbook.md" })).toBeVisible();

  await page.getByLabel("Upload artifact").setInputFiles({
    buffer: Buffer.from("one line\n"),
    mimeType: "text/plain",
    name: "trace.log",
  });
  await main.getByRole("button", { exact: true, name: "Upload" }).click();
  const trace = main.getByTestId("artifact-trace-log");
  await expect(trace, "Upload").toContainText("file · 1 version");
  expect(await order(), "the order, with the upload the newest written").toEqual([
    `artifact-${spec.slug}`,
    "artifact-trace-log",
    `artifact-${plan.artifact.slug}`,
    `artifact-${notes.artifact.slug}`,
  ]);

  const filter = control(controlRow(main), CONTROL.searchBox);
  await filter.fill("plan");
  await expect(rows, "the text box, by a name").toHaveCount(1);
  await expect(rows).toHaveAttribute("data-testid", `artifact-${plan.artifact.slug}`);
  await filter.fill("file");
  await expect(rows, "the text box, by a kind").toHaveCount(1);
  await expect(rows).toHaveAttribute("data-testid", "artifact-trace-log");
  await filter.fill("nothing holds this");
  await expect(rows).toHaveCount(0);
  await expect(
    main.getByText("No artifacts match this filter.", { exact: true }),
    "the text box's empty state"
  ).toBeVisible();
  await filter.fill("");
  await expect(rows).toHaveCount(4);

  await (await barAction(page, "New document")).click();
  const form = page.getByRole("form", { name: "New document" });
  await form.getByRole("textbox", { exact: true, name: "Title" }).fill("Drafted");
  await form.getByRole("button", { exact: true, name: "Create" }).click();
  await expect(page, "New document").toHaveURL(
    new RegExp(`/issues/${issue.key}/artifacts/drafted`)
  );
  await page.goto(`/issues/${issue.key}/artifacts`);
  await expect(rows, "New document's row").toHaveCount(5);
  await expect(rows.nth(1), "New document's row").toContainText("Drafted");
});

// SLOW(>=2s): an issue seeded with two documents, the tab reloaded twice and opened by a link.
test("the Artifacts tab's words round-trip through ?q=, a reload, a link and Back", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Artifacts address" });
  const plan = await createIssueArtifact(issue.key, { content: "# Plan\n", name: "plan.md" });
  const notes = await createIssueArtifact(issue.key, { content: "# Notes\n", name: "notes.md" });
  await page.goto(`/issues/${issue.key}`);
  await expect(page.getByTestId("issue-header")).toBeVisible();
  await page.goto(`/issues/${issue.key}/artifacts`);
  const main = page.getByTestId("main-content");
  const rows = main.locator('[data-testid^="artifact-"]');
  await expect(main.getByTestId(`artifact-${plan.artifact.slug}`)).toBeVisible();
  const all = await rows.count();
  const filter = control(controlRow(main), CONTROL.searchBox);
  const q = () => new URL(page.url()).searchParams.get("q");

  await filter.fill("lan");
  await expect(rows, "lan narrows to the plan").toHaveCount(1);
  expect(q(), "the typed words in ?q=").toBe("lan");
  await filter.press("Home");
  await filter.pressSequentially("p");
  await expect(filter, "a key typed at the caret").toHaveValue("plan");
  expect(q()).toBe("plan");
  await filter.pressSequentially("x");
  await expect(filter, "the caret after the typed key").toHaveValue("pxlan");
  await filter.press("Backspace");
  await expect(filter).toHaveValue("plan");

  await page.reload();
  await expect(filter, "the words after a reload").toHaveValue("plan");
  await expect(rows, "the narrowing after a reload").toHaveCount(1);
  await expect(rows).toHaveAttribute("data-testid", `artifact-${plan.artifact.slug}`);

  const odd = "a&b #c%25+d";
  await filter.fill(odd);
  expect(q(), "encoded words").toBe(odd);
  await page.reload();
  await expect(filter, "encoded words after a reload").toHaveValue(odd);
  await expect(main.getByText("No artifacts match this filter.", { exact: true })).toBeVisible();

  await filter.fill("");
  expect(q(), "an empty box leaves the address").toBeNull();
  await expect(rows).toHaveCount(all);

  await page.goto(`/issues/${issue.key}/artifacts?q=NOTES`);
  await expect(filter).toHaveValue("NOTES");
  await expect(rows).toHaveCount(1);
  await expect(rows).toHaveAttribute("data-testid", `artifact-${notes.artifact.slug}`);

  await filter.fill("note");
  await filter.fill("no");
  await page.goBack();
  await expect(page, "Back after typing").toHaveURL(new RegExp(`/issues/${issue.key}/artifacts$`));
});

async function seedKeptSearch(): Promise<{ documentSlug: string; rollout: string }> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  const rollout = await createIssue({ project: "CORE", title: "Harbour rollout" });
  const tide = await createComment(rollout.key, { body: "The harbour tide decides the day." });
  const lights = await createIssue({ project: "CORE", title: "Harbour lights" });
  await patchIssue(lights.key, { status: "in_progress" });
  const pilot = await createIssue({ project: "CORE", title: "Harbour pilot" }, { login: "bob" });
  const crane = await createIssue({ project: "OPS", title: "Harbour crane" }, { login: "bob" });
  const document = await createProjectDocument("CORE", {
    content: "# Harbour notes\n\nThe sextant sights the horizon.\n",
    name: "Harbour notes",
  });
  const beacons: string[] = [];
  for (let index = 1; index <= 22; index++) {
    beacons.push((await createIssue({ project: "CORE", title: `Beacon ${index}` })).key);
  }
  for (const key of [rollout.key, lights.key, pilot.key, crane.key]) {
    await searchable("harbour", "issue", key);
  }
  await searchable("harbour", "comment", tide.id);
  await searchable("harbour", "document", document.artifact.id);
  for (const key of beacons) {
    await searchable("beacon", "issue", key);
  }
  return { documentSlug: document.artifact.slug, rollout: rollout.key };
}

function hitOwners(bar: Locator): Promise<string[]> {
  return bar
    .locator(
      '#search-results [id^="search-group-issue:"], #search-results [id^="search-group-document:"]'
    )
    .evaluateAll((heads) => heads.map((head) => head.getAttribute("aria-label") ?? "").sort());
}

// SLOW(>=2s): twenty-six seeded issues and a document, the bar opened six times over four pages.
test("k-keep: the search bar keeps its narrowings, its groups, its count, its recent items and its keys @phone", async ({
  page,
}, testInfo) => {
  const phone = isPhoneProject(testInfo);
  if (!phone) await page.setViewportSize({ height: 900, width: 1440 });
  const seed = await seedKeptSearch();
  const bar = page.getByRole("dialog", { name: "Search" });
  const box = bar.getByRole("combobox", { name: "Search" });
  const scope = bar.getByTestId("search-scope");
  const harbour = [
    "CORE-1: Harbour rollout",
    "CORE-2: Harbour lights",
    "CORE-3: Harbour pilot",
    "CORE: Harbour notes",
    "OPS-1: Harbour crane",
  ].sort();

  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  for (const [keys, shut] of [
    [["/"], "Escape"],
    [["g", "p"], `${await modKey(page)}+k`],
    [[`${await modKey(page)}+k`], "Escape"],
  ] as const) {
    await page.locator("body").focus();
    for (const key of keys) await page.keyboard.press(key);
    await expect(bar, `the ${keys.join(" ")} key`).toBeVisible();
    await expect(box).toBeFocused();
    await page.keyboard.press(shut);
    await expect(bar, `the ${shut} key in the bar`).toHaveCount(0);
  }

  await page.keyboard.press(`${await modKey(page)}+k`);
  await box.fill("harbour");
  await expect.poll(() => hitOwners(bar), { message: "the words' hits" }).toEqual(harbour);
  await expect(
    bar.getByRole("group", { name: "CORE-1: Harbour rollout" }).getByRole("option"),
    "an issue's group, holding the issue and its comment"
  ).toHaveCount(2);
  if (phone) await assertPageFits(page);

  const chips = control(controlRow(bar), CONTROL.chip);
  const filters = page.getByRole("dialog", { name: "Filter" });
  const tomorrow = await page.evaluate(() => {
    const day = new Date();
    day.setDate(day.getDate() + 1);
    const pad = (value: number) => String(value).padStart(2, "0");
    return `${day.getFullYear()}-${pad(day.getMonth() + 1)}-${pad(day.getDate())}`;
  });
  const pick = async (list: string, option: string) => {
    await filters.getByRole("button", { exact: true, name: list }).click();
    await page
      .getByRole("listbox", { name: `${list} options` })
      .getByRole("option", { exact: true, name: option })
      .click();
  };
  for (const [narrowing, field, set, left] of [
    [
      "Project",
      filters.getByRole("button", { exact: true, name: "Project" }),
      () => pick("Project", "OPS"),
      ["OPS-1: Harbour crane"],
    ],
    [
      "Status",
      filters.getByRole("button", { exact: true, name: "Status" }),
      () => pick("Status", "In progress"),
      ["CORE-2: Harbour lights"],
    ],
    [
      "Author",
      filters.getByRole("searchbox", { name: "Author" }),
      async () => {
        await filters.getByRole("searchbox", { name: "Author" }).fill("bob");
        await page.keyboard.press("Enter");
      },
      ["CORE-3: Harbour pilot", "OPS-1: Harbour crane"],
    ],
    [
      "Updated since",
      filters.getByLabel("Updated since"),
      () => filters.getByLabel("Updated since").fill(tomorrow),
      [],
    ],
  ] as const) {
    await openFilterPanel(page, bar);
    await expect(field, `the ${narrowing} narrowing`).toBeVisible();
    await set();
    if (!phone) await closeControlPanel(bar);
    const named = (all: Locator) => all.filter({ hasText: new RegExp(`^${narrowing} `) });
    const chip = phone
      ? named(filters.getByRole("button", { name: REMOVE_CHIP }))
      : await barChip(page, controlRow(bar), named);
    await expect(chip, `the ${narrowing} narrowing's chip`).toHaveCount(1);
    await expect
      .poll(() => hitOwners(bar), { message: `the ${narrowing} narrowing` })
      .toEqual([...left].sort());
    await chip.click();
    await expect(chip).toHaveCount(0);
    if (!phone) await expect(chips, `the ${narrowing} narrowing's chip stayed`).toHaveCount(0);
    if (phone) await closeControlPanel(bar);
    await expect.poll(() => hitOwners(bar)).toEqual(harbour);
  }

  await box.fill("beacon");
  await expect(
    bar.getByText("Showing the best 20 of 22 matches", { exact: true }),
    "the count of matches"
  ).toBeVisible();
  await box.fill("ops");
  await expect(
    bar.getByRole("group", { name: "Projects" }).getByRole("option"),
    "the Projects group"
  ).toContainText(["Ops"]);

  await box.fill("harbour");
  await expect.poll(() => hitOwners(bar)).toEqual(harbour);
  const first = await box.getAttribute("aria-activedescendant");
  await page.keyboard.press("ArrowDown");
  await expect(box, "the ArrowDown key").not.toHaveAttribute("aria-activedescendant", first ?? "");
  await page.keyboard.press("ArrowUp");
  await expect(box, "the ArrowUp key").toHaveAttribute("aria-activedescendant", first ?? "");
  await page.keyboard.press("Enter");
  await expect(bar, "the Enter key").toHaveCount(0);
  await expect(page, "the Enter key").toHaveURL(/\/(issues|projects)\//);

  await page.goto(`/issues/${seed.rollout}`);
  await expect(page.getByTestId("issue-header")).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(scope).toHaveText(new RegExp(`Acting on ${seed.rollout}`));
  await expect(
    bar.getByRole("group", { name: "Actions" }).getByRole("option"),
    "the Actions group"
  ).not.toHaveCount(0);
  await page.keyboard.press("Backspace");
  await expect(scope, "the Backspace key").toHaveText(/Acting on the project CORE/);
  await box.fill("zebrafish");
  await expect(
    bar.getByRole("group", { name: "New issue" }).getByRole("option", {
      name: /Make a new issue from .zebrafish./,
    }),
    "the New issue group"
  ).toHaveCount(1);
  await page.keyboard.press("Escape");

  await page.goto(`/projects/CORE/documents/${seed.documentSlug}`);
  await expect(documentEditor(page)).toContainText("The sextant sights the horizon.");
  await placeCaret(page, "after", "sextant");
  await expect(documentEditor(page)).toBeFocused();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(scope).toHaveText(/Harbour notes/);
  await expect(box).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(scope, "the Tab key").toHaveText(/The sextant sights the horizon/);
  await page.keyboard.press("Escape");

  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(box).toHaveValue("");
  const recent = bar.getByRole("group", { name: "Recent" });
  await expect(
    recent.getByRole("option", { name: new RegExp(seed.rollout) }),
    "a recent issue, after a reload"
  ).toHaveCount(1);
  await expect(
    recent.getByRole("option", { name: /Harbour notes/ }),
    "a recent document, after a reload"
  ).toHaveCount(1);
  expect(
    await page.evaluate(() => localStorage.getItem("dispatch.search.recents:alice")),
    "the recent items' stored value"
  ).toContain(`/issues/${seed.rollout}`);
});

async function shutDisplay(root: Locator): Promise<void> {
  const trigger = control(controlRow(root), CONTROL.displayMenu);
  // Every caller opened the display menu with `openDisplayMenu` just before this, which waited for
  // it, so the bar has drawn its trigger in its line or among More's items, as its width gives.
  if ((await trigger.count()) === 0) {
    await shutDisplayMenu(root.page(), root);
    return;
  }
  if ((await expandedState("the surface's View menu", trigger)) === "open") await trigger.click();
  await expect(trigger).toHaveAttribute("aria-expanded", "false");
}

// SLOW(>=2s): eleven seeded rows worked through every field, sort, grouping, key and bulk action.
test("k-keep: the Inbox drawer keeps every field, sort, grouping, count, view, bulk action, Blocked on you, Clear filters, key and stored choice it had @phone", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const phone = isPhoneProject(testInfo);
  if (!phone) await page.setViewportSize({ height: 900, width: 1440 });
  const copied = await recordClipboard(page);
  const { rows } = await seedEveryField();
  const at = await lastActivity();
  const peek = drawer(page);
  const listed = peek.locator("[data-inbox-row]");
  const chips = page
    .getByRole("dialog", { name: "Filter" })
    .getByRole("button", { name: REMOVE_CHIP });
  const lineChips = control(controlRow(peek), CONTROL.chip);
  const drawerTrigger = control(controlRow(peek), CONTROL.panelTrigger);
  const rowOf = (id: string) => peek.locator(`[data-inbox-row="${id}"]`);
  const idsOf = (match: (row: ViewRow) => boolean) =>
    rows
      .filter(match)
      .map((row) => row.id)
      .sort();
  const seeded = (match: (row: ViewRow) => boolean): ViewRow => {
    const found = rows.find(match);
    if (found === undefined) throw new Error("the seed holds no such row");
    return found;
  };
  const alices = idsOf((row) => row.assignee === "alice");

  await holdReadMarks(page);

  await openIssuesTab(page, "CORE", "List");
  await expect(page.locator("[data-issue-row]").first()).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("i");
  await expect(peek, "the i key").toBeVisible();
  await expect(listed).toHaveCount(alices.length);
  expect((await drawnIds(peek)).sort(), "the drawer as it opens, on the reader's own").toEqual(
    alices
  );
  await page.keyboard.press("Escape");
  await expect(peek, "the drawer's own Escape").toHaveCount(0);
  await peekTrigger(page).click();
  await expect(listed).toHaveCount(alices.length);
  if (phone) await assertPageFits(page);

  await openFilterPanel(page, peek);
  const assignee = assigneeFilter(page);
  await assignee.click();
  const people = assigneeOptions(page);
  await expect(
    people.getByRole("option", { exact: true, name: "bob, 1 rows" }),
    "the count beside a person"
  ).toHaveCount(1);
  await people
    .getByRole("option", { exact: true, name: `alice, you, ${alices.length} rows` })
    .click();
  await assignee.click();
  await closeControlPanel(peek);
  await expect(listed, "the assignee control").toHaveCount(rows.length);
  await openFilterPanel(page, peek);
  await expect(chips.filter({ hasText: "Assignee: everyone" })).toHaveCount(1);
  await closeControlPanel(peek);

  for (const [field, value, chip, matches] of [
    ["type", /^Question,/, "Type: Question", (row: ViewRow) => row.type === "question"],
    ["priority", /^P0,/, "Priority: P0", (row: ViewRow) => row.priority === "P0"],
    ["urgency", /^Blocking,/, "Urgency: Blocking", (row: ViewRow) => row.urgency === "blocking"],
    ["project", /^CORE,/, "Project: CORE", (row: ViewRow) => row.project === "CORE"],
  ] as const) {
    await pickInboxField(page, field, value, peek);
    const expected = idsOf(matches);
    await expect(listed, `the drawer's ${field} field`).toHaveCount(expected.length);
    expect((await drawnIds(peek)).sort(), `the drawer's ${field} field`).toEqual(expected);
    await openFilterPanel(page, peek);
    await expect(chips.filter({ hasText: chip }), `the ${field} field's chip`).toHaveCount(1);
    await chips.filter({ hasText: chip }).click();
    await closeControlPanel(peek);
    await expect(listed).toHaveCount(rows.length);
  }

  await pickInboxField(page, "priority", /^P0,/, peek);
  await openFilterPanel(page, peek);
  const typeTrigger = page.getByRole("button", { name: "Filter by type" });
  await typeTrigger.click();
  await expect(
    page.getByRole("listbox", { name: "Type options" }).getByRole("option", { name: /^Question,/ }),
    "the Type counts under the priority narrowing"
  ).toHaveAccessibleName(
    `Question, ${idsOf((row) => row.priority === "P0" && row.type === "question").length} rows`
  );
  await typeTrigger.click();
  await closeControlPanel(peek);
  await openFilterPanel(page, peek);
  await chips.filter({ hasText: "Priority: P0" }).click();
  await closeControlPanel(peek);
  await expect(listed).toHaveCount(rows.length);

  await displayChoice(await openDisplayMenu(page, "View", peek), "Group by", "none").click();
  for (const sort of ["newest", "priority", "urgency", "type", "project", "assignee"] as const) {
    const menu = await openDisplayMenu(page, "View", peek);
    await displayChoice(menu, "Sort by", sort).click();
    await expect(displayChoice(menu, "Sort by", sort)).toBeChecked();
    await expect
      .poll(() => drawnIds(peek), { message: `the drawer's ${sort} sort` })
      .toEqual(sortedIds(rows, sort, at));
  }
  for (const group of [
    "priority",
    "urgency",
    "type",
    "project",
    "assignee",
    "waiting-on",
    "none",
  ] as const) {
    const menu = await openDisplayMenu(page, "View", peek);
    await displayChoice(menu, "Group by", group).click();
    const expected =
      group === "none"
        ? []
        : group === "waiting-on"
          ? [`Waiting on a person (${rows.length - 1})`, "Waiting on agents (1)"]
          : valuesOf(rows, group).map(
              (value) => `${bandLabel(group, value)} (${countsOf(rows, group).get(value)})`
            );
    await expect
      .poll(() => bandHeadings(peek), { message: `the drawer's ${group} grouping` })
      .toEqual(expected);
  }
  await displayChoice(await openDisplayMenu(page, "View", peek), "Sort by", "newest").click();
  await shutDisplay(peek);
  await expect.poll(() => drawnIds(peek)).toEqual(sortedIds(rows, "newest", at));

  await page.mouse.move(0, 0);
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  const order = sortedIds(rows, "newest", at);
  const search = peek.getByRole("searchbox", { name: "Search asks" });
  await page.keyboard.press("f");
  await expect(search, "the f key").toBeFocused();
  await page.keyboard.press("Escape");
  await expect(rowOf(order[0] ?? ""), "the Escape key, out of the search box").toBeFocused();
  await page.keyboard.press("j");
  await expect(rowOf(order[1] ?? ""), "the j key").toBeFocused();
  await page.keyboard.press("k");
  await expect(rowOf(order[0] ?? ""), "the k key").toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(rowOf(order[1] ?? ""), "the ArrowDown key").toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(rowOf(order[0] ?? ""), "the ArrowUp key").toBeFocused();

  const ledger = seeded((row) => row.type === "question" && row.priority === "P0");
  const ask = rowOf(ledger.id);
  await ask.focus();
  await page.keyboard.press("Enter");
  await expect(ask.locator("[data-ask-answer]"), "the Enter key").toBeFocused();
  await page.keyboard.press("Escape");
  await expect(ask, "the Escape key, back to the row").toBeFocused();
  await page.keyboard.press("h");
  await expect(ask.locator("[data-inbox-snooze]"), "the h key").toBeFocused();
  await page.keyboard.press("Escape");
  await expect(ask).toBeFocused();
  await page.keyboard.press("y");
  await expect
    .poll(async () => (await copied()).join(" "), { message: "the y key" })
    .toContain(ledger.issueKey ?? "");
  await page.keyboard.press("l");
  await expect(ask, "the l key moved the focus with no reading pane to take it").toBeFocused();

  const decision = rowOf(seeded((row) => row.type === "decision").id);
  await decision.focus();
  await page.keyboard.press("1");
  await expect(decision.locator("[data-ask-option]").first(), "the 1 key").toBeChecked();

  const bar = control(peek, CONTROL.selectionBar);
  await ask.focus();
  await page.keyboard.press("x");
  await expect(bar, "the x key").toContainText("1 selected");
  await page.keyboard.press("h");
  await expect(
    listTrigger(peek, "Snooze selected asks"),
    "the h key, with a row marked"
  ).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(ask, "the Escape key, out of the bulk picker").toBeFocused();
  await page.keyboard.press("Escape");
  await expect(ask).not.toBeFocused();
  await page.keyboard.press("Escape");
  await expect(bar, "the Escape key that clears the marks").toHaveCount(0);
  await expect(peek).toBeVisible();

  await walkRowRange(page, rowOf, order, bar);
  await page.keyboard.press("n");
  const compose = page.getByRole("dialog", { name: "New message" });
  await expect(compose, "the n key").toBeVisible();
  await page.keyboard.press("Escape");
  await expect(compose).toHaveCount(0);
  await expect(peek).toBeVisible();

  const more = controlRow(peek).getByRole("button", { exact: true, name: "More" });
  const markAll = page
    .getByRole("menu", { name: "More" })
    .getByRole("menuitem", { exact: true, name: "Mark all read" });
  await more.click();
  await markAll.click();
  await more.click();
  await expect(page.getByRole("menu", { name: "More" })).toBeVisible();
  await expect(markAll, "Mark all read is offered over a list with nothing unread").toHaveCount(0);
  await more.click();
  await expect
    .poll(
      async () =>
        ((await listMyReplies({ kind: ["reply", "agent"], state: "unread" })).rows ?? []).length,
      { message: "Mark all read" }
    )
    .toBe(0);

  const clock = seeded((row) => row.type === "question" && row.priority === "P3");
  const comment = seeded((row) => row.type === "comment" && row.priority === "P3");
  const message = seeded((row) => row.type === "message" && row.project === "MIRROR");
  await rowOf(clock.id).getByRole("checkbox").first().check();
  await rowOf(comment.id).getByRole("checkbox").first().check();
  await expect(bar, "two marks").toContainText("2 selected");
  await bar.getByRole("button", { exact: true, name: "Select all" }).click();
  await expect(bar, "Select all").toContainText("Every row selected");
  await bar.getByRole("button", { exact: true, name: "Clear selection" }).click();
  await expect(bar, "Clear selection").toHaveCount(0);

  await rowOf(clock.id).getByRole("checkbox").first().check();
  await pickFromList(listTrigger(bar, "Snooze selected asks"), "Tomorrow");
  await expect(rowOf(clock.id), "Snooze selected asks").toHaveCount(0);
  await expect
    .poll(
      async () => (await getInbox()).find((row) => row.id === clock.id)?.snoozed_until ?? null,
      { message: "Snooze selected asks wrote no snooze" }
    )
    .not.toBeNull();
  await rowOf(comment.id).getByRole("checkbox").first().check();
  await bar.getByRole("button", { exact: true, name: "Dismiss selected threads" }).click();
  await expect(rowOf(comment.id), "Dismiss selected threads").toHaveCount(0);
  await rowOf(message.id).focus();
  await page.keyboard.press("e");
  await expect(rowOf(message.id), "the e key").toHaveCount(0);
  const dismissed = async () =>
    ((await listMyReplies({ kind: ["reply", "agent"], state: "dismissed" })).rows ?? [])
      .map((thread) => `reply:${thread.thread_id}`)
      .sort();
  await expect
    .poll(dismissed, { message: "the two dismissals" })
    .toEqual([comment.id, message.id].sort());

  await pressDone(page, "done", peek);
  await expect
    .poll(async () => (await drawnIds(peek)).sort(), { message: "Done" })
    .toEqual([comment.id, message.id].sort());
  await rowOf(comment.id).getByRole("checkbox").first().check();
  await bar.getByRole("button", { exact: true, name: "Move to Inbox selected threads" }).click();
  await expect(rowOf(comment.id), "Move to Inbox selected threads").toHaveCount(0);
  await expect.poll(dismissed, { message: "Move to Inbox" }).toEqual([message.id]);
  await pressDone(page, "inbox", peek);
  await expect(rowOf(comment.id)).toHaveCount(1);

  const sections = controlRow(peek).getByRole("group", { name: "Inbox section" });
  const blocked = sections.getByRole("button", { name: /^Blocked on you: \d+ items?\b/ });
  await expect(blocked, "the count of what waits on the reader").toBeVisible();
  const waiting = Number(
    /: (\d+) item/.exec((await blocked.getAttribute("aria-label")) ?? "")?.[1]
  );
  const address = page.url();
  await blocked.click();
  await expect(blocked).toHaveAttribute("aria-pressed", "true");
  await expect(listed, "the count of what waits on the reader").toHaveCount(waiting);
  await expect(drawerTrigger, "Blocked on you drew a chip").toHaveAccessibleName("Filter");

  await pickInboxField(page, "type", /^Question,/, peek);
  await expect(blocked, "a field's narrowing took Blocked on you off").toHaveAttribute(
    "aria-pressed",
    "true"
  );
  const size = page.viewportSize();
  await page.setViewportSize({ height: 900, width: 720 });
  await expect(
    control(controlRow(peek), CONTROL.displayMenu),
    "View in the bar's line"
  ).toBeVisible();
  await search.fill("rule");
  const menu = await openDisplayMenu(page, "View", peek);
  for (const [section, value] of [
    ["Sort by", "priority"],
    ["Group by", "type"],
  ] as const) {
    await displayChoice(menu, section, value).click();
  }
  await shutDisplay(peek);
  await controlRow(peek).getByRole("button", { exact: true, name: "Clear filters" }).click();
  await expect(lineChips, "Clear filters left a narrowing on").toHaveCount(0);
  await expect(drawerTrigger, "Clear filters left a narrowing on").toHaveAccessibleName("Filter");
  await expect(search, "Clear filters took the words").toHaveValue("rule");
  await expect(blocked, "Clear filters took Blocked on you off").toHaveAttribute(
    "aria-pressed",
    "true"
  );
  await pressDone(page, "done", peek);
  await expect(sections, "the switch is drawn in Done").toHaveCount(0);
  expect(page.url(), "the drawer wrote its choices into the page's address").toBe(address);
  if (size !== null) await page.setViewportSize(size);
  await expect(control(controlRow(peek), CONTROL.displayMenu), "View in More").toHaveCount(0);
  await expect(doneControl(peek), "the drawer left Done").toHaveAttribute("aria-pressed", "true");
  const kept = await openDisplayMenu(page, "View", peek);
  for (const [section, value] of [
    ["Sort by", "priority"],
    ["Group by", "type"],
  ] as const) {
    await expect(
      displayChoice(kept, section, value),
      `Clear filters took the ${section}`
    ).toBeChecked();
  }
  await shutDisplay(peek);

  await pressDone(page, "inbox", peek);
  const view = await openDisplayMenu(page, "View", peek);
  await displayChoice(view, "Group by", "priority").click();
  await displayChoice(view, "Thread order", "newest").click();
  await shutDisplay(peek);
  await search.fill("");
  const p0 = peek.getByTestId("inbox-list").locator("h2 button").filter({ hasText: /^P0 / });
  await p0.click();
  await expect(p0).toHaveAttribute("aria-expanded", "false");
  await page.reload();
  await expect(page.locator("[data-issue-row]").first()).toBeVisible();
  await peekTrigger(page).click();
  await expect(listed.first()).toBeVisible();
  await expect(p0, "the folded band, after a reload").toHaveAttribute("aria-expanded", "false");
  await expect(
    displayChoice(await openDisplayMenu(page, "View", peek), "Thread order", "newest"),
    "the thread order, after a reload"
  ).toBeChecked();
  await shutDisplay(peek);

  const mirror = seeded((row) => row.type === "question" && row.priority === "P1");
  await rowOf(mirror.id).focus();
  await page.keyboard.press("o");
  await expect(page, "the o key").toHaveURL(new RegExp(`/issues/${mirror.issueKey}`));
  await expect(peek).toHaveCount(0);
});

function classTokens(text: string): string[] {
  return [...new Set(text.split(/\s+/).filter((token) => token !== ""))].sort();
}

const PILL_CLASSES_AT_THE_BASE = classTokens(
  [
    "shrink-0 md:order-last inline-flex min-h-11 items-center rounded-full px-3 text-xs",
    "font-medium md:min-h-9 md:px-2",
    theme.surfaceMutedStrongBg,
    textSecondaryOnSurface,
    theme.textSecondaryHoverToPrimary,
  ].join(" ")
);

// SLOW(>=2s): a seeded inbox of asks, threads and one credential request, read through the
test("k-needs-you: Blocked on you carries what the banner carried, narrows the Inbox to what waits on the reader, and leaves the address under Done and an agent narrowing", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const mine: { id: string; issue: string }[] = [];
  for (const title of ["Ledger rollout", "Mirror retries", "Clock drift"]) {
    const issue = await createIssue({ project: "CORE", title });
    const ask = await createAsk(issue.key, { question: `${title}?` }, SURFACE_SESSION);
    mine.push({ id: ask.id, issue: issue.key });
  }
  const bobs = await createIssue({ project: "CORE", title: "Lease handover" });
  await patchIssue(bobs.key, { assignee: "bob" });
  await createAsk(bobs.key, { question: "Whose lease?" }, SURFACE_SESSION);
  const answered = await createIssue({ project: "CORE", title: "Replay budget" });
  const answeredAsk = await createAsk(
    answered.key,
    { question: "How many replays?" },
    SURFACE_SESSION
  );
  await createComment(
    answered.key,
    { ask_id: answeredAsk.id, body: "Checking the budget now.", turn: "agent" },
    SURFACE_SESSION
  );
  const thread = await createIssue({ project: "CORE", title: "Nightly mirror" });
  await seedCommentThread(
    thread.key,
    "Is the nightly job still at 02:00?",
    "It moved to 03:00 last week."
  );
  await setLiveSessions([
    {
      dir: "/workspaces/controls",
      machine_id: "box-1",
      session_id: SURFACE_SESSION.actor.id,
      title: "Controls",
    },
  ]);
  const archived = await createIssue({ project: "CORE", title: "Archived mirror" });
  await seedDismissedThreads({ count: 1, issueKey: archived.key, prefix: "Archived" });
  await setPendingCredentialRequests([
    {
      approver: "alice",
      dispatch_scopes: null,
      identifiers: ["ANTHROPIC_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-table-controls",
      requested_at: "2026-09-27T00:00:00Z",
      session: { enrollment: null, request: null },
    },
  ]);

  await page.goto("/");
  const main = page.getByTestId("main-content");
  const list = page.getByTestId("inbox-list");
  const rows = page.locator("[data-inbox-row]");
  const bar = controlRow(main);
  const sections = bar.getByRole("group", { name: "Inbox section" });
  const all = sections.getByRole("button", { exact: true, name: "All" });
  const blocked = sections.getByRole("button", { name: /^Blocked on you\b/ });
  await expect(list).toBeVisible();
  await expect(
    main.getByText(/^Blocked on you: /),
    "the old banner's words are still drawn above the Inbox's list"
  ).toHaveCount(0);

  await expect(blocked).toHaveAccessibleName(/^Blocked on you: 4 items/);
  await expect(blocked).toHaveText("Blocked on you 4");
  const sidebar = page.getByRole("navigation", { name: "Navigation" }).getByRole("link", {
    name: /^Inbox/,
  });
  await expect(sidebar, "the sidebar's Inbox entry draws no number").toHaveText(/\d/);
  // The number was waited for above, and the entry draws it only once both counts it adds up
  // have answered, so the number read is the whole sum.
  const sidebarCount = Number((await sidebar.textContent())?.replace(/\D+/g, "") ?? "0");
  expect(sidebarCount, "the sidebar's number does not add the unread thread").toBeGreaterThan(4);

  await page.goto(
    "/?assignee=bob&type=question&priority=P2&urgency=med&project=CORE&q=lease&sort=urgency&group=waiting-on&show=inbox"
  );
  await expect(page).toHaveURL(/[?&]show=inbox(&|$)/);
  await blocked.click();
  await expect(page, "Blocked on you changed the Inbox view").not.toHaveURL(/[?&]show=/);
  await expect(page).toHaveURL(/[?&]section=needs-you(&|$)/);
  for (const param of ["assignee", "type", "priority", "urgency", "project", "q"]) {
    await expect(page, `Blocked on you left ?${param}= on`).not.toHaveURL(
      new RegExp(`[?&]${param}=`)
    );
  }
  await expect(page).toHaveURL(/[?&]sort=urgency(&|$)/);
  await expect(page).toHaveURL(/[?&]group=waiting-on(&|$)/);
  await expect(blocked).toHaveAttribute("aria-pressed", "true");
  const credentials = page.getByRole("region", { name: "Credential requests" });
  await expect(
    credentials,
    "the credential requests section went with the narrowing"
  ).toBeVisible();
  await expect(rows).toHaveCount(mine.length);
  const drawn = await drawnIds(page);
  expect([...drawn].sort(), "the narrowed list is not the asks waiting on the reader").toEqual(
    mine.map((ask) => ask.id).sort()
  );
  expect(
    drawn.length + (await credentials.getByRole("listitem").count()),
    "the page lists a different number of items than Blocked on you carries"
  ).toBe(4);
  await expect(control(bar, CONTROL.chip), "Blocked on you drew a chip").toHaveCount(0);
  await expect(
    control(bar, CONTROL.panelTrigger),
    "Filter counts Blocked on you"
  ).toHaveAccessibleName("Filter");
  await expect(doneControl(page), "Blocked on you did not keep the Inbox view").toHaveAttribute(
    "aria-pressed",
    "false"
  );

  await all.click();
  await expect(page).not.toHaveURL(/section=/);
  await expect(page).toHaveURL(/[?&]sort=urgency(&|$)/);
  await expect(all).toHaveAttribute("aria-pressed", "true");
  await expect(rows).toHaveCount(mine.length + 2);

  await blocked.click();
  await expect(page).toHaveURL(/[?&]section=needs-you(&|$)/);
  await pressDone(page, "done");
  await expect(page).toHaveURL(/[?&]show=done(&|$)/);
  await expect(page).not.toHaveURL(/section=/);
  await expect(rows, "Done lists no dismissed thread").toHaveCount(1);
  await expect(sections, "the switch is drawn in Done").toHaveCount(0);

  await page.goto("/");
  await blocked.click();
  await expect(page).toHaveURL(/[?&]section=needs-you(&|$)/);
  await page.goto("/agents");
  await page.getByRole("link", { name: /^Needs you \d+$/ }).click();
  await expect(page).toHaveURL(
    new RegExp(`[?&]agent=${encodeURIComponent(SURFACE_SESSION.actor.id)}(&|$)`)
  );
  await expect(page).not.toHaveURL(/section=/);
  await expect(sections, "the switch is drawn beside an agent narrowing").toHaveCount(0);

  for (const ask of mine) {
    await createComment(
      ask.issue,
      { ask_id: ask.id, body: "Over to you.", turn: "agent" },
      SURFACE_SESSION
    );
  }
  await setPendingCredentialRequests([]);
  await page.goto("/");
  await expect(rows).toHaveCount(mine.length + 2);
  await expect(blocked).toHaveAccessibleName("Blocked on you");
  await expect(blocked).toHaveText("Blocked on you");

  await createAsk(mine[0]?.issue ?? "", { question: "One more?" }, SURFACE_SESSION);
  await page.goto("/projects/CORE/issues");
  const pill = page.getByRole("link", { name: /^Blocked on you · / });
  await expect(pill, "the project page's pill is gone").toHaveText("Blocked on you · 1");
  await expect(pill, "the project page's pill links elsewhere").toHaveAttribute("href", "/");
  const pillClass = (await pill.getAttribute("class")) ?? "";
  expect(
    classTokens(pillClass),
    "the project page's pill wears other classes than it wore at the base"
  ).toEqual(PILL_CLASSES_AT_THE_BASE);
});

// SLOW(>=2s): eleven tables across five pages, each seeded and read.
test("every table with no controls draws its rows in the shared markup and offers no search, filter or sort", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1600 });
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultRepository("CORE", "owner/repo");
  await mintAgentToken("table-controls", "alice");
  await seedFakeGithub({
    "legion/arch": {
      contents: "read",
      files: { "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  await setSignIns([
    {
      approve: false,
      created_at: "2026-10-28T09:00:00Z",
      last_used_at: "2026-11-01T18:30:00Z",
      machine: "workstations@example-project.iam.gserviceaccount.com",
      person: "alice",
      signin_id: "11111111-1111-4111-8111-111111111111",
      thumbprint: "aaaabbbbccccddddeeeeffffgggghhhhiiiijjjjkkk",
    },
  ]);
  await setCredentialGrants([
    {
      approver: "alice",
      created_at: "2026-10-03T12:07:00Z",
      decided_by: "alice",
      enrollment: { kind: "pod", operator: "", runtime_id: "pod-7", slot: null },
      expires_at: "2026-10-03T12:22:00Z",
      grant_id: "22222222-2222-4222-8222-222222222222",
      granted: "approval",
      listedFor: "alice",
      names: ["BILLING_KEY"],
      record_id: "bb22cc33dd44ee55ff6677889900aa11bb22cc33dd44ee55ff6677889900aa11",
    },
  ]);
  await setLauncherCredentials([
    {
      approved_by: "",
      credential_id: "cred-daemon",
      dispatch_scopes: null,
      expired: false,
      expires_at: "2026-11-18T13:00:00Z",
      host: "legion-system/legion-daemon",
      issued_at: "2026-11-18T12:00:00Z",
      listedFor: "alice",
      person: null,
      reason: "",
      service: "legion-daemon",
      subject: "system:serviceaccount:legion-system:legion-daemon",
    },
  ]);
  await seedLegionDaemon("http://legion.acme.internal:9731");
  const stepped = await createIssue({ project: "CORE", title: "Records its steps" });
  await putStep(stepped.key, crypto.randomUUID(), {
    agent: `legion-core-${stepped.key.toLowerCase()}-implementer`,
    ended_at: "2026-11-16T09:40:00Z",
    generation: 1,
    kind: "step",
    model: "anthropic/claude-opus-5",
    result: "passed",
    role: "implementer",
    started_at: "2026-11-16T09:00:00Z",
    step: 1,
    task: "default",
    type: "implementation",
  });

  const readPlainTable = async (name: string): Promise<void> => {
    const shell = control(page, CONTROL.tableShell).filter({
      has: page.getByRole("table", { name }),
    });
    await expect(shell, `${name} is not drawn in the shared table markup`).toHaveCount(1);
    await expect(
      shell.locator("tbody tr").filter({ hasNot: page.locator("td[colspan]") }),
      `${name} draws no data row, only its head or its empty line`
    ).not.toHaveCount(0);
    for (const forbidden of [CONTROL.searchBox, CONTROL.panelTrigger, CONTROL.columnFilter]) {
      await expect(control(shell, forbidden), `${name} draws a ${forbidden}`).toHaveCount(0);
    }
    await expect(shell.locator("thead button"), `${name} draws a sort control`).toHaveCount(0);
    await expect(
      control(shell, CONTROL.dataTable),
      `${name} is drawn by the shared TanStack table rather than the plain shell`
    ).toHaveCount(0);
  };

  await page.goto("/settings");
  for (const name of [
    "Projects",
    "Agent tokens",
    "Architecture sources",
    "Sign-ins",
    "Live grants",
    "Legion daemons",
  ]) {
    await readPlainTable(name);
  }

  await page.goto(`/issues/${stepped.key}/steps`);
  await readPlainTable("Steps of task default");

  await page.goto("/credentials/machine");
  await expect(page.getByRole("region", { name: "Machine logins" })).toBeVisible();
  await readPlainTable("Machine logins");
});

interface DrawnItem {
  readonly parts: string;
  readonly box: readonly [height: number, width: number, list: number];
}

type ItemList = "project Board" | "project List" | "Agents page" | "Delivery list";

interface ItemAtTheBase {
  readonly parts: string;
  readonly box: readonly [height: number | "lines", width: number, list: number];
}

type LinedList = Extract<ItemList, "project Board" | "Agents page">;

async function linedHeights(items: Locator, list: LinedList): Promise<number[]> {
  return items.evaluateAll((nodes, which) => {
    const px = (value: string): number => Number.parseFloat(value);
    const flexItems = (container: Element): Element[] =>
      [...container.children].flatMap((child): Element[] => {
        if (getComputedStyle(child).display === "contents") return flexItems(child);
        return child.getClientRects().length > 0 ? [child] : [];
      });
    const lineCount = (boxes: readonly { bottom: number; top: number }[]): number => {
      let lines = 0;
      let bottom = Number.NEGATIVE_INFINITY;
      for (const box of [...boxes].sort((a, b) => a.top - b.top)) {
        if (box.top >= bottom) lines += 1;
        bottom = box.top >= bottom ? box.bottom : Math.max(bottom, box.bottom);
      }
      return lines;
    };
    const rect = (element: Element) => element.getBoundingClientRect();
    const textLines = (element: Element): number => {
      const rects: DOMRect[] = [];
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
        const range = document.createRange();
        range.selectNodeContents(text);
        rects.push(...[...range.getClientRects()].filter((line) => line.width > 0));
      }
      return lineCount(rects);
    };
    return nodes.map((node): number => {
      if (which === "project Board") {
        const row = node.querySelector("[data-issue-link]")?.nextElementSibling;
        if (row === null || row === undefined) return Number.NaN;
        const card = getComputedStyle(node);
        const contentTop = rect(node).top + px(card.borderTopWidth) + px(card.paddingTop);
        const titleLine = rect(row).top - px(getComputedStyle(row).marginTop) - contentTop;
        const rowLines = lineCount(flexItems(row).map(rect));
        return 1 + 12 + titleLine + 12 + rowLines * 44 + (rowLines - 1) * 8 + 12 + 1;
      }
      const box = node.firstElementChild;
      if (box === null) return Number.NaN;
      const directory = box.querySelector("[data-agent-dir]");
      const boxes = flexItems(box).filter((item) => item !== directory);
      const controlLines = lineCount(boxes.map(rect));
      const directoryLines = directory === null ? 0 : textLines(directory);
      const lines = controlLines + (directoryLines > 0 ? 1 : 0);
      return 1 + 6 + controlLines * 44 + directoryLines * 16 + (lines - 1) * 4 + 6 + 1;
    });
  }, list);
}

async function drawnItems(items: Locator, list: string): Promise<DrawnItem[]> {
  return items.evaluateAll((nodes, listSelector) => {
    const controls =
      'a[href], button, input, select, textarea, [role="button"], [role="checkbox"], [role="combobox"], [role="link"]';
    const tagRoles: Record<string, string> = {
      A: "link",
      BUTTON: "button",
      SELECT: "combobox",
      TEXTAREA: "textbox",
    };
    const roleOf = (element: Element): string => {
      const role = element.getAttribute("role");
      if (role !== null) return role;
      if (element instanceof HTMLInputElement) {
        return element.type === "checkbox" ? "checkbox" : "textbox";
      }
      return tagRoles[element.tagName] ?? element.tagName.toLowerCase();
    };
    const shown = (element: Element): boolean =>
      getComputedStyle(element).display === "contents" ||
      element.checkVisibility({ visibilityProperty: true });
    const textOf = (node: Node): string => (node.textContent ?? "").replace(/\s+/g, " ").trim();
    const wordsOf = (element: Element): string[] =>
      [...element.childNodes].flatMap((child): string[] => {
        if (child.nodeType === Node.TEXT_NODE) return textOf(child) === "" ? [] : [textOf(child)];
        if (!(child instanceof Element) || !shown(child)) return [];
        return child.tagName === "TIME" ? ["time"] : wordsOf(child);
      });
    const partsOf = (element: Element): string[] =>
      [...element.childNodes].flatMap((child): string[] => {
        if (child.nodeType === Node.TEXT_NODE) {
          return textOf(child) === "" ? [] : [`"${textOf(child)}"`];
        }
        if (!(child instanceof Element) || !shown(child)) return [];
        if (child.tagName === "TIME") return ["time"];
        if (!child.matches(controls)) return partsOf(child);
        const name = child.getAttribute("aria-label") ?? wordsOf(child).join(" ");
        return [`${roleOf(child)} "${name}"`];
      });
    const round = (value: number): number => Math.round(value * 100) / 100;
    return nodes.map((node): DrawnItem => {
      const box = node.getBoundingClientRect();
      const list = node.closest(listSelector)?.getBoundingClientRect().width ?? Number.NaN;
      return {
        box: [round(box.height), round(box.width), round(list)],
        parts: partsOf(node).join(" | "),
      };
    });
  }, list);
}

const ITEMS_AT_THE_BASE: Partial<Record<string, Record<ItemList, readonly ItemAtTheBase[]>>> = {
  chromium: {
    "project Board": [
      {
        box: [114, 288, 288],
        parts: 'link "CORE-1 Keyboard issue" | "Priority" | combobox "Priority of CORE-1" | "1"',
      },
      {
        box: [114, 288, 288],
        parts: 'link "CORE-2 Rollout plan" | "Priority" | combobox "Priority of CORE-2"',
      },
      {
        box: [114, 288, 288],
        parts:
          'link "CORE-3 Rollout order" | "Priority" | combobox "Priority of CORE-3" | "frontend" | "1"',
      },
      {
        box: [114, 288, 288],
        parts:
          'link "CORE-4 Rollout budget" | "Priority" | combobox "Priority of CORE-4" | "backend" | "1"',
      },
      {
        box: [114, 288, 288],
        parts:
          'link "CORE-5 Ledger mirror" | "Priority" | combobox "Priority of CORE-5" | "frontend" | "1"',
      },
      {
        box: [114, 288, 288],
        parts:
          'link "CORE-6 Clock drift" | "Priority" | combobox "Priority of CORE-6" | "backend" | "1"',
      },
      {
        box: [114, 288, 288],
        parts:
          'link "CORE-7 Replay window" | "Priority" | combobox "Priority of CORE-7" | "frontend" | "1"',
      },
      {
        box: [114, 288, 288],
        parts:
          'link "CORE-8 Lease handover" | "Priority" | combobox "Priority of CORE-8" | "backend" | "1"',
      },
    ],
    "project List": [
      {
        box: [61, 2335.19, 2335.19],
        parts:
          'checkbox "Select CORE-1" | "Priority" | combobox "Priority of CORE-1" | link "CORE-1" | link "CORE-1 Keyboard issue" | "1" | "Triage" | "No epic" | "alice" | "alice" | "1" | time',
      },
      {
        box: [49, 2335.19, 2335.19],
        parts:
          'checkbox "Select CORE-2" | "Priority" | combobox "Priority of CORE-2" | link "CORE-2" | link "CORE-2 Rollout plan" | "Triage" | "No epic" | "alice" | "alice" | time',
      },
      {
        box: [61, 2335.19, 2335.19],
        parts:
          'checkbox "Select CORE-3" | "Priority" | combobox "Priority of CORE-3" | link "CORE-3" | link "CORE-3 Rollout order" | "1" | "Todo" | "No epic" | "alice" | "alice" | "frontend" | "1" | time',
      },
      {
        box: [61, 2335.19, 2335.19],
        parts:
          'checkbox "Select CORE-4" | "Priority" | combobox "Priority of CORE-4" | link "CORE-4" | link "CORE-4 Rollout budget" | "1" | "Todo" | "No epic" | "alice" | "alice" | "backend" | "1" | time',
      },
      {
        box: [61, 2335.19, 2335.19],
        parts:
          'checkbox "Select CORE-5" | "Priority" | combobox "Priority of CORE-5" | link "CORE-5" | link "CORE-5 Ledger mirror" | "1" | "Todo" | "No epic" | "alice" | "alice" | "frontend" | "1" | time',
      },
      {
        box: [61, 2335.19, 2335.19],
        parts:
          'checkbox "Select CORE-6" | "Priority" | combobox "Priority of CORE-6" | link "CORE-6" | link "CORE-6 Clock drift" | "1" | "Todo" | "No epic" | "alice" | "alice" | "backend" | "1" | time',
      },
      {
        box: [61, 2335.19, 2335.19],
        parts:
          'checkbox "Select CORE-7" | "Priority" | combobox "Priority of CORE-7" | link "CORE-7" | link "CORE-7 Replay window" | "1" | "Todo" | "No epic" | "alice" | "alice" | "frontend" | "1" | time',
      },
      {
        box: [61, 2335.19, 2335.19],
        parts:
          'checkbox "Select CORE-8" | "Priority" | combobox "Priority of CORE-8" | link "CORE-8" | link "CORE-8 Lease handover" | "1" | "Todo" | "No epic" | "alice" | "alice" | "backend" | "1" | time',
      },
    ],
    "Agents page": [
      {
        box: [46, 1072, 1072],
        parts:
          'checkbox "Select Planner for broadcast" | button "Planner" | link "Open live conversation with Planner" | button "Copy session ID 019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01" | button "Copy session title Planner" | link "box-1" | "· planner" | "planner" | time | link "Needs you 1" | button "Pin Planner"',
      },
      {
        box: [46, 1072, 1072],
        parts:
          'checkbox "Select Reviewer for broadcast" | button "Reviewer" | link "Open live conversation with Reviewer" | button "Copy session ID 019a1c03-2f0d-7c4c-ab85-0c7d1e4f5a03" | button "Copy session title Reviewer" | link "box-1" | "· reviewer" | "reviewer" | time | button "Pin Reviewer"',
      },
    ],
    "Delivery list": [
      {
        box: [36, 1152, 1152],
        parts:
          '"Jun 1, 3:00 AM" | link "widgets#2" | "fix: a waiting widget" | "No issue" | "No session" | "octocat" | "+" | "4" | "-" | "1" | "waiting" | "rework"',
      },
      {
        box: [36, 1152, 1152],
        parts:
          '"Jun 1, 1:00 AM" | link "widgets#1" | "feat: a shipped widget" | "ACME-1 · P0" | "No session" | "octocat" | "+" | "12" | "-" | "3" | button "Open deploy run #500" | "Jun 1, 1:40 AM" | "40m"',
      },
    ],
  },
  iphone: {
    "project Board": [
      {
        box: ["lines", 288, 288],
        parts: 'link "CORE-1 Keyboard issue" | "Priority" | combobox "Priority of CORE-1" | "1"',
      },
      {
        box: ["lines", 288, 288],
        parts: 'link "CORE-2 Rollout plan" | "Priority" | combobox "Priority of CORE-2"',
      },
      {
        box: ["lines", 288, 288],
        parts:
          'link "CORE-3 Rollout order" | "Priority" | combobox "Priority of CORE-3" | "frontend" | "1"',
      },
      {
        box: ["lines", 288, 288],
        parts:
          'link "CORE-4 Rollout budget" | "Priority" | combobox "Priority of CORE-4" | "backend" | "1"',
      },
      {
        box: ["lines", 288, 288],
        parts:
          'link "CORE-5 Ledger mirror" | "Priority" | combobox "Priority of CORE-5" | "frontend" | "1"',
      },
      {
        box: ["lines", 288, 288],
        parts:
          'link "CORE-6 Clock drift" | "Priority" | combobox "Priority of CORE-6" | "backend" | "1"',
      },
      {
        box: ["lines", 288, 288],
        parts:
          'link "CORE-7 Replay window" | "Priority" | combobox "Priority of CORE-7" | "frontend" | "1"',
      },
      {
        box: ["lines", 288, 288],
        parts:
          'link "CORE-8 Lease handover" | "Priority" | combobox "Priority of CORE-8" | "backend" | "1"',
      },
    ],
    "project List": [
      {
        box: [85, 2122.69, 2122.69],
        parts:
          'checkbox "Select CORE-1" | link "CORE-1" | link "CORE-1 Keyboard issue" | "1" | "Priority" | combobox "Priority of CORE-1" | "Triage" | "No epic" | "alice" | "alice" | "1" | time',
      },
      {
        box: [65, 2122.69, 2122.69],
        parts:
          'checkbox "Select CORE-2" | link "CORE-2" | link "CORE-2 Rollout plan" | "Priority" | combobox "Priority of CORE-2" | "Triage" | "No epic" | "alice" | "alice" | time',
      },
      {
        box: [85, 2122.69, 2122.69],
        parts:
          'checkbox "Select CORE-3" | link "CORE-3" | link "CORE-3 Rollout order" | "1" | "Priority" | combobox "Priority of CORE-3" | "Todo" | "No epic" | "alice" | "alice" | "frontend" | "1" | time',
      },
      {
        box: [85, 2122.69, 2122.69],
        parts:
          'checkbox "Select CORE-4" | link "CORE-4" | link "CORE-4 Rollout budget" | "1" | "Priority" | combobox "Priority of CORE-4" | "Todo" | "No epic" | "alice" | "alice" | "backend" | "1" | time',
      },
      {
        box: [85, 2122.69, 2122.69],
        parts:
          'checkbox "Select CORE-5" | link "CORE-5" | link "CORE-5 Ledger mirror" | "1" | "Priority" | combobox "Priority of CORE-5" | "Todo" | "No epic" | "alice" | "alice" | "frontend" | "1" | time',
      },
      {
        box: [85, 2122.69, 2122.69],
        parts:
          'checkbox "Select CORE-6" | link "CORE-6" | link "CORE-6 Clock drift" | "1" | "Priority" | combobox "Priority of CORE-6" | "Todo" | "No epic" | "alice" | "alice" | "backend" | "1" | time',
      },
      {
        box: [85, 2122.69, 2122.69],
        parts:
          'checkbox "Select CORE-7" | link "CORE-7" | link "CORE-7 Replay window" | "1" | "Priority" | combobox "Priority of CORE-7" | "Todo" | "No epic" | "alice" | "alice" | "frontend" | "1" | time',
      },
      {
        box: [85, 2122.69, 2122.69],
        parts:
          'checkbox "Select CORE-8" | link "CORE-8" | link "CORE-8 Lease handover" | "1" | "Priority" | combobox "Priority of CORE-8" | "Todo" | "No epic" | "alice" | "alice" | "backend" | "1" | time',
      },
    ],
    "Agents page": [
      {
        box: ["lines", 342, 342],
        parts:
          'checkbox "Select Planner for broadcast" | button "Planner" | link "Open live conversation with Planner" | button "Copy session ID 019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01" | button "Copy session title Planner" | link "box-1" | "· /srv/planner" | "planner" | time | link "Needs you 1" | button "Pin Planner"',
      },
      {
        box: ["lines", 342, 342],
        parts:
          'checkbox "Select Reviewer for broadcast" | button "Reviewer" | link "Open live conversation with Reviewer" | button "Copy session ID 019a1c03-2f0d-7c4c-ab85-0c7d1e4f5a03" | button "Copy session title Reviewer" | link "box-1" | "· /srv/reviewer" | "reviewer" | time | button "Pin Reviewer"',
      },
    ],
    "Delivery list": [
      {
        box: [36, 1152, 1152],
        parts:
          '"Jun 1, 3:00 AM" | link "widgets#2" | "fix: a waiting widget" | "No issue" | "No session" | "octocat" | "+" | "4" | "-" | "1" | "waiting" | "rework"',
      },
      {
        box: [36, 1152, 1152],
        parts:
          '"Jun 1, 1:00 AM" | link "widgets#1" | "feat: a shipped widget" | "ACME-1 · P0" | "No session" | "octocat" | "+" | "12" | "-" | "3" | button "Open deploy run #500" | "Jun 1, 1:40 AM" | "40m"',
      },
    ],
  },
};

const ASSIGNEE_BADGE = 32;

const REPOSITORY_LINE = 32;

function priorityAtTheHead(parts: string): string {
  return parts.replace(/"([^"]*)" \| combobox "Priority of [A-Z]+-\d+"/g, 'button "$1"');
}

test.describe("R8's rows and cards", () => {
  test.use({ locale: "en-US", timezoneId: "UTC" });

  // SLOW(>=2s): six pages over two seeded fixtures, each list read until it is the base's.
  test("the Board's cards and the rows of the Agents page, the project List and the Delivery list draw the parts and the size they had at the base @phone", async ({
    page,
  }, testInfo) => {
    test.setTimeout(120_000);
    const atTheBase = ITEMS_AT_THE_BASE[testInfo.project.name];
    if (atTheBase === undefined) {
      throw new Error(`no reading at the base for the ${testInfo.project.name} project`);
    }
    const { issue } = await seedRealStackSurfaces();
    await seedSurfaces();
    if (!isPhoneProject(testInfo)) await page.setViewportSize({ height: 900, width: 1440 });
    const main = page.getByTestId("main-content");
    const lists: {
      name: ItemList;
      noun: string;
      open: () => Promise<void>;
      items: Locator;
      list: string;
    }[] = [
      {
        name: "project Board",
        noun: "card",
        open: () => openIssuesTab(page, "CORE", "Board"),
        items: main.locator("[data-board-card]"),
        list: "[data-board-column]",
      },
      {
        name: "project List",
        noun: "row",
        open: () => openIssuesTab(page, "CORE", "List"),
        items: main.locator("[data-issue-row]"),
        list: "table",
      },
      {
        name: "Agents page",
        noun: "row",
        open: async () => {
          await page.goto("/agents");
        },
        items: main.locator("[data-agent-row]:not([hidden])"),
        list: "[data-agents-list]",
      },
      {
        name: "Delivery list",
        noun: "row",
        open: async () => {
          await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list`);
        },
        items: main.locator("tbody tr[aria-rowindex]"),
        list: "table",
      },
    ];
    const changed: string[] = [];
    for (const { items, list, name, noun, open } of lists) {
      await open();
      await expect(items.first(), `the ${name} draws no ${noun}`).toBeVisible();
      const base = atTheBase[name];
      const lined = base.some((was) => was.box[0] === "lines");
      const differences = (drawn: readonly DrawnItem[], heights: readonly number[]): string[] => {
        const differs: string[] = [];
        if (drawn.length !== base.length) {
          differs.push(
            `the ${name} draws ${drawn.length} ${noun}s, and ${base.length} at the base`
          );
        }
        for (const [index, was] of base.entries()) {
          const item = drawn[index];
          if (item === undefined) continue;
          const at = `the ${name}'s ${noun} ${index + 1}`;
          if (item.parts !== priorityAtTheHead(was.parts)) {
            differs.push(
              `${at} draws ${item.parts}, and at the base ${was.parts}, which is ${priorityAtTheHead(was.parts)} with the priority's list`
            );
          }
          const [height, width, listWidth] = was.box;
          const ruled = height === "lines";
          for (const [size, now, then, from] of [
            [
              "height",
              item.box[0],
              ruled ? (heights[index] ?? Number.NaN) : height,
              ruled ? "by its lines and the base's classes" : "at the base",
            ],
            ["width", item.box[1], width, "at the base"],
            ["list's width", item.box[2], listWidth, "at the base"],
          ] as const) {
            if (!(Math.abs(now - then) <= 0.5)) {
              differs.push(
                `${at}'s ${size} is ${now}px, and ${Math.round(then * 100) / 100}px ${from}`
              );
            }
          }
        }
        return differs;
      };
      let found = [`the ${name} was never read`];
      await expect
        .poll(async () => {
          const drawn = await drawnItems(items, list);
          const heights =
            lined && (name === "project Board" || name === "Agents page")
              ? await linedHeights(items, name)
              : [];
          found = differences(drawn, heights);
          return found;
        })
        .toEqual([])
        .catch(() => undefined);
      changed.push(...found);
    }

    await page.setViewportSize({ height: 768, width: 1024 });
    const lines: [line: string, height: number, held: number, from: string][] = [];

    await putProjectDefaultRepository("CORE", "acme/widgets");
    await page.goto(`/issues/${issue}`);
    await openIssueDetails(page);
    const assigneeControl = page.getByLabel(`Assignee of ${issue}`);
    const repositoryControl = page.getByLabel(`Repository of ${issue}`);
    await expect(assigneeControl, "the issue header draws no Assignee at 1024x768").toBeVisible();
    await expect(
      repositoryControl,
      "the issue header draws no Repository at 1024x768"
    ).toBeVisible();
    lines.push(
      [
        "the issue header's Assignee badge",
        await assigneeControl.evaluate(
          (control) =>
            Math.round((control.parentElement?.getBoundingClientRect().height ?? 0) * 100) / 100
        ),
        ASSIGNEE_BADGE,
        "at the base",
      ],
      [
        "the Repository row's value in the issue header's Details",
        await repositoryControl.evaluate(
          (control) =>
            Math.round(
              (control.parentElement?.parentElement?.getBoundingClientRect().height ?? 0) * 100
            ) / 100
        ),
        REPOSITORY_LINE,
        "in the shared trigger's box",
      ]
    );
    for (const [line, height, held, from] of lines) {
      if (Math.abs(height - held) > 0.5) {
        changed.push(`${line} at 1024x768 is ${height}px, and ${held}px ${from}`);
      }
    }
    expect(
      changed,
      "a card or row draws other parts, or a box of another size, than it drew at the base, or the Repository line is not the shared trigger's box"
    ).toEqual([]);
  });
});

interface WheelRecord {
  steps: number;
  readonly places: [number, number][];
  readonly entered: [number, string | null][];
}

declare global {
  interface Window {
    __wheelRecord?: { readonly record: WheelRecord; readonly stop: AbortController };
  }
}

// SLOW(>=2s): 120 issues and 120 pull requests seeded, and two tables each scrolled by 25 wheel
test("a table that holds the keyboard focus scrolls freely, and the focus moves to no row the reader did not pick @firefox @webkit", async ({
  page,
}) => {
  test.setTimeout(150_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  const main = page.getByTestId("main-content");

  const wheelOver = async (box: Locator, rowAttribute: string, picked: string) => {
    await box.scrollIntoViewIfNeeded();
    // `scrollIntoViewIfNeeded` waited above for the box to be visible and stable, so it has a box.
    const area = await box.boundingBox();
    if (area === null) throw new Error("the table's box is not on screen");
    await page.mouse.move(area.x + 4, area.y + area.height / 2);
    const start = await settledScrollTop(box, WHEEL_STILL_FRAMES);
    await box.evaluate((node, attribute) => {
      const record: WheelRecord = { entered: [], places: [], steps: 0 };
      const stop = new AbortController();
      node.addEventListener("wheel", () => record.steps++, { passive: true, signal: stop.signal });
      node.addEventListener("scroll", () => record.places.push([record.steps, node.scrollTop]), {
        signal: stop.signal,
      });
      document.addEventListener(
        "focusin",
        (event) => {
          const row =
            event.target instanceof Element ? event.target.closest(`[${attribute}]`) : null;
          record.entered.push([record.steps, row?.getAttribute(attribute) ?? null]);
        },
        { capture: true, signal: stop.signal }
      );
      window.__wheelRecord = { record, stop };
    }, rowAttribute);
    for (let step = 1; step <= 25; step++) await page.mouse.wheel(0, 100);
    const end = await settledScrollTop(box, WHEEL_STILL_FRAMES);
    // The box held still above, so the page's record already holds every step and focus entry.
    const { entered, places } = await page.evaluate(() => {
      const kept = window.__wheelRecord;
      if (kept === undefined) throw new Error("the page kept no record of the wheel steps");
      kept.stop.abort();
      delete window.__wheelRecord;
      return kept.record;
    });
    const readings: (readonly [number, number])[] = [[0, start], ...places, [25, end]];
    const wrong: string[] = [];
    for (const [index, [steps, top]] of readings.entries()) {
      const before = readings[index - 1]?.[1] ?? top;
      if (top < before - 1) {
        wrong.push(`after wheel step ${steps} the box went back from ${before} to ${top}`);
      }
    }
    for (const [steps, row] of entered) {
      if (row !== null && row !== picked) {
        wrong.push(`after wheel step ${steps} the focus went into ${row}`);
      }
    }
    // The box held still for three frames above, so the focus no longer moves on its own.
    const focused = await focusedRowOf(page, rowAttribute);
    if (focused !== null && focused !== picked) wrong.push(`the focus ends in ${focused}`);
    const moved = end - start;
    if (moved < 1_500) wrong.push(`the box ended ${moved} px below where it started`);
    const ended = await page.evaluate(() => document.activeElement?.tagName ?? "nothing");
    return { ended, readings: readings.map(([, top]) => Math.round(top)), wrong };
  };

  await createProject({ key: "CORE", name: "Core" });
  for (let batch = 0; batch < 120; batch += 10) {
    await Promise.all(
      Array.from({ length: 10 }, (_, offset) =>
        createIssue({ project: "CORE", title: `Scrolled row ${batch + offset + 1}` })
      )
    );
  }
  await openIssuesTab(page, "CORE", "List");
  const pager = control(main, CONTROL.pager);
  await expect(pager).toContainText("120 of 120 issues");
  const perPage = listTrigger(pager, "Rows per page");
  await pickFromList(perPage, "250 per page");
  await expect(page).toHaveURL(/[?&]size=250/);
  const listBox = control(main, CONTROL.dataTable);
  const listRows = listBox.locator("[data-issue-row]");
  // `getAttribute` waits for the third row to attach, and a row carries its key from its first
  // render, so the key read is that row's own.
  const picked = (await listRows.nth(2).getAttribute("data-issue-row")) ?? "";
  const pickedBox = listBox.getByRole("checkbox", { exact: true, name: `Select ${picked}` });
  await pickedBox.click();
  const bar = control(main, CONTROL.selectionBar);
  await expect(bar).toContainText("1 selected");
  expect(await focusedRowOf(page, "data-issue-row"), "the click left the focus in no row").toBe(
    picked
  );
  const list = await wheelOver(listBox, "data-issue-row", picked);
  console.log(
    `project List, ${picked}'s checkbox clicked: ${list.readings.join(" ")}; the focus ends on ${list.ended}`
  );
  expect(list.wrong, `project List: ${list.wrong.join("; ")}`).toEqual([]);
  await page.keyboard.press("x");
  await listBox.evaluate((node) => {
    node.scrollTop = 0;
  });
  await expect(pickedBox).toBeChecked();
  await expect(bar).toContainText("1 selected");

  await seedDeliveryFixture();
  await sql(
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     )
     SELECT 'acme/widgets', 100 + n, 'feat: scrolled widget ' || n,
            'https://github.com/acme/widgets/pull/' || (100 + n), 'octocat',
            timestamptz '2024-06-01T04:00:00Z' + n * interval '1 minute',
            timestamptz '2024-06-01T06:00:00Z' + n * interval '1 minute',
            1, 1, false, null, ARRAY[]::text[], false
       FROM generate_series(1, 120) AS n`
  );
  await page.goto(`/delivery?${DELIVERY_WINDOW}&mode=list`);
  const prBox = control(main, CONTROL.dataTable);
  const pickedRow = prBox.locator("tbody tr[data-pr-row]").nth(2);
  await expect(pickedRow).toBeVisible();
  const pickedPR = (await pickedRow.getAttribute("data-pr-row")) ?? "";
  await pickedRow.focus();
  const delivery = await wheelOver(prBox, "data-pr-row", pickedPR);
  console.log(
    `Delivery list, ${pickedPR} focused: ${delivery.readings.join(" ")}; the focus ends on ${delivery.ended}`
  );
  expect(delivery.wrong, `Delivery list: ${delivery.wrong.join("; ")}`).toEqual([]);
});

test("with a field narrowing and a search on, choosing Blocked on you lists exactly the number it shows", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const mine: string[] = [];
  for (const title of ["Ledger rollout", "Mirror retries", "Clock drift"]) {
    const issue = await createIssue({ project: "CORE", title });
    if (mine.length === 0) await patchIssue(issue.key, { priority: 0 });
    const ask = await createAsk(issue.key, { question: `${title}?` }, SURFACE_SESSION);
    mine.push(ask.id);
  }

  await page.goto("/?priority=P0&q=ledger&sort=urgency&group=waiting-on");
  const rows = page.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(1);
  const blocked = page.getByRole("button", { name: /^Blocked on you: 3 items/ });
  await expect(blocked).toHaveText("Blocked on you 3");

  await blocked.click();
  await expect(page).toHaveURL(/[?&]section=needs-you(&|$)/);
  await expect(page, "the press left a field narrowing or the search on").not.toHaveURL(
    /[?&](priority|q)=/
  );
  await expect(page).toHaveURL(/[?&]sort=urgency(&|$)/);
  await expect(page).toHaveURL(/[?&]group=waiting-on(&|$)/);
  await expect(page.getByRole("searchbox", { name: "Search asks" })).toHaveValue("");
  await expect(
    rows,
    "the list holds a different number of asks than the control shows"
  ).toHaveCount(3);
  expect([...(await drawnIds(page))].sort()).toEqual([...mine].sort());
});

// SLOW(>=2s): 60 issues seeded, the List opened, a middle row marked and unmarked and then closed
test("a row a live update removes while it holds the focus hands the focus to no other row and scrolls nothing @webkit", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  for (let batch = 0; batch < 60; batch += 10) {
    await Promise.all(
      Array.from({ length: 10 }, (_, offset) =>
        createIssue({ project: "CORE", title: `Removed row ${batch + offset + 1}` })
      )
    );
  }
  await openIssuesTab(page, "CORE", "List");
  const main = page.getByTestId("main-content");
  const listBox = control(main, CONTROL.dataTable);
  await expect(listBox.locator("[data-issue-row]").first()).toBeVisible();
  await listBox.evaluate((node) => {
    node.scrollTop = Math.round(node.scrollHeight / 2);
  });
  await settledScrollTop(listBox, WHEEL_STILL_FRAMES);
  const middleRow = () =>
    listBox.evaluate((node) => {
      const within = node.getBoundingClientRect();
      const mid = [...node.querySelectorAll<HTMLElement>("[data-issue-row]")].find((row) => {
        const box = row.getBoundingClientRect();
        return box.top >= within.top + 40 && box.bottom <= within.bottom - 40;
      });
      return mid?.dataset.issueRow ?? null;
    });
  await expect
    .poll(middleRow, { message: "no row sits wholly in the middle of the box" })
    .not.toBeNull();
  const picked = await settledValue("the issue table's middle row", middleRow);
  if (picked === null) throw new Error("no row sits wholly in the middle of the box");
  const pickedBox = listBox.getByRole("checkbox", { exact: true, name: `Select ${picked}` });
  const bar = control(main, CONTROL.selectionBar);
  await pickedBox.click();
  await expect(bar).toBeVisible();
  await pickedBox.click();
  await pickedBox.evaluate((node) => (node as HTMLElement).focus({ preventScroll: true }));
  await expect(pickedBox).toBeFocused();
  await expect(bar).toHaveCount(0);
  const beforeTop = await listBox.evaluate((node) => node.scrollTop);
  const beforeY = await page.evaluate(() => window.scrollY);
  await patchIssue(picked, { status: "done" }, { login: "bob" });
  await expect(page.locator(`[data-issue-row="${picked}"]`)).toHaveCount(0);
  const inRow = await page.evaluate(
    () => document.activeElement?.closest("[data-issue-row]") != null
  );
  const afterTop = await listBox.evaluate((node) => node.scrollTop);
  const afterY = await page.evaluate(() => window.scrollY);
  expect(inRow, "the focus landed in a row the reader did not pick").toBe(false);
  expect(Math.abs(afterTop - beforeTop), "the box scrolled").toBeLessThanOrEqual(1);
  expect(Math.abs(afterY - beforeY), "the window scrolled").toBeLessThanOrEqual(1);
  await page.keyboard.press("x");
  await expect(bar).toHaveCount(0);
});

// SLOW(>=2s): the Session groups dialog opened at two widths, a group made and renamed in each.
test("a group card's Rename by Enter keeps the keyboard focus once its write lands, in the Session groups dialog @webkit", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await seedSessionGroupsFixture();
  for (const [height, width, session] of [
    [900, 1440, "Planner, first run"],
    [664, 390, "Planner, second run"],
  ] as const) {
    const name = `Crew at ${width}`;
    await page.setViewportSize({ height, width });
    await page.goto("/delivery?mode=list");
    await expect(page.getByText("3 PRs in current filter/window")).toBeVisible();
    await openFilterPanel(page);
    await page.getByRole("button", { name: "Edit groups" }).click();
    const editor = page.getByRole("dialog", { name: "Session groups" });
    await editor.getByRole("checkbox", { exact: true, name: session }).check();
    await editor.getByLabel("New group name").fill(name);
    await editor.getByRole("button", { name: "Create group" }).click();
    const card = editor.getByRole("group", { name });
    await expect(card.getByRole("button", { name: "Delete group" })).toBeEnabled();
    const renamed = `${name}, renamed`;
    await card.getByLabel("Name", { exact: true }).fill(renamed);
    await card.getByRole("button", { exact: true, name: "Rename" }).focus();
    await page.keyboard.press("Enter");
    const drawn = editor.getByRole("group", { name: renamed });
    await expect(
      drawn.getByRole("button", { name: "Delete group" }),
      `${width} px: the rename was never drawn`
    ).toBeEnabled();
    await expect(
      drawn.getByRole("button", { exact: true, name: "Rename" }),
      `${width} px: Rename lost the keyboard focus once its write landed`
    ).toBeFocused();
  }
});

// SLOW(>=2s): the Delivery page opened eight times, at two widths, by two presses, with its Window
test("clear brush window pressed with the Window control scrolled out of sight scrolls the Delivery page nothing and hands the focus to no control out of sight @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await seedDeliveryFixture();
  const brushed = `/delivery?${TIMELINE_FIXTURE_QUERY}&ws=2024-06-01T06%3A00%3A00Z&we=2024-06-01T18%3A00%3A00Z`;
  const wrong: string[] = [];
  for (const size of [
    { height: 560, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const placed of ["out of sight", "in sight"] as const) {
      for (const press of ["Enter", "click"] as const) {
        const at = `${size.width}x${size.height}, the Window control ${placed}, by ${press}`;
        await page.goto(brushed);
        const header = page.locator("header", {
          has: page.getByRole("heading", { level: 1, name: "Delivery timeline" }),
        });
        const clear = header.getByRole("button", { exact: true, name: "clear brush window" });
        const windowSelect = listTrigger(header, "Window");
        await expect(clear, `${at}: the brush drew no clear brush window`).toBeVisible();
        await expect(page.getByTestId("delivery-chart")).toBeVisible();
        const markScrollBox = () =>
          windowSelect.evaluate((node) => {
            for (const marked of document.querySelectorAll("[data-case-scroller]")) {
              marked.removeAttribute("data-case-scroller");
            }
            let scroller: Element = document.scrollingElement ?? document.documentElement;
            for (let box = node.parentElement; box !== null; box = box.parentElement) {
              const { overflowY } = getComputedStyle(box);
              if (
                (overflowY === "auto" || overflowY === "scroll") &&
                box.scrollHeight > box.clientHeight
              ) {
                scroller = box;
                break;
              }
            }
            scroller.setAttribute("data-case-scroller", "");
            return {
              document: scroller === document.scrollingElement,
              height: scroller.scrollHeight,
            };
          });
        await expect
          .poll(async () => {
            const was = await markScrollBox();
            await nextFrames(page);
            const now = await markScrollBox();
            return was.document === now.document && was.height === now.height;
          })
          .toBe(true);
        // The reader's own scroll, of that box: the select's foot 2 px above the box's visible
        // top, the button on the line under it wholly in sight; or the select's top 24 px under
        // that top. Read with the window's own scroll, so that a hand-off that scrolls either one
        // is caught at every width, as the row read the page before main's #4631.
        const before = await windowSelect.evaluate((node, out) => {
          const scroller =
            document.querySelector("[data-case-scroller]") ??
            document.scrollingElement ??
            document.documentElement;
          const sightTop =
            scroller === document.scrollingElement ? 0 : scroller.getBoundingClientRect().top;
          const box = node.getBoundingClientRect();
          scroller.scrollTop += out ? box.bottom - sightTop + 2 : box.top - sightTop - 24;
          return {
            box: Math.round(scroller.scrollTop),
            document: scroller === document.scrollingElement,
            window: Math.round(window.scrollY),
          };
        }, placed === "out of sight");
        /** The top of what the reader sees of the page: the marked scroll box's, or the window's. */
        const sightTop = await page.evaluate(() => {
          const scroller = document.querySelector("[data-case-scroller]");
          return scroller === null || scroller === document.scrollingElement
            ? 0
            : Math.round(scroller.getBoundingClientRect().top);
        });
        const select = await windowSelect.evaluate((node) => {
          const box = node.getBoundingClientRect();
          return { bottom: Math.round(box.bottom), top: Math.round(box.top) };
        });
        // One read places the case: the reader's scroll above is synchronous, and nothing else draws.
        const button = await clear.evaluate((node) => {
          const box = node.getBoundingClientRect();
          return { bottom: Math.round(box.bottom), top: Math.round(box.top) };
        });
        const selectAsPlaced =
          placed === "out of sight"
            ? select.bottom < sightTop
            : select.top >= sightTop && select.bottom <= size.height;
        if (!selectAsPlaced || button.top < sightTop || button.bottom > size.height) {
          wrong.push(
            `${at}: the page could not be scrolled to the case (scroll box ${before.box}, scrollY ${before.window}, select ${select.top}..${select.bottom} px, button ${button.top}..${button.bottom} px)`
          );
          continue;
        }
        if (press === "Enter") {
          await clear.evaluate((node) => {
            if (node instanceof HTMLElement) node.focus({ preventScroll: true });
          });
          await page.keyboard.press("Enter");
        } else {
          await clear.click();
        }
        await expect(clear, `${at}: clear brush window stayed drawn`).toHaveCount(0);
        await expect(page, `${at}: the brush stayed in the address`).not.toHaveURL(/[?&]ws=/);
        await nextFrames(page);
        await nextFrames(page);
        const holder = await focusHolder(page);
        // Read after the same hand-offs as the read above, so where the focus is is settled.
        const landed = await page.evaluate((sightTop) => {
          const active = document.activeElement;
          const box = active?.getBoundingClientRect();
          const scroller =
            document.querySelector("[data-case-scroller]") ??
            document.scrollingElement ??
            document.documentElement;
          return {
            body: active === null || active === document.body,
            bottom: Math.round(box?.bottom ?? 0),
            meets:
              box !== undefined &&
              box.bottom > sightTop &&
              box.top < window.innerHeight &&
              box.right > 0 &&
              box.left < window.innerWidth,
            ownStop:
              active instanceof HTMLElement && active.matches('main, [data-testid="main-content"]'),
            scrolled: { box: Math.round(scroller.scrollTop), window: Math.round(window.scrollY) },
            top: Math.round(box?.top ?? 0),
          };
        }, sightTop);
        // Read after the same hand-offs as the reads above, so where the focus is is settled.
        const onSelect = await windowSelect.evaluate((node) => node === document.activeElement);
        const where = `${holder.name} at ${landed.top}..${landed.bottom} px, scroll box ${before.box} -> ${landed.scrolled.box}, scrollY ${before.window} -> ${landed.scrolled.window}`;
        if (!before.document && landed.scrolled.box !== before.box) {
          wrong.push(
            `${at}: the page's scroll box scrolled ${landed.scrolled.box - before.box} px, to ${where}`
          );
        }
        if (landed.scrolled.window !== before.window) {
          wrong.push(
            `${at}: the window scrolled ${landed.scrolled.window - before.window} px, to ${where}`
          );
        }
        if (landed.body) {
          wrong.push(`${at}: the focus is on the body, ${where}`);
        } else if (placed === "in sight" && !onSelect) {
          wrong.push(`${at}: the focus is on ${where}, not on the Window control`);
        } else if (!landed.ownStop && !landed.meets) {
          wrong.push(`${at}: the focus is on ${where}, out of sight`);
        }
      }
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): an epic of 44 issues seeded, and at two widths two of them taken out of it from the
test("a bulk action that takes the marked rows out of the project List's view hands the focus to the row now at their place, never the body or the pager @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Table epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  await createIssues(44, (index) => ({
    parent: epic.key,
    project: "CORE",
    title: `Epic row ${index}`,
  }));
  const view = `/projects/CORE/issues?f.epic=${encodeURIComponent(`${epic.key} · Table epic`)}`;
  const box = page.getByTestId("issues-table-scroll");
  const rows = page.locator("[data-issue-row]");
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const markOf = (key: string) =>
    page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
  const drawn = () =>
    page.evaluate(() => {
      const scroller = document.querySelector('[data-testid="issues-table-scroll"]');
      const frame = scroller?.getBoundingClientRect();
      const listed = [...document.querySelectorAll<HTMLElement>("[data-issue-row]")];
      const topOf = (row: HTMLElement) => row.getBoundingClientRect().top;
      listed.sort((one, other) => topOf(one) - topOf(other));
      const seen = (row: HTMLElement) => {
        const mark = row.querySelector('input[type="checkbox"]');
        if (mark === null || frame === undefined) return false;
        const own = mark.getBoundingClientRect();
        const above = Math.max(0, frame.top);
        const below = Math.min(window.innerHeight, frame.bottom);
        if (own.top < above || own.bottom > below) return false;
        const hit = document.elementFromPoint(own.left + own.width / 2, own.top + own.height / 2);
        return hit !== null && row.contains(hit);
      };
      return {
        order: listed.map((row) => row.getAttribute("data-issue-row") ?? ""),
        shown: listed.filter(seen).map((row) => row.getAttribute("data-issue-row") ?? ""),
      };
    });
  const landing = () =>
    page.evaluate(() => {
      const frame = document.querySelector<HTMLElement>('[data-testid="issues-table-scroll"]');
      const scrollTop = Math.round(frame?.scrollTop ?? 0);
      const scrollY = Math.round(window.scrollY);
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { inSight: false, name: "the body", row: null, scrollTop, scrollY, top: null };
      }
      const own = focused.getBoundingClientRect();
      const clip = frame?.getBoundingClientRect();
      const top = Math.max(0, clip?.top ?? 0);
      const bottom = Math.min(window.innerHeight, clip?.bottom ?? window.innerHeight);
      const label =
        focused instanceof HTMLInputElement || focused instanceof HTMLSelectElement
          ? focused.labels?.[0]?.textContent?.trim()
          : undefined;
      return {
        inSight:
          own.top >= top - 1 &&
          own.bottom <= bottom + 1 &&
          own.left >= -1 &&
          own.right <= window.innerWidth + 1,
        name:
          focused.getAttribute("aria-label") ||
          label ||
          focused.textContent?.trim().slice(0, 40) ||
          focused.tagName.toLowerCase(),
        row: focused.closest("[data-issue-row]")?.getAttribute("data-issue-row") ?? null,
        scrollTop,
        scrollY,
        top: Math.round(own.top),
      };
    });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    const where = `project List at ${size.width}x${size.height}, two rows taken out of the epic`;
    await page.setViewportSize(size);
    await page.goto(view);
    await expect.poll(() => rows.count()).toBeGreaterThanOrEqual(6);
    await box.evaluate((node) => {
      window.scrollBy(0, node.getBoundingClientRect().top - 60);
      node.scrollTop = (node.scrollHeight - node.clientHeight) / 2;
    });
    await settledScrollTop(page);
    await settledScrollTop(box);
    await expect.poll(async () => (await drawn()).shown.length).toBeGreaterThanOrEqual(3);
    const { order, shown } = await drawn();
    const at = order.indexOf(shown[Math.floor(shown.length / 2) - 1] ?? "");
    expect(
      at !== -1 && shown.includes(order[at + 1] ?? "") && at + 2 < order.length,
      `${where}: no two adjacent rows in sight mid-list (${shown.join(", ")})`
    ).toBe(true);
    const taken = [order[at] as string, order[at + 1] as string];
    const after = order[at + 2] as string;
    for (const key of [...taken].reverse()) {
      await markOf(key).focus();
      await page.keyboard.press("Space");
      await expect(markOf(key)).toBeChecked();
    }
    await expect(bar).toContainText("2 selected");
    await bar.getByRole("button", { exact: true, name: "Take out of epic" }).focus();
    await nextFrames(page);
    // One instant is the point: where the table and the window stand just before the press.
    const before = await landing();
    await page.keyboard.press("Enter");
    await expect(bar).toHaveCount(0);
    for (const key of taken) await expect(markOf(key)).toHaveCount(0);
    await nextFrames(page);
    await nextFrames(page);
    // One read is the answer: every hand-off of the press has run, and nothing else moves.
    const now = await landing();
    const numbers = `window.scrollY ${before.scrollY} -> ${now.scrollY}, table scrollTop ${before.scrollTop} -> ${now.scrollTop}`;
    if (now.row === null || taken.includes(now.row)) {
      wrong.push(`${where}: the focus is on ${now.name}, in no listed row (${numbers})`);
    } else if (!now.inSight) {
      wrong.push(
        `${where}: the focus is on ${now.name}, out of sight at ${now.top} px (${numbers})`
      );
    } else if (now.row !== after) {
      wrong.push(
        `${where}: the focus is on ${now.name}, not on "Select ${after}", the row now at the marked rows' place (${numbers})`
      );
    }
    if (now.scrollY !== before.scrollY || now.scrollTop !== before.scrollTop) {
      wrong.push(`${where}: the press scrolled, with the focus on ${now.name}: ${numbers}`);
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

test("the Inbox's agent narrowing draws the shared chip, as the row's other narrowings do", async ({
  page,
}) => {
  await seedAgents();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/?agent=${encodeURIComponent(plannerSession.session_id)}&type=question`);
  const row = controlRow(page.getByTestId("main-content"));
  const typeChip = row.getByRole("button", { exact: true, name: "Remove Type: Question filter" });
  await expect(typeChip).toBeVisible();
  await expect(row.getByText(/Planner/).first()).toBeVisible();
  // One read is the answer: both chips are drawn, and nothing redraws the row now.
  const type = await typeChip.evaluate((chip) => ({
    class: chip.getAttribute("class") ?? "",
    tag: chip.tagName.toLowerCase(),
  }));
  // One read is the answer: both chips are drawn, and nothing redraws the row now.
  const agentChips = await row.evaluate((node) =>
    [...node.querySelectorAll("a, button")]
      .map((chip) => ({
        class: chip.getAttribute("class") ?? "",
        control: chip.getAttribute("data-control"),
        name: (chip.getAttribute("aria-label") ?? "").trim(),
        tag: chip.tagName.toLowerCase(),
        text: (chip.textContent ?? "").trim(),
      }))
      .filter(
        (chip) =>
          `${chip.name} ${chip.text}`.includes("Planner") &&
          !chip.name.startsWith("Open live conversation with")
      )
  );
  const wrong: string[] = [];
  if (agentChips.length !== 1) {
    wrong.push(
      `the row draws ${agentChips.length} controls naming the Planner where its one chip is: ${agentChips.map((chip) => `${chip.tag} "${chip.name || chip.text}"`).join(", ")}`
    );
  }
  for (const chip of agentChips) {
    const what = `the agent's chip, ${chip.tag} "${chip.name || chip.text}"`;
    if (chip.control !== CONTROL.chip) {
      wrong.push(`${what}, carries data-control=${chip.control ?? "none"}, not "${CONTROL.chip}"`);
    }
    if (chip.tag !== type.tag || chip.class !== type.class) {
      wrong.push(
        `${what}, is not drawn as the Type chip is: <${chip.tag} class="${chip.class}"> against <${type.tag} class="${type.class}">`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): three live agents pinned again at each of two widths, and the Agents page opened
test("Unpin on a pinned agent keeps the keyboard focus on a control in sight, on the Agents page at 1440 and 390 @webkit", async ({
  page,
}) => {
  const pinnedAgent = (sessionId: string, title: string): FakeSession => ({
    capabilities: ["aside", "btw", "steer"],
    dir: `/workspaces/${title.toLowerCase()}`,
    last_seen: Date.now() - 5_000,
    machine_id: "pin-host",
    roles: [],
    session_id: sessionId,
    title,
  });
  const alpha = pinnedAgent("01a0e200-4848-7473-acc5-0000000000a5", "Alpha");
  const beta = pinnedAgent("01a0e200-4848-7473-acc5-0000000000b5", "Beta");
  const gamma = pinnedAgent("01a0e200-4848-7473-acc5-0000000000c5", "Gamma");
  const agents = [alpha, beta, gamma];
  await setLiveSessions(agents);
  const landing = () =>
    page.evaluate(() => {
      const scrollY = Math.round(window.scrollY);
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { height: 0, inSight: false, name: "the body", row: null, scrollY, top: null };
      }
      const own = focused.getBoundingClientRect();
      const words = (focused.getAttribute("aria-label") || focused.textContent || "")
        .replace(/\s+/g, " ")
        .trim()
        .slice(0, 40);
      return {
        height: Math.round(own.height),
        inSight:
          own.top >= -1 &&
          own.bottom <= window.innerHeight + 1 &&
          own.left >= -1 &&
          own.right <= window.innerWidth + 1,
        name: `${focused.tagName.toLowerCase()} "${words}"`,
        row: focused.closest("[data-agent-row]")?.getAttribute("data-agent-row") ?? null,
        scrollY,
        top: Math.round(own.top),
      };
    });
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const where = `Agents page at ${size.width}x${size.height}`;
    for (const agent of agents) await putAgentState(agent.session_id, { pinned: false });
    for (const agent of agents) await putAgentState(agent.session_id, { pinned: true });
    await page.goto("/agents");
    const unpin = agentRow(page, alpha.session_id).getByRole("button", {
      exact: true,
      name: "Unpin Alpha",
    });
    await expect(unpin).toBeVisible();
    await expect(
      agentRow(page, gamma.session_id).getByRole("button", { exact: true, name: "Unpin Gamma" })
    ).toBeVisible();
    await unpin.focus();
    await nextFrames(page);
    // One instant is the point: where the window stands just before the press.
    const before = await landing();
    await page.keyboard.press("Enter");
    await expect(
      agentRow(page, alpha.session_id).getByRole("button", { exact: true, name: "Pin Alpha" })
    ).toBeVisible();
    await expect
      .poll(async () => (await landing()).top !== null)
      .toBe(true)
      .catch(() => undefined);
    await settledScrollTop(page);
    // One read is the answer: every hand-off of the press has run, and the window holds still.
    const now = await landing();
    const rowTitle = agents.find((agent) => agent.session_id === now.row)?.title ?? now.row;
    const what = now.row === null ? now.name : `${now.name} in ${rowTitle}'s row`;
    const numbers = `window.scrollY ${before.scrollY} -> ${now.scrollY}`;
    if (now.top === null) {
      wrong.push(`${where}: after Enter on Unpin Alpha the focus is on the body (${numbers})`);
    } else if (!now.inSight) {
      wrong.push(
        `${where}: after Enter on Unpin Alpha the focus is on ${what}, out of sight at ${now.top} px in a ${size.height} px window (${numbers})`
      );
    }
    const allowed = now.height + 1;
    if (Math.abs(now.scrollY - before.scrollY) > allowed) {
      wrong.push(
        `${where}: after Enter on Unpin Alpha the window scrolled ${now.scrollY - before.scrollY} px, more than the landing's own height, to ${what} (${numbers})`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): an issue's references read answered, failed over its answer and retried, at each
test("a references Retry on the Artifacts tab keeps the keyboard focus while its read is out @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const reads = { held: [] as Route[], mode: "answer" as "answer" | "fail" | "hold", path: "" };
  await page.route(
    (url) => url.pathname === reads.path,
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      if (reads.mode === "hold") {
        reads.held.push(route);
        return;
      }
      if (reads.mode === "answer") return route.continue();
      await route.fulfill({
        body: JSON.stringify({ code: "INTERNAL", error: "The references read failed." }),
        contentType: "application/json",
        status: 500,
      });
    }
  );
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const where = `Artifacts tab at ${size.width}x${size.height}`;
    const issue = await createIssue({ project: "CORE", title: `Lease format at ${size.width}` });
    const source = await createIssue({ project: "OPS", title: `Mirror plan at ${size.width}` });
    await createMessage(source.key, { body: `Depends on dispatch://${issue.key}.` });
    reads.mode = "answer";
    reads.path = `/api/v1/issues/${issue.key}/references`;
    await page.goto(`/issues/${issue.key}/artifacts`);
    await expect(
      page.locator("summary").filter({ hasText: /^Referenced by \(1\)$/ })
    ).toBeVisible();
    reads.mode = "fail";
    await createMessage(source.key, { body: `Also dispatch://${issue.key}.` });
    const alert = page.getByRole("alert").filter({ hasText: "References unavailable" });
    await expect(alert).toBeVisible();
    await alert.getByRole("button", { exact: true, name: "Retry" }).focus();
    reads.mode = "hold";
    await page.keyboard.press("Enter");
    await expect.poll(() => reads.held.length, `${where}: Retry sent no read`).toBe(1);
    await nextFrames(page);
    await nextFrames(page);
    // One read is the answer: Retry's read is held, and its press's renders have all run.
    const holding = await focusPlace(page);
    if (holding.body) {
      wrong.push(`${where}: with the read Retry sent held the focus is on the body`);
    }
    reads.mode = "answer";
    for (const route of reads.held.splice(0)) await route.continue();
    await expect(alert).toHaveCount(0);
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

async function createIssues(
  count: number,
  input: (index: number) => Parameters<typeof createIssue>[0]
): Promise<void> {
  let next = 0;
  const writer = async () => {
    for (let index = next++; index < count; index = next++) await createIssue(input(index));
  };
  await Promise.all(Array.from({ length: Math.min(10, count) }, writer));
}

async function installClockKeepingFrames(page: Page): Promise<void> {
  await page.clock.install();
  await page.addInitScript(() => {
    const clock = Reflect.get(window, "__pwClock") as
      | {
          builtins?: {
            cancelAnimationFrame?: typeof cancelAnimationFrame;
            requestAnimationFrame?: typeof requestAnimationFrame;
          };
        }
      | undefined;
    const request = clock?.builtins?.requestAnimationFrame;
    const cancel = clock?.builtins?.cancelAnimationFrame;
    if (typeof request !== "function" || typeof cancel !== "function") return;
    window.requestAnimationFrame = request;
    window.cancelAnimationFrame = cancel;
    Reflect.set(window, "__browserFrames", true);
  });
}

async function expectBrowserFrames(page: Page): Promise<void> {
  expect(
    await page.evaluate(() => Reflect.get(window, "__browserFrames") === true),
    "the page's clock left no requestAnimationFrame of the browser's to put back (__pwClock.builtins)"
  ).toBe(true);
}

interface OfflineTakeOut {
  offline: boolean;
  frame: number;
  readonly focusins: { readonly element: Element; readonly frame: number }[];
  going: {
    readonly at: number;
    readonly frame: number;
    readonly atGoing: Element | null;
    atNextFrame: Element | null;
    nextFrameSeen: boolean;
  } | null;
}

declare global {
  interface Window {
    __offlineTakeOut?: OfflineTakeOut;
  }
}

// SLOW(>=2s): an epic of 44 issues seeded, and at two widths two of them taken out of it with the
test("offline, Take out of epic hands the focus to the marked row's checkbox in the render the bar goes, never the body or the pager @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Table epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  await createIssues(44, (index) => ({
    parent: epic.key,
    project: "CORE",
    title: `Epic row ${index}`,
  }));
  const view = `/projects/CORE/issues?f.epic=${encodeURIComponent(`${epic.key} · Table epic`)}`;
  const box = page.getByTestId("issues-table-scroll");
  const rows = page.locator("[data-issue-row]");
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const markOf = (key: string) =>
    page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
  const drawn = () =>
    page.evaluate(() => {
      const scroller = document.querySelector('[data-testid="issues-table-scroll"]');
      const frame = scroller?.getBoundingClientRect();
      const listed = [...document.querySelectorAll<HTMLElement>("[data-issue-row]")];
      const topOf = (row: HTMLElement) => row.getBoundingClientRect().top;
      listed.sort((one, other) => topOf(one) - topOf(other));
      const seen = (row: HTMLElement) => {
        const mark = row.querySelector('input[type="checkbox"]');
        if (mark === null || frame === undefined) return false;
        const own = mark.getBoundingClientRect();
        const above = Math.max(0, frame.top);
        const below = Math.min(window.innerHeight, frame.bottom);
        if (own.top < above || own.bottom > below) return false;
        const hit = document.elementFromPoint(own.left + own.width / 2, own.top + own.height / 2);
        return hit !== null && row.contains(hit);
      };
      return {
        order: listed.map((row) => row.getAttribute("data-issue-row") ?? ""),
        shown: listed.filter(seen).map((row) => row.getAttribute("data-issue-row") ?? ""),
      };
    });
  const landing = (marked: string) =>
    page.evaluate((key) => {
      const frame = document.querySelector<HTMLElement>('[data-testid="issues-table-scroll"]');
      const mark = document.querySelector(`[data-issue-row="${key}"] input[type="checkbox"]`);
      const markTop = mark === null ? null : Math.round(mark.getBoundingClientRect().top);
      const scrollTop = Math.round(frame?.scrollTop ?? 0);
      const scrollY = Math.round(window.scrollY);
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { inSight: false, markTop, name: "the body", scrollTop, scrollY };
      }
      const own = focused.getBoundingClientRect();
      const clip = frame?.getBoundingClientRect();
      const top = Math.max(0, clip?.top ?? 0);
      const bottom = Math.min(window.innerHeight, clip?.bottom ?? window.innerHeight);
      const kind =
        focused instanceof HTMLInputElement ? focused.type : focused.tagName.toLowerCase();
      const label =
        focused.getAttribute("aria-label") ||
        (focused as HTMLInputElement).labels?.[0]?.textContent?.trim() ||
        (focused.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
      return {
        inSight:
          own.top >= top - 1 &&
          own.bottom <= bottom + 1 &&
          own.left >= -1 &&
          own.right <= window.innerWidth + 1,
        markTop,
        name: `${kind} "${label}"`,
        scrollTop,
        scrollY,
      };
    }, marked);
  const barRecord = () =>
    page.evaluate(() => {
      const named = (element: Element | null) => {
        if (element === null || element === document.body) return "the body";
        const kind =
          element instanceof HTMLInputElement ? element.type : element.tagName.toLowerCase();
        const label =
          element.getAttribute("aria-label") ||
          (element as HTMLInputElement).labels?.[0]?.textContent?.trim() ||
          (element.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
        return `${kind} "${label}"`;
      };
      const kept = window.__offlineTakeOut;
      const going = kept?.going ?? null;
      return {
        atGoing: going === null ? null : named(going.atGoing),
        atNextFrame: going?.nextFrameSeen === true ? named(going.atNextFrame) : null,
        focusins: (kept?.focusins ?? []).map(
          (focusin) => `${named(focusin.element)} at frame ${focusin.frame}`
        ),
        goneAt: going?.at ?? null,
        goneFrame: going?.frame ?? null,
      };
    });
  const wrong: string[] = [];
  await installClockKeepingFrames(page);
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    const where = `project List at ${size.width}x${size.height}, two rows taken out of the epic offline`;
    await page.setViewportSize(size);
    await page.goto(view);
    await expectBrowserFrames(page);
    await expect.poll(() => rows.count()).toBeGreaterThanOrEqual(6);
    await box.evaluate((node) => {
      window.scrollBy(0, node.getBoundingClientRect().top - 60);
      node.scrollTop = (node.scrollHeight - node.clientHeight) / 2;
    });
    await settledScrollTop(page);
    await settledScrollTop(box);
    await expect.poll(async () => (await drawn()).shown.length).toBeGreaterThanOrEqual(3);
    const { order, shown } = await drawn();
    const at = order.indexOf(shown[Math.floor(shown.length / 2) - 1] ?? "");
    expect(
      at !== -1 && shown.includes(order[at + 1] ?? ""),
      `${where}: no two adjacent rows in sight mid-list (${shown.join(", ")})`
    ).toBe(true);
    const taken = [order[at] as string, order[at + 1] as string];
    const last = taken[0] as string;
    for (const key of [...taken].reverse()) {
      await markOf(key).focus();
      await page.keyboard.press("Space");
      await expect(markOf(key)).toBeChecked();
    }
    await expect(bar).toContainText("2 selected");
    await bar.getByRole("button", { exact: true, name: "Take out of epic" }).focus();
    await nextFrames(page);
    const context = page.context();
    const written = new RegExp(`^/api/v1/issues/(${taken.join("|")})$`);
    const answers: { response: APIResponse; route: Route }[] = [];
    const heldReads: Route[] = [];
    let writing = false;
    let landed = false;
    await page.route(
      (url) => url.pathname === "/api/v1/issues" || written.test(url.pathname),
      async (route) => {
        const request = route.request();
        if (request.method() === "GET" && new URL(request.url()).pathname === "/api/v1/issues") {
          if (!writing) return route.fallback();
          heldReads.push(route);
          return;
        }
        if (request.method() !== "PATCH") return route.fallback();
        writing = true;
        answers.push({ response: await route.fetch(), route });
        if (answers.length < taken.length) return;
        await context.setOffline(true);
        await page.waitForFunction(() => window.__offlineTakeOut?.offline === true);
        for (const answer of answers) await answer.route.fulfill({ response: answer.response });
        landed = true;
      }
    );
    try {
      await page.evaluate(() => {
        const kept: OfflineTakeOut = { focusins: [], frame: 0, going: null, offline: false };
        window.__offlineTakeOut = kept;
        const tick = () => {
          kept.frame += 1;
          requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
        window.addEventListener("offline", () => {
          kept.offline = true;
        });
        document.addEventListener("focusin", (event) => {
          if (event.target instanceof Element) {
            kept.focusins.push({ element: event.target, frame: kept.frame });
          }
        });
        const watcher = new MutationObserver(() => {
          if (document.querySelector('[role="toolbar"][aria-label="Selected issues"]') !== null)
            return;
          watcher.disconnect();
          const going = {
            at: Date.now(),
            atGoing: document.activeElement,
            atNextFrame: null as Element | null,
            frame: kept.frame,
            nextFrameSeen: false,
          };
          kept.going = going;
          requestAnimationFrame(() => {
            going.atNextFrame = document.activeElement;
            going.nextFrameSeen = true;
          });
        });
        watcher.observe(document.body, { childList: true, subtree: true });
      });
      // One instant is the point: where the table, the window and the marked row stand just
      // before the press.
      const before = await landing(last);
      // The press's time on the page's clock, against which the bar's going is timed.
      const pressed = await page.evaluate(() => Date.now());
      await page.keyboard.press("Enter");
      await expect
        .poll(() => landed, { message: `${where}: the two writes never both landed` })
        .toBe(true);
      await expect(
        page.getByRole("status").filter({ hasText: "Took 2 issues out of their epics." }),
        `${where}: the List never said what Take out of epic did`
      ).toBeVisible();
      // One instant on purpose: a bar already gone went when the List's read settled, owing no deadline.
      const barStands = (await bar.count()) > 0;
      if (barStands) await page.clock.fastForward(REQUEST_DEADLINE_MS);
      await expect(bar)
        .toHaveCount(0)
        .catch(() => undefined);
      await nextFrames(page);
      await nextFrames(page);
      await page.waitForFunction(() => {
        const going = window.__offlineTakeOut?.going;
        return going == null || going.nextFrameSeen;
      });
      // One read once every hand-off has run and the frame after the bar's going was drawn:
      // nothing else moves the focus or scrolls the page while the browser stays offline.
      const log = await barRecord();
      // One read of where the focus rests, taken after the record and in the same still page.
      const now = await landing(last);
      const expected = `checkbox "Select ${last}"`;
      const numbers = `window.scrollY ${before.scrollY} -> ${now.scrollY}, table scrollTop ${before.scrollTop} -> ${now.scrollTop}, the checkbox of ${last} at ${before.markTop} -> ${now.markTop} px`;
      const way =
        log.goneAt === null
          ? "never"
          : log.goneAt - pressed < REQUEST_DEADLINE_MS
            ? `as its writes landed, ${log.goneAt - pressed} ms after the press, its read settled with the browser offline`
            : `at the request deadline, ${log.goneAt - pressed} ms after the press`;
      const moves = `the focus after the press: ${log.focusins.join(" -> ") || "nowhere"}`;
      if (log.goneAt === null) {
        wrong.push(
          `${where}: the selection bar never went; the focus rests on ${now.name} (${moves})`
        );
      } else if (log.atGoing !== expected && log.atNextFrame !== expected) {
        wrong.push(
          `${where}: the bar went ${way}, in frame ${log.goneFrame}, with the focus on ${log.atGoing}, and the next frame drew it on ${log.atNextFrame ?? "no frame seen"}, not on ${expected} (${moves})`
        );
      }
      if (now.name !== expected) {
        wrong.push(
          `${where}: once the bar went ${way}, the focus rests on ${now.name}, not on ${expected} (${moves}; ${numbers})`
        );
      } else if (!now.inSight) {
        wrong.push(
          `${where}: once the bar went ${way}, the focus rests on ${expected}, out of sight (${numbers})`
        );
      }
      if (now.scrollY !== before.scrollY) {
        wrong.push(`${where}: once the bar went ${way}, the window scrolled (${numbers})`);
      }
      const markStood =
        now.markTop !== null &&
        before.markTop !== null &&
        Math.abs(now.markTop - before.markTop) <= 1;
      if (now.scrollTop !== before.scrollTop && !markStood) {
        wrong.push(`${where}: once the bar went ${way}, the table's box scrolled (${numbers})`);
      }
    } finally {
      await context.setOffline(false);
      for (const route of heldReads) {
        await route.abort("internetdisconnected").catch(() => undefined);
      }
      await page.unrouteAll({ behavior: "ignoreErrors" });
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): the Delivery page opened three times in a fixture, with its live socket held, closed and open.
test("the Delivery page's Filter panel draws no count beside a verdict before the timeline answers, nor after its socket fails", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await seedDeliveryFixture();
  const main = page.getByTestId("main-content");
  const verdicts = async (facet: "Rework" | "Deployed", count: number): Promise<string[]> => {
    const panel = await openFilterPanel(page, main);
    await panel.getByRole("button", { name: new RegExp(`^${facet}: `) }).click();
    const options = page.getByRole("listbox", { name: `${facet} options` }).getByRole("option");
    await expect(options).toHaveCount(count);
    const names = await options.evaluateAll((elements) =>
      elements.map((element) => element.getAttribute("aria-label") ?? element.textContent ?? "")
    );
    await page.keyboard.press("Escape");
    await closeControlPanel(main);
    return names;
  };
  const wrong: string[] = [];
  let mode: "open" | "held" | "closed" = "open";
  await page.routeWebSocket(isLiveSocketUrl, (socket) => {
    if (mode === "open") socket.connectToServer();
    if (mode === "closed") void socket.close({ code: 1011, reason: "test network drop" });
  });
  await page.goto(`/delivery?${DELIVERY_WINDOW}`);
  await expect(main.getByRole("img", { name: /^Delivery timeline/ })).toBeVisible();
  expect(await verdicts("Rework", 2)).toEqual(["value, 1 PR", "rework, 1 PR"]);
  for (const how of ["held", "closed"] as const) {
    mode = how;
    await page.goto(`/delivery?${DELIVERY_WINDOW}`);
    for (const [facet, count] of [
      ["Rework", 2],
      ["Deployed", 3],
    ] as const) {
      const counted = (await verdicts(facet, count)).filter((name) => /\d+ PRs?$/u.test(name));
      wrong.push(
        ...counted.map(
          (name) => `socket ${how}: ${facet} offers "${name}" before the timeline answered`
        )
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): the Inbox and its Dismissed view opened six times over two asks and four threads, with the one read held, refused and answered.
test("the Inbox's Type list draws no count for any type while the thread read is out or refused", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 2; index++) {
    const issue = await createIssue({ project: "CORE", title: `Ask item ${index}` });
    await createAsk(
      issue.key,
      { question: `Item ${index}: what is the rule?`, urgency: "med" },
      SURFACE_SESSION
    );
  }
  for (const title of ["Nightly mirror", "Weekly digest"]) {
    const issue = await createIssue({ project: "CORE", title });
    await seedCommentThread(issue.key, `${title}: when does it run?`, "It moved to 03:00.");
  }
  const main = page.getByTestId("main-content");
  const rows = main.locator("[data-inbox-row]");
  const typeOptions = async (): Promise<string[]> => {
    await openFilterPanel(page, main);
    await page.getByRole("button", { name: "Filter by type" }).click();
    const options = page.getByRole("listbox", { name: "Type options" }).getByRole("option");
    await expect(options).toHaveCount(6);
    const names = await options.evaluateAll((elements) =>
      elements.map(
        (element) => element.getAttribute("aria-label") ?? element.textContent?.trim() ?? ""
      )
    );
    await page.keyboard.press("Escape");
    await closeControlPanel(main);
    return names;
  };
  const threadRead = (url: URL) =>
    url.pathname === "/api/v1/me/replies" && url.searchParams.get("state") === "inbox";
  const wrong: string[] = [];
  try {
    for (const how of ["held", "refused"] as const) {
      await page.route(threadRead, async (route) => {
        if (how === "refused") {
          await route.fulfill({
            body: '{"error":{"code":"TEST_REFUSED","message":"test refusal"}}',
            contentType: "application/json",
            status: 500,
          });
        }
      });
      await page.goto("/");
      await expect(rows).toHaveCount(2);
      const names = await typeOptions();
      wrong.push(
        ...names
          .filter((name) => /, \d+ rows?$/u.test(name))
          .map((name) => `thread read ${how}: the Type list offers "${name}"`)
      );
      await page.unrouteAll({ behavior: "ignoreErrors" });
    }
    await page.goto("/");
    await expect(rows).toHaveCount(4);
    expect(await typeOptions()).toEqual(
      expect.arrayContaining(["Question, 2 rows", "Comment, 2 rows"])
    );
  } finally {
    await page.unrouteAll({ behavior: "ignoreErrors" });
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): at two widths, a project List's Move refused for two open issues and a Move with
test("a Move with only closed issues marked keeps no press live: a live update that empties the List's bar then lands the focus where it lands after a refused Move, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const sizes = [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ] as const;
  const seeds: { epic: string; key: string; marked: [string, string] }[] = [];
  const words = ["Harbor", "Lantern", "Quarry", "Meadow", "Falcon", "Copper"];
  for (const [index, path] of ["refused", "closed", "refused", "closed"].entries()) {
    const key = `MV${String.fromCharCode(65 + index)}`;
    await createProject({ key, name: `Move ${path} ${index}` });
    const epic = await createIssue({ project: key, title: `Target epic ${key}` });
    await patchIssue(epic.key, { labels: ["epic"] });
    const tasks: string[] = [];
    for (const [at, word] of words.entries()) {
      tasks.push((await createIssue({ project: key, title: `${word} ${key} task ${at}` })).key);
    }
    if (path === "closed") {
      for (const task of tasks.slice(0, 2)) await patchIssue(task, { status: "done" });
    }
    seeds.push({ epic: `Target epic ${key}`, key, marked: [tasks[1] ?? "", tasks[0] ?? ""] });
  }
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const move = bar.getByRole("button", { exact: true, name: "Move" });
  const landing = () =>
    page.evaluate(() => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) {
        return { inRow: null, inTable: false, name: "the body" };
      }
      return {
        inRow: focused.closest("[data-issue-row]")?.getAttribute("data-issue-row") ?? null,
        inTable: focused.closest("table") !== null,
        name: `${focused.tagName}:${(focused.getAttribute("aria-label") ?? focused.textContent ?? "").trim().slice(0, 40)}`,
      };
    });
  const markAndPick = async (seed: (typeof seeds)[number]) => {
    for (const key of seed.marked) {
      const mark = page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
      await mark.focus();
      await page.keyboard.press("Space");
      await expect(mark).toBeChecked();
    }
    await expect(bar).toContainText("2 selected");
    await pickFromList(listTrigger(bar, "Move to epic"), seed.epic);
    await expect(move).not.toHaveAttribute("aria-disabled", "true");
    await move.focus();
  };
  const emptyTheBar = async (seed: (typeof seeds)[number], status: "done" | "todo") => {
    for (const key of seed.marked) await patchIssue(key, { status }, { login: "bob" });
    await expect(bar).toHaveCount(0);
    await nextFrames(page);
    await nextFrames(page);
  };
  const refuseUpdates = async (route: Route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    return route.fulfill({
      body: JSON.stringify({ code: "REFUSED_FOR_THE_ROW", error: "refused for the row" }),
      contentType: "application/json",
      status: 400,
    });
  };
  const wrong: string[] = [];
  for (const [step, size] of sizes.entries()) {
    await page.setViewportSize(size);
    const where = `project List at ${size.width}x${size.height}`;
    const refused = seeds[step * 2];
    const closed = seeds[step * 2 + 1];
    if (refused === undefined || closed === undefined)
      throw new Error("the seed holds four projects");

    await page.route(/\/api\/v1\/issues\/[^/?]+$/, refuseUpdates);
    await openIssuesTab(page, refused.key, "List");
    await markAndPick(refused);
    await page.keyboard.press("Enter");
    await expect(page.getByText(/Retry each failed change/).first()).toBeVisible();
    await expect(
      bar.getByRole("button", { exact: true, name: "Take out of epic" })
    ).not.toHaveAttribute("aria-disabled", "true");
    await page.unroute(/\/api\/v1\/issues\/[^/?]+$/, refuseUpdates);
    await expect(move).toHaveAttribute("aria-disabled", "true");
    await expect(move).toBeFocused();
    await nextFrames(page);
    await emptyTheBar(refused, "done");
    // One read is the answer: the bar went two frames back, its hand-off ran with that commit,
    // and nothing else moves the focus now.
    const afterRefused = await landing();

    await openIssuesTab(page, closed.key, "List");
    await page.goto(`/projects/${closed.key}/issues?status=done`);
    await expect(page.locator("[data-issue-row]")).toHaveCount(2);
    await markAndPick(closed);
    await page.keyboard.press("Enter");
    await expect(page.getByText(/^Only open issues can change epic\./).first()).toBeVisible();
    await expect(move).toHaveAttribute("aria-disabled", "true");
    await expect(move).toBeFocused();
    await nextFrames(page);
    await emptyTheBar(closed, "todo");
    // One read is the answer: the bar went two frames back, its hand-off ran with that commit,
    // and nothing else moves the focus now.
    const afterClosed = await landing();

    if (afterClosed.name !== afterRefused.name || afterClosed.inRow !== afterRefused.inRow) {
      wrong.push(
        `${where}: after a Move with only closed issues marked and a live update that emptied the bar, the focus is on ${afterClosed.name}${afterClosed.inTable ? " (in the table)" : ""}${afterClosed.inRow === null ? "" : ` in row ${afterClosed.inRow}`}, where after a refused Move and the same update it is on ${afterRefused.name}${afterRefused.inRow === null ? "" : ` in row ${afterRefused.inRow}`}`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): twenty labelled issues and fifteen repositories' pull requests seeded, and at each of
test("Enter on a value of the shared multi-select keeps the option the list marks active wholly inside its box once the list has redrawn, in the project List's Labels filter and the Delivery page's Repository list, at 1440 and 390 @firefox @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  for (let label = 1; label <= 20; label += 1) {
    const labelled = await createIssue({ project: "CORE", title: `Labelled ${label}` });
    await patchIssue(labelled.key, { labels: [`lab-${String(label).padStart(2, "0")}`] });
  }
  await seedDeliveryFixture();
  const pullRequests = Array.from({ length: 14 }, (_, index) => {
    const repo = `acme/r${String(index + 1).padStart(2, "0")}`;
    const number = 100 + index;
    return `('${repo}', ${number}, 'feat: a change in ${repo}', 'https://github.com/${repo}/pull/${number}', 'octocat', '2024-06-01T04:00:00Z', '2024-06-01T05:00:00Z', 1, 1, false, null, ARRAY[]::text[], false)`;
  });
  await sql(
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     ) VALUES ${pullRequests.join(", ")}`
  );
  const activeOptionSight = () =>
    page.evaluate(() => {
      const id = document.activeElement?.getAttribute("aria-activedescendant") ?? "";
      const option = id === "" ? null : document.getElementById(id);
      const none = {
        bottom: 0,
        height: 0,
        id,
        inside: false,
        name: "no option",
        scrollTop: 0,
        shownBottom: 0,
        shownTop: 0,
        top: 0,
      };
      if (option === null) return none;
      const spoken = option.getAttribute("aria-label") ?? option.textContent ?? "";
      const name = `"${spoken.replace("✓", "").replace(/\s+/g, " ").trim()}"`;
      let found = option.parentElement;
      while (found !== null && !/(auto|scroll)/.test(getComputedStyle(found).overflowY)) {
        found = found.parentElement;
      }
      if (found === null) return { ...none, name };
      const box = found;
      const boxTop = box.getBoundingClientRect().top + box.clientTop;
      let shownTop = Math.max(boxTop, 0);
      let shownBottom = Math.min(boxTop + box.clientHeight, window.innerHeight);
      for (const child of box.children) {
        if (getComputedStyle(child).position !== "sticky") continue;
        const stuck = child.getBoundingClientRect();
        if (stuck.top <= boxTop + 1) shownTop = Math.max(shownTop, stuck.bottom);
        else if (stuck.bottom >= boxTop + box.clientHeight - 1) {
          shownBottom = Math.min(shownBottom, stuck.top);
        }
      }
      const own = option.getBoundingClientRect();
      const content = (y: number) => Math.round(y - boxTop + box.scrollTop);
      return {
        bottom: content(own.bottom),
        height: box.clientHeight,
        id,
        inside: own.top >= shownTop - 1 && own.bottom <= shownBottom + 1,
        name,
        scrollTop: Math.round(box.scrollTop),
        shownBottom: content(shownBottom),
        shownTop: content(shownTop),
        top: content(own.top),
      };
    });
  const lists = [
    {
      name: "the project List's Labels filter",
      listbox: "Labels options",
      options: 20,
      clear: "Clear labels",
      counted: /, \d+ issues?$/,
      enters: [{ change: "ticks it, the first value ticked", selected: "true", foot: 1 }],
      reach: async () => {
        await openIssuesTab(page, "CORE", "List");
        await expect(page.locator("[data-issue-row]").first()).toBeVisible();
        return filterPicker(page, "Labels");
      },
    },
    {
      name: "the Delivery page's Repository list",
      listbox: "Repository options",
      options: 15,
      clear: "Clear repository",
      counted: /, \d+ PRs?$/,
      enters: [
        { change: "ticks it, which lists it first", selected: "true", foot: 1 },
        { change: "unticks it, which lists it at its own place", selected: "false", foot: 0 },
      ],
      reach: async () => {
        await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}&mode=list`);
        await expect(page.locator("[data-pr-row]").first()).toBeVisible();
        const panel = await openFilterPanel(page);
        return panel.getByRole("button", { name: /^Repository:/ });
      },
    },
  ];
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const list of lists) {
      const where = `${list.name} at ${size.width}x${size.height}`;
      const trigger = await list.reach();
      await expect(trigger).toBeVisible();
      await trigger.focus();
      await page.keyboard.press("Enter");
      const listbox = page.getByRole("listbox", { name: list.listbox });
      await expect(listbox.getByRole("option")).toHaveCount(list.options);
      for (let step = 0; step < 6; step += 1) {
        await page.keyboard.press("ArrowDown");
        await nextFrames(page);
      }
      await expect
        .poll(
          () =>
            activeOptionSight().then((sight) => Math.abs(sight.shownBottom - sight.bottom) <= 1),
          { message: `${where}: six ArrowDown left the active option off the bottom of its box` }
        )
        .toBe(true);
      const marked = await activeOptionSight();
      const option = page.locator(`[id="${marked.id}"]`);
      const foot = listbox.locator("xpath=..").getByRole("button", { name: list.clear });
      for (const enter of list.enters) {
        await page.keyboard.press("Enter");
        await expect(option).toHaveAttribute("aria-selected", enter.selected);
        await expect(foot).toHaveCount(enter.foot);
        await expect(option).toHaveAttribute("aria-label", list.counted);
        await nextFrames(page);
        // One read is the answer: the list has redrawn, and nothing else scrolls the box.
        const sight = await activeOptionSight();
        if (!sight.inside) {
          wrong.push(
            `${where}: after ArrowDown to ${marked.name} and Enter that ${enter.change}, the list marks ${sight.name} active at ${sight.top}-${sight.bottom} px of its content, and its box shows ${sight.shownTop}-${sight.shownBottom} px of it (scrollTop ${sight.scrollTop}, height ${sight.height}): the active option is out of sight`
          );
        }
      }
      await page.keyboard.press("Escape");
      await expect(listbox).toHaveCount(0);
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): the Delivery page opened over the session-groups fixture, and its window changed while the live socket holds the new window's answer.
test("the Delivery page's session-groups editor draws no count from the previous window while a new window's answer is held", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await seedSessionGroupsFixture();
  const main = page.getByTestId("main-content");
  const timelineSubscribe = (message: string | Buffer): boolean => {
    try {
      const frame = JSON.parse(String(message)) as { type?: string; view?: { kind?: string } };
      return frame.type === "subscribe" && frame.view?.kind === "timeline";
    } catch {
      return false;
    }
  };
  let holding = false;
  const held: (() => void)[] = [];
  await page.routeWebSocket(isLiveSocketUrl, (socket) => {
    const server = socket.connectToServer();
    socket.onMessage((message) => {
      if (holding && timelineSubscribe(message)) {
        held.push(() => server.send(message));
        return;
      }
      server.send(message);
    });
  });
  const sessions = async (count: number): Promise<string[]> => {
    await openFilterPanel(page, main);
    await page.getByRole("button", { name: "Edit groups" }).click();
    const editor = page.getByRole("dialog", { name: "Session groups" });
    const rows = editor
      .getByRole("list", { name: "Sessions in this window" })
      .getByRole("listitem");
    await expect(rows).toHaveCount(count);
    const names = await rows.evaluateAll((elements) =>
      elements.map((element) => (element.textContent ?? "").replace(/\s+/g, " ").trim())
    );
    await editor.getByRole("button", { name: "Close session groups" }).click();
    await expect(editor).toHaveCount(0);
    await closeControlPanel(main);
    return names;
  };
  await page.goto("/delivery");
  await expect(main.getByText("3 PRs in current filter/window")).toBeVisible();
  const answered = await sessions(3);
  expect(answered.filter((name) => /\b1 PR$/u.test(name))).toHaveLength(3);
  holding = true;
  await pickFromList(listTrigger(page, "Window"), "Last 7 days");
  await expect(page).toHaveURL(/[?&]window=7d/u);
  await expect.poll(() => held.length).toBeGreaterThan(0);
  await expect(main.getByText("Counting PRs in current filter/window…")).toBeVisible();
  const wrong = (await sessions(3))
    .filter((name) => /\b\d+ PRs?\b/u.test(name))
    .map((name) => `window held: the editor offers "${name}" before the new window answered`);
  holding = false;
  for (const send of held.splice(0)) send();
  await expect(main.getByText("2 PRs in current filter/window")).toBeVisible();
  const sevenDays = await sessions(2);
  expect(
    sevenDays.filter((name) => /^Planner, (first|second) run\b.*\b1 PR$/u.test(name))
  ).toHaveLength(2);
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): the project List opened with the registry's read held, and its Claimed by filter read before and after that read answers.
test("the project List's Claimed by filter draws no count of the lapsed claims before the agent list answers", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Nobody holds this" });
  const gone = await createIssue({ project: "CORE", title: "Held by a session that is gone" });
  const token = await mintAgentToken("claim-lapsed", "alice");
  const holder = { session_id: "e2e-claim-lapsed", title: "Lapsed holder" };
  await setLiveSessions([holder]);
  await claimIssue(gone.key, {
    actor: { id: holder.session_id, kind: "session", origin: { session_title: holder.title } },
    as: "agent",
    token,
  });
  await setLiveSessions([]);
  let holding = true;
  const held: Route[] = [];
  await page.route(
    (url) => url.pathname === "/api/v1/agents/states",
    async (route) => {
      if (holding) {
        held.push(route);
        return;
      }
      await route.continue();
    }
  );
  const claimOptions = async (): Promise<string[]> => {
    const trigger = page.getByRole("button", { name: /^Filter Claimed by(?:: \d+ picked)?$/u });
    await trigger.click();
    const options = listOf(trigger).getByRole("option");
    await expect(options).toHaveCount(3);
    const names = await options.evaluateAll((elements) =>
      elements.map((element) => element.getAttribute("aria-label") ?? "")
    );
    await page.keyboard.press("Escape");
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    return names;
  };
  await page.goto("/projects/CORE/issues");
  await expect(page.locator(`[data-issue-row="${gone.key}"]`)).toBeVisible();
  const wrong = (await claimOptions())
    .filter((name) => /^Nobody or lapsed, \d+ issues?$/u.test(name))
    .map((name) => `the registry's read out: Claimed by offers "${name}"`);
  await expect.poll(() => held.length).toBeGreaterThan(0);
  holding = false;
  for (const route of held.splice(0)) await route.continue();
  await expect.poll(claimOptions).toContain("Nobody or lapsed, 2 issues");
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): the project List opened over two open and two closed issues, with Done added while the closed issues read is held.
test("the project List's header filters draw no count while the closed issues they count are out", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const open = await createIssue({ project: "CORE", title: "Open work for alice" });
  await patchIssue(open.key, { assignee: "alice", priority: 1 });
  const other = await createIssue({ project: "CORE", title: "Open work for bob" });
  await patchIssue(other.key, { assignee: "bob", priority: 2 });
  const closed: string[] = [];
  for (const title of ["Closed work one", "Closed work two"]) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { assignee: "alice", priority: 1 });
    await changeIssueStatus(issue.key, { status: "done" });
    closed.push(issue.key);
  }
  let holding = true;
  const held: Route[] = [];
  await page.route(
    (url) =>
      url.pathname === "/api/v1/issues" &&
      url.searchParams.get("project") === "CORE" &&
      !url.searchParams.has("open"),
    async (route) => {
      if (holding) {
        held.push(route);
        return;
      }
      await route.continue();
    }
  );
  const headerOptions = async (header: string, count: number): Promise<string[]> => {
    const trigger = page.getByRole("button", {
      name: new RegExp(`^Filter ${header}(?:: \\d+ picked)?$`, "u"),
    });
    await trigger.click();
    const options = listOf(trigger).getByRole("option");
    await expect(options).toHaveCount(count);
    const names = await options.evaluateAll((elements) =>
      elements.map((element) => element.getAttribute("aria-label") ?? "")
    );
    await page.keyboard.press("Escape");
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    return names;
  };
  await page.goto("/projects/CORE/issues");
  await expect(page.locator(`[data-issue-row="${other.key}"]`)).toBeVisible();
  const status = page.getByRole("button", { name: /^Filter Status(?:: \d+ picked)?$/u });
  await status.click();
  await listOf(status)
    .getByRole("option", { name: /^Done\b/u })
    .click();
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(/[?&]status=done/u);
  await expect(page.getByText("Loading closed issues…")).toBeVisible();
  await expect.poll(() => held.length).toBeGreaterThan(0);
  const wrong: string[] = [];
  for (const header of ["Assignee", "Priority"]) {
    wrong.push(
      ...(await headerOptions(header, 2))
        .filter((name) => /, \d+ issues?$/u.test(name))
        .map((name) => `closed issues out: ${header} offers "${name}"`)
    );
  }
  holding = false;
  for (const route of held.splice(0)) await route.continue();
  await expect(page.getByText("Loading closed issues…")).toHaveCount(0);
  await expect(page.locator(`[data-issue-row="${closed[0]}"]`)).toBeVisible();
  expect(await headerOptions("Assignee", 2)).toEqual(["alice, 3 issues", "bob, 1 issue"]);
  expect(await headerOptions("Priority", 2)).toEqual(["P1, 3 issues", "P2, 1 issue"]);
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): a question seeded with two followers and a subscriber, opened in the Inbox at two widths with the subscriber read held.
test("an Inbox card's Reaches draws no count while the subscribers it counts are out", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await createProject({ key: "CORE", name: "Core" });
  const asker = { id: "e2e-reach-asker", kind: "session" as const };
  const replier = { id: "e2e-reach-replier", kind: "session" as const };
  const watcher = "e2e-reach-watcher";
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: replier.id, title: "Replier (e2e)" },
    { session_id: watcher, title: "Watcher (e2e)" },
  ]);
  let holding = true;
  const held: Route[] = [];
  await page.route(
    (url) => /^\/api\/v1\/issues\/[^/]+\/subscribers$/u.test(url.pathname),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      if (holding) {
        held.push(route);
        return;
      }
      await route.continue();
    }
  );
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    holding = true;
    const issue = await createIssue({ project: "CORE", title: `Who hears it at ${size.width}` });
    await patchIssue(issue.key, { assignee: "alice" });
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship it at ${size.width}?` },
      { actor: asker, as: "agent" }
    );
    await createComment(
      issue.key,
      { ask_id: ask.id, body: "Tests are green on my side." },
      { actor: replier, as: "agent" }
    );
    await setInterests([
      { session_id: watcher, topics: [`notifications.dispatch.issue.${issue.key}.>`] },
    ]);
    await page.goto("/");
    await expect(inboxRow(page, ask.id)).toBeVisible();
    const card = await askCard(page, ask.id);
    const heading = (await openAskRecipients(card)).getByRole("heading", {
      name: /^(?:Reaches|Recipients)\b/u,
    });
    await expect(heading).toBeVisible();
    await expect.poll(() => held.length).toBeGreaterThan(0);
    const whileOut = (await heading.textContent()) ?? "";
    wrong.push(
      ...[whileOut]
        .filter((label) => /^Reaches \d/u.test(label))
        .map(
          (label) =>
            `${size.width}x${size.height}: the card reads "${label}" while its subscribers are out`
        )
    );
    holding = false;
    for (const route of held.splice(0)) await route.continue();
    await expect(heading).toHaveText(/^Reaches 3\b/u);
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two projects of thirteen issues, and six Take out of epic presses with held writes.
test("a double click or two clicks on a marked row's held Start next while Take out of epic's writes are out leave the focus where Take out of epic alone puts it once the bar goes, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  let holding = false;
  const held: Route[] = [];
  await page.route(/\/api\/v1\/issues\/[^/?]+$/, async (route) => {
    if (route.request().method() !== "PATCH" || !holding) return route.fallback();
    held.push(route);
  });
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const rows = page.locator("[data-issue-row]");
  const landingOf = (slots: Record<string, string>) =>
    page.evaluate((slots) => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) return "the body";
      const label =
        focused instanceof HTMLInputElement ? focused.labels?.[0]?.textContent : undefined;
      const words = (focused.getAttribute("aria-label") || label || focused.textContent || "")
        .replace(/\s+/g, " ")
        .trim()
        .slice(0, 40);
      const row = focused.closest("[data-issue-row]")?.getAttribute("data-issue-row");
      const control = row == null ? words : words.replace(row, "").trim();
      const name = `${focused.tagName.toLowerCase()} "${control}"`;
      if (row === undefined || row === null) return `${name} in no row`;
      return `${name} in ${slots[row] ?? `row ${row}`}`;
    }, slots);
  const got: string[] = [];
  const want: string[] = [];
  for (const [step, size] of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ].entries()) {
    await page.setViewportSize(size);
    const key = step === 0 ? "SNA" : "SNB";
    await createProject({ key, name: `Start next ${size.width}` });
    const epic = await createIssue({ project: key, title: `Queue epic ${key}` });
    await patchIssue(epic.key, { labels: ["epic"] });
    for (let index = 0; index < 12; index++) {
      const task = await createIssue({
        parent: epic.key,
        project: key,
        title: `Queued ${key} task ${index}`,
      });
      await patchIssue(task.key, { labels: ["legion"], status: "todo" });
    }
    const view = `/projects/${key}/issues?f.epic=${encodeURIComponent(`${epic.key} · Queue epic ${key}`)}`;
    let alone = "";
    for (const press of ["no second press", "a double click", "two clicks"] as const) {
      const where = `project List at ${size.width}x${size.height} with ${press} on a marked row's held Start next`;
      await page.goto(view);
      await expect.poll(() => rows.count()).toBeGreaterThanOrEqual(4);
      const order = await rows.evaluateAll((nodes) =>
        nodes.map((node) => node.getAttribute("data-issue-row") ?? "")
      );
      const [above = "", upper = "", lower = "", after = ""] = order;
      const slots = {
        [above]: "the row above the marked two",
        [upper]: "the upper marked row",
        [lower]: "the lower marked row",
        [after]: "the row after the marked two",
      };
      for (const issue of [lower, upper]) {
        const mark = page.getByRole("checkbox", { exact: true, name: `Select ${issue}` });
        await mark.focus();
        await page.keyboard.press("Space");
        await expect(mark).toBeChecked();
      }
      await expect(bar).toContainText("2 selected");
      const takeOut = bar.getByRole("button", { exact: true, name: "Take out of epic" });
      await takeOut.focus();
      holding = true;
      await page.keyboard.press("Enter");
      await expect
        .poll(() => held.length, { message: `${where}: Take out of epic sent no write` })
        .toBeGreaterThan(0);
      const startNext = page
        .locator(`[data-issue-row="${upper}"]`)
        .getByRole("button", { exact: true, name: "Start next" });
      await expect(startNext, `${where}: the marked row's Start next is not held`).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      if (press === "a double click") await startNext.dblclick({ force: true });
      if (press === "two clicks") {
        await startNext.click({ force: true });
        await startNext.click({ force: true });
      }
      await nextFrames(page);
      holding = false;
      for (const route of held.splice(0)) await route.continue();
      await expect(bar).toHaveCount(0);
      await expect(page.locator(`[data-issue-row="${upper}"]`)).toHaveCount(0);
      await nextFrames(page);
      await nextFrames(page);
      const landing = await landingOf(slots);
      if (press === "no second press") {
        alone = landing;
      } else {
        got.push(`${where}: ${landing}`);
        want.push(`${where}: ${alone}`);
      }
    }
  }
  expect(got, got.join("; ")).toEqual(want);
});

// SLOW(>=2s): forty-five seeded issues, and two Take out of epic presses read once the box settles.
test("Take out of epic with the row marked last cut by the table box's bottom edge hands the focus to a control wholly inside every box that clips it, on the project List at 390 and 1440 @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Table epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  await createIssues(44, (index) => ({
    parent: epic.key,
    project: "CORE",
    title: `Epic row ${index}`,
  }));
  const view = `/projects/CORE/issues?f.epic=${encodeURIComponent(`${epic.key} · Table epic`)}`;
  const box = page.getByTestId("issues-table-scroll");
  const rows = page.locator("[data-issue-row]");
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const markOf = (key: string) =>
    page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
  const drawn = () =>
    page.evaluate(() => {
      const scroller = document.querySelector('[data-testid="issues-table-scroll"]');
      const frame = scroller?.getBoundingClientRect();
      const listed = [...document.querySelectorAll<HTMLElement>("[data-issue-row]")];
      const topOf = (row: HTMLElement) => row.getBoundingClientRect().top;
      listed.sort((one, other) => topOf(one) - topOf(other));
      const seen = (row: HTMLElement) => {
        const mark = row.querySelector('input[type="checkbox"]');
        if (mark === null || frame === undefined) return false;
        const own = mark.getBoundingClientRect();
        const above = Math.max(0, frame.top);
        const below = Math.min(window.innerHeight, frame.bottom);
        if (own.top < above || own.bottom > below) return false;
        const hit = document.elementFromPoint(own.left + own.width / 2, own.top + own.height / 2);
        return hit !== null && row.contains(hit);
      };
      return {
        order: listed.map((row) => row.getAttribute("data-issue-row") ?? ""),
        shown: listed.filter(seen).map((row) => row.getAttribute("data-issue-row") ?? ""),
      };
    });
  const standing = (key?: string) =>
    page.evaluate((key) => {
      const element =
        key === null
          ? document.activeElement
          : document.querySelector(`[data-issue-row="${CSS.escape(key)}"] input[type="checkbox"]`);
      if (!(element instanceof HTMLElement) || element === document.body) {
        return { text: "the body", whole: false };
      }
      const round = (value: number) => Math.round(value * 10) / 10;
      const own = element.getBoundingClientRect();
      const label =
        element instanceof HTMLInputElement ? element.labels?.[0]?.textContent?.trim() : undefined;
      const name = element.getAttribute("aria-label") || label || element.tagName.toLowerCase();
      const cuts: string[] = [];
      const cutBy = (box: string, clip: Omit<DOMRectReadOnly, "toJSON" | "x" | "y">) => {
        if (own.top < clip.top - 0.5) cuts.push(`${box}'s top edge at ${round(clip.top)}`);
        if (own.bottom > clip.bottom + 0.5) {
          cuts.push(`${box}'s bottom edge at ${round(clip.bottom)}`);
        }
        if (own.left < clip.left - 0.5) cuts.push(`${box}'s left edge at ${round(clip.left)}`);
        if (own.right > clip.right + 0.5) cuts.push(`${box}'s right edge at ${round(clip.right)}`);
      };
      cutBy("the window", {
        bottom: window.innerHeight,
        height: window.innerHeight,
        left: 0,
        right: window.innerWidth,
        top: 0,
        width: window.innerWidth,
      });
      for (let around = element.parentElement; around !== null; around = around.parentElement) {
        const style = getComputedStyle(around);
        if (style.overflowX !== "visible" || style.overflowY !== "visible") {
          cutBy(
            `the box ${around.dataset.testid ?? around.tagName.toLowerCase()}`,
            around.getBoundingClientRect()
          );
        }
      }
      const rect = `top ${round(own.top)} to bottom ${round(own.bottom)}, left ${round(own.left)} to right ${round(own.right)}`;
      const verdict =
        cuts.length === 0
          ? "wholly inside every box that clips it"
          : `cut by ${cuts.join(" and ")}`;
      return {
        text: `${element.tagName.toLowerCase()} "${name}" at ${rect}, ${verdict}`,
        whole: cuts.length === 0,
      };
    }, key ?? null);
  const landings: { text: string; whole: boolean }[] = [];
  for (const size of [
    { height: 664, width: 390 },
    { height: 900, width: 1440 },
  ]) {
    await page.setViewportSize(size);
    const where = `project List at ${size.width}x${size.height}`;
    await page.goto(view);
    await expect.poll(() => rows.count()).toBeGreaterThanOrEqual(12);
    await box.evaluate((node) => {
      window.scrollBy(0, node.getBoundingClientRect().top - 60);
      node.scrollTop = (node.scrollHeight - node.clientHeight) / 2;
    });
    await settledScrollTop(page);
    await settledScrollTop(box);
    await expect.poll(async () => (await drawn()).shown.length).toBeGreaterThanOrEqual(3);
    const { order, shown } = await drawn();
    const at = order.indexOf(shown[Math.floor(shown.length / 2)] ?? "");
    const upper = order[at] ?? "";
    const lower = order[at + 1] ?? "";
    for (const key of [lower, upper]) {
      await markOf(key).focus();
      await page.keyboard.press("Space");
      await expect(markOf(key)).toBeChecked();
    }
    await expect(bar).toContainText("2 selected");
    await markOf(upper).evaluate((mark) => {
      const scroller = mark.closest<HTMLElement>('[data-testid="issues-table-scroll"]');
      const own = mark.getBoundingClientRect();
      const bottom = Math.min(window.innerHeight, scroller?.getBoundingClientRect().bottom ?? 0);
      scroller?.scrollBy(0, own.bottom - (bottom + own.height * 0.3));
    });
    await settledScrollTop(box);
    const arranged = await standing(upper);
    expect(arranged.whole, `${where}: the row marked last is not cut: ${arranged.text}`).toBe(
      false
    );
    await bar.getByRole("button", { exact: true, name: "Take out of epic" }).focus();
    await page.keyboard.press("Enter");
    await expect(bar).toHaveCount(0);
    await expect(markOf(upper)).toHaveCount(0);
    await nextFrames(page);
    await nextFrames(page);
    const landing = await standing();
    landings.push({ text: `${where}: the focus is on ${landing.text}`, whole: landing.whole });
  }
  expect(
    landings.map((landing) => landing.whole),
    landings.map((landing) => landing.text).join("; ")
  ).toEqual(landings.map(() => true));
});

async function showDoneInFull(page: Page): Promise<void> {
  const show = page.getByRole("button", { name: "Show Icebox and Done" });
  const hide = page.getByRole("button", { name: "Hide Icebox and Done" });
  if (
    (await settledState("the Board's Icebox and Done", [
      ["shown", hide],
      ["folded", show],
    ])) === "folded"
  ) {
    await show.click();
  }
  await expect(hide).toBeVisible();
}

// SLOW(>=2s): two projects of three issues on the Board, and two keyboard moves with held dry runs.
test("a click that puts the focus on the body while a Board move's dry run is out keeps it there once the move lands, where the same move with no click takes it to the moved card, at 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 664, width: 390 });
  let holding = false;
  const held: Route[] = [];
  await page.route(/\/api\/v1\/issues\/[^/?]+\/status-change$/, async (route) => {
    const dryRun = (route.request().postData() ?? "").includes('"dry_run":true');
    if (!holding || !dryRun) return route.fallback();
    held.push(route);
  });
  const focusName = () =>
    page.evaluate(() => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) return "the body";
      const words = (focused.getAttribute("aria-label") || focused.textContent || "")
        .replace(/\s+/g, " ")
        .trim()
        .slice(0, 40);
      return `${focused.tagName.toLowerCase()} "${words}"`;
    });
  const blankSpot = () =>
    page.evaluate(() => {
      const takesFocus =
        "a[href], button, input, select, textarea, summary, iframe, label, [tabindex], [contenteditable]";
      for (let y = 4; y < window.innerHeight; y += 8) {
        for (let x = 4; x < window.innerWidth; x += 8) {
          const hit = document.elementFromPoint(x, y);
          if (
            hit !== null &&
            hit.closest(takesFocus) === null &&
            hit.closest("main, [data-board-column]") === null
          ) {
            return { x, y };
          }
        }
      }
      return null;
    });
  for (const press of ["no click", "a click on a blank spot"] as const) {
    const where = `Board at 390x664 with ${press} while the dry run is out`;
    const key = press === "no click" ? "BDNC" : "BDCL";
    await createProject({ key, name: `Board ${press}` });
    const parent = await createIssue({ project: key, title: `Parent ${key}` });
    const child = await createIssue({ parent: parent.key, project: key, title: `Child ${key}` });
    const other = await createIssue({ project: key, title: `Other ${key}` });
    for (const [issue, status] of [
      [parent, "retro"],
      [child, "todo"],
      [other, "retro"],
    ] as const) {
      await patchIssue(issue.key, { status });
    }
    await openIssuesTab(page, key, "Board");
    await showDoneInFull(page);
    const card = page.locator(`[data-board-card="${parent.key}"]`);
    await card.focus();
    await expect(card).toBeFocused();
    holding = true;
    await page.keyboard.press("Shift+L");
    await expect
      .poll(() => held.length, { message: `${where}: the move sent no dry run` })
      .toBeGreaterThan(0);
    await patchIssue(child.key, { status: "done" });
    let afterClick = "";
    if (press === "a click on a blank spot") {
      await page.evaluate(() => window.scrollTo(0, 0));
      await settledScrollTop(page);
      const spot = await blankSpot();
      expect(spot, `${where}: no point of the window takes no focus`).not.toBeNull();
      await page.mouse.click(spot?.x ?? 0, spot?.y ?? 0);
      await nextFrames(page);
      afterClick = await focusName();
    }
    holding = false;
    for (const route of held.splice(0)) await route.continue();
    await expect(
      page.locator(`[data-board-column="done"] [data-board-card="${parent.key}"]`),
      `${where}: the card did not move to Done`
    ).toHaveCount(1);
    await nextFrames(page);
    await nextFrames(page);
    if (press === "no click") {
      await expect(
        card,
        `${where}: the move did not take the focus to the moved card`
      ).toBeFocused();
    } else {
      const afterMove = await focusName();
      expect(
        afterMove,
        `${where}: the click left the focus on ${afterClick}, and the move took it to ${afterMove}`
      ).toBe(afterClick);
    }
  }
});

const RUNNING_HOLDER = { session_id: "e2e-claim-running", title: "Running holder" };

async function claimByRunningSession(issueKey: string): Promise<void> {
  await setLiveSessions([RUNNING_HOLDER]);
  await claimIssue(issueKey, {
    actor: {
      id: RUNNING_HOLDER.session_id,
      kind: "session",
      origin: { session_title: RUNNING_HOLDER.title },
    },
    as: "agent",
    token: await mintAgentToken("claim-running", "alice"),
  });
}

// SLOW(>=2s): two projects on the List, each read with the agent list refused and then answered.
test("with the agent list refused, the project List's header filters draw each count the list does not decide once the issues answer, and none that it decides", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  const seed = async (key: string, name: string, titles: readonly [string, string, string]) => {
    await createProject({ key, name });
    const alice = await createIssue({ project: key, title: titles[0] });
    await patchIssue(alice.key, { assignee: "alice", labels: ["alpha"], priority: 1 });
    const bob = await createIssue({ project: key, title: titles[1] });
    await patchIssue(bob.key, { assignee: "bob", priority: 2 });
    const more = await createIssue({ project: key, title: titles[2] });
    await patchIssue(more.key, { assignee: "alice", labels: ["alpha"], priority: 1 });
    return { alice: alice.key, bob: bob.key, more: more.key };
  };
  const core = await seed("CORE", "Core", ["Harbour crane", "Signal tower", "Ferry ramp"]);
  const held = await seed("HELD", "Held", ["Granite quarry", "Orchard fence", "Lantern repair"]);
  await claimByRunningSession(held.more);
  let refusing = true;
  let served = 0;
  let asked = 0;
  await page.route(
    (url) => url.pathname === "/api/v1/agents/states",
    async (route) => {
      asked += 1;
      if (refusing) {
        await route.fulfill({
          body: '{"error":{"code":"INTERNAL","message":"agent list refused"}}',
          contentType: "application/json",
          status: 500,
        });
        return;
      }
      served += 1;
      await route.continue();
    }
  );
  const headerFilterOptions = async (header: string, count: number): Promise<string[]> => {
    const trigger = page.getByRole("button", {
      name: new RegExp(`^Filter ${header}(?:: \\d+ picked)?$`, "u"),
    });
    await trigger.click();
    const options = listOf(trigger).getByRole("option");
    await expect(options).toHaveCount(count);
    const names = await options.evaluateAll((elements) =>
      elements.map(
        (element) =>
          element.getAttribute("aria-label") ??
          Array.from(element.children)
            .filter((child) => child.getAttribute("aria-hidden") !== "true")
            .map((child) => child.textContent ?? "")
            .join("")
            .trim()
      )
    );
    await page.keyboard.press("Escape");
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    return names.sort();
  };
  const optionValue = (name: string) => name.replace(/, \d+ issues?$/u, "");
  const missing = (offered: readonly string[], wanted: readonly string[]) =>
    wanted.filter((want) => !offered.includes(want));
  const cases = [
    {
      claims: false,
      key: "CORE",
      listed: [core.alice, core.bob, core.more],
      hidden: [] as string[],
      filters: [
        { count: 2, header: "Assignee", wanted: ["alice, 2 issues", "bob, 1 issue"] },
        { count: 2, header: "Priority", wanted: ["P1, 2 issues", "P2, 1 issue"] },
        { count: 9, header: "Status", wanted: ["Triage, 3 issues"] },
        { count: 1, header: "Labels", wanted: ["alpha, 2 issues"] },
        { count: 2, header: "Claimed by", wanted: ["Nobody, 3 issues"] },
      ],
      claimed: ["Nobody or lapsed, 3 issues", "Nobody, 3 issues"],
    },
    {
      claims: true,
      key: "HELD",
      listed: [held.alice, held.bob],
      hidden: [held.more],
      filters: [
        { count: 2, header: "Assignee", wanted: ["alice, 1 issue", "bob, 1 issue"] },
        { count: 2, header: "Priority", wanted: ["P1, 1 issue", "P2, 1 issue"] },
        { count: 9, header: "Status", wanted: ["Triage, 2 issues"] },
        { count: 1, header: "Labels", wanted: ["alpha, 1 issue"] },
        { count: 3, header: "Claimed by", wanted: ["Nobody, 2 issues"] },
      ],
      claimed: [
        "Nobody or lapsed, 2 issues",
        "Nobody, 2 issues",
        "Running holder (for alice), 1 issue",
      ],
    },
  ];
  const wrong: string[] = [];
  for (const { claims, key, listed, hidden, filters, claimed } of cases) {
    const at = `${key}, the registry's read refused`;
    refusing = true;
    asked = 0;
    await page.goto(`/projects/${key}/issues?unclaimed=1`);
    for (const row of listed) await expect(page.locator(`[data-issue-row="${row}"]`)).toBeVisible();
    for (const row of hidden)
      await expect(page.locator(`[data-issue-row="${row}"]`)).toHaveCount(0);
    if (claims) await expect(page.getByTestId("unclaimed-unchecked")).toBeVisible();
    for (const { count, header, wanted } of filters) {
      await expect
        .poll(async () => missing(await headerFilterOptions(header, count), wanted), {
          timeout: 5_000,
        })
        .toEqual([])
        .catch(() => undefined);
      const offered = await headerFilterOptions(header, count);
      wrong.push(
        ...missing(offered, wanted).map(
          (want) =>
            `${at}: ${header} offers "${offered.find((name) => optionValue(name) === optionValue(want)) ?? "no such value"}" where it should offer "${want}"`
        )
      );
    }
    const claimedOffered = await headerFilterOptions("Claimed by", claimed.length);
    wrong.push(
      ...(claims
        ? claimedOffered
            .filter((name) => optionValue(name) !== "Nobody" && optionValue(name) !== name)
            .map((name) => `${at}: Claimed by offers "${name}", a count the refused read decides`)
        : missing(claimedOffered, claimed).map(
            (want) =>
              `${at}: Claimed by offers ${claimedOffered.join(" | ")} where it should hold "${want}"`
          ))
    );
    if (!claims) {
      await expect(page.getByTestId("unclaimed-unchecked")).toHaveCount(0);
      expect(asked, `${at}: the page read agent states for a project nobody claims`).toBe(0);
    }
    served = 0;
    asked = 0;
    refusing = false;
    await page.goto(`/projects/${key}/issues?unclaimed=1`);
    for (const row of listed) await expect(page.locator(`[data-issue-row="${row}"]`)).toBeVisible();
    if (claims) await expect.poll(() => served).toBeGreaterThan(0);
    for (const { count, header, wanted } of filters) {
      await expect
        .poll(async () => missing(await headerFilterOptions(header, count), wanted), {
          message: `${key}, the registry's read answered: ${header} draws ${wanted.join(" and ")}`,
        })
        .toEqual([]);
    }
    await expect
      .poll(() => headerFilterOptions("Claimed by", claimed.length), {
        message: `${key}, the registry's read answered: Claimed by draws ${claimed.join(" and ")}`,
      })
      .toEqual(claimed);
    if (!claims) {
      expect(asked, `${key}: the page read agent states for a project nobody claims`).toBe(0);
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): eight projects of three issues on the Board, and eight keyboard moves with held dry runs.
test("a Tab onto the moving card's own link while a Board move's dry run is out leaves the focus on the moved card once the move lands, as the same move with the focus left on the card does, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  let holding = false;
  const held: Route[] = [];
  await page.route(/\/api\/v1\/issues\/[^/?]+\/status-change$/, async (route) => {
    const dryRun = (route.request().postData() ?? "").includes('"dry_run":true');
    if (!holding || !dryRun) return route.fallback();
    held.push(route);
  });
  const focusName = (moved: string) =>
    page.evaluate((moved) => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLElement) || focused === document.body) return "the body";
      if (focused.matches(`[data-board-card="${moved}"]`)) return "the moved card";
      const words = (focused.getAttribute("aria-label") || focused.textContent || "")
        .replace(/\s+/g, " ")
        .trim()
        .slice(0, 40);
      return `${focused.tagName.toLowerCase()} "${words}"`;
    }, moved);
  const got: string[] = [];
  const want: string[] = [];
  let made = 0;
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    for (const move of ["moved at once", "asked, then Unlink them"] as const) {
      for (const press of ["no Tab", "a Tab onto the card's own link"] as const) {
        const where = `Board at ${size.width}x${size.height}, a move ${move}, with ${press} while the dry run is out`;
        made += 1;
        const key = `BT${String.fromCharCode(64 + made)}`;
        await createProject({ key, name: `Board Tab ${made}` });
        const parent = await createIssue({ project: key, title: `Parent ${key}` });
        const child = await createIssue({
          parent: parent.key,
          project: key,
          title: `Child ${key}`,
        });
        const other = await createIssue({ project: key, title: `Other ${key}` });
        for (const [issue, status] of [
          [parent, "retro"],
          [child, "todo"],
          [other, "retro"],
        ] as const) {
          await patchIssue(issue.key, { status });
        }
        await openIssuesTab(page, key, "Board");
        await showDoneInFull(page);
        const moved = parent.key;
        const card = page.locator(`[data-board-card="${moved}"]`);
        await card.focus();
        await expect(card).toBeFocused();
        holding = true;
        await page.keyboard.press("Shift+L");
        await expect
          .poll(() => held.length, { message: `${where}: the move sent no dry run` })
          .toBeGreaterThan(0);
        if (move === "moved at once") await patchIssue(child.key, { status: "done" });
        if (press === "a Tab onto the card's own link") {
          await page.keyboard.press("Tab");
          await expect(
            card.locator("a").first(),
            `${where}: the Tab did not land on the card's own link`
          ).toBeFocused();
        }
        holding = false;
        for (const route of held.splice(0)) await route.continue();
        if (move === "asked, then Unlink them") {
          const question = page.getByRole("dialog", { name: `Move ${moved} to Done?` });
          await question.getByRole("button", { name: "Unlink them" }).click();
          await expect(question).toHaveCount(0);
        }
        await expect(
          page.locator(`[data-board-column="done"] [data-board-card="${moved}"]`),
          `${where}: the card did not move`
        ).toHaveCount(1);
        await nextFrames(page);
        await nextFrames(page);
        got.push(`${where}: the focus is on ${await focusName(moved)}`);
        want.push(`${where}: the focus is on the moved card`);
      }
    }
  }
  expect(got, got.join("; ")).toEqual(want);
});

// SLOW(>=2s): ninety seeded issues, and two Clear selection presses read once the box settles.
test("Clear selection with the row marked last below the view and not drawn by the project List's table hands the focus to its checkbox wholly inside the box under the sticky header, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "LONG", name: "Long list" });
  await createIssues(90, (index) => ({ project: "LONG", title: `Long row ${index}` }));
  const box = page.getByTestId("issues-table-scroll");
  const rows = page.locator("[data-issue-row]");
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const standing = () =>
    page.evaluate(() => {
      const round = (value: number) => Math.round(value * 10) / 10;
      const focused = document.activeElement;
      const scroller = document.querySelector('[data-testid="issues-table-scroll"]');
      if (!(focused instanceof HTMLElement) || focused === document.body || scroller === null) {
        return { text: "the focus is on the body", whole: false };
      }
      const own = focused.getBoundingClientRect();
      const frame = scroller.getBoundingClientRect();
      const head = scroller.querySelector("thead th")?.getBoundingClientRect().bottom ?? frame.top;
      const top = Math.max(0, frame.top, head);
      const bottom = Math.min(window.innerHeight, frame.bottom);
      const name = focused.getAttribute("aria-label") || focused.tagName.toLowerCase();
      return {
        text:
          `the focus is on "${name}" at top ${round(own.top)} to bottom ${round(own.bottom)}, ` +
          `where the box's visible part under its header runs from ${round(top)} to ${round(bottom)}`,
        whole: own.top >= top - 0.5 && own.bottom <= bottom + 0.5,
      };
    });
  const landings: { text: string; whole: boolean }[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    await page.setViewportSize(size);
    const where = `project List at ${size.width}x${size.height}`;
    await openIssuesTab(page, "LONG", "List");
    await expect.poll(() => rows.count()).toBeGreaterThanOrEqual(12);
    await box.evaluate((node) => {
      window.scrollBy(0, node.getBoundingClientRect().top - 60);
      node.scrollTop = node.scrollHeight;
    });
    await settledScrollTop(page);
    await settledScrollTop(box);
    const order = await rows.evaluateAll((nodes) =>
      nodes
        .map((node) => ({
          key: node.getAttribute("data-issue-row") ?? "",
          top: node.getBoundingClientRect().top,
        }))
        .sort((one, other) => one.top - other.top)
        .map((row) => row.key)
    );
    const marked = order[order.length - 4] ?? "";
    const mark = page.getByRole("checkbox", { exact: true, name: `Select ${marked}` });
    await mark.focus();
    await page.keyboard.press("Space");
    await expect(mark).toBeChecked();
    await expect(bar).toContainText("1 selected");
    await box.evaluate((node) => {
      node.scrollTop = 0;
    });
    await settledScrollTop(box);
    await expect(
      page.locator(`[data-issue-row="${marked}"]`),
      `${where}: the table still draws the row marked last`
    ).toHaveCount(0);
    await bar.getByRole("button", { exact: true, name: "Clear selection" }).focus();
    await page.keyboard.press("Enter");
    await expect(bar).toHaveCount(0);
    await expect(
      mark,
      `${where}: the focus is not on the checkbox of the row marked last`
    ).toBeFocused();
    await settledScrollTop(box);
    await nextFrames(page);
    const landing = await standing();
    landings.push({ text: `${where}: ${landing.text}`, whole: landing.whole });
  }
  expect(
    landings.map((landing) => landing.whole),
    landings.map((landing) => landing.text).join("; ")
  ).toEqual(landings.map(() => true));
});

// SLOW(>=2s): sixty seeded issues, and eight Take out of epic presses read once the box settles.
test("Take out of epic with the row now at the place of the row marked last cut by 70% at the table box's bottom edge or under its sticky header hands the focus to that row's checkbox at its nearest edge, as a cut of 30% does, on the project List at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CUT", name: "Cut" });
  const epic = await createIssue({ project: "CUT", title: "Cut epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  await createIssues(60, (index) => ({
    parent: epic.key,
    project: "CUT",
    title: `Cut row ${index}`,
  }));
  const view = `/projects/CUT/issues?f.epic=${encodeURIComponent(`${epic.key} · Cut epic`)}`;
  const box = page.getByTestId("issues-table-scroll");
  const rows = page.locator("[data-issue-row]");
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const markOf = (key: string) =>
    page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
  const drawn = () =>
    page.evaluate(() => {
      const scroller = document.querySelector('[data-testid="issues-table-scroll"]');
      const frame = scroller?.getBoundingClientRect();
      const head = scroller?.querySelector("thead th")?.getBoundingClientRect().bottom ?? 0;
      const listed = [...document.querySelectorAll<HTMLElement>("[data-issue-row]")];
      const topOf = (row: HTMLElement) => row.getBoundingClientRect().top;
      listed.sort((one, other) => topOf(one) - topOf(other));
      const seen = (row: HTMLElement) => {
        const mark = row.querySelector('input[type="checkbox"]');
        if (mark === null || frame === undefined) return false;
        const own = mark.getBoundingClientRect();
        return (
          own.top >= Math.max(0, frame.top, head) &&
          own.bottom <= Math.min(window.innerHeight, frame.bottom)
        );
      };
      return {
        order: listed.map((row) => row.getAttribute("data-issue-row") ?? ""),
        shown: listed.filter(seen).map((row) => row.getAttribute("data-issue-row") ?? ""),
      };
    });
  const landingOn = (key: string, edge: "bottom" | "header") =>
    page.evaluate(
      ([key, edge]) => {
        const round = (value: number) => Math.round(value * 10) / 10;
        const focused = document.activeElement;
        const scroller = document.querySelector('[data-testid="issues-table-scroll"]');
        if (!(focused instanceof HTMLElement) || focused === document.body || scroller === null) {
          return { ok: false, text: "the focus is on the body" };
        }
        const own = focused.getBoundingClientRect();
        const frame = scroller.getBoundingClientRect();
        const head =
          scroller.querySelector("thead th")?.getBoundingClientRect().bottom ?? frame.top;
        const padded =
          frame.top +
          scroller.clientTop +
          (Number.parseFloat(getComputedStyle(scroller).scrollPaddingTop) || 0);
        const top = Math.max(0, head, padded);
        const bottom = Math.min(window.innerHeight, frame.bottom);
        const name = focused.getAttribute("aria-label") || focused.tagName.toLowerCase();
        const whole = own.top >= top - 0.5 && own.bottom <= bottom + 0.5;
        const gap = edge === "bottom" ? bottom - own.bottom : own.top - top;
        return {
          ok: name === `Select ${key}` && whole && gap <= 2,
          text:
            `the focus is on "${name}" at top ${round(own.top)} to bottom ${round(own.bottom)}, ` +
            `in a visible part from ${round(top)} (the head's bottom ${round(head)}, the box's ` +
            `padding edge ${round(padded)}) to ${round(bottom)}`,
        };
      },
      [key, edge] as const
    );
  const landings: { ok: boolean; text: string }[] = [];
  for (const size of [
    { height: 900, lift: false, width: 1440 },
    { height: 664, lift: true, width: 390 },
  ]) {
    await page.setViewportSize({ height: size.height, width: size.width });
    await page.goto(view);
    await expect.poll(() => rows.count()).toBeGreaterThanOrEqual(12);
    for (const [edge, part] of [
      ["bottom", 0.3],
      ["bottom", 0.7],
      ["header", 0.3],
      ["header", 0.7],
    ] as const) {
      const where = `project List at ${size.width}x${size.height} with the mark of the row marked last cut by ${part * 100}% ${edge === "bottom" ? "at the box's bottom edge" : "under its sticky header"}`;
      await box.evaluate((node, lift) => {
        if (lift) window.scrollBy(0, node.getBoundingClientRect().top - 60);
        node.scrollTop = (node.scrollHeight - node.clientHeight) / 2;
      }, size.lift);
      if (size.lift) await settledScrollTop(page, WHEEL_STILL_FRAMES);
      await settledScrollTop(box, WHEEL_STILL_FRAMES);
      await expect.poll(async () => (await drawn()).shown.length).toBeGreaterThanOrEqual(3);
      const { order, shown } = await drawn();
      const at = order.indexOf(shown[Math.floor(shown.length / 2)] ?? "");
      const upper = order[at] ?? "";
      const lower = order[at + 1] ?? "";
      const after = order[at + 2] ?? "";
      for (const key of [lower, upper]) {
        await markOf(key).focus();
        await page.keyboard.press("Space");
        await expect(markOf(key)).toBeChecked();
      }
      await expect(bar).toContainText("2 selected");
      await markOf(upper).evaluate(
        (mark, [edge, part]) => {
          const scroller = mark.closest<HTMLElement>('[data-testid="issues-table-scroll"]');
          const own = mark.getBoundingClientRect();
          const head = scroller?.querySelector("thead th")?.getBoundingClientRect().bottom ?? 0;
          const bottom = Math.min(
            window.innerHeight,
            scroller?.getBoundingClientRect().bottom ?? 0
          );
          scroller?.scrollBy(
            0,
            edge === "bottom"
              ? own.bottom - (bottom + own.height * part)
              : own.top - (head - own.height * part)
          );
        },
        [edge, part] as const
      );
      await settledScrollTop(box, WHEEL_STILL_FRAMES);
      await bar.getByRole("button", { exact: true, name: "Take out of epic" }).focus();
      await page.keyboard.press("Enter");
      await expect(bar).toHaveCount(0);
      await expect(markOf(upper)).toHaveCount(0);
      await nextFrames(page);
      await settledScrollTop(box);
      const landing = await landingOn(after, edge);
      landings.push({
        ok: landing.ok,
        text: `${where}: ${landing.text}, want "Select ${after}" whole at that edge`,
      });
    }
  }
  expect(
    landings.map((landing) => landing.ok),
    landings.map((landing) => landing.text).join("; ")
  ).toEqual(landings.map(() => true));
});

// SLOW(>=2s): one project on the List, read with the agent list refused, and one poll of the list held.
test("with the agent list refused, the project List's header filters keep each count the list does not decide while a later poll of the list is out", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const alice = await createIssue({ project: "CORE", title: "Harbour crane" });
  await patchIssue(alice.key, { assignee: "alice", labels: ["alpha"], priority: 1 });
  const bob = await createIssue({ project: "CORE", title: "Signal tower" });
  await patchIssue(bob.key, { assignee: "bob", priority: 2 });
  const more = await createIssue({ project: "CORE", title: "Ferry ramp" });
  await patchIssue(more.key, { assignee: "alice", labels: ["alpha"], priority: 1 });
  const claimed = await createIssue({ project: "CORE", title: "Lantern repair" });
  await patchIssue(claimed.key, { assignee: "alice", labels: ["alpha"], priority: 1 });
  await claimByRunningSession(claimed.key);
  await page.clock.install();
  let holding = false;
  const held: Route[] = [];
  await page.route(
    (url) => url.pathname === "/api/v1/agents/states",
    async (route) => {
      if (holding) {
        held.push(route);
        return;
      }
      await route.fulfill({
        body: '{"error":{"code":"INTERNAL","message":"agent list refused"}}',
        contentType: "application/json",
        status: 500,
      });
    }
  );
  const headerFilterOptions = async (header: string, count: number): Promise<string[]> => {
    const trigger = page.getByRole("button", {
      name: new RegExp(`^Filter ${header}(?:: \\d+ picked)?$`, "u"),
    });
    await trigger.click();
    const options = listOf(trigger).getByRole("option");
    await expect(options).toHaveCount(count);
    const names = await options.evaluateAll((elements) =>
      elements.map(
        (element) =>
          element.getAttribute("aria-label") ??
          Array.from(element.children)
            .filter((child) => child.getAttribute("aria-hidden") !== "true")
            .map((child) => child.textContent ?? "")
            .join("")
            .trim()
      )
    );
    await page.keyboard.press("Escape");
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    return names.sort();
  };
  const filters = [
    { count: 2, header: "Assignee", wanted: ["alice, 2 issues", "bob, 1 issue"] },
    { count: 2, header: "Priority", wanted: ["P1, 2 issues", "P2, 1 issue"] },
    { count: 1, header: "Labels", wanted: ["alpha, 2 issues"] },
  ];
  const lacking = async (where: string): Promise<string[]> => {
    const wrong: string[] = [];
    for (const { count, header, wanted } of filters) {
      const offered = await headerFilterOptions(header, count);
      for (const want of wanted)
        if (!offered.includes(want))
          wrong.push(
            `${where}: ${header} offers ${offered.join(" | ")} where it should hold "${want}"`
          );
    }
    return wrong;
  };
  await page.goto("/projects/CORE/issues?unclaimed=1");
  for (const key of [alice.key, bob.key, more.key])
    await expect(page.locator(`[data-issue-row="${key}"]`)).toBeVisible();
  await expect(page.locator(`[data-issue-row="${claimed.key}"]`)).toHaveCount(0);
  await expect(page.getByTestId("unclaimed-unchecked")).toBeVisible();
  await expect.poll(() => lacking("first read refused"), { timeout: 10_000 }).toEqual([]);
  holding = true;
  await page.clock.fastForward(AGENT_REGISTRY_POLL_MS);
  await expect
    .poll(() => held.length, { message: "a later poll of the agent list" })
    .toBeGreaterThan(0);
  const whileOut = await lacking("a later poll held");
  holding = false;
  for (const route of held.splice(0))
    await route
      .fulfill({
        body: '{"error":{"code":"INTERNAL","message":"agent list refused"}}',
        contentType: "application/json",
        status: 500,
      })
      .catch(() => undefined);
  expect(whileOut, whileOut.join("; ")).toEqual([]);
});

test.describe("with touch on, as on a phone", () => {
  test.use({ hasTouch: true });

  // SLOW(>=2s): ninety issues of an epic seeded, and one Take out of epic read once the box settles.
  test("at 390 Take out of epic with the rows marked last far below the view and not drawn lands the focus on a checkbox wholly in the box's sight, or on the table, by no more than the least scroll @webkit", async ({
    page,
  }) => {
    test.setTimeout(180_000);
    await page.setViewportSize({ height: 664, width: 390 });
    await createProject({ key: "CORE", name: "Core" });
    const epic = await createIssue({ project: "CORE", title: "Table epic" });
    await patchIssue(epic.key, { labels: ["epic"] });
    await createIssues(90, (index) => ({
      parent: epic.key,
      project: "CORE",
      title: `Epic row ${index}`,
    }));
    const bar = page.getByRole("toolbar", { name: "Selected issues" });
    const box = page.getByTestId("issues-table-scroll");
    await page.goto(
      `/projects/CORE/issues?f.epic=${encodeURIComponent(`${epic.key} · Table epic`)}`
    );
    await expect.poll(() => page.locator("[data-issue-row]").count()).toBeGreaterThanOrEqual(12);
    await box.evaluate((node) => {
      window.scrollBy(0, node.getBoundingClientRect().top - 60);
      node.scrollTop = node.scrollHeight;
    });
    await settledScrollTop(box);
    await settledScrollTop(page);
    await nextFrames(page);
    const order = await page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>("[data-issue-row]")]
        .sort((a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top)
        .map((row) => row.getAttribute("data-issue-row") ?? "")
    );
    const upper = order[order.length - 4] ?? "";
    const lower = order[order.length - 3] ?? "";
    for (const key of [lower, upper]) {
      const mark = page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
      await mark.focus();
      await page.keyboard.press("Space");
      await expect(mark).toBeChecked();
    }
    await expect(bar).toContainText("2 selected");
    await box.evaluate((node) => {
      node.scrollTop = 0;
    });
    await settledScrollTop(box);
    await settledScrollTop(page);
    await nextFrames(page);
    await expect(page.locator(`[data-issue-row="${upper}"]`)).toHaveCount(0);
    const takeOutView = () =>
      page.evaluate(() => {
        const node = document.querySelector<HTMLElement>('[data-testid="issues-table-scroll"]');
        const frame = node?.getBoundingClientRect();
        const head = node?.querySelector("thead")?.getBoundingClientRect();
        const marks: Record<string, { bottom: number; top: number }> = {};
        for (const row of document.querySelectorAll<HTMLElement>("[data-issue-row]")) {
          const own = row.querySelector('input[type="checkbox"]')?.getBoundingClientRect();
          if (own !== undefined)
            marks[row.getAttribute("data-issue-row") ?? ""] = { bottom: own.bottom, top: own.top };
        }
        const focused = document.activeElement;
        return {
          bottom: Math.min(window.innerHeight, frame?.bottom ?? 0),
          boxScroll: node?.scrollTop ?? 0,
          focusedRow:
            focused instanceof HTMLInputElement && focused.type === "checkbox"
              ? (focused.closest("[data-issue-row]")?.getAttribute("data-issue-row") ?? null)
              : null,
          onTable: focused !== null && focused === node?.querySelector("table"),
          focusedName: focused?.getAttribute("aria-label") ?? focused?.tagName ?? "nothing",
          marks,
          top: Math.max(0, head?.bottom ?? frame?.top ?? 0),
          windowScroll: window.scrollY,
        };
      });
    const before = await takeOutView();
    await bar.getByRole("button", { exact: true, name: "Take out of epic" }).focus();
    await page.keyboard.press("Enter");
    await expect(bar).toHaveCount(0, { timeout: 15_000 });
    await settledScrollTop(box);
    await settledScrollTop(page);
    await nextFrames(page);
    // One read is the answer: the bar has gone and the box and the window have held still, so
    // nothing moves the focus or the rows after this.
    const now = await takeOutView();
    const scrolled =
      Math.abs(now.boxScroll - before.boxScroll) + Math.abs(now.windowScroll - before.windowScroll);
    const landed = now.focusedRow === null ? undefined : now.marks[now.focusedRow];
    const was = now.focusedRow === null ? undefined : before.marks[now.focusedRow];
    const least =
      was === undefined ? 0 : Math.max(0, was.bottom - before.bottom, before.top - was.top);
    const where =
      `the focus is on ${now.focusedName}` +
      (landed === undefined
        ? ""
        : ` at top ${Math.round(landed.top)} to bottom ${Math.round(landed.bottom)}, in the box's sight from ${Math.round(now.top)} to ${Math.round(now.bottom)}`) +
      `, and the box and the window scrolled ${Math.round(scrolled)} px where the least is ${Math.round(least)} px`;
    const whole =
      landed !== undefined && landed.top >= now.top - 1 && landed.bottom <= now.bottom + 1;
    expect(now.focusedRow !== null || now.onTable, where).toBe(true);
    expect(now.onTable || (whole && scrolled <= least + 1), where).toBe(true);
  });
});

// SLOW(>=2s): one project on the List, its clock moved five minutes, and two polls held.
test("with the agent list refilling from the start, the project List still says the list is refilling while a poll is out five minutes on, as it does in the first minute", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const alice = await createIssue({ project: "CORE", title: "Harbour crane" });
  await patchIssue(alice.key, { assignee: "alice" });
  const bob = await createIssue({ project: "CORE", title: "Signal tower" });
  await patchIssue(bob.key, { assignee: "bob" });
  const claimed = await createIssue({ project: "CORE", title: "Ferry ramp" });
  await patchIssue(claimed.key, { assignee: "alice" });
  await claimByRunningSession(claimed.key);
  await page.clock.install();
  let holding = false;
  const held: Route[] = [];
  const refilling = {
    body: JSON.stringify({ code: "ENVOY_REFILLING", error: "The agent list is refilling." }),
    contentType: "application/json",
    headers: { "Retry-After": "1" },
    status: 503,
  };
  await page.route(
    (url) => url.pathname === "/api/v1/agents/states",
    async (route) => {
      if (holding) {
        held.push(route);
        return;
      }
      await route.fulfill(refilling);
    }
  );
  const notice = page.getByTestId("unclaimed-unchecked");
  const assignee = page.getByRole("button", { name: /^Filter Assignee(?:: \d+ picked)?$/u });
  const noticeWhilePollHeld = async (ms: number, where: string): Promise<string> => {
    holding = true;
    await page.clock.fastForward(ms);
    await page.clock.runFor(1);
    await expect
      .poll(() => held.length, { message: `${where}: a poll of the agent list` })
      .toBeGreaterThan(0);
    await assignee.click();
    await expect(listOf(assignee).getByRole("option")).toHaveCount(2);
    await page.keyboard.press("Escape");
    await expect(assignee).toHaveAttribute("aria-expanded", "false");
    await page.clock.runFor(1);
    // Read once the reader's open and close have rendered, with the poll still held, so the
    // notice is what the page says while that poll is out.
    const said = (await notice.count()) === 0 ? "no notice" : ((await notice.textContent()) ?? "");
    holding = false;
    for (const route of held.splice(0)) await route.fulfill(refilling).catch(() => undefined);
    return said;
  };
  await page.goto("/projects/CORE/issues?unclaimed=1");
  for (const key of [alice.key, bob.key])
    await expect(page.locator(`[data-issue-row="${key}"]`)).toBeVisible();
  await expect(page.locator(`[data-issue-row="${claimed.key}"]`)).toHaveCount(0);
  await expect(notice).toContainText(AGENT_LIST_REFILLING);
  const first = await noticeWhilePollHeld(15_000, "in the first minute");
  expect(first, `in the first minute, with a poll out, the notice reads: ${first}`).toContain(
    AGENT_LIST_REFILLING
  );
  await expect(notice).toContainText(AGENT_LIST_REFILLING);
  const later = await noticeWhilePollHeld(300_000, "five minutes on");
  expect(later, `five minutes on, with a poll out, the notice reads: ${later}`).toContain(
    AGENT_LIST_REFILLING
  );
});

// SLOW(>=2s): ninety issues of an epic seeded, and one Take out of epic read until its box stands still after it lands.
test("after Take out of epic with the rows marked last far above the view lands, the project List's box keeps the frame it had when the focus landed @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Table epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  await createIssues(90, (index) => ({
    parent: epic.key,
    project: "CORE",
    title: `Epic row ${index}`,
  }));
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const box = page.getByTestId("issues-table-scroll");
  const traffic = watchApiRequests(page);
  await page.goto(`/projects/CORE/issues?f.epic=${encodeURIComponent(`${epic.key} · Table epic`)}`);
  await expect.poll(() => page.locator("[data-issue-row]").count()).toBeGreaterThanOrEqual(12);
  await box.evaluate((node) => {
    window.scrollBy(0, node.getBoundingClientRect().top - 60);
    node.scrollTop = 0;
  });
  await settledScrollTop(box);
  await settledScrollTop(page);
  await nextFrames(page);
  const order = await page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>("[data-issue-row]")]
      .sort((a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top)
      .map((row) => row.getAttribute("data-issue-row") ?? "")
  );
  const upper = order[2] ?? "";
  const lower = order[3] ?? "";
  for (const key of [lower, upper]) {
    const mark = page.getByRole("checkbox", { exact: true, name: `Select ${key}` });
    await mark.focus();
    await page.keyboard.press("Space");
    await expect(mark).toBeChecked();
  }
  await expect(bar).toContainText("2 selected");
  await box.evaluate((node) => {
    node.scrollTop = node.scrollHeight;
  });
  await settledScrollTop(box);
  await nextFrames(page);
  await expect(page.locator(`[data-issue-row="${upper}"]`)).toHaveCount(0);
  await box.evaluate((node) => {
    const w = window as unknown as {
      __afterLanding?: {
        first: number[] | null;
        last: number[] | null;
        landed: Element | null;
        on: boolean;
      };
    };
    const record = {
      first: null as number[] | null,
      last: null as number[] | null,
      landed: null as Element | null,
      on: true,
    };
    w.__afterLanding = record;
    const step = () => {
      if (!record.on) return;
      const barGone =
        document.querySelector('[role="toolbar"][aria-label="Selected issues"]') === null;
      const active = document.activeElement;
      if (
        record.landed === null &&
        barGone &&
        active instanceof HTMLInputElement &&
        active.type === "checkbox" &&
        node.contains(active)
      ) {
        record.landed = active;
      }
      if (record.landed !== null) {
        const frame = node.getBoundingClientRect();
        const now = [frame.top, frame.bottom, record.landed.getBoundingClientRect().top];
        if (record.first === null) record.first = now;
        record.last = now;
      }
      requestAnimationFrame(step);
    };
    requestAnimationFrame(step);
  });
  await bar.getByRole("button", { exact: true, name: "Take out of epic" }).focus();
  await page.keyboard.press("Enter");
  await expect(bar).toHaveCount(0, { timeout: 15_000 });
  const lastFrame = () =>
    page.evaluate(() => {
      const w = window as unknown as { __afterLanding?: { last: number[] | null } };
      return JSON.stringify(w.__afterLanding?.last ?? null);
    });
  await expect
    .poll(
      async () => {
        if (!traffic.quietFor(0)) return false;
        const last = await lastFrame();
        if (last === "null") return false;
        await nextFrames(page);
        return traffic.quietFor(0) && (await lastFrame()) === last;
      },
      {
        message:
          "the focus never stood on a checkbox of the table once the bar had gone, or the box never stood still after it",
      }
    )
    .toBe(true);
  // One read is the answer: nothing the press started is out and the box has stood still since
  // the landing, so the record's first and last frames after the landing are final.
  const seen = await page.evaluate(() => {
    const w = window as unknown as {
      __afterLanding?: { first: number[] | null; last: number[] | null; on: boolean };
    };
    const record = w.__afterLanding;
    if (record !== undefined) record.on = false;
    return { first: record?.first ?? null, last: record?.last ?? null };
  });
  const [topAt, bottomAt, markAt] = seen.first ?? [Number.NaN, Number.NaN, Number.NaN];
  const [topNow, bottomNow, markNow] = seen.last ?? [Number.NaN, Number.NaN, Number.NaN];
  const text =
    seen.first === null
      ? "the focus never stood on a checkbox of the table once the bar had gone"
      : `at the landing the box stood at ${Math.round(topAt)} to ${Math.round(bottomAt)}, once still at ` +
        `${Math.round(topNow)} to ${Math.round(bottomNow)}, and the landed checkbox moved ${Math.round(markNow - markAt)} px`;
  expect(seen.first, text).not.toBeNull();
  expect(
    Math.abs(topNow - topAt) <= 1 &&
      Math.abs(bottomNow - bottomAt) <= 1 &&
      Math.abs(markNow - markAt) <= 1,
    text
  ).toBe(true);
});

// SLOW(>=2s): forty issues of an epic seeded, and two Take out of epic presses with their writes held.
test("with Take out of epic's writes held and both marks then unticked, the project List leaves the focus on a control of the list, never the page body, once the rows leave, at 1440 and 390 @webkit", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Table epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  await createIssues(40, (index) => ({
    parent: epic.key,
    project: "CORE",
    title: `Epic row ${index}`,
  }));
  let holding = false;
  const held: Route[] = [];
  await page.route(
    (url) => /^\/api\/v1\/issues\/[^/]+$/u.test(url.pathname),
    async (route) => {
      if (route.request().method() !== "PATCH" || !holding) return route.fallback();
      held.push(route);
    }
  );
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  const box = page.getByTestId("issues-table-scroll");
  const wrong: string[] = [];
  for (const size of [
    { height: 900, width: 1440 },
    { height: 664, width: 390 },
  ]) {
    const where = `project List at ${size.width}x${size.height}`;
    await page.setViewportSize(size);
    await page.goto(
      `/projects/CORE/issues?f.epic=${encodeURIComponent(`${epic.key} · Table epic`)}`
    );
    await expect.poll(() => page.locator("[data-issue-row]").count()).toBeGreaterThanOrEqual(8);
    await box.evaluate((node) => window.scrollBy(0, node.getBoundingClientRect().top - 60));
    await settledScrollTop(page);
    await nextFrames(page);
    const order = await page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>("[data-issue-row]")]
        .sort((a, b) => a.getBoundingClientRect().top - b.getBoundingClientRect().top)
        .map((row) => row.getAttribute("data-issue-row") ?? "")
    );
    const upper = order[2] ?? "";
    const lower = order[3] ?? "";
    const marks = [lower, upper].map((key) =>
      page.getByRole("checkbox", { exact: true, name: `Select ${key}` })
    );
    for (const mark of marks) {
      await mark.focus();
      await page.keyboard.press("Space");
      await expect(mark).toBeChecked();
    }
    await expect(bar).toContainText("2 selected");
    holding = true;
    await bar.getByRole("button", { exact: true, name: "Take out of epic" }).focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => held.length, { message: `${where}: the writes were never sent` })
      .toBeGreaterThan(0);
    for (const mark of marks) {
      await mark.focus();
      await page.keyboard.press("Space");
      await nextFrames(page);
    }
    await expect(bar).toHaveCount(0);
    holding = false;
    for (const route of held.splice(0)) await route.continue().catch(() => undefined);
    await expect(page.locator(`[data-issue-row="${upper}"]`)).toHaveCount(0, { timeout: 15_000 });
    await expect(page.locator(`[data-issue-row="${lower}"]`)).toHaveCount(0, { timeout: 15_000 });
    await settledScrollTop(box);
    await nextFrames(page);
    // One read is the answer: both rows have left the list and the box holds still, so nothing moves
    // the focus after this.
    const focus = await box.evaluate((node) => {
      const active = document.activeElement;
      return {
        body: active === null || active === document.body,
        inList: active !== null && node.contains(active),
        name:
          active === null
            ? "nothing"
            : `${active.tagName.toLowerCase()} "${(active.getAttribute("aria-label") ?? active.textContent ?? "").trim().slice(0, 60)}"`,
      };
    });
    if (focus.body || !focus.inList) {
      wrong.push(
        `${where}: once the rows left the focus is on ${focus.body ? "the page body" : focus.name}`
      );
    }
  }
  expect(wrong, wrong.join("; ")).toEqual([]);
});

// SLOW(>=2s): two issues seeded, and the project List and the project Board opened at 1440.
test("a pointer press on empty space in the List's selection bar line or the Board's scroller focuses the box with no focus ring, and Tab draws the next control's ring @firefox @webkit", async ({
  browserName,
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const first = await createIssue({ project: "CORE", title: "First issue" });
  await createIssue({ project: "CORE", title: "Second issue" });
  await patchIssue(first.key, { status: "todo" });

  const findSpot = (box: Locator) =>
    box.evaluate((node) => {
      const rect = node.getBoundingClientRect();
      const left = Math.max(rect.left + 2, 1);
      const right = Math.min(rect.left + node.clientWidth - 2, window.innerWidth - 1);
      const top = Math.max(rect.top + 2, 1);
      const bottom = Math.min(rect.top + node.clientHeight - 2, window.innerHeight - 1);
      if (right <= left || bottom <= top) return null;
      const midY = (top + bottom) / 2;
      const candidates: [number, number][] = [
        [left + 4, bottom - 3],
        [(left + right) / 2, bottom - 3],
        [right - 4, bottom - 3],
      ];
      for (const child of node.children) {
        const childRect = child.getBoundingClientRect();
        candidates.push([childRect.right + 3, midY]);
        candidates.push([childRect.left - 3, midY]);
      }
      for (const [x, y] of candidates) {
        if (x < left || x > right || y < top || y > bottom) continue;
        if (document.elementFromPoint(x, y) === node) {
          return { x: Math.round(x), y: Math.round(y) };
        }
      }
      return null;
    });

  const emptySpotIn = async (what: string, box: Locator) => {
    await expect.poll(() => findSpot(box), { message: `no empty spot in ${what}` }).not.toBeNull();
    const settled = await settledValue(`${what} empty spot`, () => findSpot(box));
    if (settled === null) throw new Error(`no settled empty spot in ${what}`);
    return settled;
  };

  const focusRingOn = (box: Locator) =>
    box.evaluate((node) => {
      const active = document.activeElement;
      const style = active instanceof HTMLElement ? getComputedStyle(active) : null;
      return {
        boxShadow: style?.boxShadow ?? "none",
        focusVisible: active?.matches(":focus-visible") ?? false,
        isBox: active === node,
        outlineStyle: style?.outlineStyle ?? "none",
        tag: active?.tagName ?? "",
      };
    });

  const pressEmptySpotThenTab = async (
    what: string,
    box: Locator,
    holder: Locator,
    tabStaysIn: boolean
  ) => {
    const spot = await emptySpotIn(what, box);
    await page.mouse.click(spot.x, spot.y);
    await expect
      .poll(() => focusRingOn(box))
      .toEqual({
        boxShadow: "none",
        focusVisible: false,
        isBox: true,
        outlineStyle: "none",
        tag: "DIV",
      });
    await page.keyboard.press("Tab");
    await expect
      .poll(async () => {
        const state = await focusRingOn(box);
        const inHolder = await holder.evaluate((node) => {
          const active = document.activeElement;
          return active !== null && active !== node && node.contains(active);
        });
        return {
          drewRing: state.outlineStyle !== "none" || state.boxShadow !== "none",
          focusVisible: state.focusVisible,
          inHolder,
          isBox: state.isBox,
        };
      })
      .toEqual({
        drewRing: true,
        focusVisible: true,
        inHolder: tabStaysIn,
        isBox: false,
      });
  };

  await page.goto("/projects/CORE/issues");
  const mark = page.getByRole("checkbox", { exact: true, name: `Select ${first.key}` });
  await expect(mark).toBeVisible();
  await mark.click();
  const bar = page.getByRole("toolbar", { name: "Selected issues" });
  await expect(bar).toBeVisible();
  const barLine = bar.locator('> div[tabindex="-1"]').first();
  await expect(barLine).toBeVisible();
  await pressEmptySpotThenTab("selection bar line", barLine, bar, true);

  await openIssuesTab(page, "CORE", "Board");
  const scroller = page.getByTestId("board-scroll-container");
  await expect(scroller).toBeVisible();
  await expect(scroller).toHaveAttribute("tabindex", "-1");
  await expect(page.locator(`[data-board-card="${first.key}"]`)).toBeVisible();
  await pressEmptySpotThenTab("board scroller", scroller, scroller, browserName !== "firefox");
});
