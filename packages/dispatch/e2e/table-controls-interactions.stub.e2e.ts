/** The table controls under native Chromium layout and input, including narrow desktop viewports.
 *
 *  @stack stub The selection, its layout and hit testing, and the picked values' drawing are
 *  browser behavior over fixed answers. No pick confirms an epic write or reads it back. */
import { expect, type Locator } from "@playwright/test";
import { CONTROL } from "../web/src/components/control-names";
import { createIssue, createNamedVersion, createProject, patchIssue } from "./api";
import { control, listOf, listTrigger } from "./filters";
import { resizeTo } from "./frames";
import { drawer, peekTrigger, seedAsk } from "./inbox-drawer";
import { inboxList, readingView } from "./inbox-pane";
import {
  BESIDE_THE_PAGE,
  COLUMN_WIDTHS,
  type ColumnAsk,
  columnProblems,
  NAVIGATION_DRAWER,
  PHONE_SIZE,
} from "./page-column";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";
import {
  openIssuesTab,
  openSurface,
  resetScroll,
  type SurfaceScene,
  seedSurfaces,
  topOf,
} from "./table-controls";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "a picked value too long for its list's trigger ends in an ellipsis before a whole chevron, at 1024x768",
    request: "GET /api/v1/issues/CORE-4/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a picked value too long for its list's trigger ends in an ellipsis before a whole chevron, at 1024x768",
    request: "GET /api/v1/me/replies?issue=CORE-4&state=unread",
  },
  {
    project: "stub",
    row: "the Inbox selection bar sits 16 px above the viewport bottom on the page and in the drawer",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "the Inbox selection bar sits 16 px above the viewport bottom on the page and in the drawer",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  }
);

const test = stubbed<SurfaceScene>(seedSurfaces);

test.use({ abortsUnanswered });
const footerTest = stubbed(() => seedAsk("Ship the drawer behind a flag?"));

test("selecting a row moves no row, and the bar that appears is fixed over the list", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  for (const name of ["Inbox", "project List"] as const) {
    const surface = await openSurface(page, name, scene);
    await resetScroll(page, surface.firstRow);
    const before = await topOf(surface.firstRow);
    await surface.select?.();
    await resetScroll(page, surface.firstRow);
    const after = await topOf(surface.firstRow);
    expect(
      after,
      `${name}: selecting a row moved the first row from ${Math.round(before)}px to ${Math.round(after)}px`
    ).toBeCloseTo(before, 0);
    const bar = control(surface.root, CONTROL.selectionBar);
    await expect(bar, `${name}: no selection bar`).toBeVisible();
    await expect(bar, `${name}: the bar does not carry the count`).toContainText("1 selected");
    expect(
      await bar.evaluate((node) => getComputedStyle(node).position),
      `${name}: the selection bar is not fixed over the list`
    ).toBe("fixed");
  }
});

