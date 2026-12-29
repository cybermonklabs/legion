import { expect, type Locator, type Page, test } from "@playwright/test";
import { openPage, pointers, SCHEMES, type Scheme, seriousAxeFindings } from "./rows";

const PIXELS = 4;
const LINE = { small: 20, large: 28 } as const;
const OUTLINE = { small: "none", large: "2px solid, 2px outside" } as const;

const outline = (box: Locator) =>
  box.evaluate((node) => {
    const { outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
    return outlineStyle === "none"
      ? "none"
      : `${outlineWidth} ${outlineStyle}, ${outlineOffset} outside`;
  });

test.use({ deviceScaleFactor: PIXELS });

const open = (page: Page, width: number, scheme: Scheme = "light") =>
  openPage(page, { hash: "text-fields", heading: "Text fields", scheme, width });

const area = (page: Page, name: string) => page.getByRole("textbox", { name, exact: true });

async function firstLineInk(page: Page, words: Locator, line: number) {
  const box = await words.boundingBox();
  if (box === null) throw new Error("the words are not drawn");
  const png = await page.screenshot({
    clip: { ...box, height: line },
    scale: "device",
  });
  const ink = await page.evaluate(async (data) => {
    const image = new Image();
    image.src = `data:image/png;base64,${data}`;
    await image.decode();
    const canvas = document.createElement("canvas");
    canvas.width = image.width;
    canvas.height = image.height;
    const context = canvas.getContext("2d");
    if (context === null) throw new Error("no canvas to read the screenshot");
    context.drawImage(image, 0, 0);
    const { data: bytes } = context.getImageData(0, 0, image.width, image.height);
    const columns: number[] = [];
    const rows: number[] = [];
    for (let at = 0; at < bytes.length; at += 4) {
      if ((bytes[at] ?? 255) > 128) continue;
      columns.push((at / 4) % image.width);
      rows.push(Math.floor(at / 4 / image.width));
    }
    const ends = (places: number[]) =>
      places.reduce(
        ({ low, high }, place) => ({ low: Math.min(low, place), high: Math.max(high, place) }),
        { low: Number.POSITIVE_INFINITY, high: Number.NEGATIVE_INFINITY }
      );
    return { x: ends(columns), y: ends(rows) };
  }, png.toString("base64"));
  expect(ink.x.high - ink.x.low, "UNKNOWN: no words in the screenshot").toBeGreaterThan(line);
  return {
    left: box.x + ink.x.low / PIXELS,
    right: box.x + ink.x.high / PIXELS,
    top: box.y + ink.y.low / PIXELS,
    bottom: box.y + ink.y.high / PIXELS,
  };
}

const layout = (words: Locator) =>
  words.evaluate((node) => {
    const row = node.parentElement;
    if (row === null) throw new Error("the words have no row");
    return [row, ...row.children].map((part) => {
      const { x, y, width, height } = part.getBoundingClientRect();
      return { x, y, width, height };
    });
  });

const size = (words: Locator) =>
  words.evaluate((node: HTMLTextAreaElement) => ({
    height: node.getBoundingClientRect().height,
    hidden: node.scrollHeight - node.clientHeight,
    scrolled: node.scrollTop,
    scrollbar: node.offsetWidth - node.clientWidth,
  }));

const WHOLE = { hidden: 0, scrolled: 0, scrollbar: 0 };

async function editInPlace(page: Page): Promise<void> {
  for (const name of ["small", "large"] as const) {
    const words = page.getByTestId(`${name}-words`);
    const read = {
      height: await words.evaluate((node) => node.getBoundingClientRect().height),
      ink: await firstLineInk(page, words, LINE[name]),
      layout: await layout(words),
    };
    await page.getByRole("button", { name: `Edit the ${name} words` }).click();
    const box = area(page, `The ${name} words`);
    await expect(box).toBeFocused();
    const edited = await firstLineInk(page, words, LINE[name]);
    for (const side of ["left", "right", "top", "bottom"] as const) {
      expect(
        Math.abs(edited[side] - read.ink[side]),
        `${name} words, ${side}: ${read.ink[side]} read, ${edited[side]} edited`
      ).toBeLessThanOrEqual(0.5);
    }
    expect(await layout(words), `the row of the ${name} words`).toEqual(read.layout);
    expect(await size(box)).toEqual({ height: read.height, ...WHOLE });
    expect(await outline(box), `the outline of the ${name} words`).toBe(OUTLINE[name]);
  }
}

for (const width of [1440, 390]) {
  test(`words stay in place when their editing starts at ${width} px`, async ({ page }) => {
    await open(page, width);
    await editInPlace(page);
  });
}

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  async function openUnderTheFloor(page: Page): Promise<void> {
    await open(page, 390);
    expect((await pointers(page)).anyCoarse, "UNKNOWN: no coarse pointer").toBe(true);
    const floor = await page.evaluate(() => {
      const probe = document.createElement("textarea");
      probe.rows = 1;
      document.querySelector("[data-app-floor]")?.append(probe);
      const { fontSize, minHeight } = getComputedStyle(probe);
      probe.remove();
      return { fontSize, minHeight };
    });
    expect(floor, "the page's own floor on a plain text area").toEqual({
      fontSize: "16px",
      minHeight: "44px",
    });
  }

  test("words stay in place under an app's 44 px floor on every text area", async ({ page }) => {
    await openUnderTheFloor(page);
    await editInPlace(page);
  });

  test("a growing text area is 44 px high under an app's 44 px floor, and as high as its words from two lines", async ({
    page,
  }) => {
    await openUnderTheFloor(page);
    const report = area(page, "Notes on the report");
    expect(await size(report)).toMatchObject({ height: 44, hidden: 0 });
    await report.fill("Ship it\ntoday");
    const { height, hidden } = await size(report);
    expect(height).toBeCloseTo(18 + (2 * 16 * 1.25) / 0.875, 1);
    expect(hidden).toBe(0);
  });
});

