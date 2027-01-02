import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectedRoles, forceColours, openPage, SCHEMES, seriousAxeFindings } from "./rows";

const open = (page: Page, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "choice-marks", heading: "Choice marks", scheme, width: 1440 });

const marks = (page: Page, group: string) =>
  page.getByRole("group", { exact: true, name: group }).locator("input");

const paint = (mark: Locator) =>
  mark.evaluate((node) => {
    const own = getComputedStyle(node);
    return {
      edge: own.borderColor,
      face: own.backgroundColor,
      sign: getComputedStyle(node, "::before").backgroundColor,
    };
  });

for (const scheme of SCHEMES) {
  test(`a chosen mark is painted as a chosen radio or checkbox in ${scheme}`, async ({ page }) => {
    await open(page, scheme);
    const roles = await expectedRoles(page, scheme);
    const radio = marks(page, "One answer");
    const checkbox = marks(page, "Several answers");
    await radio.nth(1).check();
    await checkbox.nth(1).check();
    expect(await paint(radio.nth(1))).toEqual({
      edge: roles["primary"],
      face: roles["bg"],
      sign: roles["primary"],
    });
    expect(await paint(checkbox.nth(1))).toEqual({
      edge: roles["primary"],
      face: roles["primary"],
      sign: roles["on-primary"],
    });
    expect((await paint(radio.nth(0))).edge).toBe(roles["border-choice"]);
    expect((await paint(radio.nth(0))).sign).toBe("rgba(0, 0, 0, 0)");
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

test("a mark stands beside the middle of its label's first line", async ({ page }) => {
  await open(page);
  for (const [group, size] of [
    ["One answer", 16],
    ["Several answers", 16],
    ["One answer, small", 12],
    ["Several answers, small", 12],
  ] as const) {
    const label = page.getByRole("group", { exact: true, name: group }).locator("label").first();
    const [mark, words] = await Promise.all(
      [label.locator("input"), label.locator("strong")].map((part) =>
        part.evaluate((node) => {
          const { height, top, width } = node.getBoundingClientRect();
          return { height, middle: top + height / 2, width };
        })
      )
    );
    expect({ height: mark?.height, width: mark?.width }, group).toEqual({
      height: size,
      width: size,
    });
    expect(Math.abs((mark?.middle ?? 0) - (words?.middle ?? 99)), group).toBeLessThanOrEqual(1);
  }
});

test("a switch whose words wrap stands beside the middle of their first line", async ({ page }) => {
  await openPage(page, { hash: "controls", heading: "Controls", scheme: "light", width: 390 });
  const label = page
    .getByRole("region", { exact: true, name: "Long choices" })
    .locator("label")
    .filter({ has: page.getByRole("switch") });
  const read = await label.evaluate((node) => {
    const face = node.querySelector("button")?.getBoundingClientRect();
    const words = document.createRange();
    words.selectNodeContents(node.lastChild ?? node);
    const lines = [...words.getClientRects()];
    const first = lines[0];
    return {
      apart: Math.abs(
        (face?.top ?? 0) + (face?.height ?? 0) / 2 - ((first?.top ?? 99) + (first?.height ?? 0) / 2)
      ),
      lines: new Set(lines.map((line) => Math.round(line.top))).size,
    };
  });
  expect(read.lines).toBeGreaterThan(1);
  expect(read.apart).toBeLessThanOrEqual(1);
});

test("the mark shows the shared focus outline, and the arrow keys move the choice", async ({
  page,
}) => {
  await open(page);
  const radio = marks(page, "One answer");
  await radio.nth(0).focus();
  await expect(radio.nth(0)).toHaveCSS(
    "outline-color",
    String((await expectedRoles(page, "light"))["focus"])
  );
  await page.keyboard.press("ArrowDown");
  await expect(radio.nth(1)).toBeFocused();
  await expect(radio.nth(1)).toBeChecked();
});

test("paper keeps the colours of a chosen mark, radio, checkbox and switch, and of no empty one", async ({
  page,
}) => {
  await open(page);
  for (const group of ["One answer", "Several answers"]) {
    await expect(marks(page, group).nth(0), group).toHaveCSS("print-color-adjust", "exact");
    await expect(marks(page, group).nth(1), group).toHaveCSS("print-color-adjust", "economy");
  }
  const radio = (checked: boolean) => page.getByRole("radio", { checked, name: "Light" });
  await expect(radio(false)).toHaveCSS("print-color-adjust", "economy");
  await radio(false).click();
  await expect(radio(true).locator("span")).toHaveCSS("print-color-adjust", "exact");
  await openPage(page, { hash: "controls", heading: "Controls", scheme: "light", width: 1440 });
  const choices = page.locator('[data-row="choices"]');
  for (const [role, sign] of [
    ["checkbox", "svg"],
    ["switch", "span"],
  ] as const) {
    const control = choices.getByRole(role).first();
    await expect(control, role).toHaveCSS("print-color-adjust", "economy");
    await control.click();
    await expect(control.locator(sign), role).toHaveCSS("print-color-adjust", "exact");
  }
});

test("under forced colours the browser draws the mark", async ({ browserName, page }) => {
  test.skip(
    browserName !== "chromium",
    "WebKit reports forced colours to the page and paints the author's colours"
  );
  await open(page);
  const mark = marks(page, "Several answers").first();
  await expect(mark).toHaveCSS("appearance", "none");
  await forceColours(page);
  await expect(mark).toHaveCSS("appearance", "auto");
});
