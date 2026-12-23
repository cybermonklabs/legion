import { expect, type Locator, type Page, test } from "@playwright/test";

import { CONTROL, type ControlName, NARROW_BELOW } from "../web/src/components/control-names";
import { shownAgentRows } from "./agents";
import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  patchIssue,
} from "./api";
import {
  control,
  controlRow,
  openDisplayMenu,
  openFilterPanel,
  rowControls,
  shutDisplayMenu,
} from "./filters";
import { nextFrames } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import { hidePhoneOptions, showPhoneOptions } from "./inbox-filter";
import { inboxList, inboxRow, readingViewOf, selectRow } from "./inbox-pane";
import { isThreadRow, seedCommentThread } from "./inbox-threads";
import { isPhone } from "./reading-pane";
import { navigateInApp } from "./sends";
import { clickExpandedControl, setExpanded, settledState } from "./settled";
import type { CoverageSpot } from "./table-controls-coverage";
import { assertPageFits } from "./unclipped";

export type SurfaceName =
  | "Inbox"
  | "Inbox drawer"
  | "project List"
  | "project Board"
  | "Agents page"
  | "Delivery page"
  | "search bar"
  | "Artifacts tab"
  | "priorities page"
  | "priority page";

export const STUBBABLE_SURFACES: readonly SurfaceName[] = [
  "Inbox",
  "Inbox drawer",
  "project List",
  "project Board",
  "search bar",
  "Artifacts tab",
  "priorities page",
  "priority page",
];

export const REAL_STACK_SURFACES: readonly SurfaceName[] = ["Agents page", "Delivery page"];

export const SURFACE_CONTROLS: Record<SurfaceName, readonly ControlName[]> = {
  Inbox: [
    CONTROL.controlRow,
    CONTROL.searchBox,
    CONTROL.segmentedControl,
    CONTROL.panelTrigger,
    CONTROL.chip,
    CONTROL.displayMenu,
    CONTROL.moreMenu,
    CONTROL.barAction,
    CONTROL.selectionBar,
    CONTROL.splitButton,
  ],
  "Inbox drawer": [
    CONTROL.controlRow,
    CONTROL.searchBox,
    CONTROL.segmentedControl,
    CONTROL.panelTrigger,
    CONTROL.chip,
    CONTROL.displayMenu,
    CONTROL.moreMenu,
    CONTROL.barAction,
    CONTROL.selectionBar,
    CONTROL.splitButton,
  ],
  "project List": [
    CONTROL.controlRow,
    CONTROL.searchBox,
    CONTROL.panelTrigger,
    CONTROL.chip,
    CONTROL.displayMenu,
    CONTROL.columnsMenu,
    CONTROL.columnFilter,
    CONTROL.pager,
    CONTROL.selectionBar,
    CONTROL.dataTable,
  ],
  "project Board": [CONTROL.controlRow, CONTROL.searchBox, CONTROL.panelTrigger, CONTROL.chip],
  "Agents page": [CONTROL.controlRow, CONTROL.searchBox, CONTROL.panelTrigger, CONTROL.chip],
  "Delivery page": [
    CONTROL.controlRow,
    CONTROL.searchBox,
    CONTROL.panelTrigger,
    CONTROL.chip,
    CONTROL.columnFilter,
    CONTROL.dataTable,
  ],
  "search bar": [CONTROL.controlRow, CONTROL.searchBox, CONTROL.panelTrigger, CONTROL.chip],
  "Artifacts tab": [CONTROL.controlRow, CONTROL.searchBox, CONTROL.barAction, CONTROL.moreMenu],
  "priorities page": [
    CONTROL.controlRow,
    CONTROL.searchBox,
    CONTROL.chip,
    CONTROL.columnsMenu,
    CONTROL.displayMenu,
    CONTROL.barAction,
    CONTROL.columnFilter,
    CONTROL.pager,
    CONTROL.moreMenu,
    CONTROL.dataTable,
  ],
  "priority page": [
    CONTROL.controlRow,
    CONTROL.searchBox,
    CONTROL.panelTrigger,
    CONTROL.chip,
    CONTROL.displayMenu,
    CONTROL.columnsMenu,
    CONTROL.columnFilter,
    CONTROL.pager,
    CONTROL.selectionBar,
    CONTROL.dataTable,
  ],
};

export const STRIP_CONTROLS: readonly ControlName[] = [
  CONTROL.searchBox,
  CONTROL.panelTrigger,
  CONTROL.chip,
];

export interface SurfaceScene {
  readonly project: string;
  readonly issue: string;
  readonly priority?: string;
  readonly deliveryQuery?: string;
}

export const SURFACE_SESSION = {
  actor: { id: "e2e-table-controls", kind: "session" as const },
  as: "agent" as const,
};

export const SURFACE_SEARCH_TERM = "rollout";

const SURFACE_PRIORITY = { title: "Keep the books whole" } as const;

const SURFACE_PRIORITY_WORK = { title: "Audit the books", word: "audit" } as const;

const SURFACE_LOOSE_WORK = { title: "Ledger cleanup", word: "Ledger" } as const;

const SURFACE_PARKED_WORK = { title: "File the audit notes", word: "audit" } as const;

export async function seedSurfaces(): Promise<SurfaceScene> {
  await createProject({ key: "CORE", name: "Core" }).catch((cause: unknown) => {
    if (!String(cause).includes("PROJECT_EXISTS")) throw cause;
  });
  const titles = [
    "Rollout order",
    "Rollout budget",
    "Ledger mirror",
    "Clock drift",
    "Replay window",
    "Lease handover",
  ];
  const keys: string[] = [];
  for (const [index, title] of titles.entries()) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, {
      labels: index % 2 === 0 ? ["frontend"] : ["backend"],
      status: "todo",
    });
    if (index === 0) {
      await seedCommentThread(
        issue.key,
        "Is the mirror still nightly?",
        "It moved to the weekend."
      );
    }
    await createAsk(issue.key, { question: `${title}: what is the rule?` }, SURFACE_SESSION);
    keys.push(issue.key);
  }
  const issue = keys[0] ?? "";
  for (const name of ["plan.md", "notes.md", "budget.md"]) {
    await createIssueArtifact(issue, {
      content: `# ${name}\n\nThe rollout note this file holds.\n`,
      name,
    });
  }
  await createProject({ key: "BOOKS", name: "Books" }).catch((cause: unknown) => {
    if (!String(cause).includes("PROJECT_EXISTS")) throw cause;
  });
  const priority = await createPriority({ owner: "alice", title: SURFACE_PRIORITY.title });
  const work = await createIssue({ project: "BOOKS", title: SURFACE_PRIORITY_WORK.title });
  await patchIssue(work.key, { advances: [priority.id], status: "in_progress" });
  const loose = await createIssue({ project: "BOOKS", title: SURFACE_LOOSE_WORK.title });
  await patchIssue(loose.key, { status: "in_progress" });
  const parked = await createIssue({ project: "BOOKS", title: SURFACE_PARKED_WORK.title });
  await patchIssue(parked.key, { advances: [priority.id], status: "backlog" });
  return { issue, priority: priority.id, project: "CORE" };
}

export interface Surface {
  readonly name: SurfaceName;
  readonly root: Locator;
  readonly row: Locator;
  readonly firstRow: Locator;
  readonly head: Locator;
  readonly narrow: () => Promise<void>;
  readonly narrowing: string;
  readonly openOptions?: () => Promise<void>;
  readonly shutOptions?: () => Promise<void>;
  readonly panel?: () => Promise<void>;
  readonly display?: () => Promise<void>;
  readonly select?: () => Promise<void>;
}

export const DESKTOP_WIDTHS: readonly { height: number; width: number }[] = [
  { height: 900, width: 1440 },
  { height: 800, width: 1280 },
];

export const INBOX_TOP = 203;

export function isPhoneProject(testInfo: { project: { name: string } }): boolean {
  return testInfo.project.name.includes("phone");
}

export function widthsOf(
  page: Page,
  testInfo: { project: { name: string } }
): { height: number; width: number }[] {
  if (!isPhoneProject(testInfo)) return [...DESKTOP_WIDTHS];
  const viewport = page.viewportSize() ?? { height: 664, width: 390 };
  return [viewport];
}

export async function topOf(locator: Locator): Promise<number> {
  return locator.evaluate((node) => node.getBoundingClientRect().top);
}

export async function heightOf(locator: Locator): Promise<number> {
  return locator.evaluate((node) => node.getBoundingClientRect().height);
}

const PHONE_BAR_HEIGHT = 44;
const PHONE_WORDS_TOP = 56;
const PHONE_ASK_BODY_TOP = 56;

interface PhoneBarScene {
  readonly count: number;
  readonly id: string;
  readonly issue: string;
  readonly question: string;
}

export async function seedPhoneBar(count: number): Promise<PhoneBarScene> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone rollout" });
  await patchIssue(issue.key, { priority: 0 });
  await seedCommentThread(issue.key, "Which mirror runs first?", "The ledger mirror.");
  const question = "Which rollout starts first?";
  const open = await createAsk(issue.key, { question, urgency: "high" }, SURFACE_SESSION);
  for (let index = 1; index < count; index++) {
    await createAsk(
      issue.key,
      { question: `Check rollout ${index}?`, urgency: "high" },
      SURFACE_SESSION
    );
  }
  return { count, id: open.id, issue: issue.key, question };
}

async function expectPhoneWords(locator: Locator, where: string): Promise<void> {
  await expect(locator, where).toBeVisible();
  const top = await locator.evaluate((root) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    let first = Number.POSITIVE_INFINITY;
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (!node.textContent?.trim()) continue;
      const parent = node.parentElement;
      if (parent === null || parent.closest('[aria-hidden="true"]') !== null) continue;
      if (getComputedStyle(parent).visibility !== "visible") continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const box of range.getClientRects()) {
        if (box.width > 1 && box.height > 1) first = Math.min(first, box.top);
      }
    }
    return first;
  });
  expect(top, `${where}: first words at ${top}px`).toBeGreaterThanOrEqual(0);
  expect(top, `${where}: first words at ${top}px`).toBeLessThanOrEqual(PHONE_WORDS_TOP);
}

async function expectPhoneAskBody(card: Locator, question: string, where: string): Promise<void> {
  await expect(card.getByText(question, { exact: true }), where).toBeVisible();
  const body = card.locator("[data-ask-body]").first();
  await expect(body, where).toBeVisible();
  const top = await topOf(body);
  expect(top, `${where}: card body at ${top}px`).toBeGreaterThanOrEqual(0);
  expect(top, `${where}: card body at ${top}px`).toBeLessThanOrEqual(PHONE_ASK_BODY_TOP);
}

async function expectPhoneFixedPart(page: Page, state: string): Promise<void> {
  await nextFrames(page);
  const boxes = await page.evaluate(() =>
    [...document.querySelectorAll("*")].flatMap((node) => {
      if (node === document.scrollingElement || node.matches('[data-testid="inbox-pane-scroller"]'))
        return [];
      const style = getComputedStyle(node);
      if (
        (style.position !== "fixed" && style.position !== "sticky") ||
        style.visibility !== "visible" ||
        style.opacity === "0" ||
        style.clip === "rect(0px, 0px, 0px, 0px)" ||
        style.clipPath === "inset(50%)"
      )
        return [];
      const { bottom, height, left, right, top, width } = node.getBoundingClientRect();
      if (
        width <= 0 ||
        height <= 0 ||
        bottom <= 0 ||
        top >= innerHeight ||
        right <= 0 ||
        left >= innerWidth
      ) {
        return [];
      }
      return [{ height, name: node.getAttribute("aria-label") ?? node.outerHTML.split(">")[0] }];
    })
  );
  const height = boxes.reduce((sum, box) => sum + box.height, 0);
  expect(
    height,
    `${state}: ${height}px fixed (${boxes.map((box) => `${box.name}: ${box.height}px`).join("; ")})`
  ).toBeLessThanOrEqual(PHONE_BAR_HEIGHT);
}

