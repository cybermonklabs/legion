/** @stack real the lists the keys narrow are the server's rows and the listener's live sessions */

import { type CatalogueEntry, KEYMAP_CATALOGUE } from "../web/src/hooks/keymap-catalogue";
import { openAgents, shownAgentRows } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  editArtifact,
} from "./api";
import { displayChoice, displayField, listOf } from "./filters";
import { tabTo as tabUntil } from "./focus";
import { nextFrames } from "./frames";
import { drawer } from "./inbox-drawer";
import { inboxPane, paneScroller, selectRow } from "./inbox-pane";
import { asSession, replyRowId, seedCommentThread } from "./inbox-threads";
import { pressOnceTheShellListens } from "./keyboard";
import {
  MACHINES,
  type SpreadAsk,
  seedAsksOverTwoProjects,
  seedTwoMachines,
} from "./keyboard-complete";
import { onBody } from "./keyboard-issue";
import { machineSession } from "./machines";
import { safariPress } from "./safari-press";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const WIDE = { height: 900, width: 1440 };
const TIGHT = { height: 900, width: 1100 };
const TAB_PRESSES = 200;

async function openInboxPage(page: Page, rows: number): Promise<Locator> {
  await page.setViewportSize(WIDE);
  await page.goto("/");
  const list = page.locator("[data-inbox-row]");
  await expect(list).toHaveCount(rows);
  return list;
}

