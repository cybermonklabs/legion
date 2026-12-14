/**
 * The single-pointer way of each of Dispatch's ten drags (WCAG 2.2, success criterion 2.5.7):
 * one row per drag, which moves the drag's item by presses alone and fails on any pointer or
 * mouse move with a button held. Every press, setup included, goes through `pressTarget`, a
 * checkbox or radio through its visible label; the version `select`, which a click cannot choose
 * from, is measured and then chosen.
 *
 * @stack real the board, priority and editor-picture rows read back what the server decides of
 * each press - the status, priority and rank it stores for an issue, the rank it stores for a
 * priority, and the spec Markdown it stores for a moved picture - and the other seven rows share
 * the file so that one spec holds all ten rows
 */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { CONTROL } from "../web/src/components/control-names";

import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getIssue,
  getIssueArtifactText,
  listIssues,
  listPriorities,
  patchIssue,
  uploadIssueFile,
} from "./api";
import { openTimeline, shownTimeRange } from "./delivery-chart";
import { seedDeliveryFixture } from "./delivery-seed";
import {
  armHeldMoveGuard,
  expectBeside,
  expectInEntry,
  expectNoHeldMoves,
  expectTargets,
  expectWithinSpan,
  pressTarget,
} from "./drag-guard";
import { documentEditor, openSpec } from "./editor";
import { control, controlRow } from "./filters";
import { inboxRow } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { gotoIssue, marginShell } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { seedPriorities } from "./priorities-seed";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** The desktop width R2 reads each surface at, and the one the priorities page is measured at. */
const WIDE = { height: 900, width: 1440 } as const;

/** The phone the margin sheet and the priorities table are read at. */
const PHONE = { height: 844, width: 390 } as const;

/** The session whose questions seed the Inbox and the margin. */
const AGENT = {
  actor: { id: "e2e-drag-alternatives", kind: "session" as const },
  as: "agent" as const,
};

/** One write the page sent: the id or key its path names, and its body. */
interface Write {
  readonly target: string;
  readonly body: unknown;
}

/** Records each PATCH the page sends to a path `path` matches, whose first group names the
 *  record it writes, from now on. */
function watchPatches(page: Page, path: RegExp): Write[] {
  const sent: Write[] = [];
  page.on("request", (request) => {
    const target = path.exec(new URL(request.url()).pathname)?.[1];
    if (request.method() === "PATCH" && target !== undefined) {
      sent.push({ body: request.postDataJSON(), target: decodeURIComponent(target) });
    }
  });
  return sent;
}

/** A column header's drawn width, rounded to the pixel. */
function headerWidth(header: Locator): Promise<number> {
  return header.evaluate((cell) => Math.round(cell.getBoundingClientRect().width));
}

/** The table layout a page keeps under `key` in its local storage (`components/table-storage.ts`),
 *  or `{}` where it keeps none. */
function savedLayout(
  page: Page,
  key: string
): Promise<{ order?: string[]; sizing?: Record<string, number> }> {
  return page.evaluate((storageKey) => JSON.parse(localStorage.getItem(storageKey) ?? "{}"), key);
}

