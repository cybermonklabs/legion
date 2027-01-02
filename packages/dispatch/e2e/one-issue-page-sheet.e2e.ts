/** @stack real each row reads a conversation tree the server seeded, through the Outline sheet of
 *  the one issue page below 1024 px */
import { createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";

const LINES = 40;

async function seedTree(title: string): Promise<string> {
  await createProject({ key: "SHEET", name: "The Outline sheet" });
  const { key } = await createIssue({ project: "SHEET", title });
  for (let line = 1; line <= LINES; line += 1) {
    await comment(key, `dispatch://${key}`, `Line ${line} of the log.`, false);
  }
  return key;
}

function row(page: Page, line: number): Locator {
  return page
    .getByTestId("tree-tab")
    .getByRole("treeitem")
    .filter({ hasText: new RegExp(`Line ${line} of the log\\.`) });
}

function outline(page: Page): Locator {
  return page.getByTestId("issue-tabs").getByRole("button", { name: "Outline" });
}

function sheet(page: Page): Locator {
  return page.getByRole("dialog", { name: "Contents" });
}

async function belowStickyRows(page: Page, target: Locator): Promise<number> {
  await nextFrames(page);
  return target.evaluate((element) => {
    const top = element.getBoundingClientRect().top;
    const tree = element.closest("[data-testid=tree-tab]");
    let lowest = 0;
    for (const each of document.querySelectorAll<HTMLElement>("body *")) {
      if (tree?.contains(each) || each.contains(element)) continue;
      const style = getComputedStyle(each);
      if (style.position !== "sticky" && style.position !== "fixed") continue;
      const box = each.getBoundingClientRect();
      if (box.height === 0 || box.width === 0 || box.top > 1 || box.bottom <= 0) continue;
      if (!each.checkVisibility({ visibilityProperty: true })) continue;
      lowest = Math.max(lowest, box.bottom);
    }
    return top - lowest;
  });
}

// SLOW(>=2s): forty posts seeded, a load at 390 px, and two picks in the Outline sheet.
test("a pick in the Outline sheet by pointer and by Enter leaves the focused row below every sticky row above it @phone", async ({
  page,
}) => {
  const key = await seedTree("Picks in the sheet");
  await page.setViewportSize({ height: 844, width: 390 });
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  const target = row(page, LINES - 3);
  const entry = sheet(page).getByRole("link", { name: `Line ${LINES - 3} of the log.` });

  await outline(page).click();
  await entry.click();
  await expect(sheet(page), "a pick by pointer left the sheet open").toHaveCount(0);
  await expect(target, "a pick by pointer did not focus its row").toBeFocused();
  await expect
    .poll(() => belowStickyRows(page, target), {
      message: "a pick by pointer put the focused row under a sticky row",
    })
    .toBeGreaterThanOrEqual(-1);

  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await page.keyboard.press("Home");
  await outline(page).click();
  await entry.focus();
  await expect(entry).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(sheet(page), "a pick by Enter left the sheet open").toHaveCount(0);
  await expect(target, "a pick by Enter did not focus its row").toBeFocused();
  await expect
    .poll(() => belowStickyRows(page, target), {
      message: "a pick by Enter put the focused row under a sticky row",
    })
    .toBeGreaterThanOrEqual(-1);
});

// SLOW(>=2s): forty posts seeded, a load at 568 by 320, the sheet opened and walked by Tab.
test("the Outline sheet's list makes no unnamed Tab stop @firefox", async ({ page }) => {
  const key = await seedTree("The sheet's stops");
  await page.setViewportSize({ height: 320, width: 568 });
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  await outline(page).click();
  const list = sheet(page).getByRole("navigation", { name: "Contents" });
  await expect(list.getByRole("link")).toHaveCount(LINES);
  await expectRunsPast(sheet(page).locator("div.overflow-y-auto").first(), "the sheet's list box", {
    axis: "y",
  });

  const stops = await walkTabStops(page, { bound: 300, from: "the focus" });
  expectNoUnnamedScrollStop({ "the Outline sheet at 568 by 320": stops });
});
