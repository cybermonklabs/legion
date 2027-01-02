/** @stack stub each row reads the new issue page's Details drawer over one fixed answer: its
 *  groups and places by width, how it opens, closes, resizes and folds, the reader's stored
 *  choice, its scroll, the census of the old Details, the design audits, Escape in its lists,
 *  the Review group's place and actions, Blocked by and Blocks, titles, Shift+M and the
 *  words of its People, Where it sits, Review and About rows. Re-record after a change to a
 *  seed or to what the page reads: `bun run e2e:stub:record -- issue-page-drawer.stub`. */
import { readFileSync } from "node:fs";
import { expect, type Locator, type Page, type Request, type Route } from "@playwright/test";

import { designFindings } from "./design-audits";
import { listTrigger } from "./filters";
import { nextFrames, resizeTo } from "./frames";
import {
  closeDetails,
  detailsClose,
  detailsControl,
  gotoIssue,
  marginResizeHandle,
  viewportAt,
} from "./issue-page";
import {
  CLAIM_TITLE,
  DEFAULT_DRAWER_WIDTH,
  type DrawerScene,
  drawer,
  drawerPlace,
  expectFocusOutside,
  FOLDS_KEY,
  GROUP_ORDER,
  type GroupId,
  group,
  groupFold,
  groupTitles,
  OPENER_TITLE,
  phoneSheet,
  property,
  READER,
  REVIEW_STATES,
  type ReviewState,
  ROWS,
  reachableAt,
  seedDrawerIssue,
  seedGatedIssue,
  seedReviewStates,
  storedChoice,
  titledElements,
  type WatchedBoxes,
  WIDTH_STEP,
  watchBoxes,
  watchedLocator,
} from "./issue-page-drawer";
import { withIssuePage } from "./issue-page-option";
import { actionsControl, actionsMenu, issueHeader } from "./issue-page-p";
import { stubbed } from "./stub/stub-test";
import { assertNoSidewaysScroll } from "./unclipped";

const drawerTest = stubbed(seedDrawerIssue);
const reviewTest = stubbed(seedReviewStates);
const gatedTest = stubbed(seedGatedIssue);

async function arrive(page: Page, path: string, width: number, height?: number): Promise<void> {
  await page.setViewportSize({ height: height ?? viewportAt(width).height, width });
  await gotoIssue(page, path);
}

async function onTheNewPage(page: Page): Promise<void> {
  await withIssuePage(page.context(), READER);
}

async function openByControl(page: Page): Promise<void> {
  if (await drawer(page).isVisible()) return;
  await expect(detailsControl(page), "the page draws no Details control").toBeVisible();
  await detailsControl(page).click();
  await expect(drawer(page), "the Details control did not open the drawer").toBeVisible();
}

async function drawerOpenFor(page: Page, width: number): Promise<void> {
  if (width >= 1280) {
    await expect(drawer(page), `at ${width} px the drawer is not open on arrival`).toBeVisible();
    return;
  }
  await openByControl(page);
}

async function blur(page: Page): Promise<void> {
  await page.evaluate(() => {
    const active = document.activeElement;
    if (active instanceof HTMLElement) active.blur();
  });
}

const PLACES = [
  { kind: "docked", width: 1440 },
  { kind: "docked", width: 1280 },
  { kind: "overlay", width: 1279 },
  { kind: "overlay", width: 1024 },
  { kind: "overlay", width: 768 },
  { kind: "sheet", width: 767 },
] as const;

async function expectGroupsIn(page: Page, width: number, kind: "docked" | "overlay" | "sheet") {
  const where = `at ${width} px`;
  await expect
    .poll(() => groupTitles(page), { message: `${where} the drawer's groups` })
    .toEqual([...GROUP_ORDER]);
  const place = await drawerPlace(page);
  if (kind === "docked") {
    expect(place, `${where} the drawer stands in the page's dock`).toMatchObject({
      dialog: false,
      docked: true,
      inDock: true,
      position: "sticky",
    });
    expect(
      place.left,
      `${where} the drawer starts at ${place.left} px, over the body that ends at ${place.bodyRight} px`
    ).toBeGreaterThanOrEqual(place.bodyRight - 1);
    expect(place.right, `${where} the drawer ends inside the window`).toBeLessThanOrEqual(width);
  } else if (kind === "overlay") {
    expect(place, `${where} the drawer is an overlay, not docked`).toMatchObject({
      dialog: false,
      docked: false,
      inDock: false,
      modal: false,
      position: "fixed",
    });
    expect(place.right, `${where} the overlay stands at the window's right edge`).toBe(width);
    expect(place.width, `${where} the overlay keeps its own width`).toBeLessThan(width);
  } else {
    expect(place, `${where} the drawer is a phone sheet`).toMatchObject({
      dialog: true,
      docked: false,
      modal: true,
      position: "fixed",
    });
    expect(place.width, `${where} the sheet takes the window's width`).toBe(width);
    await expect(phoneSheet(page), `${where} the sheet is a dialog named Details`).toBeVisible();
  }
}

drawerTest(`${ROWS.groups} at 1440, 1280, 1279, 1024, 768 and 767 px`, async ({ page, scene }) => {
  drawerTest.setTimeout(120_000);
  await onTheNewPage(page);
  for (const { kind, width } of PLACES) {
    await arrive(page, `/issues/${scene.issue}`, width);
    if (kind !== "docked") {
      await expect(drawer(page), `at ${width} px the drawer arrives open`).toBeHidden();
    }
    await drawerOpenFor(page, width);
    await expectGroupsIn(page, width, kind);
  }
});

drawerTest(`${ROWS.groups} at 390 px @phone @phone-only`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 390);
  await expect(drawer(page), "at 390 px the drawer arrives open").toBeHidden();
  await detailsControl(page).tap();
  await expect(drawer(page)).toBeVisible();
  await expectGroupsIn(page, 390, "sheet");
});