async function expectPhoneHeight(locator: Locator, where: string): Promise<void> {
  await expect(locator, where).toHaveCount(1);
  await expect(locator, where).toBeVisible();
  const height = await heightOf(locator);
  expect(Math.abs(height - PHONE_BAR_HEIGHT), `${where}: ${height}px high`).toBeLessThanOrEqual(1);
}

const PHONE_SELECTION_BUTTONS = [
  "Back to the Inbox list",
  "Previous item",
  "Next item",
  "More",
  "Clear selection",
  "More selection actions",
];

async function expectPhoneSelectionLine(
  selection: Locator,
  count: string,
  where: string
): Promise<void> {
  await selection.scrollIntoViewIfNeeded();
  const { controls } = await readBar(selection);
  expect(
    controls.map(({ name }) => name),
    `${where}: buttons in reading order`
  ).toEqual(PHONE_SELECTION_BUTTONS);
  const countBox = selection.getByText(count, { exact: true });
  await expect(countBox).toBeVisible();
  const words = await countBox.evaluate((node) => {
    const { clientWidth, scrollWidth, textContent } = node;
    const { left, right, width } = node.getBoundingClientRect();
    return { clientWidth, left, name: textContent, right, scrollWidth, width };
  });
  const bar = await selection.evaluate((node) => {
    const { left, right, width } = node.getBoundingClientRect();
    return { left, right, width };
  });
  const line = [...controls.slice(0, 4), words, ...controls.slice(4)];
  const boxes = line.map(({ name, left, width }) => ({ left, name, width }));
  await test.info().attach(`${where}: ${count}`, {
    body: JSON.stringify({ bar, boxes, count: words }),
    contentType: "application/json",
  });
  expect(words.clientWidth, `${where}: room for ${count}`).toBeGreaterThan(0);
  expect(words.scrollWidth, `${where}: whole text of ${count}`).toBeLessThanOrEqual(
    words.clientWidth
  );
  expect(
    line.filter(
      ({ left, right }, index) =>
        left < bar.left - 0.5 || right > (line[index + 1]?.left ?? bar.right) + 0.5
    ),
    `${where}: selection line overlaps or extends outside the bar: ${JSON.stringify(boxes)}`
  ).toEqual([]);
  const itemTargets = await selection.getByRole("button").evaluateAll((buttons) =>
    buttons.slice(0, 4).map((button) => {
      const { bottom, height, left, right, top, width } = button.getBoundingClientRect();
      const misses: string[] = [];
      for (const x of [Math.ceil(left), Math.floor((left + right) / 2), Math.ceil(right) - 1]) {
        for (const y of [Math.ceil(top), Math.floor((top + bottom) / 2), Math.ceil(bottom) - 1]) {
          if (!button.contains(document.elementFromPoint(x, y))) misses.push(`${x},${y}`);
        }
      }
      return { height, misses, name: button.getAttribute("aria-label"), width };
    })
  );
  expect(
    itemTargets.filter(({ height, misses, width }) => height < 44 || width < 44 || misses.length),
    `${where}: each item button must have a 44×44px touch area`
  ).toEqual([]);
}

export async function expectPhoneInboxOneRow(
  page: Page,
  scene: PhoneBarScene,
  dismissFromPanel = false
): Promise<void> {
  await page.goto("/?group=none");
  const list = inboxList(page);
  const rows = list.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(scene.count + 1);
  const bar = page.locator("[data-inbox-phone-bar]");
  const where = `Inbox at ${page.viewportSize()?.width}px`;
  await expect(controlRow(page)).toHaveCount(1);
  await expectPhoneHeight(bar, `${where}: the list bar`);
  await expect(bar.getByRole("button", { name: "Open navigation" })).toBeVisible();
  await expect(bar.getByRole("heading", { level: 1 })).toHaveText(/^Inbox \d+$/);
  const search = bar.getByRole("button", { name: "Inbox search" });
  await expect(search).toBeVisible();
  await expect(bar.getByRole("button", { name: "Inbox options" })).toBeVisible();
  await expectPhoneNewMessage(bar, where);
  await expectPhoneWords(rows.first(), `${where}: first row`);
  await expectPhoneFixedPart(page, `${where}: list`);
  await assertPageFits(page);

  await search.click();
  await expect(bar.getByRole("searchbox", { name: "Search asks" })).toBeFocused();
  await expectPhoneHeight(bar, `${where}: searching in the list bar`);
  await bar.getByRole("button", { name: "Close search" }).click();
  await expect(search).toBeFocused();

  const rowIds = await rows.evaluateAll((all) =>
    all.map((row) => row.getAttribute("data-inbox-row"))
  );
  const openedIndex = rowIds.indexOf(scene.id);
  expect(openedIndex, `${where}: the question to open is in the list`).toBeGreaterThanOrEqual(0);
  const nextId = rowIds[openedIndex + 1];
  const stepId = nextId ?? rowIds[openedIndex - 1];
  if (stepId == null) throw new Error(`${where}: ${scene.id} has no item to step to`);

  await selectRow(page, scene.id);
  const view = readingViewOf(page, scene.id);
  const card = view.getByTestId(`ask-${scene.id}`);
  const strip = view.locator("[data-inbox-reading-bar]");
  await expect(list).toBeHidden();
  await expect(bar).toBeHidden();
  await expectPhoneHeight(strip, `${where}: the reading strip`);
  await expect(strip.getByRole("link", { name: new RegExp(scene.issue) })).toBeVisible();
  await expect(strip).not.toContainText("HIGH");
  await expect(card).toHaveAccessibleName("Urgency: High");
  const readingButtons = ["Next item", "Previous item", "Back to the Inbox list", "More"];
  for (const name of readingButtons) {
    await expect(strip.getByRole("button", { exact: true, name })).toBeVisible();
  }
  await expectPhoneAskBody(card, scene.question, `${where}: opened question`);
  await expectPhoneFixedPart(page, `${where}: opened question`);
  await expect(view.getByRole("checkbox")).toHaveCount(0);

  await page.keyboard.press("x");
  const selection = page.getByRole("toolbar", { name: "Selected rows" });
  await expect(selection).toContainText("1 selected");
  await expect(strip).toBeHidden();
  await expectPhoneHeight(selection, `${where}: replacement for the reading strip`);
  await expectPhoneAskBody(card, scene.question, `${where}: opened question, one row marked`);
  await expectPhoneFixedPart(page, `${where}: opened question, one row marked`);
  const selectionButton = (name: string) => selection.getByRole("button", { exact: true, name });
  for (const name of readingButtons) {
    await expect(selectionButton(name)).toBeVisible();
  }
  await expectPhoneSelectionLine(selection, "1 selected", where);
  const more = selectionButton("More");
  const itemMenu = view.locator("[data-inbox-more-menu]");
  await more.click();
  await expect(itemMenu).toBeVisible();
  await more.click();
  await expect(itemMenu).toBeHidden();

  const answer = view.getByRole("textbox", { name: "Your answer" });
  await answer.click();
  await expect(answer).toBeFocused();
  await expect(selection).toContainText("1 selected");
  await expectPhoneAskBody(card, scene.question, `${where}: one row marked, answer box focused`);
  await expectPhoneFixedPart(page, `${where}: one row marked, answer box focused`);

  await selectionButton(nextId == null ? "Previous item" : "Next item").click();
  const steppedView = readingViewOf(page, stepId);
  await expect(steppedView).toBeVisible();
  await expect(selection).toContainText("1 selected");

  await selectionButton("Back to the Inbox list").click();
  await expect(steppedView).toHaveCount(0);
  await expect(list).toBeVisible();
  await expectPhoneHeight(selection, `${where}: replacement for the list bar`);
  await expect(bar).toBeHidden();
  await expect(inboxRow(page, scene.id).getByRole("checkbox")).toBeChecked();
  await page.evaluate(() => window.scrollTo(0, 0));
  const screen = await page.evaluate(() => {
    window.scrollTo(0, window.innerHeight);
    return window.innerHeight;
  });
  await expect
    .poll(() => page.evaluate(() => window.scrollY), {
      message: `${where}: list scroll by a screen`,
    })
    .toBeGreaterThanOrEqual(screen - 1);
  await expect(selection).toContainText("1 selected");
  await expectPhoneFixedPart(page, `${where}: list scrolled by one screen, one row marked`);

  const threadId = rowIds.find((id) => id !== null && isThreadRow(id));
  if (threadId == null) throw new Error(`${where}: no thread row to mark`);
  const thread = inboxRow(page, threadId);
  await thread.getByRole("checkbox").check();
  await selectRow(page, scene.id);
  await expect(view).toBeVisible();
  await expectPhoneSelectionLine(selection, "2 selected", where);
  const selectionMore = selectionButton("More selection actions");
  const selectionMenu = page.getByRole("dialog", { name: "More selection actions" });
  await selectionMore.click();
  await expect(selectionMenu.getByRole("button", { name: "Snooze selected asks" })).toBeVisible();
  const dismiss = selectionMenu.getByRole("button", { name: "Dismiss selected threads" });
  await expect(dismiss).toBeVisible();
  await expect(
    selectionMenu.getByRole("button", { name: "Select all", exact: true })
  ).toBeVisible();
  await selectionMore.click();
  await expect(selectionMenu).toBeHidden();
  if (dismissFromPanel) {
    await selectionMore.click();
    await dismiss.click();
    await expect(selectionMenu).toBeHidden();
    await expect(thread).toHaveCount(0);
    await expect(selection).toHaveCount(0);
    await expectPhoneHeight(
      page.locator("[data-inbox-reading-bar]"),
      `${where}: the reading strip after Dismiss`
    );
  }

  await page.goto("/?group=none&priority=P0,P1&urgency=high,blocking&type=question&project=CORE");
  await expect(rows).toHaveCount(scene.count);
  await expect(bar.getByRole("button", { name: "Inbox options" })).toHaveAttribute(
    "aria-description",
    "6 active filters"
  );
  await expectPhoneHeight(bar, `${where}: six narrowings on`);
  await expectPhoneWords(rows.first(), `${where}: first row with six narrowings on`);
  await assertPageFits(page);
}

async function expectPhoneNewMessage(bar: Locator, where: string): Promise<void> {
  const last = bar.getByRole("button").last();
  await expect(last, `${where}: the last button`).toHaveAccessibleName("New message");
  await expect(last, `${where}: New message shows only its icon`).toHaveText("✎");
  const fill = await last.evaluate((node) => getComputedStyle(node).backgroundColor);
  expect(fill, `${where}: New message is not filled`).not.toMatch(NO_FILL);
}