// SLOW(>=2s): read three surfaces at five desktop widths and a phone's width, with the sidebar
test("the selection bar stands centred on the column of the list it marks, clear of the Navigation, its rail and its drawer, on the project List, the Inbox and the Inbox drawer", async ({
  page,
  scene,
}) => {
  test.setTimeout(180_000);
  const bar = `[data-control="${CONTROL.selectionBar}"]`;
  const desktop = (width: number) => ({ height: 900, width });
  const problems: string[] = [];
  const onPage: ColumnAsk = {
    beside: BESIDE_THE_PAGE,
    centred: true,
    column: "#main-content",
    float: bar,
  };
  for (const name of ["project List", "Inbox"] as const) {
    await resizeTo(page, desktop(1440));
    const surface = await openSurface(page, name, scene);
    await surface.select?.();
    for (const sidebar of ["shown", "collapsed"] as const) {
      if (sidebar === "collapsed") {
        await resizeTo(page, desktop(1440));
        await page.getByRole("button", { name: "Hide sidebar" }).click();
        await expect(page.getByTestId("sidebar-rail")).toBeVisible();
      }
      for (const width of COLUMN_WIDTHS) {
        await resizeTo(page, desktop(width));
        const beside = sidebar === "shown" ? "Navigation" : "the Navigation's rail";
        problems.push(
          ...(await columnProblems(
            page,
            `${name} ${width}x900, sidebar ${sidebar}`,
            onPage,
            width >= 1280 ? [beside] : []
          ))
        );
      }
    }
    await resizeTo(page, PHONE_SIZE);
    problems.push(...(await columnProblems(page, `${name} 390x844`, onPage)));
    await resizeTo(page, desktop(1440));
    await page.getByRole("button", { name: "Show sidebar" }).click();
    await expect(page.getByTestId("sidebar-rail")).toHaveCount(0);
  }
  const list = await openSurface(page, "project List", scene);
  await list.select?.();
  for (const size of [desktop(1024), PHONE_SIZE]) {
    await resizeTo(page, size);
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.locator(NAVIGATION_DRAWER)).toBeVisible();
    problems.push(
      ...(await columnProblems(
        page,
        `project List ${size.width}x${size.height}, navigation drawer open`,
        {
          column: "#main-content",
          float: bar,
          under: { "the navigation drawer": NAVIGATION_DRAWER },
        },
        ["the navigation drawer"]
      ))
    );
    const covered = await page.locator(bar).evaluate((selection, drawerSelector) => {
      const navigation = document.querySelector(drawerSelector);
      if (navigation === null) return false;
      const { left, right, top, bottom } = selection.getBoundingClientRect();
      if (right <= left || bottom <= top) return false;
      const box = navigation.getBoundingClientRect();
      const overlapLeft = Math.max(left, box.left);
      const overlapRight = Math.min(right, box.right);
      const overlapTop = Math.max(top, box.top);
      const overlapBottom = Math.min(bottom, box.bottom);
      const overlaps = overlapRight > overlapLeft && overlapBottom > overlapTop;
      const hit = overlaps
        ? document.elementFromPoint(
            (overlapLeft + overlapRight) / 2,
            (overlapTop + overlapBottom) / 2
          )
        : document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
      return (
        hit !== null &&
        (overlaps ? navigation.contains(hit) : hit === navigation.previousElementSibling)
      );
    }, NAVIGATION_DRAWER);
    if (!covered)
      problems.push(`project List ${size.width}x${size.height}: uncovered by Navigation`);
    await page.keyboard.press("Escape");
    await expect(page.locator(NAVIGATION_DRAWER)).toHaveCount(0);
  }
  await resizeTo(page, desktop(1440));
  const inDrawer = await openSurface(page, "Inbox drawer", scene);
  await inDrawer.select?.();
  const drawerBar: ColumnAsk = {
    centred: true,
    column: '[data-testid="inbox-drawer"]',
    float: `[data-testid="inbox-drawer"] ${bar}`,
  };
  for (const size of [...COLUMN_WIDTHS.map(desktop), PHONE_SIZE]) {
    await resizeTo(page, size);
    problems.push(
      ...(await columnProblems(page, `Inbox drawer ${size.width}x${size.height}`, drawerBar))
    );
  }
  expect(problems).toEqual([]);
});