// SLOW(>=2s): five moves, each opening the card's Move panel and waiting for the board's PATCH
// and its reread.
test("board card: the Move menu moves a card one place in its cell, to the top of another status and between two cards of another lane, each in one PATCH", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  // Created in the rank order the row reads: A above B, and D above F.
  const a = await createIssue({ project: "CORE", title: "Alpha card" });
  const b = await createIssue({ project: "CORE", title: "Bravo card" });
  const c = await createIssue({ project: "CORE", title: "Charlie card" });
  const d = await createIssue({ project: "CORE", title: "Delta card" });
  const e = await createIssue({ project: "CORE", title: "Echo card" });
  const f = await createIssue({ project: "CORE", title: "Foxtrot card" });
  await Promise.all([
    patchIssue(a.key, { priority: 3, status: "todo" }),
    patchIssue(b.key, { priority: 3, status: "todo" }),
    patchIssue(c.key, { priority: 3, status: "in_progress" }),
    patchIssue(d.key, { priority: 0, status: "needs_review" }),
    patchIssue(e.key, { priority: 1, status: "todo" }),
    patchIssue(f.key, { priority: 0, status: "needs_review" }),
  ]);
  const serverOrder = async (keys: readonly string[]) =>
    (await listIssues("CORE")).map((issue) => issue.key).filter((key) => keys.includes(key));

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize({ height: 900, width: 1920 });
    const sent = watchPatches(page, /^\/api\/v1\/issues\/([^/]+)$/);
    await page.goto("/projects/CORE/issues");
    const boardView = page.getByRole("button", { exact: true, name: "Board" });
    await pressTarget(boardView, [boardView]);
    await expect(boardView).toHaveAttribute("aria-pressed", "true");
    const showLanes = page.getByRole("button", { exact: true, name: "Show lanes" });
    await pressTarget(showLanes, [showLanes]);
    await expect(page.getByRole("button", { exact: true, name: "Hide lanes" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    // The board's default: Icebox and Done are collapsed rails.
    await expect(
      page.getByRole("button", { exact: true, name: "Show Icebox & Done" })
    ).toHaveAttribute("aria-pressed", "false");
    const cell = (lane: string, status: string) =>
      page
        .getByRole("region", { exact: true, name: `${lane} lane` })
        .getByRole("region", { exact: true, name: status });
    await expect(cell("P3", "Todo").getByRole("article")).toHaveText([/Alpha card/, /Bravo card/]);
    await expect(cell("P3", "In progress").getByRole("article")).toHaveText([/Charlie card/]);
    await expect(cell("P0", "Needs review").getByRole("article")).toHaveText([
      /Delta card/,
      /Foxtrot card/,
    ]);
    await expect(cell("P1", "Todo").getByRole("article")).toHaveText([/Echo card/]);

    const board = page.getByRole("region", { exact: true, name: "Project board" });
    const card = (key: string) => board.locator(`[data-board-card="${key}"]`);
    const moveButton = (key: string) => card(key).locator("[data-board-move]");
    const panel = (key: string) => page.getByRole("dialog", { exact: true, name: `Move ${key}` });
    /** The board with its panels shut: each card's Move button. */
    const shut = [board.locator("[data-board-move]")];
    /** The Move panel of `key` open: its two step buttons, its lane and status choices (each a
     *  label around a hidden radio, the label the pointer's target) and its Place buttons. */
    const opened = (key: string) => [
      panel(key).getByRole("button", { name: new RegExp(`^Move ${key} (up|down)$`) }),
      panel(key).locator("label"),
      panel(key).getByRole("button", { name: new RegExp(`^Move ${key} (to|after) `) }),
    ];
    const openMove = async (key: string) => {
      await pressTarget(moveButton(key), shut);
      await expect(panel(key)).toBeVisible();
    };
    const choose = async (key: string, choice: string) => {
      // A `has` locator is read inside the label, so it names the radio from the page down.
      const label = panel(key)
        .locator("label")
        .filter({ has: page.getByRole("radio", { exact: true, name: choice }) });
      await pressTarget(label, opened(key));
      await expect(panel(key).getByRole("radio", { exact: true, name: choice })).toBeChecked();
    };
    const press = (key: string, name: string) =>
      pressTarget(panel(key).getByRole("button", { exact: true, name }), opened(key));

    // Each card's Move button is on the card.
    for (const key of [a.key, b.key, c.key, d.key, e.key, f.key]) {
      await expect(moveButton(key)).toHaveAccessibleName(`Move ${key}`);
      await expect(moveButton(key)).toHaveRole("button");
    }

    // One place down its cell, then back up: the moves Shift+J and Shift+K make.
    await openMove(a.key);
    await press(a.key, `Move ${a.key} down`);
    await expect
      .poll(() => sent.slice(0))
      .toEqual([{ body: { rank: { after: b.key } }, target: a.key }]);
    await expect(card(a.key)).toBeFocused();
    await expect.poll(() => serverOrder([a.key, b.key])).toEqual([b.key, a.key]);
    await expect.poll(() => getIssue(a.key)).toMatchObject({ priority: 3, status: "todo" });

    await openMove(a.key);
    await press(a.key, `Move ${a.key} up`);
    await expect
      .poll(() => sent.slice(1))
      .toEqual([{ body: { rank: { before: b.key } }, target: a.key }]);
    await expect(card(a.key)).toBeFocused();
    await expect.poll(() => serverOrder([a.key, b.key])).toEqual([a.key, b.key]);
    await expect.poll(() => getIssue(a.key)).toMatchObject({ priority: 3, status: "todo" });

    // To the top of the next status in its lane: the move Shift+L makes.
    await openMove(a.key);
    await choose(a.key, "In progress");
    await press(a.key, `Move ${a.key} to top of P3, In progress`);
    await expect
      .poll(() => sent.slice(2))
      .toEqual([{ body: { rank: { before: c.key }, status: "in_progress" }, target: a.key }]);
    await expect(cell("P3", "In progress").getByRole("article")).toHaveText([
      /Alpha card/,
      /Charlie card/,
    ]);
    await expect(card(a.key)).toBeFocused();
    await expect.poll(() => getIssue(a.key)).toMatchObject({ priority: 3, status: "in_progress" });
    await expect.poll(() => serverOrder([a.key, c.key])).toEqual([a.key, c.key]);

    // Between two cards of another lane and another status: priority, status and place in one
    // write, which no key makes, so the focus is on the card's Move button.
    await openMove(a.key);
    await choose(a.key, "P0");
    await choose(a.key, "Needs review");
    await press(a.key, `Move ${a.key} after ${d.key} in P0, Needs review`);
    await expect
      .poll(() => sent.slice(3))
      .toEqual([
        {
          body: { priority: 0, rank: { after: d.key, before: f.key }, status: "needs_review" },
          target: a.key,
        },
      ]);
    await expect(moveButton(a.key)).toBeFocused();
    await expect.poll(() => getIssue(a.key)).toMatchObject({ priority: 0, status: "needs_review" });
    await expect.poll(() => serverOrder([d.key, a.key, f.key])).toEqual([d.key, a.key, f.key]);

    // To a collapsed rail of another lane, where the board draws no card: the focus goes to
    // that lane's rail, as a key's move puts it there.
    await openMove(c.key);
    await choose(c.key, "P0");
    await choose(c.key, "Done");
    await press(c.key, `Move ${c.key} to P0, Done`);
    await expect
      .poll(() => sent.slice(4))
      .toEqual([{ body: expect.objectContaining({ priority: 0, status: "done" }), target: c.key }]);
    await expect(card(c.key)).toHaveCount(0);
    await expect(page.locator('[data-board-column="done"][data-board-lane="0"]')).toBeFocused();
    await expect.poll(() => getIssue(c.key)).toMatchObject({ priority: 0, status: "done" });
    await expect
      .poll(async () => (await listIssues("CORE")).find((issue) => issue.key === c.key))
      .toMatchObject({ status: "done" });

    expect(
      sent.map((write) => write.target),
      "one PATCH for each move, and none of the card no press moved"
    ).toEqual([a.key, a.key, a.key, a.key, c.key]);
    expect(await getIssue(e.key)).toMatchObject({ priority: 1, status: "todo" });
    await expectTargets(...shut);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

// SLOW(>=2s): the priorities corpus, then three presses, each read back from the server.
test("priority row: Move up and Move down move a priority past the drawn row beside it, and the first row's Move up is held", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  const [first, second, third] = seed.ids;
  const [firstTitle, , thirdTitle] = seed.titles;
  const stored = async () => {
    const rows = (await listPriorities()).priorities ?? [];
    return { order: rows.map((row) => row.id), ranks: rows.map((row) => row.rank) };
  };
  // Every rank as the server stores it, before any press.
  const seeded = await stored();
  expect(seeded.order).toEqual([first, second, third]);
  const rankOf = (reading: { order: string[]; ranks: string[] }, id: string) =>
    reading.ranks[reading.order.indexOf(id)];

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(WIDE);
    const sent = watchPatches(page, /^\/api\/v1\/priorities\/([^/]+)$/);
    await page.goto("/priorities");
    const table = page.getByRole("table", { exact: true, name: "Priorities table" });
    const row = (id: string) => table.locator(`tr[data-priority-row="${id}"]`);
    const step = (id: string, place: number, title: string, way: "up" | "down") =>
      row(id).getByRole("button", { exact: true, name: `Move #${place} ${title} ${way}` });
    const drawnOrder = () =>
      table
        .locator("tr[data-priority-row]")
        .evaluateAll((rows) => rows.map((one) => one.getAttribute("data-priority-row")));
    // The default order, ascending, and no grouping: the one view the grip is drawn in.
    await expect.poll(drawnOrder).toEqual([first, second, third]);
    await expect(
      row(first).getByRole("button", {
        exact: true,
        name: `Move #1 ${firstTitle}: drag it, or press the up and down arrows`,
      })
    ).toBeVisible();

    // Each priority's two buttons are on its own row.
    for (const [place, id] of seed.ids.entries()) {
      const title = seed.titles[place] ?? "";
      await expect(step(id, place + 1, title, "up")).toBeVisible();
      await expect(step(id, place + 1, title, "down")).toBeVisible();
    }
    const controls = [table.getByRole("button", { name: /^Move #\d+ .+ (up|down)$/ })];

    // #3 up: the drop of #3 onto #2, the drawn row above it.
    await pressTarget(step(third, 3, thirdTitle, "up"), controls);
    await expect
      .poll(() => sent.slice(0))
      .toEqual([{ body: { rank: { before: second } }, target: third }]);
    await expect.poll(drawnOrder).toEqual([first, third, second]);
    await expect(step(third, 2, thirdTitle, "up")).toBeFocused();
    const moved = await stored();
    expect(moved.order).toEqual([first, third, second]);
    expect(rankOf(moved, third)).not.toEqual(rankOf(seeded, third));
    expect(rankOf(moved, second)).toEqual(rankOf(seeded, second));
    expect(rankOf(moved, first)).toEqual(rankOf(seeded, first));

    // And back down: the drop of it onto #2 again, now the drawn row below it.
    await pressTarget(step(third, 2, thirdTitle, "down"), controls);
    await expect
      .poll(() => sent.slice(1))
      .toEqual([{ body: { rank: { after: second } }, target: third }]);
    await expect.poll(drawnOrder).toEqual([first, second, third]);
    await expect(step(third, 3, thirdTitle, "down")).toBeFocused();
    const back = await stored();
    expect(back.order).toEqual([first, second, third]);
    expect(rankOf(back, third)).not.toEqual(rankOf(moved, third));
    expect(rankOf(back, second)).toEqual(rankOf(seeded, second));
    expect(rankOf(back, first)).toEqual(rankOf(seeded, first));

    // #1 up has no drawn row above it: held, and it writes nothing.
    await pressTarget(step(first, 1, firstTitle, "up"), controls, { held: true });
    expect(await stored(), "the held press moved no priority").toEqual(back);
    await expect.poll(drawnOrder).toEqual([first, second, third]);
    expect(sent, "the held press sent no PATCH").toHaveLength(2);
    await expectTargets(...controls);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

/** The project List's columns, every one its table has (`COLUMNS`,
 *  `web/src/features/project/issues-table-model.ts`), hidden ones included: the whole order a
 *  column's move saves. */
const LIST_COLUMNS = [
  "select",
  "priority",
  "queue",
  "key",
  "title",
  "status",
  "epic",
  "assignee",
  "author",
  "labels",
  "claim",
  "asks",
  "created",
  "updated",
] as const;

/** The priorities table's columns by their headers, the names the Columns menu gives their tick
 *  boxes (`PRIORITY_COLUMNS`, `web/src/features/priorities/priorities-model.ts`). */
const PRIORITY_HEADERS = [
  "#",
  "Priority",
  "Owner",
  "Active",
  "Triage, Todo",
  "Backlog, icebox",
  "Closed, 7 days",
  "Newest event",
] as const;

/** The controls of each header of `table`, by its column: each control's name. */
function headerControls(table: Locator): Promise<Record<string, string[]>> {
  return table
    .locator("thead th")
    .evaluateAll((cells) =>
      Object.fromEntries(
        cells.map((cell) => [
          cell.getAttribute("data-column") ?? "",
          [...cell.querySelectorAll("button, input, select, a[href], [role='button']")].map(
            (one) =>
              one.getAttribute("aria-label") ??
              one.getAttribute("title") ??
              (one.textContent ?? "").trim()
          ),
        ])
      )
    );
}

/** The priorities table at a phone's width, as the row reads it before and after a reload: `#`
 *  and the title alone, `#` at 76 px and the two taking the whole box, both pinned and neither
 *  movable, no resize edge, `#`'s header holding its sort alone, and no Columns menu. */
async function expectPhonePriorities(page: Page): Promise<void> {
  const table = page.getByRole("table", { exact: true, name: "Priorities table" });
  // The header the row reads is drawn, with its sort.
  await expect(table.locator('th[data-column="order"] button[title^="Sort"]')).toBeVisible();
  const phoneTable = () =>
    table.evaluate((element) => {
      const box = element.closest('[data-testid$="-table-scroll"]');
      const headers = [...element.querySelectorAll<HTMLElement>("thead th")];
      const order = element.querySelector('th[data-column="order"]');
      const sum = headers.reduce(
        (total, header) => total + header.getBoundingClientRect().width,
        0
      );
      return {
        columns: headers.map((header) => header.getAttribute("data-column")),
        draggable: headers.map(
          (header) =>
            header.querySelector('button[title^="Sort"]')?.getAttribute("draggable") ?? null
        ),
        fillsTheBox: box !== null && Math.abs(sum - box.clientWidth) <= 1,
        orderControls: [
          ...(order?.querySelectorAll("button, input, select, a[href], [role='button']") ?? []),
        ].map((one) =>
          one.matches('button[title^="Sort"]') ? "sort" : one.outerHTML.slice(0, 60)
        ),
        orderWidth: Math.round(order?.getBoundingClientRect().width ?? 0),
        pinned: headers.map((header) => header.style.left !== ""),
        resizeEdges: element.querySelectorAll("span.cursor-col-resize").length,
      };
    });
  await expect.poll(phoneTable, { message: "the priorities table at a phone's width" }).toEqual({
    columns: ["order", "title"],
    draggable: ["false", "false"],
    fillsTheBox: true,
    orderControls: ["sort"],
    orderWidth: 76,
    pinned: [true, true],
    resizeEdges: 0,
  });
  await expect(control(page.getByTestId("main-content"), CONTROL.columnsMenu)).toHaveCount(0);
}

// SLOW(>=2s): the priorities corpus, five presses on the project List, five more and six ticks
// on the priorities page, then a phone's width and a reload.
test("table column: the Columns menu moves a column and steps its width, and on a phone the priorities table draws # and the title alone", async ({
  browser,
}) => {
  await seedPriorities();
  // A fresh context: no column order or width is saved.
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(WIDE);
    const main = page.getByTestId("main-content");
    const panel = page.getByRole("dialog", { exact: true, name: "Columns" });
    const moves = panel.getByRole("button", { name: /^Move .+ (left|right)$/ });
    const widths = panel.getByRole("button", { name: /^Make .+ (narrower|wider)$/ });
    const defaults = panel.getByRole("button", { name: / default width$/ });
    const item = (name: string) => panel.getByRole("button", { exact: true, name });
    const columnsMenu = control(controlRow(main), CONTROL.columnsMenu);

    await page.goto("/projects/CORE/issues");
    const listView = page.getByRole("button", { exact: true, name: "List" });
    await pressTarget(listView, [listView]);
    await expect(listView).toHaveAttribute("aria-pressed", "true");
    const list = page.getByRole("table", { exact: true, name: "Project issues table" });
    const epic = list.locator('th[data-column="epic"]');
    const epicAndStatus = () =>
      list
        .locator("thead th")
        .evaluateAll((cells) =>
          cells
            .map((cell) => cell.getAttribute("data-column"))
            .filter((id) => id === "epic" || id === "status")
        );
    const savedOrder = async () => {
      const order = (await savedLayout(page, "dispatch.project-table.CORE")).order ?? [];
      return {
        columns: [...order].sort(),
        epicBeforeStatus: order.indexOf("status") - order.indexOf("epic") === 1,
      };
    };
    expect((await savedLayout(page, "dispatch.project-table.CORE")).order ?? []).toEqual([]);
    await expect.poll(epicAndStatus).toEqual(["status", "epic"]);
    await expect.poll(() => headerWidth(epic)).toBe(220);
    const headersBefore = await settledValue("the List's header controls", () =>
      headerControls(list)
    );
    expect(headersBefore.epic?.[0], "the Epic header holds its sort").toMatch(/^Sort by Epic/);

    await pressTarget(columnsMenu, [columnsMenu]);
    await expect(panel).toBeVisible();
    const listControls = [moves, widths, defaults];
    await expectInEntry(panel, "Epic", [
      item("Move Epic left"),
      item("Move Epic right"),
      item("Make Epic narrower"),
      item("Make Epic wider"),
      item("Epic default width"),
    ]);
    /** Presses one of the menu's items, which leaves the panel open and the focus on it. */
    const pressItem = async (name: string, controls: readonly Locator[]) => {
      await pressTarget(item(name), controls);
      await expect(panel).toBeVisible();
      await expect(item(name)).toBeFocused();
    };

    await pressItem("Move Epic left", listControls);
    await expect.poll(epicAndStatus).toEqual(["epic", "status"]);
    await expect
      .poll(savedOrder)
      .toEqual({ columns: [...LIST_COLUMNS].sort(), epicBeforeStatus: true });
    await pressItem("Move Epic right", listControls);
    await expect.poll(epicAndStatus).toEqual(["status", "epic"]);

    await pressItem("Make Epic wider", listControls);
    await expect.poll(() => headerWidth(epic)).toBe(244);
    await pressItem("Make Epic narrower", listControls);
    await expect.poll(() => headerWidth(epic)).toBe(220);
    await pressItem("Make Epic narrower", listControls);
    await expect.poll(() => headerWidth(epic)).toBe(196);
    await pressItem("Epic default width", listControls);
    await expect.poll(() => headerWidth(epic)).toBe(220);
    expect(
      await settledValue("the List's header controls", () => headerControls(list)),
      "no header of the List gained a control"
    ).toEqual(headersBefore);

    // The priorities table at a desktop's width: a width saved for the title, which the desktop's
    // fill column does not draw, and one for #, then every column hidden but the title.
    await page.goto("/priorities");
    const priorities = page.getByRole("table", { exact: true, name: "Priorities table" });
    const order = priorities.locator('th[data-column="order"]');
    await expect.poll(() => headerWidth(order)).toBe(76);
    await pressTarget(columnsMenu, [columnsMenu]);
    await expect(panel).toBeVisible();
    await expectInEntry(panel, "Priority", [item("Make Priority narrower")]);
    await expectInEntry(panel, "#", [item("Make # wider")]);
    await pressItem("Make Priority narrower", listControls);
    for (let press = 0; press < 4; press++) {
      await pressItem("Make # wider", listControls);
    }
    await expect.poll(() => headerWidth(order)).toBe(172);
    await expect
      .poll(async () => (await savedLayout(page, "dispatch.project-table.priorities")).sizing)
      .toEqual({ order: 172, title: expect.any(Number) });
    const tick = (header: string) => panel.getByRole("checkbox", { exact: true, name: header });
    // Closed, 7 days starts hidden, so pressing its label would show a column instead.
    for (const header of PRIORITY_HEADERS) {
      await expect(tick(header)).toBeChecked({ checked: header !== "Closed, 7 days" });
    }
    const toHide = PRIORITY_HEADERS.filter((one) => one !== "Priority" && one !== "Closed, 7 days");
    for (const header of toHide) {
      const label = panel
        .locator("label")
        .filter({ has: page.getByRole("checkbox", { exact: true, name: header }) });
      await pressTarget(label, [moves.or(widths).or(defaults)]);
      await expect(tick(header)).not.toBeChecked();
    }
    for (const header of PRIORITY_HEADERS) {
      await expect(tick(header)).toBeChecked({ checked: header === "Priority" });
    }
    // Only pinned columns are drawn now, which no Move item moves.
    await pressTarget(columnsMenu, [widths, defaults]);
    await expect(panel).toHaveCount(0);
    await expectTargets(columnsMenu);

    await page.setViewportSize(PHONE);
    await expectPhonePriorities(page);
    await page.reload();
    await expectPhonePriorities(page);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

// SLOW(>=2s): the Inbox's first load with its reading pane open, then three presses that each
// redraw the pane.
test("Inbox pane divider: Make the reading pane narrower and wider step the pane two points beside the divider", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reading pane width" });
  const ask = await createAsk(issue.key, { question: "Is the reading pane wide enough?" }, AGENT);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(WIDE);
    await page.goto(inboxAt(ask.id));
    await expect(inboxRow(page, ask.id)).toHaveAttribute("data-inbox-selected", "true");
    const divider = page.getByTestId("inbox-pane-divider");
    // The pane at its default share, 60% of the two columns.
    await expect(divider).toHaveAttribute("aria-valuenow", "60");
    const paneWidth = () =>
      page.locator("#inbox-pane").evaluate((pane) => pane.getBoundingClientRect().width);
    const start = await settledValue("the reading pane's width", paneWidth);
    const narrower = page.getByRole("button", {
      exact: true,
      name: "Make the reading pane narrower",
    });
    const wider = page.getByRole("button", { exact: true, name: "Make the reading pane wider" });
    const controls = [narrower, wider];
    await expectBeside(controls, divider);

    await pressTarget(narrower, controls);
    await expect(divider).toHaveAttribute("aria-valuenow", "58");
    await expect(narrower).toBeFocused();
    await expect.poll(paneWidth).toBeLessThan(start);
    await pressTarget(wider, controls);
    await expect(divider).toHaveAttribute("aria-valuenow", "60");
    await expect(wider).toBeFocused();
    await pressTarget(wider, controls);
    await expect(divider).toHaveAttribute("aria-valuenow", "62");
    await expect(wider).toBeFocused();
    await expect.poll(paneWidth).toBeGreaterThan(start);
    await expectTargets(...controls);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

// SLOW(>=2s): the issue page's first load at a phone's width, with its editor and its margin's
// question.
test("margin sheet: a press on the handle opens the review panel and a second closes it, the focus on the handle under its new name", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe review panel opens and closes by a press on its handle.\n",
    title: "Review panel handle",
  });
  await createAsk(issue.key, { question: "Does the handle open the panel?" }, AGENT);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(PHONE);
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("tab", { name: "Spec" })).toHaveAttribute("aria-selected", "true");
    const sheet = page.getByTestId("margin-sheet");
    const open = sheet.getByRole("button", {
      exact: true,
      name: "Open review panel (1 open ask)",
    });
    const close = sheet.getByRole("button", {
      exact: true,
      name: "Close review panel (1 open ask)",
    });
    await expect(open).toBeVisible();
    await expect(sheet).toHaveAttribute("data-expanded", "false");

    await pressTarget(open, [open]);
    await expect(sheet).toHaveAttribute("data-expanded", "true");
    await expect(close).toBeFocused();
    await pressTarget(close, [close]);
    await expect(sheet).toHaveAttribute("data-expanded", "false");
    await expect(open).toBeFocused();
    await expectTargets(open);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

// SLOW(>=2s): the issue page's first load with its editor and its margin, then two presses that
// each redraw the margin column.
test("margin column: Make the margin narrower and wider step the margin column 24 px beside its handle", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe margin column narrows and widens by a press beside its handle.\n",
    title: "Margin column width",
  });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(WIDE);
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("tab", { name: "Spec" })).toHaveAttribute("aria-selected", "true");
    // The issue page every reader has unless they turn the new one on: its margin is a column
    // beside the document, at its default width.
    const shell = page.getByTestId("desktop-margin-shell");
    const handle = shell.getByRole("separator", { exact: true, name: "Resize margin" });
    await expect(handle).toBeVisible();
    const shellWidth = () =>
      shell.evaluate((column) => Math.round(column.getBoundingClientRect().width));
    await expect.poll(shellWidth).toBe(384);
    const narrower = page.getByRole("button", { exact: true, name: "Make the margin narrower" });
    const wider = page.getByRole("button", { exact: true, name: "Make the margin wider" });
    const controls = [narrower, wider];
    await expectBeside(controls, handle);

    await pressTarget(narrower, controls);
    await expect.poll(shellWidth).toBe(360);
    await expect(narrower).toBeFocused();
    await pressTarget(wider, controls);
    await expect.poll(shellWidth).toBe(384);
    await expect(wider).toBeFocused();
    await expectTargets(...controls);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

// SLOW(>=2s): the new issue page's first load, Details opened by its control, then two presses
// that each redraw the drawer.
test("Details drawer: Make Details narrower and wider step the open drawer 24 px beside its handle", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nDetails narrows and widens by a press beside its handle.\n",
    title: "Details drawer width",
  });
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(WIDE);
    await gotoIssue(page, `/issues/${issue.key}`);
    // Every load draws Details closed; its control in the page's header opens it.
    const drawer = marginShell(page);
    await expect(drawer).toHaveCount(1);
    await expect(drawer).toBeHidden();
    const details = page.getByTestId("issue-details-control");
    await pressTarget(details, [details]);
    await expect(drawer).toBeVisible();
    const handle = drawer.getByRole("separator", { exact: true, name: "Resize margin" });
    const drawerWidth = () =>
      drawer.evaluate((aside) => Math.round(aside.getBoundingClientRect().width));
    await expect.poll(drawerWidth).toBe(384);
    const narrower = drawer.getByRole("button", { exact: true, name: "Make Details narrower" });
    const wider = drawer.getByRole("button", { exact: true, name: "Make Details wider" });
    const controls = [narrower, wider];
    await expectBeside(controls, handle);

    await pressTarget(narrower, controls);
    await expect.poll(drawerWidth).toBe(360);
    await expect(narrower).toBeFocused();
    await pressTarget(wider, controls);
    await expect.poll(drawerWidth).toBe(384);
    await expect(wider).toBeFocused();
    await expectTargets(...controls);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

/** The start of 2024-06-01, the day `seedDeliveryFixture` writes its runs in and the timeline
 *  is opened on (`TIMELINE_FIXTURE_QUERY`), in epoch ms. */
const FIXTURE_DAY = Date.parse("2024-06-01T00:00:00Z");

/** The range of that day from hour `from` to hour `to`, as `shownTimeRange` answers it. */
function hours(from: number, to: number): { start: number; end: number } {
  return { end: FIXTURE_DAY + to * 3_600_000, start: FIXTURE_DAY + from * 3_600_000 };
}

/** The timeline's five buttons above its chart, by their names. */
function timelineButtons(page: Page) {
  const button = (name: string) => page.getByRole("button", { exact: true, name });
  return {
    brush: button("Set the brush window to the shown range"),
    earlier: button("Show earlier on the timeline"),
    later: button("Show later on the timeline"),
    zoomIn: button("Zoom in on the timeline"),
    zoomOut: button("Zoom out of the timeline"),
  } as const;
}

/** The brush window the page's address names, each end in epoch ms, or null where it names
 *  none. */
function brushInAddress(page: Page): { ws: number | null; we: number | null } {
  const params = new URL(page.url()).searchParams;
  const at = (name: string) => {
    const value = params.get(name);
    return value === null ? null : Date.parse(value);
  };
  return { we: at("we"), ws: at("ws") };
}

// SLOW(>=2s): the Delivery fixture and the timeline's first paint, then five presses, each read
// back from the chart.
test("timeline zoom: Zoom in, Zoom out, Show earlier and Show later change the range the timeline shows, the focus on each pressed button", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(WIDE);
    await openTimeline(page);
    // The read window: the whole of the fixture's day, and no brush window.
    await expect.poll(() => shownTimeRange(page)).toEqual(hours(0, 24));
    await expect.poll(() => brushInAddress(page)).toEqual({ we: null, ws: null });
    const buttons = timelineButtons(page);
    const controls = Object.values(buttons);
    // The five buttons are beside the chart, within its width.
    const chart = page.getByTestId("delivery-chart");
    await expectBeside(controls, chart);
    await expectWithinSpan(controls, chart);

    // Each press, the range it shows next, and whether the press left its button held: Show
    // earlier stops at the window's start, with the span kept.
    const steps = [
      [buttons.zoomIn, hours(6, 18), false],
      [buttons.zoomIn, hours(9, 15), false],
      [buttons.zoomOut, hours(6, 18), false],
      [buttons.earlier, hours(0, 12), true],
      [buttons.later, hours(6, 18), false],
    ] as const;
    for (const [button, range, held] of steps) {
      await pressTarget(button, controls);
      await expect
        .poll(() => shownTimeRange(page), {
          message: `the range the timeline shows after ${button}`,
        })
        .toEqual(range);
      await expect(button).toBeFocused();
      if (held) await expect(button).toHaveAttribute("aria-disabled", "true");
      else await expect(button).not.toHaveAttribute("aria-disabled", "true");
      // A zoom or a move writes no brush window.
      expect(brushInAddress(page), `the address after ${button}`).toEqual({ we: null, ws: null });
    }
    await expectTargets(...controls);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

// SLOW(>=2s): the Delivery fixture and the timeline's first paint, then a zoom, the brush press
// and clear brush window.
test("timeline brush: Set the brush window to the shown range writes the range the timeline shows into the address, and clear brush window takes it out", async ({
  browser,
}) => {
  await seedDeliveryFixture();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(WIDE);
    await openTimeline(page);
    const day = hours(0, 24);
    await expect.poll(() => shownTimeRange(page)).toEqual(day);
    await expect.poll(() => brushInAddress(page)).toEqual({ we: null, ws: null });
    const buttons = timelineButtons(page);
    const controls = Object.values(buttons);
    const chart = page.getByTestId("delivery-chart");
    await expectBeside(controls, chart);
    await expectWithinSpan(controls, chart);

    // A range shown that is not the read window, so a brush of the read window fails below.
    await pressTarget(buttons.zoomIn, controls);
    await expect
      .poll(() => shownTimeRange(page), { message: "the range the timeline shows after Zoom in" })
      .not.toEqual(day);
    const shown = await settledValue("the range the timeline shows after Zoom in", () =>
      shownTimeRange(page)
    );
    if (shown === null) throw new Error("the timeline shows no range after Zoom in");
    expect(shown, "Zoom in changed the range the timeline shows").not.toEqual(day);

    await pressTarget(buttons.brush, controls);
    await expect
      .poll(() => brushInAddress(page), { message: "the address's brush window" })
      .toEqual({ we: shown.end, ws: shown.start });
    const clear = page.getByRole("button", { exact: true, name: "clear brush window" });
    await expect(clear).toBeVisible();
    await expect(buttons.brush).toBeFocused();

    await pressTarget(clear, [...controls, clear]);
    await expect
      .poll(() => brushInAddress(page), { message: "the address after clear brush window" })
      .toEqual({ we: null, ws: null });
    await expect(clear).toHaveCount(0);
    await expectTargets(...controls);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});

/** The corpus's picture in a table cell (`pmdoc/testdata/corpus/table-cell-pipes.md`, its image
 *  row): its alt text, its address and its title each hold a `|`, which the cell escapes. */
const PIPES_CORPUS = fixture("table-cell-pipes").markdown.split("\n");
const PIPES_IMAGE_ROW = PIPES_CORPUS.find((line) => line.startsWith("| image |")) ?? "";
const CELL_PICTURE = /!\[.*\)/.exec(PIPES_IMAGE_ROW)?.[0] ?? "";

/** A two-row table, the corpus's head and its image row, whose last cell holds that picture. */
const PICTURE_TABLE = [PIPES_CORPUS[0], PIPES_CORPUS[1], PIPES_IMAGE_ROW].join("\n");

/** The same picture as a paragraph spells it, with no `\` before any of its pipes; its alt text,
 *  which names its controls; and its address, which its `img` carries. */
const PARAGRAPH_PICTURE = CELL_PICTURE.replaceAll("\\|", "|");
const PICTURE_ALT = /^!\[([^\]]*)\]/.exec(PARAGRAPH_PICTURE)?.[1] ?? "";
const PICTURE_SRC = /\]\((\S+)/.exec(PARAGRAPH_PICTURE)?.[1] ?? "";

// SLOW(>=2s): a picture uploaded and a spec written around it, the live editor's first load,
// four presses each read back from the stored spec, then a past version.
test("editor picture: Move picture down and up move a drawn picture, a fallback link and a picture leaving a table cell past the next block, each written once and unchanged", async ({
  browser,
}) => {
  // What decides the last press's scope: the corpus's picture holds a `|` in its alt text and
  // its address, which its cell escapes.
  expect(
    {
      alt: PICTURE_ALT.includes("|"),
      escaped: CELL_PICTURE.includes("\\|"),
      src: PICTURE_SRC.includes("|"),
    },
    `the corpus's picture in a table cell (${PIPES_IMAGE_ROW})`
  ).toEqual({ alt: true, escaped: true, src: true });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Pictures\n\nIntro.",
    title: "Pictures that move",
  });
  const shot = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "shot.png",
  });
  // A markdown document: its version's route answers JSON, which no `<img>` can draw, so its
  // picture shows as a link.
  const notes = await createIssueArtifact(issue.key, { content: "# Notes\n", name: "notes.md" });
  expect([shot.artifact.slug, notes.artifact.slug]).toEqual(["shot-png", "notes-md"]);
  const shotRef = `dispatch://${issue.key}/artifact/shot-png@v1`;
  const notesRef = `dispatch://${issue.key}/artifact/notes-md@v1`;
  const shotLine = `![shot.png](${shotRef})`;
  const notesLine = `![notes.md](${notesRef})`;
  // An agent writes the pictures into the spec, each on its own line, as `dispatch doc-edit`
  // does: a new version, whose number the server assigns.
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown: [
            shotLine,
            "Middle paragraph.",
            notesLine,
            "Below the pictures.",
            PICTURE_TABLE,
            "After the table.",
          ].join("\n\n"),
          op: "insert",
        },
      ],
    },
    AGENT
  );
  const newestVersion = async () =>
    Math.max(
      ...((await getArtifact(issue.primary_artifact_id)).versions ?? []).map(({ number }) => number)
    );
  await expect.poll(newestVersion).toBeGreaterThan(1);
  const pictured = await newestVersion();
  const stored = async () => (await getIssueArtifactText(issue.key, "spec")).markdown;
  /** The blocks just before and just after `block` in the stored spec, or null where it holds
   *  no such block. A block is a run of lines between blank lines, trimmed. */
  const beside = async (block: string) => {
    const blocks = (await stored())
      .split(/\n[ \t]*\n/)
      .map((one) => one.trim())
      .filter((one) => one !== "");
    const at = blocks.indexOf(block);
    return at < 0 ? null : { after: blocks[at + 1], before: blocks[at - 1] };
  };

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await armHeldMoveGuard(page);
    await page.setViewportSize(WIDE);
    await openSpec(page, issue.key, "After the table.");
    const editor = documentEditor(page);
    const shotPicture = editor.locator(`[data-dispatch-doc-picture="${shotRef}"]`);
    const notesPicture = editor.locator(`[data-dispatch-doc-picture="${notesRef}"]`);
    // A picture from elsewhere carries no Dispatch reference: its wrapper is the one that holds
    // its `img`.
    const tablePicture = editor
      .locator("[data-dispatch-doc-picture-external]")
      .filter({ has: page.locator(`img[src="${PICTURE_SRC}"]`) });
    const move = (picture: Locator, label: string, way: "up" | "down") =>
      picture.getByRole("button", { exact: true, name: `Move picture ${label} ${way}` });
    const controls = [editor.getByRole("button", { name: /^Move picture .+ (up|down)$/ })];
    await expect(shotPicture.getByRole("img", { name: "shot.png" })).toBeVisible();

    // Each picture's two buttons are on the picture: inside its own wrapper, and nowhere else.
    const pictures = [
      [shotPicture, "shot.png"],
      [notesPicture, "notes.md"],
      [tablePicture, PICTURE_ALT],
    ] as const;
    for (const [picture, label] of pictures) {
      for (const way of ["up", "down"] as const) {
        await expect(move(picture, label, way)).toBeVisible();
        await expect(
          editor.getByRole("button", { exact: true, name: `Move picture ${label} ${way}` })
        ).toHaveCount(1);
      }
    }

    // The drawn picture, past the paragraph after it.
    await pressTarget(move(shotPicture, "shot.png", "down"), controls);
    await expect.poll(async () => (await beside("Middle paragraph."))?.after).toBe(shotLine);
    expect((await stored()).split(shotLine), `${shotLine} is written once`).toHaveLength(2);
    await expect(move(shotPicture, "shot.png", "down")).toBeFocused();

    // The link a picture that cannot draw shows, past the paragraph after it and back. A
    // versioned picture draws a lazy `img` first and turns into its link once that fails to
    // load, so it is scrolled to and its link waited for.
    await notesPicture.scrollIntoViewIfNeeded();
    await expect(
      notesPicture.getByRole("link", { exact: true, name: `${issue.key} notes-md` })
    ).toBeVisible();
    for (const [way, side] of [
      ["down", "after"],
      ["up", "before"],
    ] as const) {
      await pressTarget(move(notesPicture, "notes.md", way), controls);
      await expect.poll(async () => (await beside("Below the pictures."))?.[side]).toBe(notesLine);
      const text = await stored();
      expect(text.split(notesLine), `${notesLine} is written once`).toHaveLength(2);
      expect(text, "the link's words never reach the spec").not.toContain(
        `[${issue.key} notes-md](`
      );
      await expect(move(notesPicture, "notes.md", way)).toBeFocused();
    }

    // The picture in the table's last cell leaves the table whole, for the boundary past the
    // next block, and is written as a paragraph spells it: no table row holds it.
    await pressTarget(move(tablePicture, PICTURE_ALT, "down"), controls);
    await expect
      .poll(async () => (await beside("After the table."))?.after)
      .toBe(PARAGRAPH_PICTURE);
    const moved = await stored();
    expect(moved.split(PARAGRAPH_PICTURE), `${PARAGRAPH_PICTURE} is written once`).toHaveLength(2);
    expect(moved, "the cell's spelling of the picture is gone").not.toContain(CELL_PICTURE);
    const host = new URL(PICTURE_SRC).host;
    expect(
      moved.split("\n").filter((line) => line.trimStart().startsWith("|") && line.includes(host)),
      "no table row holds the picture"
    ).toEqual([]);
    await expect(move(tablePicture, PICTURE_ALT, "down")).toBeFocused();
    await expectTargets(...controls);

    // A past version is read-only: it draws the pictures and no control that moves one. A
    // version is chosen from a `select`, which a click chooses nothing from, so its box is
    // measured as `pressTarget` measures a press and its option is picked as Playwright picks one.
    const versionPicker = page.getByRole("combobox", { name: "Version" });
    await expectTargets(versionPicker);
    await versionPicker.selectOption(String(pictured));
    const versionView = page.getByTestId("version-view");
    await expect(versionView.getByRole("img", { name: "shot.png" })).toBeVisible();
    await expect(versionView.getByRole("button", { name: /^Move picture / })).toHaveCount(0);
  } finally {
    await context.close();
    expectNoHeldMoves();
  }
});
