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
  fault: (typeof PRIORITY_FAULTS)[number]
): Promise<Surface> {
  const address = `/priorities?tab=${fault.tab}`;
  await navigateInApp(page, address);
  const main = page.getByTestId("main-content");
  const root = main.getByRole("region", { exact: true, name: fault.label });
  const firstRow = root.locator("[data-issue-row]").first();
  await expect(firstRow).toBeVisible();
  await expect(controlRow(main), `${fault.label}: only the active tab draws a bar`).toHaveCount(1);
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
      await expect(
        control(bar, CONTROL.panelTrigger),
        `${fault.label}: the Filter trigger does not count the status filter`
      ).toHaveAccessibleName(/^Filter · 1$/);
      await nextFrames(page);
      await nextFrames(page);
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

export function barChips(bar: Locator): { line: Locator; more: Locator } {
  return {
    line: bar.locator("[data-chip-strip]").getByRole("button", { name: REMOVE_CHIP }),
    more: bar.getByRole("button", { name: MORE_CHIPS }),
  };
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

export function designOf(reading: BarReading): string[] {
  return reading.controls.map(
    (one) => `${one.control} "${one.name.replace(/^Blocked on you: .*$/, "Blocked on you")}"`
  );
}

export async function expectNoGrowth(
  page: Page,
  name: SurfaceName,
  scene: SurfaceScene,
  size: { height: number; width: number },
  phone: boolean,
  options: { readonly unmoved?: boolean } = {}
): Promise<void> {
  const { unmoved = false } = options;
  const surface = await openSurface(page, name, scene, { phone, searchTerm: SURFACE_SEARCH_TERM });
  const at = `${name} at ${size.width}x${size.height}`;
  if (name === "priority page") {
    if (unmoved) await expectSurfaceNoGrowth(page, surface, at, surface, true);
    const flagged = unmoved
      ? await openSurface(page, name, scene, { phone, searchTerm: SURFACE_SEARCH_TERM })
      : surface;
    const unclaimed = {
      narrow: () => pickIssueFlag(page, "Unclaimed"),
      narrowing: "the Unclaimed flag picked",
    };
    await expectSurfaceNoGrowth(page, flagged, at, unclaimed, false);
  } else {
    await expectSurfaceNoGrowth(page, surface, at, surface, unmoved);
  }
  if (name === "priorities page") {
    for (const fault of PRIORITY_FAULTS) {
      const tab = await openPriorityFault(page, fault);
      await expectSurfaceNoGrowth(page, tab, `${at}, ${fault.label}`, tab, false);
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
  unmoved: boolean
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
  let narrowed = first;
  for (const [act, run, grows] of acts) {
    if (run === undefined) continue;
    await run();
    const narrows = run === narrowing.narrow;
    if (unmoved && narrows) {
      await expect(surface.firstRow).toBeVisible();
    }
    if (grows) {
      await expect(surface.firstRow, `${where}: ${act} left no first row`).toBeVisible();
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
    } else if (gapFirst !== undefined) {
      expect(
        after,
        `${at}: ${act} moved the first row from ${Math.round(narrowed)}px to ${Math.round(after)}px`
      ).toBeCloseTo(narrowed, 0);
      expect(
        Math.abs(after - first),
        `${at}: ${act} left the first row at ${Math.round(after)}px against a first reading of ${Math.round(first)}px`
      ).toBeLessThanOrEqual(1);
    }
    if (grows) {
      expect(
        Math.abs(after - first),
        `${where}: ${act} moved the first row from ${Math.round(first)}px to ${Math.round(after)}px`
      ).toBeLessThanOrEqual(1);
    }
    if (run === surface.panel) {
      await page.keyboard.press("Escape");
      const trigger = control(rowControls(surface.root), CONTROL.panelTrigger);
      if (unmoved) {
        await expect(trigger, `${at}: Escape left the filter panel open`).toHaveAttribute(
          "aria-expanded",
          "false"
        );
      }
      await expect(trigger, `${where}: Escape left the filter panel open`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      await surface.shutOptions?.();
    }
    if (run === surface.display) {
      await shutDisplayMenu(page, surface.root);
      await surface.shutOptions?.();
    }
  }
}