footerTest(
  "the Inbox selection bar sits 16 px above the viewport bottom on the page and in the drawer",
  async ({ page, scene: { askId, issueKey } }) => {
    const markAndReadBottom = async (root: Locator, where: string) => {
      await inboxList(root).locator(`[data-inbox-row="${askId}"]`).getByRole("checkbox").check();
      const bar = root.getByRole("toolbar", { name: "Selected rows" });
      await expect(bar).toBeVisible();
      await expect
        .poll(
          () => bar.evaluate((node) => window.innerHeight - node.getBoundingClientRect().bottom),
          `${where}: pixels between the selection bar and the viewport bottom`
        )
        .toBeCloseTo(16, 0);
    };

    await page.setViewportSize({ height: 768, width: 1024 });
    await page.goto("/");
    await expect(readingView(page)).toHaveCount(0);
    await markAndReadBottom(page.getByTestId("main-content"), "Inbox page at 1024x768");

    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${issueKey}`);
    await peekTrigger(page).click();
    await markAndReadBottom(drawer(page), "Inbox drawer at 1440x900");
  }
);

const LONG_TITLE =
  "Retire the ledger mirror and hand every lease it still holds to the regional daemons";

const pickerTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const longEpic = await createIssue({ project: "CORE", title: LONG_TITLE });
  const shortEpic = await createIssue({ project: "CORE", title: "Short epic" });
  for (const epic of [longEpic, shortEpic]) await patchIssue(epic.key, { labels: ["epic"] });
  const member = await createIssue({
    project: "CORE",
    parent: shortEpic.key,
    title: "Handover step",
  });
  const documented = await createIssue({
    project: "CORE",
    spec: "The lease passes at noon.\n",
    title: "Lease handover",
  });
  await createNamedVersion(documented.primary_artifact_id, LONG_TITLE);
  return { documented: documented.key, member: member.key };
});

function longValueDrawing(trigger: Locator): Promise<string[]> {
  return trigger.evaluate(async (node) => {
    await Promise.all(node.getAnimations({ subtree: true }).map((animation) => animation.finished));
    const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
    let text = walker.nextNode();
    while (text !== null && (text.textContent ?? "").trim() === "") text = walker.nextNode();
    const holder = text?.parentElement;
    if (text === null || holder === null || holder === undefined) return ["it holds no text"];
    const style = getComputedStyle(node);
    const box = node.getBoundingClientRect();
    const contentRight =
      box.right - Number.parseFloat(style.borderRightWidth) - Number.parseFloat(style.paddingRight);
    const room =
      node.clientWidth -
      Number.parseFloat(style.paddingLeft) -
      Number.parseFloat(style.paddingRight);
    const range = document.createRange();
    range.selectNodeContents(text);
    const width = range.getBoundingClientRect().width;
    if (width <= room) {
      return [`its value is ${Math.round(width)} px wide, which fits its ${Math.round(room)} px`];
    }
    const wrong: string[] = [];
    const element = `the value's own element, a ${holder.tagName.toLowerCase()}`;
    if (!(holder.scrollWidth > holder.clientWidth)) {
      wrong.push(
        `${element}, is as wide as the value, so a box around it cuts it with no ellipsis`
      );
    }
    const ending = getComputedStyle(holder).textOverflow;
    if (ending !== "ellipsis") wrong.push(`${element}, ends it in "${ending}", not an ellipsis`);
    const chevron = node.querySelector("svg");
    if (chevron === null) {
      wrong.push("it draws no chevron");
    } else {
      const own = chevron.getBoundingClientRect();
      if (Math.abs(own.width - 16) > 0.5 || Math.abs(own.right - contentRight) > 1) {
        wrong.push(
          `its chevron is ${own.width} px wide at ${Math.round(own.left)}-${Math.round(own.right)} px, not whole at the trigger's end, ${Math.round(contentRight)} px`
        );
      }
    }
    return wrong;
  });
}

// SLOW(>=2s): three picker journeys open a list, narrow it by typing, select with Enter, and
pickerTest(
  "a picked value too long for its list's trigger ends in an ellipsis before a whole chevron, at 1024x768",
  async ({ page, scene }) => {
    await page.setViewportSize({ height: 768, width: 1024 });
    const wrong: string[] = [];
    const pick = async (trigger: Locator, word: string) => {
      await trigger.click();
      await expect(listOf(trigger).getByRole("combobox")).toBeFocused();
      await page.keyboard.type(word);
      await expect(listOf(trigger).getByRole("option")).toHaveCount(1);
      await page.keyboard.press("Enter");
      await expect(trigger).toHaveAttribute("aria-expanded", "false");
    };
    const read = async (name: string, trigger: Locator) => {
      await expect(trigger, `${name} does not show the value picked`).toContainText(LONG_TITLE);
      for (const what of await longValueDrawing(trigger)) wrong.push(`${name}: ${what}`);
    };

    await openIssuesTab(page, "CORE", "List");
    await page
      .getByTestId("main-content")
      .getByRole("checkbox", { exact: true, name: `Select ${scene.member}` })
      .check();
    const moveTo = listTrigger(page, "Move to epic");
    await pick(moveTo, "regional");
    await read("the List's Move to epic", moveTo);

    await page.goto("/projects/CORE/issues?group=epic");
    await page
      .getByRole("row")
      .filter({ has: page.getByRole("button", { name: /Short epic/ }) })
      .getByRole("button", { name: "Epic actions ▾" })
      .click();
    const mergeInto = listTrigger(page, "Merge into another epic");
    await pick(mergeInto, "regional");
    await read("an epic's Merge into another epic", mergeInto);

    await page.goto(`/issues/${scene.documented}/spec`);
    const version = listTrigger(page, "Version");
    await pick(version, "regional");
    await read("the Spec tab's Version", version);
    expect(wrong, wrong.join("; ")).toEqual([]);
  }
);