async function openDrawer(page: Page, rows: number): Promise<Locator> {
  await page.evaluate(() => localStorage.clear());
  await page.goto("/projects/CORE");
  await expect(page.getByRole("button", { exact: true, name: "Board" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("i");
  const list = drawer(page).locator("[data-inbox-row]");
  await expect(list).toHaveCount(rows);
  return list;
}

async function focusRowWithJ(page: Page): Promise<Locator> {
  await page.keyboard.press("j");
  const focused = drawer(page).locator("[data-inbox-row]:focus");
  await expect(focused, "k-filter-keys: in the drawer, j focuses a row").toHaveCount(1);
  const id = String(await focused.getAttribute("data-inbox-row"));
  return drawer(page).locator(`[data-inbox-row="${id}"]`);
}

async function expectFocusOnPage(page: Page, step: string): Promise<void> {
  await expect.poll(() => onBody(page), { message: step }).toBe(true);
}

async function focusPage(page: Page, step: string): Promise<void> {
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  await expectFocusOnPage(page, step);
}

async function shiftFOpens(page: Page, first: Locator, place: string): Promise<Locator> {
  await page.keyboard.press("Shift+F");
  const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
  await expect(panel, `k-filter-keys: ${place}, Shift+F opens the filter panel`).toBeVisible();
  await expect(
    first,
    `k-filter-keys: ${place}, the focus is on the panel's first control`
  ).toBeFocused();
  return panel;
}

async function shiftVOpens(page: Page, section: string, place: string): Promise<Locator> {
  await page.keyboard.press("Shift+V");
  const menu = page.getByRole("dialog", { exact: true, name: "View" });
  await expect(menu, `k-filter-keys: ${place}, Shift+V opens the View menu`).toBeVisible();
  await expect(
    displayField(menu, section),
    `k-filter-keys: ${place}, the focus is on the menu's first control`
  ).toBeFocused();
  return menu;
}

async function tickField(
  page: Page,
  field: Locator,
  typed: string,
  option: RegExp,
  place: string
): Promise<void> {
  await expect(field, `k-filter-keys: ${place}, the focus is on the field`).toBeFocused();
  await page.keyboard.press("Enter");
  const list = listOf(field);
  await expect(list, `k-filter-keys: ${place}, Enter opens the field's list`).toBeVisible();
  await expect(list.getByRole("option").first()).toBeVisible();
  const search = list.getByRole("combobox");
  if ((await search.count()) > 0) {
    await page.keyboard.type(typed);
    const options = list.getByRole("option");
    await expect(
      options,
      `k-filter-keys: ${place}, typing narrows the list to one value`
    ).toHaveCount(1);
    await expect(options).toHaveAccessibleName(option);
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    await expect(
      options,
      `k-filter-keys: ${place}, ArrowDown and Enter turn the value on`
    ).toHaveAttribute("aria-selected", "true");
  } else {
    const address = page.url();
    const choices = list.getByRole("listbox");
    await page.keyboard.type(typed);
    await expect(
      choices,
      `k-filter-keys: ${place}, letters and digits typed in the list stay in it`
    ).toBeFocused();
    expect(page.url(), `k-filter-keys: ${place}, a typed key moved the page`).toBe(address);
    const wanted = list.getByRole("option", { name: option });
    const wantedId = await wanted.getAttribute("id");
    for (let step = 0; step < 8; step += 1) {
      if ((await choices.getAttribute("aria-activedescendant")) === wantedId) break;
      await page.keyboard.press("ArrowDown");
    }
    await expect(choices).toHaveAttribute("aria-activedescendant", wantedId ?? "");
    await page.keyboard.press("Enter");
    await expect(
      wanted,
      `k-filter-keys: ${place}, ArrowDown and Enter turn the value on`
    ).toHaveAttribute("aria-selected", "true");
  }
  await page.keyboard.press("Escape");
  await expect(list, `k-filter-keys: ${place}, Escape closes the field's list`).toBeHidden();
  await expect(
    field,
    `k-filter-keys: ${place}, Escape leaves the focus on the field`
  ).toBeFocused();
}

async function escapeCloses(
  page: Page,
  panel: Locator,
  before: Locator | null,
  place: string
): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(panel, `k-filter-keys: ${place}, Escape closes the panel`).toBeHidden();
  const step = `k-filter-keys: ${place}, Escape puts the focus back where it was before the key`;
  if (before === null) await expectFocusOnPage(page, step);
  else await expect(before, step).toBeFocused();
}

async function arrowToNext(
  page: Page,
  menu: Locator,
  section: string,
  [from, to]: readonly [string, string],
  place: string
): Promise<void> {
  const field = displayField(menu, section);
  await expect(field).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(displayChoice(menu, section, from)).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("Enter");
  await expect(
    field,
    `k-filter-keys: ${place}, ArrowDown and Enter pick the next ${section} choice and close its list`
  ).toBeFocused();
  await expect(displayChoice(menu, section, to)).toHaveCount(0);
}

// SLOW(>=2s): the Inbox opened twice, with its filter panel worked by key in each.
test("k-filter-keys: on the Inbox page and in its drawer Shift+F opens the Filter panel on its first field, whose keys narrow the list, and Escape twice hands the focus back", async ({
  page,
}) => {
  await seedAsksOverTwoProjects();
  const field = page.getByRole("button", { name: "Filter by priority" });

  const rows = await openInboxPage(page, 4);
  await focusPage(page, "k-filter-keys: on the Inbox, the focus starts on the page");
  const panel = await shiftFOpens(page, field, "on the Inbox");
  await tickField(page, field, "j1", /^P1,/, "on the Inbox");
  await expect(rows, "k-filter-keys: on the Inbox, the field narrows the list").toHaveCount(2);
  await escapeCloses(page, panel, null, "on the Inbox");
  await expect(rows, "k-filter-keys: on the Inbox, the narrowing stays").toHaveCount(2);
  await expect(page).toHaveURL(/[?&]priority=P1(&|$)/);

  const inDrawer = await openDrawer(page, 4);
  const drawerRow = await focusRowWithJ(page);
  const drawerPanel = await shiftFOpens(page, field, "in the drawer");
  await tickField(page, field, "j1", /^P1,/, "in the drawer");
  await expect(inDrawer, "k-filter-keys: in the drawer, the field narrows the list").toHaveCount(2);
  await escapeCloses(page, drawerPanel, drawerRow, "in the drawer");
  await expect(inDrawer, "k-filter-keys: in the drawer, the narrowing stays").toHaveCount(2);
  await expect(drawer(page), "k-filter-keys: the drawer stays open").toBeVisible();
});

async function prioritiesListed(rows: Locator, asks: readonly SpreadAsk[]) {
  const ids = await rows.evaluateAll((nodes) =>
    nodes.map((node) => node.getAttribute("data-inbox-row"))
  );
  return ids.map((id) => asks.find((ask) => ask.askId === id)?.priority);
}

// SLOW(>=2s): the Inbox opened twice, with its View menu worked by key in each.
test("k-filter-keys: on the Inbox page and in its drawer Shift+V opens the View menu on its first choice, whose arrows sort and group the list, and Escape hands the focus back", async ({
  page,
}) => {
  const asks = await seedAsksOverTwoProjects();

  const rows = await openInboxPage(page, 4);
  await focusPage(page, "k-filter-keys: on the Inbox, the focus starts on the page");
  const menu = await shiftVOpens(page, "Sort by", "on the Inbox");
  await arrowToNext(page, menu, "Sort by", ["newest", "priority"], "on the Inbox");
  await expect(page, "k-filter-keys: on the Inbox, the list is sorted by priority").toHaveURL(
    /[?&]sort=priority(&|$)/
  );
  await page.keyboard.press("ArrowDown");
  await arrowToNext(page, menu, "Group by", ["priority", "urgency"], "on the Inbox");
  await expect(page, "k-filter-keys: on the Inbox, the list is grouped by urgency").toHaveURL(
    /[?&]group=urgency(&|$)/
  );
  await expect(
    page.getByRole("button", { name: /^Medium \(4\)$/ }),
    "k-filter-keys: on the Inbox, the list is banded by urgency"
  ).toBeVisible();
  await expect
    .poll(() => prioritiesListed(rows, asks), {
      message: "k-filter-keys: on the Inbox, the band lists the rows by priority",
    })
    .toEqual([1, 1, 2, 2]);
  await escapeCloses(page, menu, null, "the Inbox's View menu");

  await openDrawer(page, 4);
  const drawerRow = await focusRowWithJ(page);
  const drawerMenu = await shiftVOpens(page, "Sort by", "in the drawer");
  await page.keyboard.press("ArrowDown");
  await arrowToNext(page, drawerMenu, "Group by", ["priority", "urgency"], "in the drawer");
  await expect(
    drawer(page).getByRole("button", { name: /^Medium \(4\)$/ }),
    "k-filter-keys: in the drawer, the list is banded by urgency"
  ).toBeVisible();
  await escapeCloses(page, drawerMenu, drawerRow, "the drawer's View menu");
  await expect(drawer(page), "k-filter-keys: the drawer stays open").toBeVisible();
});

test("k-filter-keys: beside the list Shift+F opens the Filter panel while the reading pane holds the focus, and types an F while the reply box holds it", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  const thread = await seedCommentThread(issue.key, "Which mirror replays?", "The second one.");
  await openInboxPage(page, 1);
  await selectRow(page, replyRowId(thread));
  const box = inboxPane(page).getByRole("textbox", { name: "Reply" });
  await expect(box).toBeVisible();
  await page.keyboard.press("l");
  await expect(paneScroller(page)).toBeFocused();
  const panel = await shiftFOpens(
    page,
    page.getByRole("button", { name: "Filter by priority" }),
    "in the reading pane"
  );
  await escapeCloses(page, panel, paneScroller(page), "in the reading pane");

  await box.click();
  await page.keyboard.press("Shift+F");
  await expect(box, "k-filter-keys: in the reply box, Shift+F types an F").toHaveValue("F");
  await nextFrames(page);
  await expect(panel, "k-filter-keys: in the reply box, Shift+F opens no panel").toBeHidden();
});

test("k-filter-keys: on the Inbox page, after a press elsewhere shuts the Filter panel that Shift+F opened and the field's list open in it, Escape out of a panel opened by a press as Safari makes it puts the focus on its button", async ({
  page,
}) => {
  await seedAsksOverTwoProjects();
  const rows = await openInboxPage(page, 4);
  await rows.nth(1).focus();
  const field = page.getByRole("button", { name: "Filter by priority" });
  const panel = await shiftFOpens(page, field, "from a row");
  await page.keyboard.press("Enter");
  const list = listOf(field);
  await expect(list, "k-filter-keys: Enter opens the field's list").toBeVisible();
  await page.mouse.click(WIDE.width - 40, WIDE.height - 200);
  await expect(list, "k-filter-keys: a press elsewhere shuts the field's list").toBeHidden();
  await expect(panel, "k-filter-keys: a press elsewhere shuts the panel").toBeHidden();
  const trigger = page.getByRole("button", { exact: true, name: "Filter" });
  await safariPress(trigger);
  await expect(panel).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(panel).toBeHidden();
  await nextFrames(page);
  await expect(
    trigger,
    "k-filter-keys: Escape out of a panel the pointer opened leaves the focus on its button"
  ).toBeFocused();
});

// SLOW(>=2s): the Inbox laid out five times, with its View menu opened by key in three of them.
test("k-filter-keys: on the Inbox page the focus goes back to the row Shift+V was pressed on, by Escape after the window widened with the View menu open in More, and at once as the window narrows and closes the menu", async ({
  page,
}) => {
  await seedAsksOverTwoProjects();
  const rows = await openInboxPage(page, 4);
  await page.setViewportSize(TIGHT);
  const inBar = page.getByRole("button", { exact: true, name: "View" });
  await expect(inBar, "k-filter-keys: the narrow bar keeps View in More").toHaveCount(0);
  const row = rows.nth(1);
  await row.focus();
  const menu = await shiftVOpens(page, "Sort by", "in the narrow bar");
  await page.setViewportSize(WIDE);
  await expect(inBar, "k-filter-keys: the wide bar draws View").toBeVisible();
  await expect(
    page.getByRole("menu", { name: "More" }),
    "k-filter-keys: More closes as View leaves it"
  ).toHaveCount(0);
  await escapeCloses(page, menu, row, "after the window widened");

  await shiftVOpens(page, "Sort by", "in the wide bar");
  await page.setViewportSize(TIGHT);
  await expect(menu, "k-filter-keys: the View menu closes as it goes into More").toBeHidden();
  await expect(row, "k-filter-keys: the focus is back on the row").toBeFocused();

  await shiftVOpens(page, "Sort by", "in the narrow bar again");
  await page.setViewportSize({ height: 900, width: 900 });
  await expect(
    page.getByRole("button", { name: "Inbox options" }),
    "k-filter-keys: the Inbox keeps its controls in Inbox options"
  ).toBeVisible();
  await expect(menu, "k-filter-keys: the View menu closes with its bar").toBeHidden();
  await expect(row, "k-filter-keys: the focus is on the row below 1024 px").toBeFocused();
});

// SLOW(>=2s): Firefox opens the Inbox, then its filter panel and the Priority list by key.
test("k-filter-keys: on the Inbox page an Escape held down in the Filter panel's open list closes the list alone, and the panel stays open with the focus on the field @firefox", async ({
  page,
}) => {
  await seedAsksOverTwoProjects();
  await openInboxPage(page, 4);
  await focusPage(page, "k-filter-keys: the focus starts on the page");
  const field = page.getByRole("button", { name: "Filter by priority" });
  const panel = await shiftFOpens(page, field, "on the Inbox");
  await page.keyboard.press("Enter");
  const list = listOf(field);
  await expect(list, "k-filter-keys: Enter opens the field's list").toBeVisible();
  for (let press = 0; press < 11; press += 1) await page.keyboard.down("Escape");
  await page.keyboard.up("Escape");
  await expect(list, "k-filter-keys: the held Escape closes the list").toBeHidden();
  await nextFrames(page);
  await expect(panel, "k-filter-keys: its repeats leave the panel open").toBeVisible();
  await expect(field, "k-filter-keys: the focus is on the field").toBeFocused();
  await escapeCloses(page, panel, null, "after the held Escape");
});

test("k-filter-keys: on the Agents page Shift+F opens the Filter panel on its first field, whose keys narrow the list, and Escape twice hands the focus back", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  await seedTwoMachines(Date.now());
  await createAsk(
    issue.key,
    { question: "Which mirror replays first?" },
    { actor: { id: sessionIds.observer, kind: "session" as const }, as: "agent" as const }
  );
  await page.setViewportSize(WIDE);
  await openAgents(page);
  const agents = shownAgentRows(page);
  await expect(agents).toHaveCount(2);
  await focusPage(page, "k-filter-keys: on the Agents page, the focus starts on the page");
  const group = page.getByRole("button", { name: "Filter by group" });
  const panel = await shiftFOpens(page, group, "on the Agents page");
  await tickField(page, group, "Idl", /^Idle/, "on the Agents page");
  await expect(agents, "k-filter-keys: on the Agents page, the field narrows the list").toHaveCount(
    1
  );
  await escapeCloses(page, panel, null, "on the Agents page");
  await expect(agents, "k-filter-keys: on the Agents page, the narrowing stays").toHaveCount(1);
});