async function expectResize(page: Page, width: number): Promise<void> {
  const handle = marginResizeHandle(page);
  await expect(handle, `at ${width} px the drawer draws no resize handle`).toBeVisible();
  const before = await drawerPlace(page);
  await handle.focus();
  await page.keyboard.press("ArrowLeft");
  await expect
    .poll(async () => (await drawerPlace(page)).width, {
      message: `at ${width} px ArrowLeft on the handle did not widen the drawer by ${WIDTH_STEP} px`,
    })
    .toBe(before.width + WIDTH_STEP);
  await expect(handle).toHaveAttribute("aria-valuenow", String(before.width + WIDTH_STEP));
  if (width >= 1280) {
    const wider = await drawerPlace(page);
    expect(
      wider.bodyRight,
      `at ${width} px the body did not give the wider docked drawer its room`
    ).toBeLessThanOrEqual(wider.left + 1);
  }
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("ArrowRight");
  await expect
    .poll(async () => (await drawerPlace(page)).width, {
      message: `at ${width} px ArrowRight on the handle did not narrow the drawer`,
    })
    .toBe(before.width - WIDTH_STEP);
  await page.keyboard.press("ArrowLeft");
  await expect.poll(async () => (await drawerPlace(page)).width).toBe(before.width);
}

async function expectFold(page: Page, width: number): Promise<void> {
  const fold = groupFold(page, "people");
  const assignee = property(page, "Assignee");
  await expect(fold, `at ${width} px People's fold is open`).toHaveAttribute(
    "aria-expanded",
    "true"
  );
  await expect(assignee).toBeVisible();
  await fold.click();
  await expect(fold, `at ${width} px People did not fold`).toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await expect(assignee, `at ${width} px the folded People still draws Assignee`).toBeHidden();
  expect(
    await page.evaluate((key) => window.localStorage.getItem(key), FOLDS_KEY),
    `at ${width} px the fold was not kept`
  ).toBe("people");
  await expect(group(page, "labels").locator("h2 button")).toHaveAttribute("aria-expanded", "true");
  await fold.click();
  await expect(fold).toHaveAttribute("aria-expanded", "true");
  await expect(assignee).toBeVisible();
}

drawerTest(`${ROWS.openClose} at 1440, 1024 and 768 px`, async ({ page, scene }) => {
  drawerTest.setTimeout(120_000);
  await onTheNewPage(page);
  for (const width of [1440, 1024, 768]) {
    await arrive(page, `/issues/${scene.issue}`, width);
    const where = `at ${width} px`;
    const control = detailsControl(page);
    if (width >= 1280) {
      await expect(drawer(page), `${where} the drawer is not open on arrival`).toBeVisible();
      await closeDetails(page);
    }
    await expect(drawer(page), `${where} the drawer is not shut`).toBeHidden();
    await expect(control, `${where} the page draws no Details control`).toBeVisible();
    await expect(control).toHaveAttribute("aria-expanded", "false");
    await control.click();
    await expect(
      drawer(page),
      `${where} the Details control did not open the drawer`
    ).toBeVisible();
    await expect(control).toHaveAttribute("aria-expanded", "true");
    await expect.soft(control, `${where} the Details control gave its focus away`).toBeFocused();
    await control.click();
    await expect(
      drawer(page),
      `${where} the Details control did not close the drawer`
    ).toBeHidden();
    await blur(page);
    await page.keyboard.press("Shift+M");
    await expect(drawer(page), `${where} Shift+M did not open the drawer`).toBeVisible();
    await page.keyboard.press("Shift+M");
    await expect(drawer(page), `${where} Shift+M did not close the drawer`).toBeHidden();
    await control.click();
    await expect(drawer(page)).toBeVisible();
    await expectResize(page, width);
    await expectFold(page, width);
    await detailsClose(page).click();
    await expect(drawer(page), `${where} Close did not close the drawer`).toBeHidden();
  }
});

drawerTest(`${ROWS.openClose} as a sheet at 390 px @phone @phone-only`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 390);
  const control = detailsControl(page);
  await expect(drawer(page)).toBeHidden();
  await control.tap();
  await expect(phoneSheet(page), "a tap on Details did not open the sheet").toBeVisible();
  await expect(detailsClose(page), "the sheet did not take the focus to Close").toBeFocused();
  await expectFold(page, 390);
  await detailsClose(page).tap();
  await expect(phoneSheet(page), "Close did not close the sheet").toBeHidden();
  await expect.soft(control, "closing the sheet left the focus off its opener").toBeFocused();
  await page.keyboard.press("Shift+M");
  await expect(phoneSheet(page), "Shift+M did not open the sheet").toBeVisible();
  await page.keyboard.press("Shift+M");
  await expect(phoneSheet(page), "Shift+M did not close the sheet").toBeHidden();
});

drawerTest(ROWS.stored, async ({ page, scene }) => {
  drawerTest.setTimeout(120_000);
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 1440);
  await expect(drawer(page), "at 1440 px the drawer is not open on arrival").toBeVisible();
  await nextFrames(page);
  await expectFocusOutside(page, "at 1440 px the arrival");
  expect(await storedChoice(page), "the arrival wrote the stored choice").toBeNull();

  await closeDetails(page);
  expect(await storedChoice(page), "the reader's close was not stored").toBe("shut");
  await page.reload();
  await expect(detailsControl(page)).toBeVisible();
  await expect(drawer(page), "the reader's close did not hold across a reload").toBeHidden();
  await gotoIssue(page, `/issues/${scene.other}`);
  await expect(detailsControl(page)).toBeVisible();
  await expect(drawer(page), "the reader's close did not hold on another issue").toBeHidden();

  await resizeTo(page, viewportAt(1279));
  await expect(drawer(page)).toBeHidden();
  await openByControl(page);
  await closeDetails(page);
  expect(await storedChoice(page), "at 1279 px the reader's open and close wrote").toBe("shut");
  await resizeTo(page, viewportAt(1280));
  await expect(drawer(page), "at 1280 px the stored close was not followed").toBeHidden();

  await openByControl(page);
  expect(await storedChoice(page), "at 1280 px the reader's open was not stored").toBe("open");
  await resizeTo(page, viewportAt(1279));
  await expect(drawer(page), "at 1279 px the reader's open did not hold").toBeVisible();
  await resizeTo(page, viewportAt(1280));
  await expect(drawer(page), "back at 1280 px the reader's open did not hold").toBeVisible();

  await page.setViewportSize(viewportAt(1279));
  await gotoIssue(page, `/issues/${scene.issue}`);
  await expect(detailsControl(page)).toBeVisible();
  await expect(drawer(page), "at 1279 px the drawer arrives open").toBeHidden();
  expect(await storedChoice(page), "the 1279 px arrival wrote the stored choice").toBe("open");
});

