import { expect, type Locator, type Page, test } from "@playwright/test";
import { openPage, SCHEMES, type Scheme, seriousAxeFindings } from "./rows";

const open = (page: Page, width: number, scheme: Scheme = "light") =>
  openPage(page, { hash: "copy", heading: "Copy buttons", scheme, width });

async function box(locator: Locator) {
  const rect = await locator.boundingBox();
  if (rect === null) throw new Error(`No visible box for ${locator}`);
  return { ...rect, right: rect.x + rect.width, bottom: rect.y + rect.height };
}

test("a copy button with words copies by keyboard and says Copied under itself", async ({
  browserName,
  page,
}) => {
  await page.addInitScript(() => {
    const clipboard = navigator.clipboard;
    const write = clipboard.writeText.bind(clipboard);
    clipboard.writeText = async (text) => {
      await write(text);
      document.documentElement.setAttribute("data-copied-text", text);
    };
  });
  if (browserName === "chromium") {
    await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  }
  await open(page, 390);
  const button = page.getByRole("button", { exact: true, name: "Copy session ID planner-0001" });
  await expect(button).toHaveText("Session ID");
  const before = await box(button);
  await button.focus();
  await page.keyboard.press("Enter");
  const said = page.getByRole("status").filter({ hasText: "Copied" });
  await expect(said).toBeVisible();
  await expect(button).toBeFocused();
  await expect(page.locator("html")).toHaveAttribute("data-copied-text", "planner-0001");
  expect(await box(button)).toEqual(before);
  expect((await box(said)).y).toBeGreaterThanOrEqual(before.bottom);
});

for (const [width, line] of [
  [390, 36],
  [1440, 28],
] as const) {
  test(`at ${width} px a copy button is ${line} px high and breaks a long word inside its line`, async ({
    page,
  }) => {
    await open(page, width);
    const short = page.getByRole("button", { exact: true, name: "Copy session ID planner-0001" });
    expect((await box(short)).height).toBe(line);
    const narrow = page.getByTestId("narrow");
    const long = narrow.getByRole("button");
    const [frame, face] = [await box(narrow), await box(long)];
    expect(face.right).toBeLessThanOrEqual(frame.right);
    expect(face.height).toBeGreaterThan(line);
    expect(await long.evaluate((node) => node.scrollWidth - node.clientWidth)).toBe(0);
  });
}

test("the words of a copy button can be selected with the pointer", async ({
  browserName,
  page,
}) => {
  if (browserName === "chromium") {
    await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  }
  await open(page, 1440);
  const words = page.getByTestId("narrow").getByRole("button").locator("span");
  expect(await words.evaluate((node) => getComputedStyle(node).userSelect)).toBe("text");
  if (browserName === "webkit") return;
  const line = await box(words);
  await page.mouse.move(line.x + 2, line.y + 8);
  await page.mouse.down();
  await page.mouse.move(line.x + 120, line.y + 8, { steps: 8 });
  await page.mouse.up();
  await expect(page.getByRole("status").filter({ hasText: "Copied" })).toBeVisible();
  const selected = await page.evaluate(() => getSelection()?.toString() ?? "");
  expect(selected.length).toBeGreaterThan(3);
  expect(await words.textContent()).toContain(selected);
});

for (const scheme of SCHEMES) {
  test(`no serious or critical axe finding on copy buttons in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    await expect(page.getByRole("button", { name: "Copy reference CORE-42" })).toBeVisible();
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}