test("k-filter-keys: on the Agents page the search bar's Open the filter panel opens the Filter panel with the focus on its first field", async ({
  page,
}) => {
  await seedTwoMachines(Date.now());
  await page.setViewportSize(WIDE);
  await openAgents(page);
  await expect(shownAgentRows(page)).toHaveCount(2);
  await page.keyboard.press("Control+k");
  const search = page.getByRole("dialog", { name: "Search" });
  await search.getByRole("combobox", { name: "Search" }).fill("open the filter");
  await expect(
    search.getByRole("group", { name: "Actions" }).getByRole("option"),
    "k-filter-keys: the search bar offers the Agents page's Filter panel"
  ).toHaveCount(1);
  await page.keyboard.press("Enter");
  await expect(search).toHaveCount(0);
  const panel = page.getByRole("dialog", { exact: true, name: "Filter" });
  await expect(panel, "k-filter-keys: the search bar's row opens the filter panel").toBeVisible();
  await expectFocusOn(
    page,
    page.getByRole("button", { name: "Filter by group" }),
    "k-filter-keys: the search bar's row puts the focus on the panel's first control"
  );
});

function focusAgainst(target: Locator): Promise<string> {
  return target.evaluateAll((elements) => {
    if (elements.length !== 1) return `on no one target: the page draws ${elements.length}`;
    const focused = document.activeElement;
    if (focused === elements[0]) return "on it";
    if (focused === null || focused === document.body) return "on the page's body";
    const name = focused.getAttribute("aria-label") ?? (focused.textContent ?? "").trim();
    return `on ${focused.getAttribute("role") ?? focused.tagName.toLowerCase()} "${name.slice(0, 80)}"`;
  });
}

