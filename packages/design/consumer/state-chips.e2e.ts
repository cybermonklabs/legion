import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectPressAreas } from "./press-areas";
import { expectedRoles, openPage, pointers, SCHEMES, seriousAxeFindings } from "./rows";
import { themeColours } from "./theme-colours";

const SETS = ["theme", "palette"] as const;
type ChipSet = (typeof SETS)[number];

const COLOURS = {
  theme: {
    chosen: "primary",
    danger: "danger",
    edge: "border-strong",
    face: "surface",
    fill: "surface-hover",
    muted: "text-muted",
    onChosen: "on-primary",
    success: "success",
  },
  palette: {
    chosen: "page-ink",
    danger: "page-failed",
    edge: "page-hair",
    face: "page-paper",
    fill: "page-mark",
    muted: "page-muted",
    onChosen: "page-paper",
    success: "page-passed",
  },
} as const;

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "state-chips", heading: "State chips", scheme, width });

const chips = (page: Page, set: ChipSet, row: "choices" | "narrow" | "states") =>
  page.locator(`[data-set="${set}"] [data-row="${row}"]`).getByRole("button");

const looks = (row: Locator) =>
  row.evaluateAll((faces) =>
    faces.map((face) => {
      const { backgroundColor, borderTopColor, borderTopStyle, color } = getComputedStyle(face);
      return [face.textContent, borderTopStyle, borderTopColor, backgroundColor, color];
    })
  );

const NO_LINE = "rgba(0, 0, 0, 0)";

for (const scheme of SCHEMES) {
  for (const set of SETS) {
    test(`state chips draw their states and choices in the colours of the ${set} in ${scheme}`, async ({
      page,
    }) => {
      await open(page, 1440, scheme);
      const { chosen, danger, edge, face, fill, muted, onChosen, success } = await themeColours(
        page,
        COLOURS[set]
      );
      expect(
        new Set([chosen, danger, edge, face, fill, muted, success]).size,
        "UNKNOWN: colours alike"
      ).toBe(7);
      expect(await looks(chips(page, set, "states"))).toEqual([
        ["3 unread replies", "solid", NO_LINE, fill, muted],
        ["Draft", "dashed", edge, face, muted],
        ["Approved v2", "solid", success, face, success],
        ["Changes requested", "solid", danger, face, danger],
        ["Held", "solid", NO_LINE, fill, muted],
      ]);
      expect(await looks(chips(page, set, "choices"))).toEqual([
        ["All 1", "solid", edge, face, muted],
        ["Failing 2", "solid", chosen, chosen, onChosen],
        ["Passing 3", "solid", edge, face, muted],
      ]);
    });
  }

  test(`the state chips page has no serious or critical axe finding in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

for (const [width, height] of [
  [390, 36],
  [1440, 28],
] as const) {
  test(`at ${width} px a state chip is ${height} px high, cuts a long name inside its column, and one that wraps shows it whole`, async ({
    page,
  }) => {
    await open(page, width);
    const heights = await chips(page, "theme", "states").evaluateAll((faces) =>
      faces.map((face) => face.getBoundingClientRect().height)
    );
    expect(heights).toEqual(Array.from({ length: 5 }, () => height));
    const [wrapped, cut] = await chips(page, "theme", "narrow").evaluateAll((faces) =>
      faces.map((face) => {
        const column = face.parentElement as HTMLElement;
        const range = document.createRange();
        range.selectNodeContents(face);
        const words = range.getBoundingClientRect();
        const box = face.getBoundingClientRect();
        return {
          height: box.height,
          inColumn: box.right <= column.getBoundingClientRect().right + 0.5,
          wordsInside: words.right <= box.right && words.bottom <= box.bottom,
        };
      })
    );
    expect(cut).toMatchObject({ height, inColumn: true });
    expect(wrapped).toMatchObject({ inColumn: true, wordsInside: true });
    expect(wrapped?.height).toBeGreaterThan(height);
  });
}

test("a chip whose words are cut tells all of them on hover, and one with a title of its own tells that", async ({
  page,
}) => {
  await open(page, 1440);
  const told = await chips(page, "theme", "narrow").evaluateAll((faces) =>
    faces.map((face) => {
      const words = face.querySelector("span") as HTMLElement;
      return {
        cut: words.scrollWidth > words.clientWidth,
        own: face.getAttribute("title"),
        whole: words.getAttribute("title"),
      };
    })
  );
  const name = "Nightly release pipeline on the shared build cluster";
  expect(told).toEqual([
    { cut: false, own: null, whole: null },
    { cut: true, own: `Remove ${name}`, whole: null },
    { cut: true, own: null, whole: `Parent ${name}` },
  ]);
});

test("a state chip shows the shared focus ring and takes Enter and Space", async ({ page }) => {
  await open(page, 1440);
  const draft = chips(page, "theme", "states").filter({ hasText: "Draft" });
  await draft.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("status")).toHaveText("Pressed: Draft");
  const { focus } = await expectedRoles(page, "light");
  const ring = await draft.evaluate((face) => {
    const style = getComputedStyle(face);
    return `${style.outlineWidth} ${style.outlineStyle} ${style.outlineColor} ${style.outlineOffset}`;
  });
  expect(ring).toBe(`2px solid ${focus} 2px`);
  const all = chips(page, "theme", "choices").filter({ hasText: "All" });
  await all.focus();
  await page.keyboard.press("Space");
  await expect(all).toHaveAttribute("aria-pressed", "true");
  await expect(chips(page, "theme", "choices").filter({ hasText: "Failing" })).toHaveAttribute(
    "aria-pressed",
    "false"
  );
});

test("under forced colours the chosen chip has a thicker edge than the others", async ({
  browserName,
  page,
}) => {
  test.skip(browserName !== "chromium", "only Chromium emulates forced colours");
  await open(page, 1440);
  await page.emulateMedia({ forcedColors: "active" });
  const edges = await chips(page, "theme", "choices").evaluateAll((faces) =>
    faces.map((face) => getComputedStyle(face).borderTopWidth)
  );
  expect(edges).toEqual(["1px", "3px", "1px"]);
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [390, 1440]) {
    test(`state chips keep press areas of 44 px of their own at ${width} px`, async ({ page }) => {
      await open(page, width);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      for (const set of SETS) {
        await expectPressAreas(chips(page, set, "states"), 5);
        await expectPressAreas(chips(page, set, "choices"), 3);
        await expectPressAreas(chips(page, set, "narrow"), 3);
      }
    });
  }
});
