import { expect, type Page, test } from "@playwright/test";
import { expectedRoles, openPage, pointers, SCHEMES, seriousAxeFindings } from "./rows";

const LIMIT = 360;

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "growing", heading: "Growing text areas", scheme, width });

const notes = (page: Page) => page.getByRole("textbox", { exact: true, name: "Notes" });

const drawn = (page: Page, field = notes(page)) =>
  field.evaluate((node) => ({
    height: node.getBoundingClientRect().height,
    scrolls: node.scrollHeight > node.clientHeight,
  }));

const edges = (page: Page) =>
  notes(page).evaluate((node) => {
    const { borderTopColor, outlineColor, outlineOffset, outlineStyle, outlineWidth } =
      getComputedStyle(node);
    return {
      border: borderTopColor,
      outline:
        outlineStyle === "none"
          ? "none"
          : `${outlineWidth} ${outlineStyle} ${outlineColor}, ${outlineOffset} outside`,
    };
  });

for (const scheme of SCHEMES) {
  test(`the growing text area page has no serious or critical axe finding in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

test("a growing text area shows the shared focus outline, and a refused one keeps the danger border under it", async ({
  page,
}) => {
  await open(page, 1440);
  const roles = await expectedRoles(page, "light");
  const outline = `2px solid ${roles["focus"]}, 2px outside`;
  expect(await edges(page)).toEqual({ border: roles["border-strong"], outline: "none" });
  await notes(page).focus();
  expect(await edges(page)).toEqual({ border: roles["focus"], outline });
  await page.getByRole("button", { name: "Refuse the notes" }).click();
  expect(await edges(page)).toEqual({ border: roles["danger"], outline: "none" });
  await notes(page).focus();
  expect(await edges(page)).toEqual({ border: roles["danger"], outline });
});

test("inside a palette scope a growing text area takes that palette's face and placeholder", async ({
  page,
}) => {
  await open(page, 1440);
  const roles = await expectedRoles(page, "light");
  const face = (name: string) =>
    page.getByRole("textbox", { exact: true, name }).evaluate((node) => ({
      background: getComputedStyle(node).backgroundColor,
      placeholder: getComputedStyle(node, "::placeholder").color,
    }));
  expect(await face("Notes in a palette of their own")).toEqual({
    background: roles["attention-tint"],
    placeholder: roles["attention-text"],
  });
  const plain = await notes(page).evaluate((node) => {
    const probe = document.createElement("textarea");
    probe.placeholder = "What changed";
    node.after(probe);
    const { color } = getComputedStyle(probe, "::placeholder");
    probe.remove();
    return color;
  });
  expect(await face("Notes")).toEqual({
    background: roles["surface-recessed"],
    placeholder: plain,
  });
});

test("a growing text area grows line by line as a person types, up to 40% of the window, and then scrolls", async ({
  page,
}) => {
  await open(page, 1440);
  await notes(page).focus();
  expect(await drawn(page)).toEqual({ height: 44, scrolls: false });
  await page.keyboard.type("one");
  const one = await drawn(page);
  for (let more = 1; more <= 3; more += 1) {
    await page.keyboard.press("Enter");
    expect(await drawn(page)).toEqual({ height: 18 + 20 * (more + 1), scrolls: false });
  }
  expect(one).toEqual({ height: 44, scrolls: false });
  await notes(page).fill("word\n".repeat(40));
  expect(await drawn(page)).toEqual({ height: LIMIT, scrolls: true });
});

test("a growing text area in a place with little room stops at the lower limit of that place", async ({
  page,
}) => {
  await open(page, 1440);
  const field = page.getByRole("textbox", {
    exact: true,
    name: "Notes where there is little room",
  });
  expect(await drawn(page, field)).toEqual({ height: 44, scrolls: false });
  await field.fill("word\n".repeat(40));
  expect(await drawn(page, field)).toEqual({ height: 96, scrolls: true });
});

test("a growing text area starts at the height that its place sets, and grows from there", async ({
  page,
}) => {
  await open(page, 1440);
  const field = page.getByRole("textbox", { name: "Notes that start taller" });
  expect(await drawn(page, field)).toEqual({ height: 96, scrolls: false });
  await field.fill("1\n2\n3\n4\n5");
  expect(await drawn(page, field)).toEqual({ height: 18 + 20 * 5, scrolls: false });
});

test("a growing text area that starts at a number of lines holds just as many, whatever its frame", async ({
  page,
}) => {
  await open(page, 1440);
  const three = page.getByRole("textbox", { name: "Notes that start at three lines" });
  const start = (await drawn(page, three)).height;
  await three.fill("1\n2\n3");
  expect(await drawn(page, three)).toEqual({ height: start, scrolls: false });
  await three.fill("1\n2\n3\n4");
  expect(await drawn(page, three)).toEqual({ height: start + 20, scrolls: false });

  const inLine = page.getByRole("textbox", { name: "Notes in a line of its own look" });
  await inLine.evaluate((node) =>
    node.parentElement?.style.setProperty("--growing-start-lines", "2")
  );
  const two = (await drawn(page, inLine)).height;
  await inLine.fill("1\n2");
  expect(await drawn(page, inLine)).toEqual({ height: two, scrolls: false });
  await inLine.fill("1\n2\n3");
  expect((await drawn(page, inLine)).height).toBeGreaterThan(two);
});

test("in a window with little room a growing text area starts no taller than its limit", async ({
  page,
}) => {
  await open(page, 1440);
  const field = page.getByRole("textbox", { name: "Notes that start taller" });
  expect(await drawn(page, field)).toEqual({ height: 96, scrolls: false });
  await page.setViewportSize({ height: 200, width: 1440 });
  expect(await drawn(page, field)).toEqual({ height: 80, scrolls: false });
  await field.fill("word\n".repeat(40));
  expect(await drawn(page, field)).toEqual({ height: 80, scrolls: true });
});

test("a growing text area whose container shows the focus draws no edge, face or outline, and takes the container's type", async ({
  page,
}) => {
  await open(page, 1440);
  const field = page.getByRole("textbox", { name: "Notes in a line of its own look" });
  await field.focus();
  const look = await field.evaluate((node) => {
    const own = getComputedStyle(node);
    const around = getComputedStyle(node.parentElement ?? node);
    return {
      background: own.backgroundColor,
      border: own.borderTopWidth,
      line: [own.fontSize === around.fontSize, own.lineHeight === around.lineHeight],
      outline: own.outlineStyle,
    };
  });
  expect(look).toEqual({
    background: "rgba(0, 0, 0, 0)",
    border: "0px",
    line: [true, true],
    outline: "none",
  });
  const one = (await drawn(page, field)).height;
  await field.fill("1\n2\n3");
  expect((await drawn(page, field)).height).toBe(one + 2 * (one - 2));
});

test("a growing text area is exactly as high as its lines where its place takes the pad away, and in forced colours its outline stands where its place sets it", async ({
  page,
}) => {
  await open(page, 1440);
  const flush = page.getByRole("textbox", { name: "Notes as high as their lines" });
  const line = await flush.evaluate((node) => Number.parseFloat(getComputedStyle(node).lineHeight));
  expect.soft(await drawn(page, flush)).toEqual({ height: line, scrolls: false });
  await flush.fill("1\n2\n3");
  expect.soft(await drawn(page, flush)).toEqual({ height: 3 * line, scrolls: false });

  await page.emulateMedia({ forcedColors: "active" });
  expect(
    await page.evaluate(() => matchMedia("(forced-colors: active)").matches),
    "UNKNOWN: (forced-colors: active) does not match"
  ).toBe(true);
  const outline = async (name: string) => {
    const field = page.getByRole("textbox", { name });
    await field.focus();
    return field.evaluate((node) => {
      const { outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
      return `${outlineWidth} ${outlineStyle}, ${outlineOffset} outside`;
    });
  };
  expect.soft(await outline("Notes as high as their lines")).toBe("2px solid, -1px outside");
  expect.soft(await outline("Notes in a line of its own look")).toBe("2px solid, 2px outside");
});

test("a growing text area opens at the height of its draft, grows for text that the page sets, and shrinks when a paste takes lines away or the text is deleted", async ({
  page,
}) => {
  await open(page, 1440);
  const draft = page.getByRole("textbox", { name: "Notes that open with a draft" });
  await expect(draft).toHaveValue("Line 1\nLine 2\nLine 3");
  expect(await drawn(page, draft)).toEqual({ height: 78, scrolls: false });

  const setThreeLines = async () => {
    await page.getByRole("button", { name: "Set three lines" }).click();
    await expect(notes(page)).toHaveValue("Line 1\nLine 2\nLine 3");
    expect(await drawn(page)).toEqual({ height: 78, scrolls: false });
  };
  await setThreeLines();
  await notes(page).press("ControlOrMeta+End");
  await page.keyboard.press("Shift+Home");
  await page.keyboard.press("ControlOrMeta+x");
  await expect(notes(page)).toHaveValue("Line 1\nLine 2\n");
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("ControlOrMeta+v");
  await expect(notes(page)).toHaveValue("Line 3");
  expect(await drawn(page)).toEqual({ height: 44, scrolls: false });

  await setThreeLines();
  await notes(page).press("ControlOrMeta+a");
  await page.keyboard.press("Delete");
  await expect(notes(page)).toHaveValue("");
  expect(await drawn(page)).toEqual({ height: 44, scrolls: false });
});

test("a growing text area fits its text again when the page's font arrives", async ({ page }) => {
  const held = Promise.withResolvers<void>();
  await page.route(/\.woff2(\?|$)/, async (route) => {
    await held.promise;
    await route.continue();
  });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/#growing", { waitUntil: "commit" });
  await expect(page.getByRole("heading", { name: "Growing text areas" })).toBeVisible();
  await notes(page).fill("00000 ".repeat(150));
  const before = await drawn(page);
  held.resolve();
  await page.evaluate(() => document.fonts.ready);
  const fitted = await notes(page).evaluate((node) => {
    const fresh = node.cloneNode() as HTMLTextAreaElement;
    fresh.value = (node as HTMLTextAreaElement).value;
    node.after(fresh);
    const { height } = fresh.getBoundingClientRect();
    fresh.remove();
    return height;
  });
  expect(fitted, "UNKNOWN: the font does not change where the lines break").not.toBe(before.height);
  expect(await drawn(page)).toEqual({ height: fitted, scrolls: false });
});

test("the page does not move while a growing text area at its end grows", async ({ page }) => {
  await open(page, 1440);
  await page.getByRole("button", { name: "Set eight lines" }).click();
  await notes(page).focus();
  await page.keyboard.press("ControlOrMeta+End");
  await expect.poll(() => drawn(page)).toEqual({ height: 18 + 20 * 8, scrolls: false });
  const before = await page.evaluate(() => {
    window.scrollTo(0, document.documentElement.scrollHeight);
    return { end: scrollY + innerHeight - document.documentElement.scrollHeight, y: scrollY };
  });
  expect(before.y, "UNKNOWN: the page is too short to scroll").toBeGreaterThan(100);
  expect(Math.abs(before.end), "UNKNOWN: the page is not at its end").toBeLessThan(1);
  await page.evaluate(() => {
    const seen = new Set([scrollY]);
    addEventListener("scroll", () => seen.add(scrollY));
    Object.assign(window, { seenScroll: seen });
  });
  await notes(page).press("Enter");
  await expect.poll(() => drawn(page)).toEqual({ height: 18 + 20 * 9, scrolls: false });
  const places = await page.evaluate(
    () =>
      new Promise<number[]>((resolve) => {
        const { seenScroll } = window as unknown as { seenScroll: Set<number> };
        requestAnimationFrame(() => requestAnimationFrame(() => resolve([...seenScroll, scrollY])));
      })
  );
  expect([...new Set(places)]).toEqual([before.y]);
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  test("an empty growing text area is 44 px high, with 16 px text on a phone so that iOS does not zoom in", async ({
    page,
  }) => {
    await open(page, 1440);
    const { anyCoarse } = await pointers(page);
    expect(anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    expect((await drawn(page)).height).toBe(44);
    await page.setViewportSize({ height: 900, width: 390 });
    expect((await drawn(page)).height).toBe(44);
    await expect(notes(page)).toHaveCSS("font-size", "16px");
  });

  test("a growing text area keeps 44 px in a window so low that its limit is less", async ({
    page,
  }) => {
    await open(page, 1440);
    await page.setViewportSize({ height: 100, width: 1440 });
    expect(await drawn(page)).toEqual({ height: 44, scrolls: false });
    await notes(page).fill("word\n".repeat(40));
    expect(await drawn(page)).toEqual({ height: 44, scrolls: true });
  });
});