async function expectFocusOn(page: Page, target: Locator, step: string): Promise<void> {
  await expect.poll(() => focusAgainst(target), { message: step }).toBe("on it");
  await nextFrames(page);
  expect(await focusAgainst(target), `${step}, two frames later`).toBe("on it");
}

async function tabTo(page: Page, control: Locator, message: string): Promise<void> {
  for (let press = 0; press < TAB_PRESSES; press += 1) {
    if ((await focusAgainst(control)) === "on it") return;
    await page.keyboard.press("Tab");
  }
  expect(await focusAgainst(control), message).toBe("on it");
}

function highlightedBy(search: Locator): Promise<string> {
  return search.evaluate((box) => {
    const row = document.getElementById(box.getAttribute("aria-activedescendant") ?? "");
    return (row?.textContent ?? "").replace("✓", "").trim();
  });
}

async function arrowTo(
  page: Page,
  search: Locator,
  rows: readonly string[],
  [from, to]: readonly [string, string],
  step: string
): Promise<void> {
  const by = rows.indexOf(to) - rows.indexOf(from);
  for (let press = 0; press < Math.abs(by); press += 1) {
    await page.keyboard.press(by > 0 ? "ArrowDown" : "ArrowUp");
  }
  await expect.poll(() => highlightedBy(search), { message: step }).toBe(to);
}