test("a text area is as high as its words, set from outside, at a new width or typed", async ({
  page,
}) => {
  await open(page, 1440);
  const outside = area(page, "Words from outside");
  const plain = () =>
    page.getByTestId("plain-words").evaluate((node) => node.getBoundingClientRect().height);
  expect(await size(outside)).toEqual({ height: 20, ...WHOLE });
  await page.getByRole("button", { name: "Long words" }).click();
  const narrow = await size(outside);
  expect(narrow).toEqual({ height: await plain(), ...WHOLE });
  expect(narrow.height).toBeGreaterThanOrEqual(6 * 20);
  await page.getByRole("button", { name: "Change the width" }).click();
  const wide = await size(outside);
  expect(wide).toEqual({ height: await plain(), ...WHOLE });
  expect(wide.height).toBeLessThan(narrow.height);
  await page.getByRole("button", { name: "Change the width" }).click();
  expect(await size(outside)).toEqual(narrow);
  await page.getByRole("button", { name: "Short words" }).click();
  expect(await size(outside)).toEqual({ height: 20, ...WHOLE });

  const own = area(page, "Words of its own");
  await own.focus();
  await page.keyboard.press("End");
  await page.keyboard.press("Enter");
  expect(await size(own)).toEqual({ height: 40, ...WHOLE });
  await page.keyboard.type("today");
  expect(await size(own)).toEqual({ height: 40, ...WHOLE });
  await own.fill("");
  expect(await size(own), "an empty area is as high as its placeholder").toEqual({
    height: 40,
    ...WHOLE,
  });
});

test("forced colours draw the outline that a container replaces", async ({ page }) => {
  await page.emulateMedia({ forcedColors: "active" });
  await open(page, 1440);
  expect(
    await page.evaluate(() => matchMedia("(forced-colors: active)").matches),
    "UNKNOWN: no forced colours"
  ).toBe(true);
  await page.getByRole("button", { name: "Edit the small words" }).click();
  await expect(area(page, "The small words")).toBeFocused();
  expect(await outline(area(page, "The small words"))).toBe("2px solid, 2px outside");
});

test("a hidden label names its field and takes no room", async ({ page }) => {
  await open(page, 1440);
  const field = page.getByTestId("hidden-label");
  const input = field.getByRole("searchbox", { name: "Search the reports", exact: true });
  const [frame, box] = [await field.boundingBox(), await input.boundingBox()];
  expect(box).toEqual(frame);
  const label = await field.locator("label").boundingBox();
  expect(label).toMatchObject({ width: 1, height: 1 });
});

for (const scheme of SCHEMES) {
  test(`no serious or critical axe finding on text fields in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    for (const name of ["small", "large"]) {
      await page.getByRole("button", { name: `Edit the ${name} words` }).click();
      await expect(area(page, `The ${name} words`)).toBeFocused();
      expect(await seriousAxeFindings(page)).toEqual([]);
    }
  });
}