async function holdEditorsAcross1280(page: Page, key: string, moves: string): Promise<void> {
  const thrown: string[] = [];
  const threw = (error: Error) => thrown.push(error.message);
  const writes: string[] = [];
  const wrote = (request: Request) => {
    if (request.method() !== "GET") writes.push(`${request.method()} ${request.url()}`);
  };
  page.on("pageerror", threw);
  page.on("request", wrote);
  await property(page, "Due date")
    .getByRole("button", { name: new RegExp(`Due date of ${key}$`) })
    .click();
  const due = property(page, "Due date").getByLabel(`Due date of ${key}`, { exact: true });
  await expect(due, `${moves}: the Due date value opened no date editor`).toBeFocused();
  for (const width of [1280, 1279]) {
    await resizeTo(page, viewportAt(width));
    await expect(drawer(page), `${moves}: at ${width} px Details did not stay open`).toBeVisible();
    await expect(
      due,
      `${moves}: at ${width} px the date editor closed as Details moved`
    ).toBeVisible();
    await expect(
      due,
      `${moves}: at ${width} px the date editor lost the focus as Details moved`
    ).toBeFocused();
  }
  await due.press("Escape");
  await expect(due, `${moves}: Escape left the date editor open`).toBeHidden();

  await property(page, "Repository")
    .getByRole("button", { name: new RegExp(`Repository of ${key}$`) })
    .click();
  const repository = property(page, "Repository").getByLabel(`Repository of ${key}`, {
    exact: true,
  });
  await expect(repository, `${moves}: the Repository value opened no box`).toBeFocused();
  await repository.pressSequentially("acme/wid");
  await repository.evaluate((field: HTMLInputElement) => field.setSelectionRange(2, 5));
  for (const width of [1280, 1279]) {
    await resizeTo(page, viewportAt(width));
    await expect(drawer(page), `${moves}: at ${width} px Details did not stay open`).toBeVisible();
    await expect(
      repository,
      `${moves}: at ${width} px the repository box lost the typed words as Details moved`
    ).toHaveValue("acme/wid");
    await expect(
      repository,
      `${moves}: at ${width} px the repository box lost the focus as Details moved`
    ).toBeFocused();
    expect(
      await repository.evaluate((field: HTMLInputElement) => [
        field.selectionStart,
        field.selectionEnd,
      ]),
      `${moves}: at ${width} px the repository box lost the selected words as Details moved`
    ).toEqual([2, 5]);
  }
  await repository.press("Escape");
  await expect(repository, `${moves}: Escape left the repository box open`).toBeHidden();
  page.off("request", wrote);
  page.off("pageerror", threw);
  expect(writes, `${moves}: moving Details with an editor open sent a write`).toEqual([]);
  expect(thrown, `${moves}: moving Details with an editor open threw`).toEqual([]);
}

drawerTest(`the focus on the way back across 1280 px: ${ROWS.stored}`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 1279);
  await openByControl(page);
  await holdEditorsAcross1280(page, scene.issue, "with moveBefore");
  await detailsClose(page).focus();
  await resizeTo(page, viewportAt(1280));
  await expect(drawer(page), "at 1280 px the drawer did not stay open").toBeVisible();
  await expect(detailsClose(page), "moving into the dock lost the focus on Close").toBeFocused();
  await detailsClose(page).click();
  await expect(drawer(page)).toBeHidden();
  await expect
    .soft(detailsControl(page), "Close left the focus off the Details control")
    .toBeFocused();
  await page.keyboard.press("Shift+M");
  await expect(drawer(page)).toBeVisible();
  await expect(detailsClose(page), "Shift+M did not put the focus on Close").toBeFocused();
  await resizeTo(page, viewportAt(1279));
  await expect(drawer(page), "at 1279 px the reader's open did not hold").toBeVisible();
  await expect(detailsClose(page), "moving out of the dock lost the focus on Close").toBeFocused();
  await detailsClose(page).click();
  await expect(drawer(page)).toBeHidden();
  await expect(detailsControl(page), "Close left the focus off the Details control").toBeFocused();

  expect(await storedChoice(page), "Shift+M at 1280 px did not store the open").toBe("open");
  await resizeTo(page, viewportAt(1280));
  await page.reload();
  await expect(drawer(page), "at 1280 px the drawer is not open on arrival").toBeVisible();
  await detailsClose(page).focus();
  await resizeTo(page, viewportAt(1279));
  await expect(
    drawer(page),
    "at 1279 px the drawer that opened on arrival stayed open"
  ).toBeHidden();
  const lost = await page.evaluate(() => {
    const active = document.activeElement;
    return (
      active === null ||
      active === document.body ||
      active.closest("aside[data-details]") !== null ||
      active.getClientRects().length === 0
    );
  });
  expect(lost, "the drawer that shut at 1279 px took the focus with it").toBe(false);
  await expect(detailsControl(page), "the focus did not come back to Details").toBeFocused();

  await page.addInitScript(() => {
    Object.defineProperty(Element.prototype, "moveBefore", {
      configurable: true,
      value: undefined,
    });
  });
  await page.reload();
  expect(
    await page.evaluate(() => typeof document.createElement("div").moveBefore),
    "the page still has moveBefore"
  ).toBe("undefined");
  await openByControl(page);
  await holdEditorsAcross1280(page, scene.issue, "without moveBefore");
});