export async function expectPhoneInboxBar(page: Page, scene: PhoneBarScene): Promise<void> {
  await page.goto("/?group=none");
  const rows = inboxList(page).locator("[data-inbox-row]");
  await expect(rows).toHaveCount(scene.count + 1);
  const bar = page.locator("[data-inbox-phone-bar]");
  const where = `Inbox bar at ${page.viewportSize()?.width}px`;
  const row = controlRow(page);
  await expect(bar).toBeVisible();
  expectControlSizes((await readBar(row, true)).controls, where, true);
  const buttons = bar.getByRole("button");
  const names = ["Open navigation", "Inbox search", "Inbox options", "New message"] as const;
  await expect(buttons).toHaveCount(names.length);
  await expectPhoneNewMessage(bar, where);
  let right = 0;
  for (const [index, name] of names.entries()) {
    const button = buttons.nth(index);
    await expect(button, where).toHaveAccessibleName(name);
    const style = await button.evaluate((node) => {
      const css = getComputedStyle(node);
      return {
        background: css.backgroundColor,
        borders: [
          css.borderTopWidth,
          css.borderRightWidth,
          css.borderBottomWidth,
          css.borderLeftWidth,
        ],
      };
    });
    if (name !== "New message") {
      expect(style.background, `${where}: ${name}'s fill`).toMatch(NO_FILL);
      expect(style.borders, `${where}: ${name}'s borders`).toEqual(["0px", "0px", "0px", "0px"]);
    }
    // The button's name and resting style were read, so its box must be drawn now.
    const box = await button.boundingBox();
    if (box === null) throw new Error(`${where}: no box for ${name}`);
    expect(
      box.x,
      `${where}: ${name} starts before the end of the last button`
    ).toBeGreaterThanOrEqual(right - 1);
    right = box.x + box.width;
    expect(right, `${where}: ${name} extends beyond the window`).toBeLessThanOrEqual(
      page.viewportSize()?.width ?? 0
    );
  }
  await assertPageFits(page);
  await bar.getByRole("button", { name: "Inbox search" }).click();
  await expect(control(bar, CONTROL.searchBox)).toBeFocused();
  expectControlSizes((await readBar(row, true)).controls, `${where}, search open`, true);
  await bar.getByRole("button", { name: "Close search" }).click();

  const options = bar.getByRole("button", { name: "Inbox options" });
  const panel = page.getByRole("dialog", { name: "Inbox options" });
  await options.click();
  await expect(panel.getByRole("button", { exact: true, name: "Done" })).toHaveAttribute(
    "aria-pressed",
    "false"
  );
  await expect(panel.getByRole("button", { exact: true, name: "All" })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  const blocked = panel.getByRole("button", { name: `Blocked on you: ${scene.count} items` });
  await expect(blocked).toHaveText(`Blocked on you ${scene.count}`);
  await expect(blocked.getByText(String(scene.count), { exact: true })).toBeVisible();
  for (const name of ["Filter", "Mark all read", "View"]) {
    await expect(panel.getByRole("button", { exact: true, name })).toBeVisible();
  }
  await expect(panel.getByRole("button", { exact: true, name: "New message" })).toHaveCount(0);

  await page.goto("/?group=none&priority=P0&urgency=high&type=question");
  await expect(rows).toHaveCount(scene.count);
  await expect(options).toHaveAttribute("aria-description", "3 active filters");
  await expect(options.locator("span[aria-hidden=true]")).toHaveText("3");
  await expect(bar.getByRole("button", { name: "Clear filters" })).toHaveCount(0);
  await options.click();
  const filter = await openFilterPanel(page);
  const removes = filter.getByRole("button", { name: REMOVE_CHIP });
  await expect(removes).toHaveCount(3);
  for (const name of [/Priority.*P0/i, /Urgency.*High/i, /Type.*Question/i]) {
    await expect(removes.filter({ hasText: name })).toBeVisible();
  }
}

export async function drawnControlNames(root: Locator): Promise<string[]> {
  const found = await root.evaluate((node) =>
    [...node.querySelectorAll("[data-control]")].map(
      (element) => element.getAttribute("data-control") ?? ""
    )
  );
  return [...new Set(found)].sort();
}

export async function straysBetween(root: Locator, top: number, bottom: number): Promise<string[]> {
  return root.evaluate(
    (node, [from, to, wanted]) =>
      [...node.querySelectorAll<HTMLElement>(wanted.map((n) => `[data-control="${n}"]`).join(","))]
        .filter((element) => element.closest('[data-control="control-row"]') === null)
        .filter((element) => element.closest("[data-ask-card]") === null)
        .filter((element) => {
          const box = element.getBoundingClientRect();
          return box.height > 0 && box.top >= from - 0.5 && box.top < to;
        })
        .map(
          (element) =>
            `${element.getAttribute("data-control")} "${(
              element.getAttribute("aria-label") ??
              element.textContent ??
              ""
            )
              .trim()
              .slice(0, 48)}" at ${Math.round(element.getBoundingClientRect().top)}px`
        ),
    [top, bottom, [...STRIP_CONTROLS]] as [number, number, string[]]
  );
}

async function gapBoxes(root: Locator, top: number, bottom: number): Promise<string[]> {
  return root.evaluate(
    (node, [from, to]) => {
      const inside = (element: Element): boolean => {
        const box = element.getBoundingClientRect();
        return box.height > 0 && box.top >= from - 0.5 && box.bottom <= to + 0.5;
      };
      return [...node.querySelectorAll("*")]
        .filter((element) => inside(element))
        .filter((element) => element.parentElement === null || !inside(element.parentElement))
        .map(
          (element) =>
            `${element.tagName.toLowerCase()} ${Math.round(element.getBoundingClientRect().height)}px "${(element.textContent ?? "").trim().slice(0, 40)}"`
        );
    },
    [top, bottom] as [number, number]
  );
}

export async function closeControlPanel(within: Locator | Page): Promise<void> {
  const trigger = control(rowControls(within), CONTROL.panelTrigger).first();
  await setExpanded("the row's filter trigger", trigger, "shut");
}

export async function pickInboxField(
  page: Page,
  field: string,
  option: RegExp,
  within: Locator | Page = page
): Promise<void> {
  await pickInboxFields(page, [[field, option]], within);
}

async function pickInboxFields(
  page: Page,
  picks: readonly (readonly [string, RegExp])[],
  within: Locator | Page = page
): Promise<void> {
  if (picks.length === 0) return;
  await openFilterPanel(page, within);
  const trigger = (field: string) => page.getByRole("button", { name: `Filter by ${field}` });
  let shown: string | undefined;
  for (const [field, option] of picks) {
    if (field !== shown) {
      if (shown !== undefined) {
        await clickExpandedControl(`the ${shown} filter`, trigger(shown), "shut");
      }
      await setExpanded(`the ${field} filter`, trigger(field), "open");
      shown = field;
    }
    await page.getByRole("option", { name: option }).first().click();
  }
  if (shown !== undefined) {
    await clickExpandedControl(`the ${shown} filter`, trigger(shown), "shut");
  }
  await closeControlPanel(within);
}

export async function pickIssueFlag(page: Page, flag: string): Promise<void> {
  await openFilterPanel(page);
  await page.getByRole("dialog", { name: "Filter" }).getByRole("button", { name: flag }).click();
  await closeControlPanel(page);
}

export async function resetScroll(page: Page, firstRow: Locator): Promise<void> {
  await page.evaluate(() => window.scrollTo(0, 0));
  await firstRow.evaluate((node) => {
    for (let box = node.parentElement; box !== null; box = box.parentElement) {
      if (box.scrollTop !== 0) box.scrollTop = 0;
    }
  });
}

async function openInbox(page: Page): Promise<Surface> {
  const main = page.getByTestId("main-content");
  const phone = isPhone(page);
  const root = phone ? page.locator("body") : main;
  await page.goto("/");
  const firstRow = page.locator("[data-inbox-row]").first();
  await expect(firstRow).toBeVisible();
  return {
    name: "Inbox",
    root,
    row: controlRow(root),
    firstRow,
    head: main.getByRole("heading", { level: 1, name: "Inbox" }),
    narrow: async () => {
      await showPhoneOptions(page);
      await pickInboxField(page, "project", /^CORE,/);
      await hidePhoneOptions(page);
    },
    narrowing: "the project CORE picked",
    openOptions: phone ? () => showPhoneOptions(page) : undefined,
    shutOptions: phone ? () => hidePhoneOptions(page) : undefined,
    panel: async () => {
      await showPhoneOptions(page);
      await openFilterPanel(page, root);
    },
    display: async () => {
      await showPhoneOptions(page);
      await openDisplayMenu(page, "View", root);
    },
    select: async () => {
      await firstRow.getByRole("checkbox").first().click();
      await expect(control(root, CONTROL.selectionBar)).toBeVisible();
    },
  };
}

export async function openIssuesTab(
  page: Page,
  project: string,
  view: "List" | "Board"
): Promise<void> {
  await page.goto(`/projects/${project}/issues`);
  const button = page.getByRole("button", { exact: true, name: view });
  await expect(button).toBeVisible();
  const shown = await settledState(`the ${view} switch`, [
    ["pressed", button.and(page.locator('[aria-pressed="true"]'))],
    ["unpressed", button.and(page.locator('[aria-pressed="false"]'))],
  ]);
  if (shown === "unpressed") await button.click();
  await expect(button).toHaveAttribute("aria-pressed", "true");
}

export async function setBoardLanes(page: Page, lanes: "hidden" | "shown"): Promise<void> {
  const showLanes = page.getByRole("button", { name: "Show lanes" });
  const hideLanes = page.getByRole("button", { name: "Hide lanes" });
  const now = await settledState("the Board's lanes switch", [
    ["shown", hideLanes],
    ["hidden", showLanes],
  ]);
  if (now !== lanes) await (now === "shown" ? hideLanes : showLanes).click();
  await expect(lanes === "shown" ? hideLanes : showLanes).toBeVisible();
}

async function openInboxDrawer(page: Page, scene: SurfaceScene): Promise<Surface> {
  await openIssuesTab(page, scene.project, "List");
  await expect(page.locator("[data-issue-row]").first()).toBeVisible();
  await peekTrigger(page).click();
  const root = drawer(page);
  const firstRow = root.locator("[data-inbox-row]").first();
  await expect(firstRow).toBeVisible();
  return {
    name: "Inbox drawer",
    root,
    row: controlRow(root),
    firstRow,
    head: root,
    narrow: () => pickInboxField(page, "project", /^CORE,/, root),
    narrowing: "the project CORE picked",
    panel: async () => {
      await openFilterPanel(page, root);
    },
    display: async () => {
      await openDisplayMenu(page, "View", root);
    },
    select: async () => {
      await firstRow.getByRole("checkbox").first().click();
      await expect(control(root, CONTROL.selectionBar)).toBeVisible();
    },
  };
}

async function openProjectList(page: Page, scene: SurfaceScene): Promise<Surface> {
  const root = page.getByTestId("main-content");
  await openIssuesTab(page, scene.project, "List");
  const firstRow = page.locator("[data-issue-row]").first();
  await expect(firstRow).toBeVisible();
  return {
    name: "project List",
    root,
    row: controlRow(root),
    firstRow,
    head: root.getByRole("heading", { level: 1 }),
    narrow: () => pickIssueFlag(page, "Needs you"),
    narrowing: "Needs you picked",
    panel: async () => {
      await openFilterPanel(page, root);
    },
    display: async () => {
      await openDisplayMenu(page, "View", root);
    },
    select: async () => {
      await firstRow.getByRole("checkbox").first().click();
      await expect(control(root, CONTROL.selectionBar)).toBeVisible();
    },
  };
}

async function openProjectBoard(page: Page, scene: SurfaceScene): Promise<Surface> {
  const root = page.getByTestId("main-content");
  await openIssuesTab(page, scene.project, "Board");
  const firstRow = page.locator("[data-board-card]").first();
  await expect(firstRow).toBeVisible();
  return {
    name: "project Board",
    root,
    row: controlRow(root),
    firstRow,
    head: root.getByRole("heading", { level: 1 }),
    narrow: () => pickIssueFlag(page, "Needs you"),
    narrowing: "Needs you picked",
    panel: async () => {
      await openFilterPanel(page, root);
    },
  };
}

async function openAgentsPage(page: Page): Promise<Surface> {
  const root = page.getByTestId("main-content");
  await page.goto("/agents");
  await expect(root.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
  const firstRow = shownAgentRows(page).first();
  await expect(firstRow).toBeVisible();
  return {
    name: "Agents page",
    root,
    row: controlRow(root),
    firstRow,
    head: root.getByRole("heading", { level: 1, name: "Agents" }),
    narrow: async () => {
      await openFilterPanel(page, root);
      const trigger = page.getByRole("button", { name: "Filter by machine" });
      await setExpanded("the machine filter", trigger, "open");
      await page.getByRole("listbox").getByRole("option").first().click();
      await clickExpandedControl("the machine filter", trigger, "shut");
      await closeControlPanel(root);
    },
    narrowing: "one machine picked",
    panel: async () => {
      await openFilterPanel(page, root);
    },
  };
}

async function openDeliveryPage(page: Page, scene: SurfaceScene): Promise<Surface> {
  const root = page.getByTestId("main-content");
  await page.goto(`/delivery?${scene.deliveryQuery ?? ""}&mode=list`);
  await expect(root.getByRole("heading", { level: 1, name: "Delivery timeline" })).toBeVisible();
  const firstRow = page.locator("[data-pr-row]").first();
  await expect(firstRow).toBeVisible();
  return {
    name: "Delivery page",
    root,
    row: controlRow(root),
    firstRow,
    head: root.getByRole("heading", { level: 1, name: "Delivery timeline" }),
    narrow: async () => {
      await openFilterPanel(page, root);
      const trigger = page.getByRole("dialog", { name: "Filter" }).getByRole("button", {
        name: /^Repository: /,
      });
      await setExpanded("the Repository filter", trigger, "open");
      await page.getByRole("listbox").getByRole("option").first().click();
      await clickExpandedControl("the Repository filter", trigger, "shut");
      await closeControlPanel(root);
    },
    narrowing: "one repository picked",
    panel: async () => {
      await openFilterPanel(page, root);
    },
  };
}

export async function createSessionGroup(
  page: Page,
  name: string
): Promise<{ card: Locator; editor: Locator; id: string }> {
  await expect(page.getByText("3 PRs in current filter/window")).toBeVisible();
  await openFilterPanel(page);
  await page.getByRole("button", { name: "Edit groups" }).click();
  const editor = page.getByRole("dialog", { name: "Session groups" });
  await editor.getByRole("checkbox", { exact: true, name: "Planner, first run" }).check();
  await editor.getByLabel("New group name").fill(name);
  const created = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      response.url().endsWith("/api/v1/delivery/session-groups")
  );
  await editor.getByRole("button", { name: "Create group" }).click();
  const group = (await (await created).json()) as { id: string };
  const card = editor.getByRole("group", { name });
  await expect(card.getByRole("button", { name: "Delete group" })).toBeEnabled();
  return { card, editor, id: group.id };
}

async function openSearchBar(page: Page, phone: boolean, term: string): Promise<Surface> {
  await page.goto("/");
  if (phone) await page.getByRole("button", { name: "Open navigation" }).click();
  await page.getByRole("button", { name: /^search/i }).click();
  const root = page.getByRole("dialog", { name: "Search" });
  await expect(root).toBeVisible();
  await control(controlRow(root), CONTROL.searchBox).fill(term);
  await expect(root.locator("#search-results [role='option']").first()).toBeVisible();
  const firstRow = root.locator("#search-results > *").first();
  return {
    name: "search bar",
    root,
    row: controlRow(root),
    firstRow,
    head: root,
    narrow: async () => {
      await openFilterPanel(page, root);
      await page
        .getByRole("dialog", { name: "Filter" })
        .getByRole("button", { name: "Status" })
        .click();
      await page
        .getByRole("listbox", { name: "Status options" })
        .getByRole("option", { name: "Todo" })
        .click();
      await closeControlPanel(root);
    },
    narrowing: "the status Todo picked",
    panel: async () => {
      await openFilterPanel(page, root);
    },
  };
}

async function openArtifactsTab(page: Page, scene: SurfaceScene): Promise<Surface> {
  const root = page.getByTestId("main-content");
  await page.goto(`/issues/${scene.issue}/artifacts`);
  const firstRow = root.locator('[data-testid^="artifact-"]').first();
  await expect(firstRow).toBeVisible();
  return {
    name: "Artifacts tab",
    root,
    row: controlRow(root),
    firstRow,
    head: page.getByTestId("issue-header").getByRole("heading", { level: 1 }),
    narrow: async () => {
      await control(controlRow(root), CONTROL.searchBox).fill("a");
    },
    narrowing: "a word typed",
  };
}

async function openPrioritiesPage(page: Page): Promise<Surface> {
  const root = page.getByTestId("main-content");
  await page.goto("/priorities");
  const head = root.getByRole("heading", { level: 1, name: "Priorities" });
  await expect(head).toBeVisible();
  const table = root.getByRole("region", { exact: true, name: "Priorities" });
  const firstRow = table.locator("[data-priority-row]").first();
  await expect(firstRow).toBeVisible();
  return {
    name: "priorities page",
    root,
    row: controlRow(table),
    firstRow,
    head,
    narrow: async () => {
      await navigateInApp(page, "/priorities?p.f.owner=alice");
      await expect(control(controlRow(table), CONTROL.chip).first()).toBeVisible();
    },
    narrowing: "the owner alice in the address",
    display: async () => {
      await openDisplayMenu(page, "View", table);
    },
  };
}

async function openPriorityPage(page: Page, scene: SurfaceScene): Promise<Surface> {
  if (scene.priority === undefined) throw new Error("the seed named no priority to open");
  const root = page.getByTestId("main-content");
  await page.goto(`/priorities/${scene.priority}`);
  const head = root.getByRole("heading", { level: 1 });
  await expect(head).toBeVisible();
  const firstRow = root.locator("[data-issue-row]").first();
  await expect(firstRow).toBeVisible();
  await expect(root.getByRole("textbox", { exact: true, name: "Description" })).toBeVisible();
  return {
    name: "priority page",
    root,
    row: controlRow(root),
    firstRow,
    head,
    narrow: async () => {
      await control(controlRow(root), CONTROL.searchBox).fill(SURFACE_PRIORITY_WORK.word);
    },
    narrowing: `the word ${SURFACE_PRIORITY_WORK.word} searched`,
    panel: async () => {
      await openFilterPanel(page, root);
    },
    display: async () => {
      await openDisplayMenu(page, "View", root);
    },
    select: async () => {
      await firstRow.getByRole("checkbox").first().click();
      await expect(control(root, CONTROL.selectionBar)).toBeVisible();
    },
  };
}

export async function openSurface(
  page: Page,
  name: SurfaceName,
  scene: SurfaceScene,
  options: { phone?: boolean; searchTerm?: string } = {}
): Promise<Surface> {
  switch (name) {
    case "Inbox":
      return openInbox(page);
    case "Inbox drawer":
      return openInboxDrawer(page, scene);
    case "project List":
      return openProjectList(page, scene);
    case "project Board":
      return openProjectBoard(page, scene);
    case "Agents page":
      return openAgentsPage(page);
    case "Delivery page":
      return openDeliveryPage(page, scene);
    case "search bar":
      return openSearchBar(page, options.phone ?? false, options.searchTerm ?? "rollout");
    case "Artifacts tab":
      return openArtifactsTab(page, scene);
    case "priorities page":
      return openPrioritiesPage(page);
    case "priority page":
      return openPriorityPage(page, scene);
  }
}

export const MORE_CHIPS = /^\d+ more filters?$/;

export const REMOVE_CHIP = /^Remove .+ filter$/;

export const HEADER_LINE = "[data-inbox-header-line]";

const NO_FILL = /^(transparent|rgba\(0, 0, 0, 0\))$/;

const PRIORITY_FAULTS = [
  {
    tab: "none",
    label: "Active under no priority",
    status: "in_progress",
    word: "In progress",
    key: "n",
    title: SURFACE_LOOSE_WORK.word,
  },
  {
    tab: "backlog",
    label: "Priority work in backlog or icebox",
    status: "backlog",
    word: "Backlog",
    key: "k",
    title: SURFACE_PARKED_WORK.word,
  },
] as const;

async function openPriorityFault(
  page: Page,
  fault: (typeof PRIORITY_FAULTS)[number],
  spot: CoverageSpot | undefined
): Promise<Surface> {
  const address = `/priorities?tab=${fault.tab}`;
  await navigateInApp(page, address);
  const main = page.getByTestId("main-content");
  const root = main.getByRole("region", { exact: true, name: fault.label });
  const firstRow = root.locator("[data-issue-row]").first();
  await expect(firstRow).toBeVisible();
  await expect(controlRow(main), `${fault.label}: only the active tab draws a bar`).toHaveCount(1);
  spot?.ran("only the active tab draws a bar", "no narrowing on");
  const bar = controlRow(root);
  const narrowing = "its status in the address";
  return {
    name: "project List",
    root,
    row: bar,
    firstRow,
    head: main.getByRole("heading", { level: 1, name: "Priorities" }),
    narrow: async () => {
      await navigateInApp(page, `${address}&${fault.key}.status=${fault.status}`);
      await settledBar(
        page,
        "project List",
        bar,
        1,
        `${fault.label}, one narrowing on`,
        spot?.under(narrowing)
      );
    },
    narrowing,
    panel: async () => {
      await openFilterPanel(page, root);
    },
    display: async () => {
      await openDisplayMenu(page, "View", root);
    },
    select: async () => {
      await firstRow.getByRole("checkbox").first().click();
      await expect(control(root, CONTROL.selectionBar)).toBeVisible();
    },
  };
}

function faultAddress(fault: (typeof PRIORITY_FAULTS)[number], count: number): string {
  const narrowings = [
    "needs-you=1",
    `${fault.key}.status=${fault.status}`,
    `${fault.key}.unclaimed=1`,
    `${fault.key}.f.key=BOOKS`,
    `${fault.key}.f.title=${fault.title}`,
    "unread=1",
  ];
  return [`/priorities?tab=${fault.tab}`, ...narrowings.slice(0, count)].join("&");
}

const BAR_NARROWINGS: Partial<Record<SurfaceName, readonly string[]>> = {
  Inbox: [
    "type=question",
    "type=comment",
    "type=decision",
    "type=approval",
    "type=agent",
    "project=CORE",
  ],
  "project List": [
    "needs-you=1",
    "label=frontend",
    "unclaimed=1",
    "unread=1",
    "status=todo",
    "f.key=CORE",
  ],
  "project Board": [
    "needs-you=1",
    "q=Rollout",
    "unclaimed=1",
    "unread=1",
    "label=frontend",
    "label=backend",
  ],
  "Agents page": [
    "machine=box-1",
    "group=needs-you",
    "group=active",
    "role=planner",
    "group=idle",
    "group=quiet",
  ],
  "Delivery page": [
    "repo=acme/widgets",
    "author=octocat",
    "priority=P1",
    "component=ACME/api",
    "session=e2e-planner-1",
    "issue=CORE-1",
  ],
  "priorities page": ["p.f.owner=alice", "p.f.title=books", "p.f.order=%231", "p.f.newest=Today"],
  "priority page": [
    "w.unclaimed=1",
    "w.status=in_progress",
    "w.f.key=BOOKS",
    "w.f.title=Audit",
    "needs-you=1",
    "unread=1",
  ],
};

const INBOX_PICKS: readonly (readonly [string, RegExp])[] = [
  ["type", /^Question,/],
  ["type", /^Comment,/],
  ["type", /^Decision,/],
  ["type", /^Approval,/],
  ["type", /^Agent message,/],
  ["project", /^CORE,/],
];

function narrowedAddress(name: SurfaceName, scene: SurfaceScene, count: number): string {
  const picked = (BAR_NARROWINGS[name] ?? []).slice(0, count);
  if (name === "Inbox" || name === "Agents page") {
    const lists = new Map<string, string[]>();
    for (const one of picked) {
      const [key = "", value = ""] = one.split("=");
      lists.set(key, [...(lists.get(key) ?? []), value]);
    }
    const path = name === "Inbox" ? "/" : "/agents";
    return `${path}?${[...lists].map(([key, values]) => `${key}=${values.join(",")}`).join("&")}`;
  }
  if (name === "Delivery page") {
    return `/delivery?${scene.deliveryQuery ?? ""}&mode=list&${picked.join("&")}`;
  }
  const path =
    name === "priorities page"
      ? "/priorities"
      : name === "priority page"
        ? `/priorities/${scene.priority ?? ""}`
        : `/projects/${scene.project}/issues`;
  return `${path}?${picked.join("&")}`;
}

const SEARCH_BAR_PICKS: readonly ((
  page: Page,
  panel: Locator,
  scene: SurfaceScene
) => Promise<void>)[] = [
  async (page, panel) => {
    await panel.getByRole("button", { exact: true, name: "Status" }).click();
    await page
      .getByRole("listbox", { name: "Status options" })
      .getByRole("option", { name: "Todo" })
      .click();
  },
  async (page, panel, scene) => {
    await panel.getByRole("button", { exact: true, name: "Project" }).click();
    await page
      .getByRole("listbox", { name: "Project options" })
      .getByRole("option", { name: new RegExp(`^${scene.project}\\b`) })
      .click();
  },
  async (_page, panel) => {
    const author = panel.getByRole("searchbox", { name: "Author" });
    await author.fill("alice");
    await author.press("Enter");
  },
  async (_page, panel) => {
    await panel.getByLabel("Updated since").fill("2020-01-01");
  },
];

export function barChips(bar: Locator): { line: Locator; more: Locator } {
  return {
    line: bar.locator("[data-chip-strip]").getByRole("button", { name: REMOVE_CHIP }),
    more: bar.getByRole("button", { name: MORE_CHIPS }),
  };
}

async function moreCount(more: Locator): Promise<number> {
  // Each caller reads this inside an `expect.poll` or after `settledBar` settled the line, so
  // whether the line draws a `+N more` is the answer polled for or the one it settled on.
  if ((await more.count()) === 0) return 0;
  return Number.parseInt((await more.getAttribute("aria-label")) ?? "0", 10);
}

async function expectChipsStandFor(bar: Locator, count: number, where: string): Promise<number> {
  const { line, more } = barChips(bar);
  let n = 0;
  await expect
    .poll(
      async () => {
        n = await moreCount(more);
        return (await line.count()) + n;
      },
      {
        message: `${where}: the chips line and its +N more stand for another number than the ${count} narrowings on`,
      }
    )
    .toBe(count);
  return n;
}

export async function settledBar(
  page: Page,
  name: SurfaceName,
  bar: Locator,
  count: number,
  where: string,
  spot?: CoverageSpot
) {
  if (name === "priorities page") await expectChipsStandFor(bar, count, where);
  else {
    await expect(
      control(bar, CONTROL.panelTrigger),
      `${where}: its trigger counts another number than the ${count} narrowings on`
    ).toHaveAccessibleName(new RegExp(`^Filter · ${count}$`));
  }
  await nextFrames(page);
  await nextFrames(page);
  spot?.ran("the bar stands for the narrowings");
}

async function narrowBar(
  page: Page,
  name: SurfaceName,
  scene: SurfaceScene,
  surface: Surface,
  count: number,
  where: string,
  spot: CoverageSpot | undefined
): Promise<string> {
  if (name === "Artifacts tab") {
    await surface.narrow();
    await nextFrames(page);
    return surface.narrowing;
  }
  if (name === "Inbox drawer" || name === "search bar") {
    const said = await control(surface.row, CONTROL.panelTrigger).evaluate(
      (trigger) => trigger.getAttribute("aria-label") ?? trigger.textContent ?? ""
    );
    const already = Number(/·\s*(\d+)/.exec(said)?.[1] ?? 0);
    const picked = Math.min(
      count,
      name === "Inbox drawer" ? INBOX_PICKS.length : SEARCH_BAR_PICKS.length
    );
    if (name === "Inbox drawer") {
      await pickInboxFields(page, INBOX_PICKS.slice(already, picked), surface.root);
    } else if (already < picked) {
      const panel = await openFilterPanel(page, surface.root);
      for (const pick of SEARCH_BAR_PICKS.slice(already, picked)) await pick(page, panel, scene);
      await closeControlPanel(surface.root);
    }
    const on = `${picked} narrowings on`;
    await settledBar(page, name, surface.row, picked, `${where}, ${on}`, spot?.under(on));
    return on;
  }
  await navigateInApp(page, narrowedAddress(name, scene, count));
  const on = `${count} narrowings on`;
  await settledBar(page, name, surface.row, count, `${where}, ${on}`, spot?.under(on));
  return on;
}

interface BarControl {
  readonly background: string;
  readonly border: number;
  readonly besideTrigger: boolean;
  readonly button: boolean;
  readonly control: string;
  readonly height: number;
  readonly left: number;
  readonly missedTouchPoints: readonly string[];
  readonly name: string;
  readonly pressed: boolean;
  readonly right: number;
  readonly shown: string;
  readonly weight: string;
  readonly width: number;
  readonly words: string;
}

export interface PlaceholderRoom {
  readonly placeholder: string;
  readonly placeholderWidth: number;
  readonly room: number;
}

export async function placeholderRoom(scope: Locator): Promise<PlaceholderRoom> {
  const field = scope.locator('input[data-control="search-box"]').first();
  // Every caller reads a bar or a header line it waited for, drawn with its controls, so whether
  // it holds a search box is settled by now.
  if ((await field.count()) === 0) return { placeholder: "", placeholderWidth: 0, room: 0 };
  return field.evaluate((node: HTMLInputElement) => {
    const style = getComputedStyle(node);
    const probe = document.createElement("span");
    probe.textContent = node.placeholder;
    probe.style.cssText = "position: absolute; visibility: hidden; white-space: pre";
    for (const property of [
      "fontFamily",
      "fontSize",
      "fontStyle",
      "fontWeight",
      "letterSpacing",
    ] as const) {
      probe.style[property] = style[property];
    }
    document.body.append(probe);
    const placeholderWidth = probe.getBoundingClientRect().width;
    probe.remove();
    return {
      placeholder: node.placeholder,
      placeholderWidth,
      room:
        node.clientWidth -
        Number.parseFloat(style.paddingLeft) -
        Number.parseFloat(style.paddingRight),
    };
  });
}

interface BarReading extends PlaceholderRoom {
  readonly controls: readonly BarControl[];
  readonly height: number;
  readonly width: number;
}

export async function readBar(bar: Locator, readTouch = false): Promise<BarReading> {
  if (readTouch) await bar.scrollIntoViewIfNeeded();
  const reading = bar.evaluate((node, touch) => {
    const trigger = node.querySelector('[data-control="panel-trigger"]');
    const controls = [...node.querySelectorAll<HTMLElement>("input, button, a[href]")]
      .filter((element) =>
        element.checkVisibility({ opacityProperty: true, visibilityProperty: true })
      )
      .map((element) => {
        const drawn = element.matches(".bar-search-input")
          ? (element.parentElement ?? element)
          : element;
        const style = getComputedStyle(drawn);
        const box = drawn.getBoundingClientRect();
        const missedTouchPoints: string[] = [];
        if (touch) {
          const x = box.left + box.width / 2;
          const y = box.top + box.height / 2;
          for (const dx of [-21.75, 0, 21.75]) {
            for (const dy of [-21.75, 0, 21.75]) {
              const hit = document.elementFromPoint(x + dx, y + dy);
              if (!element.contains(hit)) {
                missedTouchPoints.push(
                  `(${x + dx}, ${y + dy}): ${hit?.getAttribute("aria-label") ?? hit?.tagName ?? "outside viewport"}`
                );
              }
            }
          }
        }
        const spoken = element.cloneNode(true) as HTMLElement;
        for (const hidden of spoken.querySelectorAll('[aria-hidden="true"]')) hidden.remove();
        const name = (
          element.getAttribute("aria-label") ??
          element.getAttribute("title") ??
          spoken.textContent ??
          ""
        ).trim();
        return {
          background: style.backgroundColor,
          border:
            Number.parseFloat(style.borderTopWidth) +
            Number.parseFloat(style.borderRightWidth) +
            Number.parseFloat(style.borderBottomWidth) +
            Number.parseFloat(style.borderLeftWidth),
          besideTrigger:
            trigger !== null &&
            trigger !== element &&
            trigger.parentElement === element.parentElement,
          button: element.tagName === "BUTTON",
          control:
            element.getAttribute("data-control") ??
            element.closest('[data-control="segmented-control"]')?.getAttribute("data-control") ??
            (name === "Clear filters" ? "clear" : element.tagName.toLowerCase()),
          height: box.height,
          left: box.left,
          missedTouchPoints,
          name,
          pressed: element.getAttribute("aria-pressed") === "true",
          right: box.right,
          shown: (spoken.textContent ?? "").trim(),
          weight: style.fontWeight,
          width: box.width,
          words: (element.textContent ?? "").trim(),
        };
      });
    const box = node.getBoundingClientRect();
    return { controls, height: box.height, width: box.width };
  }, readTouch);
  const [line, room] = await Promise.all([reading, placeholderRoom(bar)]);
  return { ...line, ...room };
}

export function expectControlSizes(
  controls: readonly BarControl[],
  where: string,
  phone: boolean,
  spot?: CoverageSpot
): void {
  const height = phone ? 36 : 28;
  const drawn = (one: BarControl) => `${one.control} "${one.name}": ${one.height}px`;
  const off = controls.filter((one) => Math.abs(one.height - height) > 1).map(drawn);
  expect(off, `${where}: drawn control height should be ${height}px; ${off.join(", ")}`).toEqual(
    []
  );
  spot?.ran("the controls are drawn at the pointer's height");
  if (phone) {
    const missed = controls
      .filter((one) => one.missedTouchPoints.length > 0)
      .map((one) => `${drawn(one)} missed ${one.missedTouchPoints.join(", ")}`);
    expect(missed, `${where}: controls without a 44×44px touch area; ${missed.join(", ")}`).toEqual(
      []
    );
    spot?.ran("the controls hold a 44x44 px touch area");
  }
}

function saidOf(reading: BarReading): string {
  return `a ${Math.round(reading.width)}px bar ${Math.round(reading.height)}px tall holding ${reading.controls
    .map((one) => `${one.control} "${one.name}" (${Math.round(one.height)}px)`)
    .join(", ")}`;
}

async function chipsOfBar(
  page: Page,
  bar: Locator,
  count: number,
  where: string,
  spot: CoverageSpot | undefined
): Promise<{ line: string[]; listed: string[] }> {
  const { line, more } = barChips(bar);
  const n = await expectChipsStandFor(bar, count, where);
  spot?.ran("the chips stand for the narrowings");
  const names = (chips: Locator) =>
    chips.evaluateAll((all) => all.map((chip) => chip.getAttribute("aria-label") ?? ""));
  const drawn = await names(line);
  if (n === 0) {
    spot?.ran("the line draws no +N more");
    return { line: drawn, listed: [] };
  }
  spot?.ran("the line draws a +N more");
  await more.click();
  const panel = page.getByRole("dialog", { name: MORE_CHIPS });
  await expect(panel, `${where}: +N more opened no panel`).toBeVisible();
  spot?.ran("+N more opens its panel");
  const listed = await names(panel.getByRole("button", { name: REMOVE_CHIP }));
  expect(listed.length, `${where}: +${n} more lists ${listed.join(", ")}`).toBe(n);
  spot?.ran("+N more's panel lists the chips it holds");
  await page.keyboard.press("Escape");
  await expect(panel, `${where}: Escape left the panel of +N more open`).toHaveCount(0);
  spot?.ran("Escape shuts +N more's panel");
  return { line: drawn, listed };
}

async function expectOneBar(
  page: Page,
  name: SurfaceName,
  bar: Locator,
  where: string,
  spot: CoverageSpot | undefined
): Promise<BarReading> {
  const reading = await readBar(bar);
  const said = saidOf(reading);
  const tallest = Math.max(...reading.controls.map((one) => one.height));
  expect(
    Math.abs(reading.height - tallest),
    `${where}: ${said}, so it is not one line as tall as its tallest control`
  ).toBeLessThanOrEqual(1);
  spot?.ran("the bar is one line");
  expect(reading.controls[0]?.control, `${where}: ${said}, its first control`).toBe(
    INBOXES.includes(name) ? CONTROL.segmentedControl : CONTROL.searchBox
  );
  spot?.ran("the bar's first control");
  expect(
    reading.placeholderWidth,
    `${where}: the search box has ${Math.round(reading.room)}px for its placeholder "${reading.placeholder}", which takes ${Math.round(reading.placeholderWidth)}px in the box's font`
  ).toBeLessThanOrEqual(reading.room);
  spot?.ran("the bar's search box shows its whole placeholder");
  await expectPageFitsAt(page, where, spot);
  if (reading.width >= NARROW_BELOW) {
    spot?.ran("the bar takes the wide layout");
    return reading;
  }
  spot?.ran("the bar takes the narrow layout");
  const chips = reading.controls.filter((one) => one.control === CONTROL.chip);
  const kept = name === "priorities page" ? chips.filter((one) => MORE_CHIPS.test(one.name)) : [];
  expect(
    chips.filter((one) => !kept.includes(one)).map((one) => one.name),
    `${where}: ${said}, chips in the narrow bar's line`
  ).toEqual([]);
  spot?.ran("the narrow line holds no chip");
  expect(kept.length, `${where}: ${said}, more than one +N more`).toBeLessThanOrEqual(1);
  spot?.ran("the narrow line holds at most one +N more");
  for (const one of reading.controls) {
    if (one.control === CONTROL.barAction) {
      expect(one.name, `${where}: ${said}, ${one.control} has no name`).not.toBe("");
      expect(one.shown, `${where}: ${said}, ${one.name} shows words in the narrow layout`).toBe("");
      continue;
    }
    if (
      one.control !== CONTROL.panelTrigger &&
      one.control !== CONTROL.displayMenu &&
      one.control !== CONTROL.moreMenu
    ) {
      continue;
    }
    expect(one.name, `${where}: ${said}, ${one.control} has no name`).not.toBe("");
    expect(one.words, `${where}: ${said}, ${one.control} shows words in the narrow layout`).toMatch(
      one.control === CONTROL.panelTrigger ? /^\d*$/ : /^$/
    );
  }
  spot?.ran("the narrow line's controls are named and show no words");
  return reading;
}

async function expectActionsInMore(
  page: Page,
  bar: Locator,
  reading: BarReading,
  where: string,
  spot: CoverageSpot | undefined
): Promise<void> {
  expect(
    reading.controls.filter((one) => one.control === CONTROL.barAction).map((one) => one.name),
    `${where}: ${saidOf(reading)}, actions in the narrow bar's line`
  ).toEqual([]);
  spot?.ran("the narrow line holds no action");
  await control(bar, CONTROL.moreMenu).click();
  for (const label of ["New document", "Upload"]) {
    await expect(
      page.getByRole("menuitem", { exact: true, name: label }),
      `${where}: More holds no ${label}`
    ).toBeVisible();
  }
  spot?.ran("More holds New document and Upload");
  await page.keyboard.press("Escape");
  await expect(
    page.getByRole("menu", { name: "More" }),
    `${where}: Escape left More open`
  ).toHaveCount(0);
  spot?.ran("Escape shuts More");
}

export async function expectOneBarOn(
  page: Page,
  name: SurfaceName,
  scene: SurfaceScene,
  size: { height: number; width: number },
  phone: boolean,
  options: { readonly spot?: CoverageSpot; readonly surface?: Surface } = {}
): Promise<void> {
  const { spot } = options;
  const surface =
    options.surface ??
    (await openSurface(page, name, scene, { phone, searchTerm: SURFACE_SEARCH_TERM }));
  const where = `${name} at ${size.width}x${size.height}`;
  const plain = spot?.under("no narrowing on");
  await expect(surface.row, `${where}: not exactly one control bar above its list`).toHaveCount(1);
  plain?.ran("one control bar");
  const headed = INBOXES.includes(name);
  const [top, bottom] = await Promise.all([
    headed
      ? surface.root.locator(HEADER_LINE).evaluate((node) => node.getBoundingClientRect().bottom)
      : topOf(surface.head),
    topOf(surface.firstRow),
  ]);
  const strays = await straysBetween(surface.root, top, bottom);
  expect(
    strays,
    `${where}: ${strays.join("; ")} is drawn between the title and the first row, outside the bar${headed ? " and the header line" : ""}`
  ).toEqual([]);
  plain?.ran("no stray control outside the bar");
  const rest = await expectOneBar(page, name, surface.row, `${where}, no narrowing on`, plain);
  if (name === "Inbox drawer") {
    expect(
      rest.width,
      `${where}: the drawer's bar is ${Math.round(rest.width)}px wide`
    ).toBeLessThan(NARROW_BELOW);
    plain?.ran("the drawer's bar is narrower than 640 px");
  }
  if (name === "Artifacts tab" && phone) {
    await expectActionsInMore(page, surface.row, rest, where, plain);
  }
  const wanted = name === "priorities page" ? 4 : 6;
  const on = await narrowBar(page, name, scene, surface, wanted, where, spot);
  await expectOneBar(page, name, surface.row, `${where}, ${on}`, spot?.under(on));
  if (phone && name === "priorities page") {
    const two = spot?.under("2 narrowings on");
    await navigateInApp(page, narrowedAddress(name, scene, 2));
    await settledBar(page, name, surface.row, 2, `${where}, two narrowings on`, two);
    const line = (await readBar(surface.row)).controls.filter(
      (one) => one.control === CONTROL.chip
    );
    expect(
      line.map((one) => one.name),
      `${where}, two narrowings on: the narrow bar's chips`
    ).toEqual(["2 more filters"]);
    two?.ran("the narrow line keeps one +N more for its chips");
  }
  if (name === "priorities page") {
    for (const fault of PRIORITY_FAULTS) {
      const tabSpot = spot?.under(fault.label);
      const tab = await openPriorityFault(page, fault, tabSpot);
      const at = `${where}, ${fault.label}`;
      await expectOneBar(
        page,
        tab.name,
        tab.row,
        `${at}, no narrowing on`,
        tabSpot?.under("no narrowing on")
      );
      await tab.narrow();
      await expectOneBar(
        page,
        tab.name,
        tab.row,
        `${at}, one narrowing on`,
        tabSpot?.under(tab.narrowing)
      );
      const six = `${at}, six narrowings on`;
      const sixSpot = tabSpot?.under("6 narrowings on");
      await navigateInApp(page, faultAddress(fault, 6));
      await settledBar(page, tab.name, tab.row, 6, six, sixSpot);
      await expectOneBar(page, tab.name, tab.row, six, sixSpot);
    }
  }
}

export function barDesign(name: SurfaceName, narrow: boolean, phone = false): string[] {
  switch (name) {
    case "Inbox":
    case "Inbox drawer":
      return narrow
        ? [
            'segmented-control "All"',
            'segmented-control "Blocked on you"',
            'panel-trigger "Filter"',
            'more-menu "More"',
            'bar-action "New message"',
          ]
        : [
            'segmented-control "All"',
            'segmented-control "Blocked on you"',
            'panel-trigger "Filter"',
            'display-menu "View"',
            'more-menu "More"',
            'bar-action "New message"',
          ];
    case "project Board":
      return ['search-box "Search issues"', 'panel-trigger "Filter"'];
    case "Agents page":
      return ['search-box "Search agents"', 'panel-trigger "Filter"'];
    case "Delivery page":
      return ['search-box "Search pull requests"', 'panel-trigger "Filter"'];
    case "search bar":
      return ['search-box "Search"', 'panel-trigger "Filter"'];
    case "Artifacts tab":
      return narrow
        ? ['search-box "Filter artifacts"', 'more-menu "More"']
        : ['search-box "Filter artifacts"', 'bar-action "New document"', 'bar-action "Upload"'];
    case "priorities page":
      return [
        'search-box "Search priorities"',
        ...(narrow ? [] : ['bar-action "New priority"']),
        ...(phone ? [] : ['columns-menu "Columns"']),
        'display-menu "View"',
        ...(narrow ? ['more-menu "More"'] : []),
      ];
    default:
      return [
        'search-box "Search issues"',
        'panel-trigger "Filter"',
        'columns-menu "Columns"',
        'display-menu "View"',
      ];
  }
}

const CLEARS: readonly SurfaceName[] = ["Inbox", "project List", "priority page"];

export const INBOXES: readonly SurfaceName[] = ["Inbox", "Inbox drawer"];

export function designOf(reading: BarReading): string[] {
  return reading.controls.map(
    (one) => `${one.control} "${one.name.replace(/^Blocked on you: .*$/, "Blocked on you")}"`
  );
}

async function expectInboxBar(
  page: Page,
  name: SurfaceName,
  bar: Locator,
  rest: BarReading,
  phone: boolean,
  where: string,
  spot: CoverageSpot | undefined
): Promise<void> {
  const resting = spot?.under("at rest");
  const narrow = rest.width < NARROW_BELOW;
  const said = `${where}: ${saidOf(rest)}`;
  const [all, blocked] = rest.controls;
  expect(all?.name, `${said}, the switch's first part`).toBe("All");
  resting?.ran("the switch's first part is All");
  expect(blocked?.name, `${said}, Blocked on you's name`).toMatch(/^Blocked on you: \d+ items?\b/);
  resting?.ran("Blocked on you names its count");
  const count = /: (\d+) item/.exec(blocked?.name ?? "")?.[1] ?? "";
  expect([all?.shown, blocked?.shown], `${said}, the switch's words`).toEqual(
    narrow ? ["All", `You · ${count}`] : ["All", `Blocked on you ${count}`]
  );
  resting?.ran("the switch shows its words for the layout");
  expect(all?.pressed, `${said}, All is not the chosen part`).toBe(true);
  resting?.ran("All is the chosen part");
  expect(
    [all?.background !== blocked?.background, all?.weight !== blocked?.weight],
    `${said}, the chosen part does not differ in its fill and its weight`
  ).toEqual([true, true]);
  resting?.ran("the chosen part differs in its fill and its weight");
  const main = rest.controls.at(-1);
  expect(main?.name, `${said}, New message is not the bar's last control`).toBe("New message");
  resting?.ran("New message is the bar's last control");
  expect(main?.background, `${said}, New message is not filled`).not.toMatch(NO_FILL);
  resting?.ran("New message is filled");
  if (narrow) {
    expect(main?.shown, `${said}, New message shows words`).toBe("");
    resting?.ran("New message shows no words");
  }
  await control(bar, CONTROL.moreMenu).click();
  const more = page.getByRole("menu", { name: "More" });
  for (const item of narrow ? ["View", "Mark all read"] : ["Mark all read"]) {
    await expect(
      more.getByRole("menuitem", { exact: true, name: item }),
      `${where}: More holds no ${item}`
    ).toBeVisible();
  }
  resting?.ran("More holds its items for the layout");
  await expect(more.getByRole("menuitem", { exact: true, name: "New message" })).toHaveCount(0);
  resting?.ran("More holds no New message");
  await page.keyboard.press("Escape");
  await expect(more, `${where}: Escape left More open`).toHaveCount(0);
  resting?.ran("Escape shuts More");
  if (phone) {
    // More was waited shut above and nothing since has resized the page, so the bar's box is the
    // one the controls of `rest` were read in.
    const box = await bar.evaluate((node) => node.getBoundingClientRect().toJSON() as DOMRect);
    const misplaced = rest.controls.flatMap((one, index) => {
      const out =
        one.left < box.left - 0.5 || one.right > box.right + 0.5 ? [`${one.name} outside`] : [];
      const over = rest.controls
        .slice(index + 1)
        .filter((other) => other.left < one.right - 0.5 && one.left < other.right - 0.5)
        .map((other) => `${one.name} over ${other.name}`);
      return [...out, ...over];
    });
    expect(misplaced, `${said}, items outside the bar or over another`).toEqual([]);
    resting?.ran("no item stands outside the bar or over another");
  }
  if (name !== "Inbox") return;
  const agent = spot?.under("an agent narrowing on");
  await navigateInApp(page, `/?agent=${encodeURIComponent(SURFACE_SESSION.actor.id)}`);
  await settledBar(page, name, bar, 1, `${where}, an agent narrowing on`, agent);
  const panel = await openFilterPanel(page, page.getByTestId("main-content"));
  await expect(
    panel.getByRole("button", { name: /^Remove Asks from .+ filter$/ }),
    `${where}: the Filter panel does not list the agent narrowing`
  ).toHaveCount(1);
  agent?.ran("the Filter panel lists the agent narrowing");
  await closeControlPanel(page.getByTestId("main-content"));
}

async function expectRestingBar(
  bar: Locator,
  name: SurfaceName,
  where: string,
  phone: boolean,
  spot: CoverageSpot | undefined
): Promise<BarReading> {
  await expect(bar, `${where}: no control bar`).toBeVisible();
  spot?.ran("the bar is drawn");
  const rest = await readBar(bar, phone);
  expectControlSizes(rest.controls, where, phone, spot);
  const narrow = rest.width < NARROW_BELOW;
  spot?.ran(narrow ? "the bar takes the narrow layout" : "the bar takes the wide layout");
  const said = `${where}: ${saidOf(rest)}`;
  expect(
    designOf(rest),
    `${said}, not its design's controls in the ${narrow ? "narrow" : "wide"} layout`
  ).toEqual(barDesign(name, narrow, phone));
  spot?.ran("the bar draws its design's controls");
  const painted = rest.controls.filter(
    (one) =>
      one.button &&
      !one.pressed &&
      !(
        one.control === CONTROL.barAction &&
        one === rest.controls.at(-1) &&
        INBOXES.includes(name)
      ) &&
      (one.border !== 0 || !NO_FILL.test(one.background))
  );
  expect(
    painted.map((one) => `${one.control} "${one.name}": ${one.border}px border, ${one.background}`),
    `${said}, buttons with a border or a fill at rest`
  ).toEqual([]);
  spot?.ran("no button but the chosen part and the main action is painted at rest");
  return rest;
}

async function expectPriorityIssueChips(
  page: Page,
  region: Locator,
  where: string,
  status: string,
  spot: CoverageSpot | undefined
): Promise<void> {
  const bar = controlRow(region);
  await settledBar(page, "project List", bar, 1, where, spot);
  const chip = `Remove Status: ${status} filter`;
  // settledBar waited for the bar to count its one narrowing, so its width is settled.
  const width = await bar.evaluate((node) => node.getBoundingClientRect().width);
  if (width < NARROW_BELOW) {
    spot?.ran("the bar takes the narrow layout");
    const panel = await openFilterPanel(page, region);
    await expect(
      control(panel, CONTROL.chip).and(panel.getByRole("button", { exact: true, name: chip })),
      `${where}: the Filter panel lists no ${status} chip`
    ).toBeVisible();
    spot?.ran("the Filters panel lists the status chip");
    await closeControlPanel(region);
  } else {
    spot?.ran("the bar takes the wide layout");
    const { line, listed } = await chipsOfBar(page, bar, 1, where, spot);
    expect([...line, ...listed], `${where}: the bar's ${status} chip`).toEqual([chip]);
    spot?.ran("the bar's chip is the status chip");
  }
}

async function expectFlagAndColumn(
  page: Page,
  bar: Locator,
  root: Locator,
  address: string,
  chips: readonly string[],
  where: string,
  spot: CoverageSpot | undefined
): Promise<void> {
  const flagged = spot?.under("a flag and a column on");
  await navigateInApp(page, address);
  await settledBar(
    page,
    "project List",
    bar,
    chips.length,
    `${where}, a flag and a column on`,
    flagged
  );
  const panel = await openFilterPanel(page, root);
  for (const chip of chips) {
    await expect(
      panel.getByRole("button", { exact: true, name: `Remove ${chip} filter` }),
      `${where}: the Filter panel does not list ${chip}`
    ).toHaveCount(1);
  }
  flagged?.ran("the Filters panel lists each narrowing");
  await closeControlPanel(root);
}

async function expectNarrowingsListed(
  page: Page,
  bar: Locator,
  root: Locator,
  count: number,
  at: string,
  spot: CoverageSpot | undefined
): Promise<void> {
  const many = await readBar(bar);
  if (many.width < NARROW_BELOW) {
    spot?.ran("the bar takes the narrow layout");
    expect(
      many.controls.find((each) => each.control === CONTROL.panelTrigger)?.words,
      `${at}: ${saidOf(many)}, its trigger's badge`
    ).toBe(String(count));
    spot?.ran("the trigger's badge counts the narrowings");
    expect(
      many.controls.filter((each) => each.control === CONTROL.chip || each.control === "clear"),
      `${at}: ${saidOf(many)}, chips or Clear filters in the narrow line`
    ).toEqual([]);
    spot?.ran("the narrow line holds no chip or Clear filters");
  } else {
    spot?.ran("the bar takes the wide layout");
    const { line, listed } = await chipsOfBar(page, bar, count, at, spot);
    expect(new Set([...line, ...listed]).size, `${at}: ${count} chips, each once`).toBe(count);
    spot?.ran("each chip stands once");
  }
  const panel = await openFilterPanel(page, root);
  await expect(
    panel.getByRole("button", { name: REMOVE_CHIP }),
    `${at}: the panel's top does not list every narrowing with its remove control`
  ).toHaveCount(count);
  spot?.ran("the panel lists every narrowing with its remove control");
  await closeControlPanel(root);
  await expect(control(bar, CONTROL.panelTrigger)).toHaveAttribute("aria-expanded", "false");
  spot?.ran("the panel shuts");
}

function expectClearBesideTrigger(
  reading: BarReading,
  at: string,
  spot: CoverageSpot | undefined
): void {
  const trigger = reading.controls.findIndex((each) => each.control === CONTROL.panelTrigger);
  expect(
    reading.controls[trigger + 1]?.control,
    `${at}: ${saidOf(reading)}, no Clear filters after its trigger`
  ).toBe("clear");
  spot?.ran("Clear filters is the control after the trigger");
  expect(
    reading.controls.find((each) => each.control === "clear")?.besideTrigger,
    `${at}: Clear filters is not in its trigger's group`
  ).toBe(true);
  spot?.ran("Clear filters is in the trigger's group");
}

const RESTING_FILL_FRAMES = 20;

async function restingTriggerFill(page: Page, bar: Locator, where: string): Promise<string> {
  const viewport = page.viewportSize();
  if (viewport === null) {
    throw new Error(`${where}: the page has no viewport, so the pointer has no corner to rest in`);
  }
  await page.mouse.move(viewport.width - 1, viewport.height - 1);
  // The page itself waits out the trigger's fades and takes a fill only once two frames running
  // agree with no transition on, so the branch below reads a settled answer, not one instant's.
  const { fill, seen } = await control(bar, CONTROL.panelTrigger).evaluate(
    async (trigger, frames) => {
      const seen: string[] = [];
      let last: string | undefined;
      for (let frame = 0; frame < frames; frame++) {
        const running = trigger
          .getAnimations()
          .filter((animation) => animation instanceof CSSTransition);
        if (running.length > 0) {
          await Promise.allSettled(running.map((fade) => fade.finished));
          last = undefined;
        }
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => drawn.resolve());
        await drawn.promise;
        const now = getComputedStyle(trigger).backgroundColor;
        seen.push(now);
        const fading = trigger
          .getAnimations()
          .some((animation) => animation instanceof CSSTransition);
        if (now === last && !fading) return { fill: now, seen };
        last = now;
      }
      return { fill: undefined, seen };
    },
    RESTING_FILL_FRAMES
  );
  if (fill === undefined) {
    throw new Error(
      `${where}: the trigger's fill did not hold for two frames running within ${RESTING_FILL_FRAMES} frames; it read ${seen.join(", ")}`
    );
  }
  return fill;
}

