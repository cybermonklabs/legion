import { expect, type Page, test } from "@playwright/test";
import { tapListbox } from "./listbox-taps";
import { forceColours, windowOfThePage } from "./rows";

async function open(page: Page, width: number): Promise<void> {
  await page.setViewportSize({ width, height: 900 });
  await page.goto("/#listbox");
  await expect(page.getByRole("heading", { name: "Listbox" })).toBeVisible();
}

async function heights(page: Page) {
  const option = await page.getByRole("option", { name: "api" }).boundingBox();
  const action = await page.getByRole("button", { name: "Clear labels" }).boundingBox();
  const search = await page.getByRole("combobox", { name: "Search labels" }).boundingBox();
  return {
    action: Math.round(action?.height ?? 0),
    option: Math.round(option?.height ?? 0),
    search: Math.round(search?.height ?? 0),
  };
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

test("with a mouse the listbox's rows and its search box are 28 px", async ({ page }) => {
  await open(page, 390);
  expect(await pointer(page)).toEqual({ anyCoarse: false, coarse: false });
  expect(await heights(page)).toEqual({ action: 28, option: 28, search: 28 });
});

test("the words of a row, of Clear and of a note start in one column", async ({ page }) => {
  await open(page, 390);
  const row = await page.getByRole("option", { name: "api" }).boundingBox();
  const starts = [
    page.getByRole("option", { name: "api" }),
    page.getByRole("button", { name: "Clear labels" }),
    page.getByText("No label matches"),
  ].map((part) =>
    part.evaluate((element) => {
      const words = document.createRange();
      if (element.lastChild !== null) words.selectNodeContents(element.lastChild);
      return Math.round(words.getBoundingClientRect().left);
    })
  );
  const column = Math.round((row?.x ?? 0) + 32);
  expect(await Promise.all(starts)).toEqual([column, column, column]);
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

const chosenRow = (page: Page) =>
  page.getByRole("listbox", { name: "Search results" }).getByRole("option", { selected: true });

test("the line around the chosen row has 3:1 against the row in both themes", async ({ page }) => {
  await open(page, 390);
  const chosen = chosenRow(page);
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    const contrast = await chosen.evaluate((row) => {
      const context = Object.assign(document.createElement("canvas"), {
        height: 1,
        width: 1,
      }).getContext("2d");
      if (context === null) throw new Error("UNKNOWN: no canvas to read the colours from");
      const luminance = (colour: string) => {
        context.fillStyle = colour;
        context.fillRect(0, 0, 1, 1);
        const [red = 0, green = 0, blue = 0] = [...context.getImageData(0, 0, 1, 1).data]
          .slice(0, 3)
          .map((channel) => channel / 255)
          .map((value) => (value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4));
        return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
      };
      const { backgroundColor, boxShadow } = getComputedStyle(row);
      const line = boxShadow.split(/,(?![^(]*\))/).find((part) => part.includes("1px inset"));
      if (line === undefined) throw new Error(`no line of 1 px in ${boxShadow}`);
      const [dark = 0, light = 0] = [
        luminance(line.trim().replace(/ 0px 0px .*$/, "")),
        luminance(backgroundColor),
      ].sort((a, b) => a - b);
      return (light + 0.05) / (dark + 0.05);
    });
    expect(contrast, colorScheme).toBeGreaterThanOrEqual(3);
  }
});

test("the chosen row keeps a line around it in forced colours", async ({ page }) => {
  await open(page, 390);
  await forceColours(page);
  await expect(chosenRow(page)).toHaveCSS("outline-style", "solid");
  await expect(chosenRow(page)).toHaveCSS("outline-width", "1px");
});

test.describe("with a finger", () => {
  test.use({ hasTouch: true });

  test("a grouped list's rows are 36 px and take a press on 44 px, also at a heading and between two groups", async ({
    page,
  }) => {
    await open(page, 390);
    expect(await groupedRows(page)).toEqual(GROUPED.map((row) => ({ face: 36, reached: 3, row })));
    const roomOverGroups = await page
      .getByRole("listbox", { name: "Search results" })
      .evaluate((list) => {
        let foot = list.getBoundingClientRect().top;
        return [...list.children].map((group) => {
          const { bottom, top } = group.getBoundingClientRect();
          const room = Math.round(top - foot);
          foot = bottom;
          return room;
        });
      });
    expect(roomOverGroups).toEqual([0, 0]);
  });

  test("native caret, cancel and separate option and Clear taps at 390", async ({
    page,
    browserName,
  }) => {
    test.skip(browserName !== "chromium", "Chromium's native search cancel uses this input layout");
    await tapListbox(page, 390, false);
  });

  test("the listbox's rows and its search box are 36 px under an app's 44 px floor on every button and input", async ({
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
    expect(await heights(page)).toEqual({ action: 36, option: 36, search: 36 });
  });
});