function scroller(page: Page): Locator {
  return drawer(page).locator('[data-testid="margin-sheet"]');
}

async function lastControl(page: Page): Promise<Locator> {
  const index = await drawer(page).evaluate((aside) => {
    const controls = [
      ...aside.querySelectorAll<HTMLElement>(
        'a[href], button, input, select, textarea, [role="button"], [tabindex="0"]'
      ),
    ].filter((element) => element.getClientRects().length > 0 && !element.matches("hr"));
    const last = controls.at(-1);
    if (last === undefined) return -1;
    last.setAttribute("data-drawer-last", "");
    return controls.length;
  });
  expect(index, "the drawer draws no control").toBeGreaterThan(0);
  return drawer(page).locator("[data-drawer-last]");
}

for (const size of [
  { height: 900, width: 1440 },
  { height: 720, width: 1280 },
  { height: 768, width: 1024 },
]) {
  drawerTest(`${ROWS.scroll} at ${size.width}x${size.height}`, async ({ page, scene }) => {
    await onTheNewPage(page);
    await arrive(page, `/issues/${scene.issue}`, size.width, size.height);
    await drawerOpenFor(page, size.width);
    const box = scroller(page);
    const room = await box.evaluate((element) => element.scrollHeight - element.clientHeight);
    expect(room, "the drawer does not overflow, so the reading proves nothing").toBeGreaterThan(
      100
    );
    const last = await lastControl(page);
    const area = await box.boundingBox();
    if (area === null) throw new Error("the drawer's scroller has no box");
    await page.mouse.move(area.x + area.width / 2, area.y + Math.min(area.height, 300) / 2);
    for (let step = 0; step < 40; step += 1) {
      const end = await box.evaluate(
        (element) => element.scrollTop + element.clientHeight >= element.scrollHeight - 1
      );
      if (end) break;
      await page.mouse.wheel(0, 400);
      await nextFrames(page);
    }
    expect(
      await box.evaluate((element) => element.scrollTop),
      "the wheel did not scroll the drawer"
    ).toBeGreaterThan(0);
    const reach = await reachableAt(last);
    expect(reach.inside, `the drawer's last control is covered: ${reach.hit}`).toBe(true);
  });
}

function fill(words: string, scene: DrawerScene): string {
  return words
    .replaceAll("{key}", scene.issue)
    .replaceAll("{parent}", scene.parent)
    .replaceAll("{blocker}", scene.blockers[0] ?? "")
    .replaceAll("{blocked}", scene.blocked)
    .replaceAll("{claimTitle}", CLAIM_TITLE)
    .replaceAll("{openerTitle}", OPENER_TITLE);
}

const OLD_DETAILS = [
  "status",
  "priority",
  "assignee",
  "labels",
  "advances",
  "parent",
  "due-date",
  "blocked-by",
  "blocks",
  "repository",
  "pull-request",
  "links",
  "claim",
  "route",
  "components",
  "checklist",
  "opened-by",
  "collaborators",
  "approval",
  "referenced-by",
  "files",
  "focused-row",
  "pinned",
  "history",
];

interface CensusItem {
  readonly controls: boolean;
  readonly id: string;
  readonly label: string;
  readonly pages: readonly ("today" | "new")[];
  readonly place:
    | { readonly kind: "drawer"; readonly testid: string }
    | { readonly kind: "foot"; readonly testid: string }
    | { readonly group: GroupId; readonly kind: "group"; readonly row: string }
    | { readonly kind: "head"; readonly name: string }
    | { readonly kind: "menu"; readonly name: string };
  readonly row: string;
  readonly value?: string;
  readonly was?: string;
}

const census = JSON.parse(
  readFileSync(new URL("./fixtures/details-census.json", import.meta.url), "utf8")
) as readonly CensusItem[];

const CONTROLS = 'a[href], button, input, select, textarea, [role="combobox"], [role="button"]';

drawerTest(ROWS.census, async ({ page, scene }) => {
  drawerTest.setTimeout(120_000);
  await onTheNewPage(page);
  expect(
    census.map((item) => item.id),
    "the census lost an item of the old Details"
  ).toEqual(expect.arrayContaining(OLD_DETAILS));
  const rows: readonly string[] = Object.values(ROWS);
  await arrive(page, `/issues/${scene.issue}`, 1440);
  await expect(drawer(page)).toBeVisible();
  const head = page.getByTestId("issue-state-actions");
  for (const item of census) {
    const named = `${item.label} (${item.pages.join(" and ")} Details)`;
    expect.soft(rows, `${named} names a row that does not exist: ${item.row}`).toContain(item.row);
    const place = item.place;
    let reached: Locator;
    if (place.kind === "group") {
      reached = group(page, place.group).locator(`[data-details-property="${place.row}"]`);
    } else if (place.kind === "head") {
      reached = listTrigger(head, fill(place.name, scene));
    } else if (place.kind === "menu") {
      await actionsControl(page).click();
      reached = actionsMenu(page).getByRole("menuitem").filter({ hasText: place.name });
    } else if (place.kind === "foot") {
      reached = page.getByTestId(place.testid);
    } else {
      reached = drawer(page).getByTestId(place.testid);
    }
    await expect.soft(reached, `${named} does not stand in its place`).toBeVisible();
    if (item.controls) {
      const controls =
        place.kind === "head" || place.kind === "menu"
          ? reached
          : reached.locator(CONTROLS).filter({ visible: true });
      expect
        .soft(await controls.count(), `${named} keeps no control in its place`)
        .toBeGreaterThan(0);
    }
    if (item.value !== undefined) {
      await expect
        .soft(reached, `${named} does not read its value`)
        .toContainText(fill(item.value, scene));
    }
    if (place.kind === "menu") await page.keyboard.press("Escape");
  }
});