async function expectClearTakesBoth(
  page: Page,
  bar: Locator,
  address: string,
  at: string,
  spot: CoverageSpot | undefined
): Promise<void> {
  const on = `${at}, a flag and a column on`;
  const flagged = spot?.under("a flag and a column on");
  const two = await readBar(bar);
  expect(await restingTriggerFill(page, bar, on), `${on}: its trigger has no fill`).not.toMatch(
    NO_FILL
  );
  flagged?.ran("the trigger's fill holds still");
  flagged?.ran("the trigger is drawn on a fill");
  if (two.width < NARROW_BELOW) {
    flagged?.ran("the bar takes the narrow layout");
    expect(
      two.controls.filter((each) => each.control === "clear").length,
      `${on}: ${saidOf(two)}, a Clear filters`
    ).toBe(0);
    flagged?.ran("the line draws no Clear filters");
    return;
  }
  flagged?.ran("the bar takes the wide layout");
  expectClearBesideTrigger(two, on, flagged);
  const keys = [...new URL(address, page.url()).searchParams.keys()].filter((key) => key !== "tab");
  const button = bar.getByRole("button", { exact: true, name: "Clear filters" });
  await button.click();
  const cleared = `${at}, Clear filters pressed`;
  const pressed = spot?.under("Clear filters pressed");
  await expect(
    control(bar, CONTROL.panelTrigger),
    `${cleared}: its trigger still counts a narrowing`
  ).toHaveAccessibleName(/^Filter$/);
  pressed?.ran("the trigger counts no narrowing");
  const { line, more } = barChips(bar);
  await expect(line, `${cleared}: chips left in the line`).toHaveCount(0);
  pressed?.ran("the line holds no chip");
  await expect(more, `${cleared}: a +N more left in the line`).toHaveCount(0);
  pressed?.ran("the line holds no +N more");
  await expect(button, `${cleared}: Clear filters is still drawn`).toHaveCount(0);
  pressed?.ran("Clear filters is gone");
  await expect
    .poll(() => [...new URL(page.url()).searchParams.keys()].filter((key) => keys.includes(key)), {
      message: `${cleared}: the address still holds these of ${keys.join(", ")}`,
    })
    .toEqual([]);
  pressed?.ran("the address holds no narrowing's key");
}