interface GhostList {
  readonly what: string;
  readonly field: "machine" | "role";
  readonly ghost: string;
  readonly search: string;
  readonly rows: readonly string[];
  readonly live: string;
}

async function ghostListFocus(page: Page, list: GhostList): Promise<void> {
  const say = (step: string) => `k-list-focus: ${list.what}, ${step}`;
  const now = Date.now();
  const planner = machineSession(sessionIds.planner, "Planner", {
    host: MACHINES[0],
    lastSeen: now - 30_000,
  });
  await seedTwoMachines(now, [{ ...planner, roles: ["planner"] }]);
  await page.setViewportSize(WIDE);
  const trigger = page.getByRole("button", { name: `Filter by ${list.field}` });
  const search = listOf(trigger).getByRole("combobox", { name: list.search });
  const row = (value: string) => listOf(trigger).getByRole("option", { exact: true, name: value });
  const staysOpen = (step: string) =>
    expect(trigger, say(step)).toHaveAttribute("aria-expanded", "true");
  const openList = async (pass: string) => {
    await page.goto(`/agents?${list.field}=${list.ghost}`);
    await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
    await focusPage(page, say(`${pass}: the focus starts on the page`));
    await page.keyboard.press("Shift+F");
    await expect(
      page.getByRole("dialog", { exact: true, name: "Filter" }),
      say(`${pass}: Shift+F opens the Filter panel`)
    ).toBeVisible();
    await tabTo(page, trigger, say(`${pass}: Tab reaches the list's trigger`));
    await page.keyboard.press("Enter");
    await expectFocusOn(page, search, say(`${pass}: Enter opens the list on its search box`));
  };

  await openList("by the arrows");
  await expect(
    listOf(trigger).getByRole("option"),
    say(`the list holds ${list.rows.join(", ")}`)
  ).toHaveText(list.rows.map((value) => new RegExp(`^✓?${value}$`)));
  await expect
    .poll(() => highlightedBy(search), { message: say("the list opens on the picked row") })
    .toBe(list.ghost);
  await arrowTo(
    page,
    search,
    list.rows,
    [list.ghost, list.live],
    say(`the arrows reach ${list.live}`)
  );
  await page.keyboard.press("Enter");
  await expect(row(list.live), say(`Enter picks ${list.live}`)).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expectFocusOn(page, search, say(`the pick of ${list.live} leaves the focus in the box`));
  await staysOpen("the pick keeps the list open");
  await arrowTo(
    page,
    search,
    list.rows,
    [list.live, list.ghost],
    say(`the arrows reach ${list.ghost}`)
  );
  await page.keyboard.press("Enter");
  await expect(
    row(list.ghost),
    say(`Enter unpicks ${list.ghost} and takes its row away`)
  ).toHaveCount(0);
  await expectFocusOn(page, search, say("the row that left leaves the focus in the box"));
  await staysOpen("the unpick keeps the list open");

  await openList("on its focused row");
  await row(list.ghost).focus();
  await expect(row(list.ghost), say(`the ${list.ghost} row takes the focus`)).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    row(list.ghost),
    say(`Enter on the focused ${list.ghost} row takes the row away`)
  ).toHaveCount(0);
  await expectFocusOn(page, search, say("the focused row that left leaves the focus in the box"));
  await staysOpen("the unpick on the focused row keeps the list open");
}