drawerTest(`${ROWS.audits} with a mouse`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 1024);
  await openByControl(page);
  await assertNoSidewaysScroll(scroller(page), "the Details drawer");
  await assertNoSidewaysScroll(page.locator("html"), "the page");
});

drawerTest.describe("with touch", () => {
  drawerTest.use({ hasTouch: true });
  drawerTest(`${ROWS.audits} with touch`, async ({ page, scene }) => {
    await onTheNewPage(page);
    await arrive(page, `/issues/${scene.issue}`, 1024);
    await expect(detailsControl(page)).toBeVisible();
    await detailsControl(page).tap();
    await expect(drawer(page)).toBeVisible();
    expect(
      await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
      "the touch reading has no coarse pointer"
    ).toBe(true);
    expect
      .soft(
        await designFindings(page, "aside[data-details]", "presses"),
        "the Details drawer at 1024 px: a control's press area is under 44 px"
      )
      .toEqual([]);
    await assertNoSidewaysScroll(scroller(page), "the Details drawer");
  });
});

async function expectEscapeCloses(page: Page, trigger: Locator, name: string): Promise<void> {
  await expect(trigger, `${name} is not drawn`).toBeVisible();
  await trigger.click();
  await expect(trigger, `${name} did not open its list`).toHaveAttribute("aria-expanded", "true");
  await page.keyboard.press("Escape");
  await expect(trigger, `Escape did not close ${name}`).toHaveAttribute("aria-expanded", "false");
  await expect(trigger, `Escape left the focus off ${name}`).toBeFocused();
}

drawerTest(`${ROWS.escape} at 1440 px`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 1440);
  await expect(drawer(page)).toBeVisible();
  const head = page.getByTestId("issue-state-actions");
  await expectEscapeCloses(page, listTrigger(head, "Status"), "the head's Status list");
  await expect(drawer(page), "Escape in Status closed the drawer").toBeVisible();
  await expectEscapeCloses(page, listTrigger(head, `Priority of ${scene.issue}`), "Priority");
  await expect(drawer(page), "Escape in Priority closed the drawer").toBeVisible();
  await expectEscapeCloses(
    page,
    listTrigger(property(page, "Assignee"), `Assignee of ${scene.issue}`),
    "the drawer's Assignee list"
  );
  await expect(drawer(page), "Escape in Assignee closed the drawer").toBeVisible();
});

drawerTest(`${ROWS.escape} at 390 px @phone @phone-only`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 390);
  const head = issueHeader(page);
  await expectEscapeCloses(page, listTrigger(head, "Status"), "the head's Status list");
  await expectEscapeCloses(page, listTrigger(head, `Priority of ${scene.issue}`), "Priority");
  await detailsControl(page).tap();
  await expect(phoneSheet(page)).toBeVisible();
  await expectEscapeCloses(
    page,
    listTrigger(property(page, "Assignee"), `Assignee of ${scene.issue}`),
    "the drawer's Assignee list"
  );
  await expect(phoneSheet(page), "Escape in Assignee closed the sheet").toBeVisible();
});

const REVIEW_BUTTONS =
  '#issue-property-group-review [data-testid="issue-review"] button:not([data-approval-artifact])';

const REVIEW_HEADING = "#issue-property-group-review h2";

const REVIEW_PARTS = {
  approve: { css: REVIEW_BUTTONS, words: "^Approve" },
  body: '[data-testid="issue-column"]',
  changes: { css: REVIEW_BUTTONS, words: "^Request changes" },
  chip: "#issue-property-group-review [data-approval-artifact]",
};

interface HeldReads {
  readonly end: () => Promise<void>;
  readonly release: () => void;
}

async function holdReads(page: Page, issue: string): Promise<HeldReads> {
  const { promise, resolve } = Promise.withResolvers<void>();
  const hold = async (route: Route) => {
    const url = new URL(route.request().url());
    if (
      route.request().method() !== "GET" ||
      url.pathname.endsWith(`/api/v1/issues/${issue}`) ||
      url.pathname.endsWith(`/api/v2/issues/${issue}`) ||
      url.pathname.includes("whoami")
    ) {
      await route.fallback();
      return;
    }
    await promise;
    await route.fallback();
  };
  await page.route("**/api/**", hold);
  return { end: () => page.unroute("**/api/**", hold), release: resolve };
}

async function expectStill(
  page: Page,
  watched: WatchedBoxes,
  where: string,
  parts: readonly (keyof typeof REVIEW_PARTS)[]
): Promise<void> {
  await expect(
    watchedLocator(page, REVIEW_PARTS.approve),
    `${where}: Approve is not drawn`
  ).toBeVisible();
  await page.waitForLoadState("networkidle");
  await nextFrames(page);
  const first = await watched.first();
  const now = await watched.now();
  for (const part of parts) {
    const from = first[part];
    const to = now[part];
    expect(from, `${where}: no frame drew ${part}`).toBeDefined();
    expect(to, `${where}: ${part} is gone once the page settled`).toBeDefined();
    if (from === undefined || to === undefined) continue;
    const moved = Math.max(
      Math.abs(from.x - to.x),
      Math.abs(from.y - to.y),
      Math.abs(from.width - to.width)
    );
    expect
      .soft(
        moved,
        `${where}: ${part} moved from (${Math.round(from.x)}, ${Math.round(from.y)}) w${Math.round(from.width)} to (${Math.round(to.x)}, ${Math.round(to.y)}) w${Math.round(to.width)}`
      )
      .toBeLessThanOrEqual(1);
  }
}