async function expectLineFits(
  bar: Locator,
  at: string,
  spot: CoverageSpot | undefined
): Promise<void> {
  // `settledBar` waited until the trigger counted the six, and two frames more, which the line
  // takes to read its chips' widths and draw again by them, so this is the line it settled on.
  const box = await bar.evaluate((node) => {
    const { left, right, width } = node.getBoundingClientRect();
    return { left, right, width };
  });
  if (box.width < NARROW_BELOW) {
    spot?.ran("the bar takes the narrow layout");
    return;
  }
  spot?.ran("the bar takes the wide layout");
  const { line, more } = barChips(bar);
  const chips = await line.evaluateAll((all) =>
    all.map((chip) => {
      const { left, right } = chip.getBoundingClientRect();
      return { left, name: chip.getAttribute("aria-label") ?? "", right };
    })
  );
  const n = await moreCount(more);
  const drawn = chips.map(
    (chip) => `"${chip.name}" at ${Math.round(chip.left)}-${Math.round(chip.right)}px`
  );
  const said = `a bar at ${Math.round(box.left)}-${Math.round(box.right)}px whose line draws ${drawn.length === 0 ? "no chip" : drawn.join(", ")}`;
  expect(n, `${at}: ${said}, and no +N more holds the rest`).toBeGreaterThanOrEqual(1);
  spot?.ran("a +N more holds the chips that do not fit");
  expect(
    chips.filter((chip) => chip.right > box.right + 1).map((chip) => chip.name),
    `${at}: ${said}, so these stand past its right edge`
  ).toEqual([]);
  spot?.ran("no chip stands past the bar's right edge");
}

