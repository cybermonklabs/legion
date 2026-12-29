import { expect, type Locator, type Page, test } from "@playwright/test";
import { openPage, SCHEMES, type Scheme, seriousAxeFindings } from "./rows";

const open = (page: Page, width: number, scheme: Scheme = "light") =>
  openPage(page, { hash: "copy", heading: "Copy buttons", scheme, width });

async function box(locator: Locator) {
  const rect = await locator.boundingBox();
  if (rect === null) throw new Error(`No visible box for ${locator}`);
  return { ...rect, right: rect.x + rect.width, bottom: rect.y + rect.height };
}

const sessionId = (page: Page) =>
  page.getByRole("button", { exact: true, name: "Copy session ID planner-0001" });

async function recordCopies(page: Page, browserName: string) {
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
}

test("a copy button with words copies by keyboard and says Copied under itself", async ({
  browserName,
  page,
}) => {
  await recordCopies(page, browserName);
  await open(page, 390);
  const button = sessionId(page);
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

test("a press on Copied reaches the button under it", async ({ browserName, page }) => {
  await recordCopies(page, browserName);
  await open(page, 1440);
  await sessionId(page).click();
  const said = page.getByRole("status").filter({ hasText: "Copied" });
  await expect(said).toBeVisible();
  const under = page.getByTestId("narrow").getByRole("button");
  const [note, next] = [await box(said), await box(under)];
  expect(note.bottom, "Copied does not stand over the button under it").toBeGreaterThan(next.y + 2);
  await page.mouse.click(note.x + note.width / 2, note.bottom - 2);
  await expect(page.locator("html")).toHaveAttribute(
    "data-copied-text",
    (await under.textContent()) ?? ""
  );
});

test("Copy failed stands in the line with the text to select and covers no control", async ({
  page,
}) => {
  await page.addInitScript(() => {
    navigator.clipboard.writeText = () => Promise.reject(new Error("refused"));
    document.execCommand = () => false;
  });
  await open(page, 1440);
  await sessionId(page).click();
  const said = page.getByRole("status").filter({ hasText: "Copy failed" });
  await expect(said).toBeVisible();
  const text = page.getByText("planner-0001", { exact: true });
  const next = await box(page.getByTestId("narrow").getByRole("button"));
  expect((await box(said)).bottom).toBeLessThanOrEqual(next.y);
  expect((await box(text)).bottom).toBeLessThanOrEqual(next.y);
});

for (const [width, line] of [
  [390, 36],
  [1440, 28],
] as const) {
  test(`at ${width} px a copy button is ${line} px high and breaks a long word inside its line`, async ({
    page,
  }) => {
    await open(page, width);
    expect((await box(sessionId(page))).height).toBe(line);
    const narrow = page.getByTestId("narrow");
    const long = narrow.getByRole("button");
    const [frame, face] = [await box(narrow), await box(long)];
    expect(face.right).toBeLessThanOrEqual(frame.right);
    expect(face.height).toBeGreaterThan(line);
    expect(await long.evaluate((node) => node.scrollWidth - node.clientWidth)).toBe(0);
  });
}

for (const [where, hasTouch, granted] of [
  ["with a mouse", false, true],
  ["with a mouse on a touch screen", true, true],
  ["and stay selected when the browser refuses the clipboard", false, false],
] as const) {
  test.describe(where, () => {
    test.use({ hasTouch });
    test("the words of a copy button can be selected", async ({ browserName, page }) => {
      test.skip(browserName === "webkit", "WebKit selects no text inside a button");
      if (granted) await recordCopies(page, browserName);
      else
        await page.addInitScript(() => {
          navigator.clipboard.writeText = () => Promise.reject(new Error("refused"));
        });
      await open(page, 1440);
      const words = page.getByTestId("narrow").getByRole("button").locator("span");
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
  });
}

for (const scheme of SCHEMES) {
  test(`no serious or critical axe finding on copy buttons in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    await expect(page.getByRole("button", { name: "Copy reference CORE-42" })).toBeVisible();
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}