drawerTest(`${ROWS.moves} at 1440 and 1024 px`, async ({ page, scene }) => {
  drawerTest.setTimeout(120_000);
  await onTheNewPage(page);
  const watched = await watchBoxes(page, REVIEW_PARTS);
  await page.setViewportSize(viewportAt(1440));
  await gotoIssue(page, `/issues/${scene.issue}`);
  await expect(page.locator(REVIEW_PARTS.chip)).toBeVisible();
  const drawn = (await watched.first()).chip?.at ?? Number.POSITIVE_INFINITY;
  expect(drawn, "at 1440 px the Review group was drawn later than 2.5 s").toBeLessThanOrEqual(
    2_500
  );
  for (const load of ["a load", "a reload"]) {
    const held = await holdReads(page, scene.issue);
    if (load === "a load") await page.goto(`/issues/${scene.issue}`);
    else await page.reload();
    await expect(page.locator(REVIEW_HEADING)).toBeVisible();
    await page.waitForTimeout(1_500);
    held.release();
    await expectStill(page, watched, `at 1440 px on ${load}`, [
      "chip",
      "approve",
      "changes",
      "body",
    ]);
    await held.end();
  }
  await page.setViewportSize(viewportAt(1024));
  for (const load of ["a load", "a reload"]) {
    const held = await holdReads(page, scene.issue);
    if (load === "a load") await page.goto(`/issues/${scene.issue}`);
    else await page.reload();
    await openByControl(page);
    await page.waitForTimeout(1_500);
    held.release();
    await expectStill(page, watched, `at 1024 px on ${load}`, ["chip", "approve", "changes"]);
    await held.end();
  }
});

drawerTest(`${ROWS.moves} at 390 px with touch @phone @phone-only`, async ({ page, scene }) => {
  await onTheNewPage(page);
  const watched = await watchBoxes(page, REVIEW_PARTS);
  await page.setViewportSize(viewportAt(390));
  for (const load of ["a load", "a reload"]) {
    const held = await holdReads(page, scene.issue);
    if (load === "a load") await page.goto(`/issues/${scene.issue}`);
    else await page.reload();
    await expect(detailsControl(page)).toBeVisible();
    await detailsControl(page).tap();
    await expect(phoneSheet(page)).toBeVisible();
    await page.waitForTimeout(1_500);
    held.release();
    await expectStill(page, watched, `at 390 px on ${load}`, ["chip", "approve", "changes"]);
    await held.end();
  }
});

const STATUS_WORD = /Backlog|Todo|Triage|In progress|Done/;

async function expectBlockers(page: Page, scene: DrawerScene, width: number): Promise<void> {
  const lists = [
    ["Blocked by", scene.blockers, scene.blockerTitles],
    ["Blocks", [scene.blocked], [scene.blockedTitle]],
  ] as const;
  for (const [label, keys, titles] of lists) {
    const row = property(page, label);
    await expect(row, `at ${width} px the drawer draws no ${label}`).toBeVisible();
    for (const [index, key] of keys.entries()) {
      const title = titles[index] ?? "";
      const where = `${label} at ${width} px, ${key}`;
      const link = row.locator(`a[href="/issues/${key}"]`);
      const line = link.locator("xpath=..");
      await expect.soft(link, `${where} is not a link`).toBeVisible();
      await expect.soft(line, `${where}: its title is not whole`).toContainText(title);
      await expect
        .soft(
          line.getByRole("img", { name: STATUS_WORD }),
          `${where}: its status is drawn as no image named by the status word`
        )
        .toHaveCount(1);
      await expect
        .soft(link, `${where}: the link is not named by the issue's key`)
        .toHaveAccessibleName(key);
    }
  }
  await expect(
    property(page, "Blocked by").getByRole("button", {
      name: `Edit issues ${scene.issue} waits on`,
    }),
    `at ${width} px Blocked by does not keep one control that opens its editor`
  ).toHaveCount(1);
}

drawerTest(`${ROWS.blockers} at 1440 and 1024 px`, async ({ page, scene }) => {
  await onTheNewPage(page);
  for (const width of [1440, 1024]) {
    await arrive(page, `/issues/${scene.issue}`, width);
    await drawerOpenFor(page, width);
    await expectBlockers(page, scene, width);
  }
});

drawerTest(`${ROWS.blockers} at 390 px @phone @phone-only`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 390);
  await detailsControl(page).tap();
  await expect(phoneSheet(page)).toBeVisible();
  await expectBlockers(page, scene, 390);
});

async function expectNoTitles(page: Page, scene: DrawerScene, width: number): Promise<void> {
  const groups = drawer(page).getByTestId("issue-property-groups");
  await expect(groups).toBeVisible();
  await expect(property(page, "Claimed by")).toContainText(CLAIM_TITLE);
  expect(await titledElements(groups), `at ${width} px the drawer's groups carry titles`).toEqual(
    []
  );
  const release = property(page, "Claimed by").getByRole("button", {
    name: `Release the claim on ${scene.issue}`,
  });
  await expect(release, `at ${width} px the claim draws no Release`).toBeVisible();
  await expect
    .soft(property(page, "Opened by"), `at ${width} px Opened by does not name the agent`)
    .toContainText(OPENER_TITLE);
}

drawerTest(`${ROWS.noTitles} at 1440 and 1024 px`, async ({ page, scene }) => {
  await onTheNewPage(page);
  for (const width of [1440, 1024]) {
    await arrive(page, `/issues/${scene.issue}`, width);
    await drawerOpenFor(page, width);
    await expectNoTitles(page, scene, width);
  }
});

drawerTest(`${ROWS.noTitles} at 390 px @phone @phone-only`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 390);
  await detailsControl(page).tap();
  await expect(phoneSheet(page)).toBeVisible();
  await expectNoTitles(page, scene, 390);
});

const REVIEW_DRAWS: Readonly<
  Record<ReviewState, { approve: number; changes: number; chip: RegExp | null }>
> = {
  "asks the reader": { approve: 1, changes: 1, chip: /Awaiting/ },
  "asks another person": { approve: 1, changes: 1, chip: /Awaiting/ },
  stale: { approve: 1, changes: 1, chip: /changed|Stale|latest/i },
  "changes requested": { approve: 1, changes: 1, chip: /Changes requested/ },
  approved: { approve: 0, changes: 1, chip: /Approved/ },
  "draft, a request open on another document": { approve: 0, changes: 0, chip: null },
  "draft, no request": { approve: 0, changes: 0, chip: null },
};