// SLOW(>=2s): the Agents page loaded twice, its Role list opened by key and picked from each time.
test("k-list-focus: on the Agents page's Filter, Enter on a role the arrows reach, on the picked role no live session reports, and on that role's focused row leaves the focus in the Role list's search box @firefox @webkit", async ({
  page,
}) => {
  await ghostListFocus(page, {
    field: "role",
    ghost: "ghost-role",
    live: "planner",
    rows: ["planner", "ghost-role"],
    search: "Search roles",
    what: "the Agents Role list",
  });
});

// SLOW(>=2s): the Agents page loaded twice, its Machine list opened by key and picked from each time.
test("k-list-focus: on the Agents page's Filter, Enter on a machine the arrows reach, on the picked machine no live session reports, and on that machine's focused row leaves the focus in the Machine list's search box @firefox @webkit", async ({
  page,
}) => {
  await ghostListFocus(page, {
    field: "machine",
    ghost: "ghost-box",
    live: MACHINES[0],
    rows: [...MACHINES, "ghost-box"],
    search: "Search machines",
    what: "the Agents Machine list",
  });
});

// SLOW(>=2s): four questions over two projects seeded, the Inbox loaded on Core and a project no row holds, its Project list opened by key.
test("k-list-focus: on the Inbox's Filter, Enter on the focused row of a picked project no row holds takes the row away and leaves the focus in the Project list's search box @firefox @webkit", async ({
  page,
}) => {
  const say = (step: string) => `k-list-focus: the Inbox Project list, ${step}`;
  await seedAsksOverTwoProjects();
  await page.setViewportSize(WIDE);
  await page.goto("/?project=CORE,GHOST");
  await expect(
    page.locator("[data-inbox-row]"),
    say("the Inbox shows Core's two rows")
  ).toHaveCount(2);
  const trigger = page.getByRole("button", { name: "Filter by project" });
  const search = listOf(trigger).getByRole("combobox", { name: "Search project" });
  const ghost = listOf(trigger).getByRole("option", { name: /^GHOST\b/ });
  await focusPage(page, say("the focus starts on the page"));
  await page.keyboard.press("Shift+F");
  await expect(
    page.getByRole("dialog", { exact: true, name: "Filter" }),
    say("Shift+F opens the Filter panel")
  ).toBeVisible();
  await tabTo(page, trigger, say("Tab reaches the list's trigger"));
  await page.keyboard.press("Enter");
  await expectFocusOn(page, search, say("Enter opens the list on its search box"));
  await ghost.focus();
  await expect(ghost, say("the GHOST row takes the focus")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(ghost, say("Enter on the focused GHOST row takes the row away")).toHaveCount(0);
  await expectFocusOn(page, search, say("the focused row that left leaves the focus in the box"));
  await expect(trigger, say("the unpick keeps the list open")).toHaveAttribute(
    "aria-expanded",
    "true"
  );
});

const SECOND_KEYS = ["Alt+Shift+I", "Alt+Shift+U", "Alt+Shift+Y", "Alt+Shift+J"];

function keyNoActionHolds(): string {
  const held = new Set(
    (Object.values(KEYMAP_CATALOGUE) as readonly CatalogueEntry[]).flatMap((entry) =>
      [...entry.keys, ...(entry.fixedKeys ?? [])].map((key) => key.toLowerCase())
    )
  );
  const free = SECOND_KEYS.find((key) => !held.has(key.toLowerCase()));
  if (free === undefined) throw new Error("c-remap-settings: the catalogue holds every key tried");
  return free;
}

async function pressOnPage(page: Page, keys: readonly string[]): Promise<void> {
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  for (const key of keys) await page.keyboard.press(key);
}

async function helpKeysOf(page: Page, label: string): Promise<string[]> {
  await pressOnPage(page, ["?"]);
  const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  await expect(help).toBeVisible();
  const row = help.getByRole("listitem").filter({ hasText: label }).first();
  const keys = await row.locator("kbd").allTextContents();
  await page.keyboard.press("Escape");
  await expect(help).toHaveCount(0);
  return keys;
}

test("c-remap-settings: a second key of Go to Inbox runs it in another tab at once, a held key and a first press are refused by name, no key runs nothing, and Reset all puts every key back", async ({
  context,
  page,
}) => {
  await createProject({ key: "KEYS", name: "Keyboard controls" });
  const { artifact } = await createProjectDocument("KEYS", {
    content: "# Runbook\n\nThe mirror replays the ledger at noon.\n",
    name: "Runbook",
  });
  const documentPath = `/projects/KEYS/documents/${artifact.slug}`;
  const second = keyNoActionHolds();
  const other = await context.newPage();
  const openDocument = async () => {
    await other.goto(documentPath);
    await expect(other.getByRole("heading", { name: "Runbook" }).first()).toBeVisible();
  };
  try {
    await page.setViewportSize(WIDE);
    await other.setViewportSize(WIDE);
    await openDocument();
    await page.goto("/settings#keyboard-shortcuts");
    const shortcuts = page.getByRole("region", { name: "Keyboard shortcuts" });
    await expect(shortcuts, "Settings has a Keyboard shortcuts section").toBeVisible();
    for (const scope of ["Global", "Inbox", "Board", "Agents"]) {
      await expect(
        shortcuts.getByRole("button", { name: new RegExp(`^${scope} \\(\\d+\\)$`) }),
        `c-remap-settings: the section lists the ${scope} actions, shut`
      ).toHaveAttribute("aria-expanded", "false");
    }
    await shortcuts.getByRole("button", { name: /^Global \(\d+\)$/ }).click();
    const goToInbox = shortcuts.getByRole("listitem", { exact: true, name: "Go to Inbox" });
    await expect(goToInbox.getByRole("button", { name: "Change g then i" })).toBeVisible();

    await goToInbox.getByRole("button", { name: "Add key" }).click();
    await page.keyboard.press(second);
    await expect(goToInbox.getByRole("button", { name: `Remove ${second}` })).toBeVisible();

    await pressOnPage(other, [second]);
    await expect(other, "the new key runs Go to Inbox without a reload").toHaveURL(/\/$/);
    await openDocument();
    await pressOnPage(other, ["g", "i"]);
    await expect(other, "g i still runs Go to Inbox").toHaveURL(/\/$/);
    expect(await helpKeysOf(other, "Go to Inbox")).toEqual(["g", "i", second]);

    for (const [key, named] of [
      ["c", /c is already the key of Create issue\./],
      ["g", /^g is the first press of g then \w+, /],
    ] as const) {
      await goToInbox.getByRole("button", { name: "Add key" }).click();
      await page.keyboard.press(key);
      await expect(goToInbox.getByRole("alert")).toHaveText(named);
      await page.keyboard.press("Escape");
      await expect(goToInbox.getByRole("alert")).toHaveCount(0);
    }

    await goToInbox.getByRole("button", { name: "Remove g then i" }).click();
    await goToInbox.getByRole("button", { name: `Remove ${second}` }).click();
    await expect(goToInbox.getByText("No key")).toBeVisible();
    await openDocument();
    await pressOnPage(other, [second]);
    await pressOnPage(other, ["g", "i"]);
    await expect(other, "with no key, nothing runs Go to Inbox").toHaveURL(
      new RegExp(`${documentPath}$`)
    );
    await expect(
      drawer(other),
      "the tab's keys were live while nothing ran: i opened the Inbox"
    ).toBeVisible();
    await other.keyboard.press("Escape");
    await expect(drawer(other)).toHaveCount(0);
    await pressOnPage(other, ["?"]);
    await expect(
      other.getByRole("dialog", { name: "Keyboard shortcuts" }),
      "the tab's keys were live while nothing ran"
    ).toBeVisible();
    await other.keyboard.press("Escape");

    await shortcuts.getByRole("button", { name: "Reset all" }).click();
    await expect(goToInbox.getByRole("button", { name: "Change g then i" })).toBeVisible();
    await openDocument();
    await pressOnPage(other, [second]);
    await expect(other, "after Reset all the second key does nothing").toHaveURL(
      new RegExp(`${documentPath}$`)
    );
    await pressOnPage(other, ["Escape", "g", "i"]);
    await expect(other, "after Reset all g i runs Go to Inbox").toHaveURL(/\/$/);
  } finally {
    await other.close();
  }
});

const AWAY = "https://example.com/a";

async function seedLinkCopy(origin: string) {
  await createProject({ key: "CORE", name: "Core" });
  const other = await createIssue({ project: "CORE", title: "Ledger handover" });
  const reference = `dispatch://${other.key}`;
  const links = `Read [a page elsewhere](${AWAY}), [the other issue](${reference}), its key ${other.key} and [the other issue's page](${origin}/issues/${other.key}).`;
  const host = await createIssue({
    project: "CORE",
    spec: `# Mirror replay\n\n${links}\n\nThe anchor of a review comment.\n`,
    title: "Mirror replay",
  });
  const comment = await createComment(host.key, {
    anchor: { artifact: "spec", quote: "The anchor of a review comment." },
    body: links,
  });
  await editArtifact(
    host.primary_artifact_id,
    { ops: [{ after: "end", markdown: "A later line.", op: "insert" }] },
    asSession()
  );
  const ask = await createAsk(host.key, { question: `Which page? ${links}` }, asSession());
  return { askId: ask.id, commentId: comment.id, hostKey: host.key, reference };
}

async function expectCopiedLink(page: Page, link: Locator, expected: string): Promise<void> {
  await expect(link).toBeFocused();
  await page.evaluate(() => navigator.clipboard.writeText("clipboard control"));
  await page.keyboard.press("y");
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(expected);
}

async function expectReferencesDrawn(body: Locator, reference: string): Promise<void> {
  await expect(body.locator(`a[data-dispatch-ref="${reference}"]`)).toHaveCount(3);
}

test("k-link-copy: y on a focused link copies its address in the Inbox's reading pane and in the drawer, before the Inbox's own y", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize(WIDE);
  await page.goto("/agents");
  const seed = await seedLinkCopy(new URL(page.url()).origin);
  await page.goto("/");
  await selectRow(page, seed.askId);
  await page.keyboard.press("l");
  const pane = paneScroller(page);
  await expect(pane).toBeFocused();
  const outside = pane.getByRole("link", { exact: true, name: "a page elsewhere" });
  const references = pane.locator(`a[data-dispatch-ref="${seed.reference}"]`);
  await expect(references).toHaveCount(3);
  await tabUntil(page, outside, "the external link in the Inbox reading pane", 64);
  await expectCopiedLink(page, outside, AWAY);
  for (const index of [0, 1, 2]) {
    const link = references.nth(index);
    await tabUntil(page, link, `issue reference ${index + 1} in the Inbox reading pane`, 64);
    await expectCopiedLink(page, link, seed.reference);
  }

  await page.goto("/projects/CORE");
  await pressOnceTheShellListens(page, "i");
  const inbox = drawer(page);
  const question = inbox.locator(`[data-inbox-row="${seed.askId}"]`);
  const drawerLink = question.getByRole("link", { exact: true, name: "a page elsewhere" });
  await expect(drawerLink).toBeVisible();
  await tabUntil(page, drawerLink, "the external link in the Inbox drawer", 64);
  await expectCopiedLink(page, drawerLink, AWAY);
});

