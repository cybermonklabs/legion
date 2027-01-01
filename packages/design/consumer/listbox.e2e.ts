import { expect, type Page, test } from "@playwright/test";
import { tapListbox } from "./listbox-taps";
import { windowOfThePage } from "./rows";

async function open(page: Page, width: number): Promise<void> {
  await page.setViewportSize({ width, height: 900 });
  await page.goto("/#listbox");
  await expect(page.getByRole("heading", { name: "Listbox" })).toBeVisible();
}

async function heights(page: Page) {
  const option = await page.getByRole("option", { name: "api" }).boundingBox();
  const action = await page.getByRole("button", { name: "Clear labels" }).boundingBox();
  return { action: Math.round(action?.height ?? 0), option: Math.round(option?.height ?? 0) };
}

async function groupedRows(page: Page) {
  await windowOfThePage(page, 390);
  return page
    .getByRole("listbox", { name: "Search results" })
    .getByRole("option")
    .evaluateAll((rows) =>
      rows.map((row) => {
        const box = row.getBoundingClientRect();
        const x = box.left + box.width / 2;
        const y = box.top + box.height / 2;
        const reached = [-21, 0, 21].filter((dy) =>
          row.contains(document.elementFromPoint(x, y + dy))
        );
        return {
          face: Math.round(box.height),
          reached: reached.length,
          row: row.firstChild?.textContent,
        };
      })
    );
}

const GROUPED = ["Open issue", "Close issue", "Core", "Operations"];

async function pointer(page: Page) {
  return page.evaluate(() => ({
    anyCoarse: matchMedia("(any-pointer: coarse)").matches,
    coarse: matchMedia("(pointer: coarse)").matches,
  }));
}

test("with a mouse the listbox's rows are 28 px", async ({ page }) => {
  await open(page, 390);
  expect(await pointer(page)).toEqual({ anyCoarse: false, coarse: false });
  expect(await heights(page)).toEqual({ action: 28, option: 28 });
});

test("with a mouse a grouped list's rows are 28 px, and the chosen one is the row that the press took", async ({
  page,
}) => {
  await open(page, 390);
  expect((await groupedRows(page)).map(({ face, row }) => [row, face])).toEqual(
    GROUPED.map((row) => [row, 28])
  );
  const results = page.getByRole("listbox", { name: "Search results" });
  await results.getByRole("option", { name: "Core" }).click();
  await expect(results.getByRole("option", { selected: true })).toHaveText([/^Core/]);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`in the ${colorScheme} theme a label and a key cap keep their outline on the chosen row and under the mouse`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme });
    await open(page, 390);
    const results = page.getByRole("listbox", { name: "Search results" });
    await results.getByRole("option", { name: "Core" }).hover();
    const rows = await results
      .getByRole("option", { name: /^(Open issue|Core)/ })
      .evaluateAll((all) =>
        all.map((row) => ({
          ground: getComputedStyle(row).backgroundColor,
          lines: [...row.querySelectorAll("span, kbd")].map(
            (part) => getComputedStyle(part).borderTopColor
          ),
        }))
      );
    expect(rows).toHaveLength(2);
    for (const { ground, lines } of rows) {
      expect(ground).not.toBe("rgba(0, 0, 0, 0)");
      expect(lines).toHaveLength(2);
      expect(lines).not.toContain(ground);
    }
  });
}

test.describe("with a finger", () => {
  test.use({ hasTouch: true });

  test("a grouped list's rows are 36 px and take a press on 44 px, also at a heading and between two groups", async ({
    page,
  }) => {
    await open(page, 390);
    expect(await groupedRows(page)).toEqual(GROUPED.map((row) => ({ face: 36, reached: 3, row })));
  });

  test("native caret, cancel and separate option and Clear taps at 390", async ({
    page,
    browserName,
  }) => {
    test.skip(browserName !== "chromium", "Chromium's native search cancel uses this input layout");
    await tapListbox(page, 390, false);
  });

  test("the listbox's rows are 36 px under an app's 44 px floor on every button", async ({
    page,
  }) => {
    await open(page, 390);
    expect(await pointer(page)).toEqual({ anyCoarse: true, coarse: true });
    const floor = await page.evaluate(() => {
      const probe = document.createElement("button");
      document.querySelector("[data-app-floor]")?.append(probe);
      const height = probe.getBoundingClientRect().height;
      probe.remove();
      return Math.round(height);
    });
    expect(floor, "the page's own 44 px floor on a plain button").toBe(44);
    expect(await heights(page)).toEqual({ action: 36, option: 36 });
  });
});