async function expectReviewStates(
  page: Page,
  reviews: Readonly<Record<ReviewState, string>>,
  width: number
): Promise<void> {
  for (const state of REVIEW_STATES) {
    await arrive(page, `/issues/${reviews[state]}`, width);
    if (width < 1280) {
      await detailsControl(page).click();
      await expect(drawer(page)).toBeVisible();
    } else {
      await expect(drawer(page)).toBeVisible();
    }
    const review = drawer(page).getByTestId("issue-review");
    await expect(review).toBeVisible();
    await page.waitForLoadState("networkidle");
    const want = REVIEW_DRAWS[state];
    const where = `the Review group at ${width} px, ${state}`;
    await expect
      .soft(review.getByRole("button", { name: /^Approve\b/ }), `${where}: Approve`)
      .toHaveCount(want.approve);
    await expect
      .soft(review.getByRole("button", { name: /^Request changes\b/ }), `${where}: Request changes`)
      .toHaveCount(want.changes);
    if (want.chip !== null) {
      await expect.soft(review, `${where}: its chip`).toContainText(want.chip);
    }
  }
}

reviewTest(`${ROWS.review} at 1440 px`, async ({ page, scene }) => {
  reviewTest.setTimeout(120_000);
  await onTheNewPage(page);
  await expectReviewStates(page, scene.reviews, 1440);
});

reviewTest(`${ROWS.review} at 390 px @phone @phone-only`, async ({ page, scene }) => {
  reviewTest.setTimeout(120_000);
  await onTheNewPage(page);
  await expectReviewStates(page, scene.reviews, 390);
});

async function expectKeyList(page: Page, width: number): Promise<void> {
  await blur(page);
  await page.keyboard.press("?");
  const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  await expect(keys, `at ${width} px ? opened no key list`).toBeVisible();
  const lines = await keys.evaluate((dialog) =>
    [...dialog.querySelectorAll("li[data-enabled]")].map((line) => ({
      keys: [...line.querySelectorAll("kbd")]
        .map((kbd) => (kbd.textContent ?? "").trim())
        .join(" "),
      label: (line.querySelector("span")?.textContent ?? "").trim(),
    }))
  );
  const named = lines.filter((line) => line.label === "Open or close Details");
  expect(named.length, `at ${width} px the key list names Open or close Details`).toBe(1);
  const chord = named[0]?.keys ?? "";
  expect(chord, `at ${width} px the key list does not say Shift and M`).toMatch(/Shift|⇧/);
  expect(chord).toMatch(/\bM$/);
  expect(
    lines.filter((line) => line.keys === chord).map((line) => line.label),
    `at ${width} px the key list names another key for ${chord}`
  ).toEqual(["Open or close Details"]);
  await page.keyboard.press("Escape");
  await expect(keys).toBeHidden();
}

for (const width of [1440, 1024]) {
  drawerTest(`at ${width} px, ${ROWS.shiftM}`, async ({ page, scene }) => {
    await onTheNewPage(page);
    await arrive(page, `/issues/${scene.issue}`, width);
    if (width >= 1280) {
      await expect(drawer(page), "the drawer is not open on arrival").toBeVisible();
      await nextFrames(page);
      await expectFocusOutside(page, `at ${width} px the arrival`);
    }
    await expectKeyList(page, width);
    const wasOpen = await drawer(page).isVisible();
    await blur(page);
    await page.keyboard.press("Shift+M");
    await expect(drawer(page), `at ${width} px the first Shift+M`).toBeVisible({
      visible: !wasOpen,
    });
    await page.keyboard.press("Shift+M");
    await expect(drawer(page), `at ${width} px the second Shift+M`).toBeVisible({
      visible: wasOpen,
    });
    if (wasOpen) {
      await page.keyboard.press("Shift+M");
      await expect(drawer(page)).toBeHidden();
    }
    const opener = detailsControl(page);
    await opener.focus();
    await page.keyboard.press("Shift+M");
    await expect(drawer(page)).toBeVisible();
    await expect(detailsClose(page), `at ${width} px Shift+M did not focus Close`).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(drawer(page), `at ${width} px Escape did not close the drawer`).toBeHidden();
    await expect(opener, `at ${width} px Escape did not give the focus back`).toBeFocused();
    if (width >= 1280) {
      await page.keyboard.press("Shift+M");
      await expect(drawer(page)).toBeVisible();
      await detailsClose(page).click();
      await expect(drawer(page)).toBeHidden();
      await page.waitForLoadState("networkidle");
      await page.waitForTimeout(500);
      await expect(drawer(page), "the drawer opened again after the reader closed it").toBeHidden();
    }
  });
}

drawerTest(`${ROWS.shiftM} at 390 px @phone @phone-only`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 390);
  await expectKeyList(page, 390);
  const opener = detailsControl(page);
  await opener.focus();
  await page.keyboard.press("Shift+M");
  await expect(phoneSheet(page), "Shift+M did not open the sheet").toBeVisible();
  await expect(detailsClose(page), "the sheet did not focus Close").toBeFocused();
  await page.keyboard.press("Shift+M");
  await expect(phoneSheet(page), "Shift+M in the sheet did not close it").toBeHidden();
  await expect(opener, "Shift+M did not give the focus back to the opener").toBeFocused();
  await opener.tap();
  await expect(phoneSheet(page)).toBeVisible();
  await expect(detailsClose(page)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(phoneSheet(page), "Escape did not close the sheet").toBeHidden();
  await expect(opener, "Escape did not give the focus back to the opener").toBeFocused();
});