async function expectPageFitsAt(page: Page, at: string, spot?: CoverageSpot): Promise<void> {
  try {
    await assertPageFits(page);
  } catch (cause) {
    const said = cause instanceof Error ? cause.message : String(cause);
    throw new Error(`${at}: ${said}`, { cause });
  }
  spot?.ran("the page does not scroll sideways");
}

export async function expectBarDesign(
  page: Page,
  name: SurfaceName,
  scene: SurfaceScene,
  size: { height: number; width: number },
  phone: boolean,
  spot?: CoverageSpot
): Promise<void> {
  const where = `${name} at ${size.width}x${size.height}`;
  const surface = await openSurface(page, name, scene, { phone, searchTerm: SURFACE_SEARCH_TERM });
  const bar = surface.row;
  const plain = spot?.under("no narrowing on");
  expect(
    await page.evaluate(
      (kind) => matchMedia(`(pointer: ${kind})`).matches,
      phone ? "coarse" : "fine"
    ),
    `${where}: primary pointer is not ${phone ? "coarse" : "fine"}`
  ).toBe(true);
  plain?.ran("the primary pointer is the project's kind");
  if (INBOXES.includes(name)) {
    const header = surface.root.locator(HEADER_LINE);
    await expect(control(header, CONTROL.searchBox)).toBeVisible();
    plain?.ran("the header line draws a search box");
    const search = (await readBar(header, phone)).controls.filter(
      (one) => one.control === CONTROL.searchBox
    );
    expectControlSizes(search, `${where}, header search`, phone, plain);
  }
  const toRest = async () => {
    await page.mouse.move(size.width - 1, size.height - 1);
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  };
  await toRest();
  const resting = spot?.under("at rest");
  const rest = await expectRestingBar(bar, name, where, phone, resting);
  const narrow = rest.width < NARROW_BELOW;
  if (narrow && name === "priorities page") {
    await control(bar, CONTROL.moreMenu).click();
    await expect(
      page.getByRole("menuitem", { name: "New priority" }),
      `${where}: More holds no New priority`
    ).toBeVisible();
    resting?.ran("More holds New priority");
    await page.keyboard.press("Escape");
  }
  if (name === "Artifacts tab") {
    if (narrow) await expectActionsInMore(page, bar, rest, where, resting);
    return;
  }
  if (name === "priorities page") {
    const fourOn = await narrowBar(page, name, scene, surface, 4, where, spot);
    const four = spot?.under(fourOn);
    const at = `${where}, four narrowings on`;
    expectControlSizes((await readBar(bar, phone)).controls, at, phone, four);
    const { line, listed } = await chipsOfBar(page, bar, 4, at, four);
    expect(new Set([...line, ...listed]).size, `${at}: four chips, each once`).toBe(4);
    four?.ran("each chip stands once");
    for (const fault of PRIORITY_FAULTS) {
      const tabSpot = spot?.under(fault.label);
      await toRest();
      const tab = await openPriorityFault(page, fault, tabSpot);
      const at = `${where}, ${fault.label}`;
      await toRest();
      await expectRestingBar(tab.row, tab.name, at, phone, tabSpot?.under("at rest"));
      await tab.narrow();
      await expectPriorityIssueChips(page, tab.root, at, fault.word, tabSpot?.under(tab.narrowing));
      const flagAndColumn = faultAddress(fault, 2);
      await expectFlagAndColumn(
        page,
        tab.row,
        tab.root,
        flagAndColumn,
        ["Needs you", `Status: ${fault.word}`],
        at,
        tabSpot
      );
      await expectClearTakesBoth(page, tab.row, flagAndColumn, at, tabSpot);
      const six = `${at}, six narrowings on`;
      const sixSpot = tabSpot?.under("6 narrowings on");
      await navigateInApp(page, faultAddress(fault, 6));
      await settledBar(page, tab.name, tab.row, 6, six, sixSpot);
      if (phone) await closeControlPanel(tab.root);
      expectControlSizes((await readBar(tab.row, phone)).controls, six, phone, sixSpot);
      await expectLineFits(tab.row, six, sixSpot);
      await expectNarrowingsListed(page, tab.row, tab.root, 6, six, sixSpot);
      await expectPageFitsAt(page, six, sixSpot);
    }
    const work = await openPriorityPage(page, scene);
    const workSpot = spot?.under("work under the priority");
    await toRest();
    await expectRestingBar(
      work.row,
      work.name,
      `${where}, work under the priority`,
      phone,
      workSpot?.under("at rest")
    );
    await navigateInApp(page, `/priorities/${scene.priority}?w.status=in_progress`);
    await expectPriorityIssueChips(
      page,
      work.root,
      `${where}, work under the priority`,
      "In progress",
      workSpot?.under("its status in the address")
    );
    return;
  }
  if (INBOXES.includes(name)) await expectInboxBar(page, name, bar, rest, phone, where, spot);

  const onceOn = await narrowBar(page, name, scene, surface, 1, where, spot);
  const once = spot?.under(onceOn);
  if (phone) await closeControlPanel(surface.root);
  const one = await readBar(bar, phone);
  expectControlSizes(one.controls, `${where}, one narrowing on`, phone, once);
  expect(
    await restingTriggerFill(page, bar, `${where}, one narrowing on`),
    `${where}, one narrowing on: its trigger has no fill`
  ).not.toMatch(NO_FILL);
  once?.ran("the trigger's fill holds still");
  once?.ran("the trigger is drawn on a fill");
  const clear = one.controls.filter((each) => each.control === "clear");
  if (narrow || !CLEARS.includes(name)) {
    expect(clear.length, `${where}, one narrowing on: ${saidOf(one)}, a Clear filters`).toBe(0);
    once?.ran("the line draws no Clear filters");
  } else {
    expectClearBesideTrigger(one, `${where}, one narrowing on`, once);
  }

  if (name === "project List") {
    await expectFlagAndColumn(
      page,
      bar,
      surface.root,
      `/projects/${scene.project}/issues?needs-you=1&label=frontend`,
      ["Needs you", "Label: frontend"],
      where,
      spot
    );
  }

  const wanted = phone ? 3 : 6;
  const count = name === "search bar" ? Math.min(wanted, SEARCH_BAR_PICKS.length) : wanted;
  const on = await narrowBar(page, name, scene, surface, count, where, spot);
  const at = `${where}, ${on}`;
  if (phone) await closeControlPanel(surface.root);
  expectControlSizes((await readBar(bar, phone)).controls, at, phone, spot?.under(on));
  await expectNarrowingsListed(page, bar, surface.root, count, at, spot?.under(on));
}

