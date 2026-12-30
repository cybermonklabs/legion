import { expect, type Page, test } from "@playwright/test";
import {
  openPage,
  pointers,
  SCHEMES,
  seriousAxeFindings,
  setRootFont,
  TARGET_AT_ROOT_FONT,
  targetHeight,
} from "./rows";

const LONG = "Service on the shared build cluster";

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "sort-buttons", heading: "Sort buttons", scheme, width });

const headings = (page: Page) => page.locator("th button:not([aria-label])");

for (const scheme of SCHEMES) {
  test(`the sort buttons page has no serious or critical axe finding in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    await headings(page).first().click();
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

test("a sort button pressed by keyboard turns its arrow and keeps the focus", async ({ page }) => {
  await open(page, 1440);
  const heading = headings(page).first();
  await heading.focus();
  for (const words of ["#▲", "#▼", "#"]) {
    await page.keyboard.press("Enter");
    await expect(heading).toHaveText(words);
    await expect(heading).toBeFocused();
  }
});

test("a long heading is cut before its arrow, and a wrapped one shows every word", async ({
  page,
}) => {
  await open(page, 1440);
  const cut = (name: string) =>
    headings(page)
      .filter({ hasText: name })
      .evaluate((button) => {
        const [words, arrow] = [...button.children];
        if (words === undefined || arrow === undefined) throw new Error("no arrow is drawn");
        return {
          arrowInside:
            arrow.getBoundingClientRect().width > 0 &&
            arrow.getBoundingClientRect().right <= button.getBoundingClientRect().right + 0.5,
          words: words.scrollWidth > words.clientWidth,
        };
      });
  for (const [name, words] of [
    [LONG, true],
    ["Newest event", false],
  ] as const) {
    await headings(page).filter({ hasText: name }).click();
    expect(await cut(name), name).toEqual({ arrowInside: true, words });
  }
});

test("the words of a heading at the end of a column end at its edge, however wide it is", async ({
  page,
}) => {
  await open(page, 1440);
  const edge = await page.getByRole("button", { name: "Runs" }).evaluate((button) => {
    const words = document.createRange();
    words.selectNodeContents(button);
    const box = button.getBoundingClientRect();
    return {
      gap: Math.round(box.right - words.getBoundingClientRect().right),
      room: words.getBoundingClientRect().width < box.width / 2,
    };
  });
  expect(edge).toEqual({ gap: 0, room: true });
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const [font, target] of TARGET_AT_ROOT_FONT) {
    test(`with a root font of ${font} px a heading is pressed ${target} px high`, async ({
      page,
    }) => {
      await open(page, 1440);
      const { anyCoarse } = await pointers(page);
      expect(anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      await setRootFont(page, font);
      expect(await targetHeight(headings(page).first())).toBe(target);
    });
  }

  for (const width of [1440, 390]) {
    test(`at ${width} px a heading is pressed 44 px high and leaves the control beside it alone`, async ({
      page,
    }) => {
      await open(page, width);
      const { anyCoarse } = await pointers(page);
      expect(anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      const targets = await headings(page).evaluateAll((buttons) =>
        buttons.map((button) => {
          button.scrollIntoView({ block: "center", inline: "center" });
          const beside = button.nextElementSibling;
          if (beside === null) throw new Error("no control stands beside the heading");
          const box = button.getBoundingClientRect();
          const area = getComputedStyle(button, "::before");
          const next = beside.getBoundingClientRect();
          return {
            besideKept: beside.contains(
              document.elementFromPoint(next.left + 1, next.top + next.height / 2)
            ),
            tall: Number.parseFloat(area.height) >= 44,
            wider: Number.parseFloat(area.width) > box.width + 0.5,
          };
        })
      );
      expect(targets).toEqual(
        Array.from({ length: 4 }, () => ({ besideKept: true, tall: true, wider: false }))
      );
    });
  }
});