gatedTest(`${ROWS.route}: no route and no claim`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.unclaimed}`, 1440);
  await expect(drawer(page)).toBeVisible();
  await expect(
    property(page, "Messages go to"),
    "Messages go to does not say who gets a person's comment"
  ).toContainText(/agents that wrote the spec/);
});

drawerTest(`${ROWS.claim} at 1440 and 390 px`, async ({ page, scene }) => {
  await onTheNewPage(page);
  for (const width of [1440, 390]) {
    await arrive(page, `/issues/${scene.issue}`, width);
    await drawerOpenFor(page, width);
    const claim = property(page, "Claimed by");
    const value = claim.locator("dd");
    await expect(value, `at ${width} px the claim does not name its agent`).toContainText(
      CLAIM_TITLE
    );
    await expect
      .soft(value, `at ${width} px the claim repeats its label`)
      .not.toContainText("Claimed by");
    expect
      .soft(
        await designFindings(page, '[data-details-property="Claimed by"]', "dots"),
        `at ${width} px a line of the claim starts with a dot`
      )
      .toEqual([]);
    const broken = await value.evaluate((element) => {
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      const breaks: string[] = [];
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const text = node.textContent ?? "";
        for (const match of text.matchAll(/[A-Z][A-Z0-9]+-\d+/g)) {
          const range = document.createRange();
          range.setStart(node, match.index ?? 0);
          range.setEnd(node, (match.index ?? 0) + match[0].length);
          const tops = new Set([...range.getClientRects()].map((rect) => Math.round(rect.top)));
          if (tops.size > 1) breaks.push(match[0]);
        }
      }
      return breaks;
    });
    expect.soft(broken, `at ${width} px the agent's key breaks across lines`).toEqual([]);
  }
});

drawerTest(ROWS.progress, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 1440);
  await expect(drawer(page)).toBeVisible();
  for (const [label, testId] of [
    ["Children", "issue-progress-children"],
    ["All under it", "issue-progress-subtree"],
  ] as const) {
    const row = property(page, label);
    await expect.soft(row, `the drawer draws no ${label}`).toBeVisible();
    await expect
      .soft(row.locator(`[data-testid="${testId}"][role="img"]`), `${label} draws no bar`)
      .toHaveCount(1);
    await expect.soft(row, `${label} does not read N of M done`).toContainText(/\d+ of \d+ done/);
    await expect.soft(row, `${label} reads N/M`).not.toContainText(/\d+\/\d+/);
  }
});

gatedTest(ROWS.gated, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 1440);
  await expect(drawer(page)).toBeVisible();
  const review = group(page, "review");
  await expect(review).toBeVisible();
  for (const name of ["Verification", "Spec"]) {
    await expect.soft(review, `the Review group does not name ${name}`).toContainText(name);
  }
});

drawerTest(ROWS.openedBy, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 1440);
  await expect(drawer(page)).toBeVisible();
  const opened = property(page, "Opened by");
  await expect(opened, "Opened by does not name the agent").toContainText(OPENER_TITLE);
  await expect(opened.locator("time"), "Opened by gives no time").toHaveCount(1);
});

drawerTest(`${ROWS.tidy} at 1440 and 390 px`, async ({ page, scene }) => {
  await onTheNewPage(page);
  for (const width of [1440, 390]) {
    await arrive(page, `/issues/${scene.issue}`, width);
    await drawerOpenFor(page, width);
    const read = await drawer(page).evaluate((aside) => {
      const shown = (element: Element) => element.getClientRects().length > 0;
      const text = aside.textContent ?? "";
      const headings = [...aside.querySelectorAll("h2, h3")]
        .filter(shown)
        .map((heading) => (heading.textContent ?? "").trim());
      return {
        headings,
        rowYouAreOn: text.split("The row you are on").length - 1,
      };
    });
    const where = `at ${width} px`;
    expect.soft(read.rowYouAreOn, `${where} the drawer says The row you are on`).toBe(1);
    const pairs = read.headings.slice(1).map((heading, index) => [read.headings[index], heading]);
    expect
      .soft(
        pairs.filter(
          ([before, after]) => before === after || (before === "Your pins" && after === "Pinned")
        ),
        `${where} a heading repeats the one before it`
      )
      .toEqual([]);
  }
});

for (const width of [1440, 1024]) {
  drawerTest(`${ROWS.keptWidth} at ${width} px`, async ({ page, scene }) => {
    await onTheNewPage(page);
    await arrive(page, `/issues/${scene.issue}`, width);
    await drawerOpenFor(page, width);
    expect((await drawerPlace(page)).width, "the drawer's default width").toBe(
      DEFAULT_DRAWER_WIDTH
    );
    await marginResizeHandle(page).focus();
    await page.keyboard.press("ArrowLeft");
    await page.keyboard.press("ArrowLeft");
    const wider = DEFAULT_DRAWER_WIDTH + 2 * WIDTH_STEP;
    await expect.poll(async () => (await drawerPlace(page)).width).toBe(wider);
    await detailsClose(page).click();
    await expect(drawer(page)).toBeHidden();
    await openByControl(page);
    expect((await drawerPlace(page)).width, "a reopen lost the width").toBe(wider);
    await page.reload();
    await drawerOpenFor(page, width);
    expect((await drawerPlace(page)).width, "a reload lost the width").toBe(wider);
    await marginResizeHandle(page).dblclick();
    await expect
      .poll(async () => (await drawerPlace(page)).width, {
        message: "a double click did not reset",
      })
      .toBe(DEFAULT_DRAWER_WIDTH);
  });
}

drawerTest(`${ROWS.foldTarget}: the l key`, async ({ page, scene }) => {
  await onTheNewPage(page);
  await arrive(page, `/issues/${scene.issue}`, 1440);
  await expect(drawer(page)).toBeVisible();
  const fold = groupFold(page, "labels");
  await fold.click();
  await expect(fold).toHaveAttribute("aria-expanded", "false");
  await detailsControl(page).focus();
  await page.keyboard.press("l");
  await expect(fold, "l did not unfold Labels").toHaveAttribute("aria-expanded", "true");
  await expect(
    group(page, "labels").locator('[data-details-row="labels"] button[aria-expanded="true"]'),
    "l did not open the labels control, as it does in an open group"
  ).toHaveCount(1);
});