test("k-link-copy: y on a focused link copies its address on the Conversation tab, in a past version and in the margin's sheet", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize(WIDE);
  await page.goto("/agents");
  const seed = await seedLinkCopy(new URL(page.url()).origin);
  await page.goto(`/issues/${seed.hostKey}/conversation`);
  const turn = page.locator(`[data-turn="comment:${seed.commentId}"]`);
  const link = turn.getByRole("link", { exact: true, name: "a page elsewhere" });
  await expectReferencesDrawn(turn, seed.reference);
  await link.focus();
  await expectCopiedLink(page, link, AWAY);

  await page.goto(`/issues/${seed.hostKey}/artifact/spec?v=1`);
  const version = page.getByRole("region", { name: "Document version 1" });
  const pastLinks = [
    [version.getByRole("link", { exact: true, name: "a page elsewhere" }), AWAY],
    [version.getByRole("link", { exact: true, name: "the other issue" }), seed.reference],
    [
      version
        .locator("a.dispatch-reference")
        .and(version.getByRole("link", { name: /Ledger handover/ })),
      seed.reference,
    ],
    [version.getByRole("link", { exact: true, name: "the other issue's page" }), seed.reference],
  ] as const;
  for (const [pastLink] of pastLinks) await expect(pastLink).toBeVisible();
  for (const [index, [pastLink, address]] of pastLinks.entries()) {
    await tabUntil(page, pastLink, `link ${index + 1} in the past version of the spec`, 96);
    await expectCopiedLink(page, pastLink, address);
  }

  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto(`/issues/${seed.hostKey}/spec`);
  await page.getByRole("button", { name: /Open review panel/ }).click();
  const sheet = page.getByTestId("margin-sheet");
  await expect(sheet).toHaveAttribute("data-expanded", "true");
  const sheetItem = sheet.locator(`[data-margin-item="${seed.commentId}"]`);
  const sheetLink = sheetItem.getByRole("link", { exact: true, name: "a page elsewhere" });
  await expect(sheetLink).toBeVisible();
  await expectReferencesDrawn(sheetItem, seed.reference);
  await tabUntil(page, sheetLink, "the external link in the margin's sheet", 64);
  await expectCopiedLink(page, sheetLink, AWAY);
});