export async function expectNoGrowth(
  page: Page,
  name: SurfaceName,
  scene: SurfaceScene,
  size: { height: number; width: number },
  phone: boolean,
  options: { readonly spot?: CoverageSpot; readonly unmoved?: boolean } = {}
): Promise<void> {
  const { spot, unmoved = false } = options;
  const surface = await openSurface(page, name, scene, { phone, searchTerm: SURFACE_SEARCH_TERM });
  const at = `${name} at ${size.width}x${size.height}`;
  if (name === "priority page") {
    if (unmoved) await expectSurfaceNoGrowth(page, surface, at, surface, true, spot);
    const flagged = unmoved
      ? await openSurface(page, name, scene, { phone, searchTerm: SURFACE_SEARCH_TERM })
      : surface;
    const unclaimed = {
      narrow: () => pickIssueFlag(page, "Unclaimed"),
      narrowing: "the Unclaimed flag picked",
    };
    await expectSurfaceNoGrowth(page, flagged, at, unclaimed, false, spot);
  } else {
    await expectSurfaceNoGrowth(page, surface, at, surface, unmoved, spot);
  }
  if (name === "priorities page") {
    for (const fault of PRIORITY_FAULTS) {
      const faultSpot = spot?.under(fault.label);
      const tab = await openPriorityFault(page, fault, faultSpot);
      await expectSurfaceNoGrowth(page, tab, `${at}, ${fault.label}`, tab, false, faultSpot);
    }
  }
}

type NoGrowthAct = readonly [act: string, run: (() => Promise<void>) | undefined, grows: boolean];

async function gapOf(surface: Surface, top: number): Promise<{ boxes: string[]; row: number }> {
  const row = Math.round(await heightOf(surface.row));
  return { boxes: await gapBoxes(surface.root, (await topOf(surface.row)) + row, top), row };
}

async function expectSurfaceNoGrowth(
  page: Page,
  surface: Surface,
  at: string,
  narrowing: Pick<Surface, "narrow" | "narrowing">,
  unmoved: boolean,
  spot: CoverageSpot | undefined
): Promise<void> {
  const { name } = surface;
  // `openSurface` waited for the page's first row, so the bar is laid out, and its width follows
  // the viewport the row set before it opened the page.
  const width = await surface.row.evaluate((node) => node.getBoundingClientRect().width);
  const where = `${at}, its bar ${Math.round(width)}px wide (the ${width < NARROW_BELOW ? "narrow" : "wide"} layout)`;
  await resetScroll(page, surface.firstRow);
  const first = await topOf(surface.firstRow);
  const gapFirst = unmoved ? await gapOf(surface, first) : undefined;
  const agents: NoGrowthAct[] =
    name === "Agents page"
      ? [
          [
            "one row's checkbox ticked",
            () =>
              surface.firstRow.getByRole("checkbox", { name: /^Select .+ for broadcast$/ }).check(),
            true,
          ],
          [
            "every matching row selected",
            () =>
              surface.root
                .getByRole("checkbox", { exact: true, name: "Select all matching agents" })
                .check(),
            true,
          ],
        ]
      : [];
  const options: NoGrowthAct[] = unmoved
    ? [
        ["the options panel opened", surface.openOptions, false],
        ["the options panel shut", surface.shutOptions, false],
      ]
    : [];
  const acts: NoGrowthAct[] = [
    ["one narrowing applied", narrowing.narrow, true],
    ...options,
    ["the filter panel opened", surface.panel, true],
    ["the display menu opened", surface.display, true],
    ["a row selected", surface.select, true],
    ...agents,
  ];
  const narrowedSpot = spot?.under(narrowing.narrowing);
  let narrowed = first;
  for (const [act, run, grows] of acts) {
    if (run === undefined) continue;
    await run();
    const narrows = run === narrowing.narrow;
    const actSpot = narrows ? narrowedSpot : narrowedSpot?.under(act);
    if (unmoved && narrows) {
      await expect(surface.firstRow).toBeVisible();
      actSpot?.ran("the first row is drawn");
    }
    if (grows) {
      await expect(surface.firstRow, `${where}: ${act} left no first row`).toBeVisible();
      actSpot?.ran("the first row is still drawn, naming the bar's layout");
    }
    await resetScroll(page, surface.firstRow);
    const after = await topOf(surface.firstRow);
    if (gapFirst !== undefined && narrows) {
      narrowed = after;
      const gap = await gapOf(surface, narrowed);
      expect(
        Math.abs(narrowed - first),
        `${at}: one narrowing moved the first row from ${Math.round(first)}px to ${Math.round(narrowed)}px, while the control row went from ${gapFirst.row}px to ${gap.row}px; between the row and the first row, before: ${gapFirst.boxes.join("; ") || "nothing"}; after: ${gap.boxes.join("; ") || "nothing"}`
      ).toBeLessThanOrEqual(1);
      actSpot?.ran(
        "the narrowing moves the first row at most 1 px, naming the control row and the gap"
      );
    } else if (gapFirst !== undefined) {
      expect(
        after,
        `${at}: ${act} moved the first row from ${Math.round(narrowed)}px to ${Math.round(after)}px`
      ).toBeCloseTo(narrowed, 0);
      actSpot?.ran("the first row stays at its narrowed top");
      expect(
        Math.abs(after - first),
        `${at}: ${act} left the first row at ${Math.round(after)}px against a first reading of ${Math.round(first)}px`
      ).toBeLessThanOrEqual(1);
      actSpot?.ran("the first row stays within 1 px of its first top");
    }
    if (grows) {
      expect(
        Math.abs(after - first),
        `${where}: ${act} moved the first row from ${Math.round(first)}px to ${Math.round(after)}px`
      ).toBeLessThanOrEqual(1);
      actSpot?.ran("the first row stays within 1 px of its first top, naming the bar's layout");
    }
    if (run === surface.panel) {
      await page.keyboard.press("Escape");
      const trigger = control(rowControls(surface.root), CONTROL.panelTrigger);
      if (unmoved) {
        await expect(trigger, `${at}: Escape left the filter panel open`).toHaveAttribute(
          "aria-expanded",
          "false"
        );
        actSpot?.ran("Escape shuts the filter panel");
      }
      await expect(trigger, `${where}: Escape left the filter panel open`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      actSpot?.ran("Escape shuts the filter panel, naming the bar's layout");
      await surface.shutOptions?.();
    }
    if (run === surface.display) {
      await shutDisplayMenu(page, surface.root);
      await surface.shutOptions?.();
    }
  }
}
