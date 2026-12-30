import { expect, type Locator, type Page, test } from "@playwright/test";
import { openPage, SCHEMES, type Scheme, seriousAxeFindings, setRootFont } from "./rows";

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

const pressesTakeNoFocusAsInSafari = (page: Page) =>
  page.addInitScript(() =>
    window.addEventListener("mousedown", (event) => event.preventDefault(), { capture: true })
  );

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
  expect((await box(said)).y).toBeGreaterThanOrEqual(
    (await box(button.getByText("Session ID"))).bottom
  );
});

for (const [width, font] of [
  [390, 16],
  [1440, 16],
  [280, 32],
] as const) {
  test(`at ${width} px with a font of ${font} px Copied stands between the words of its button and the words under it`, async ({
    browserName,
    page,
  }) => {
    await recordCopies(page, browserName);
    await open(page, width);
    await setRootFont(page, font);
    const under = page.getByTestId("narrow").getByRole("button");
    const said = page.getByRole("status").filter({ hasText: "Copied" });
    await sessionId(page).click();
    const first = await box(said);
    expect(first.y).toBeGreaterThanOrEqual(
      (await box(sessionId(page).getByText("Session ID"))).bottom
    );
    expect(first.bottom).toBeLessThanOrEqual((await box(under.locator("span"))).y);
    await expect(said).toHaveCount(0);
    await under.click();
    expect((await box(said)).y).toBeGreaterThanOrEqual((await box(under.locator("span"))).bottom);
  });
}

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

test("a key press before the browser refuses a copy gives the hidden text box up", async ({
  page,
}) => {
  await page.addInitScript(() => {
    navigator.clipboard.writeText = () => {
      const refused = Promise.withResolvers<void>();
      window.addEventListener("keydown", () => refused.reject(new Error("refused")), {
        once: true,
      });
      return refused.promise;
    };
    document.execCommand = () => {
      const field = document.querySelector("textarea[readonly]");
      document.documentElement.setAttribute(
        "data-fallback-text",
        field instanceof HTMLTextAreaElement ? field.value : ""
      );
      return true;
    };
  });
  await open(page, 1440);
  await sessionId(page).click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("status").filter({ hasText: "Copy failed" })).toBeVisible();
  await expect(page.getByText("planner-0001", { exact: true })).toBeVisible();
  await expect(page.locator("html")).not.toHaveAttribute("data-fallback-text");
});

test("a copy the browser refuses after a newer copy does not copy over it", async ({ page }) => {
  await page.addInitScript(() => {
    let refuseFirst: ((reason: Error) => void) | undefined;
    navigator.clipboard.writeText = (text) => {
      if (refuseFirst === undefined) {
        const held = Promise.withResolvers<void>();
        refuseFirst = held.reject;
        return held.promise;
      }
      document.documentElement.setAttribute("data-copied-text", text);
      refuseFirst(new Error("refused"));
      return Promise.resolve();
    };
    document.execCommand = () => {
      const field = document.querySelector("textarea[readonly]");
      document.documentElement.setAttribute(
        "data-fallback-text",
        field instanceof HTMLTextAreaElement ? field.value : ""
      );
      return true;
    };
  });
  await pressesTakeNoFocusAsInSafari(page);
  await open(page, 1440);
  const newer = page.getByTestId("narrow").getByRole("button");
  await sessionId(page).click();
  await newer.click();
  await expect(page.getByRole("status").filter({ hasText: "Copy failed" })).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute(
    "data-copied-text",
    (await newer.textContent()) ?? ""
  );
  await expect(page.locator("html")).not.toHaveAttribute("data-fallback-text");
});

test("a copy the hidden text box takes puts the focus on the button", async ({ page }) => {
  await page.addInitScript(() => {
    navigator.clipboard.writeText = () => Promise.reject(new Error("refused"));
    document.execCommand = () => true;
  });
  await pressesTakeNoFocusAsInSafari(page);
  await open(page, 1440);
  const button = sessionId(page);
  await button.click();
  await expect(page.getByRole("status").filter({ hasText: "Copied" })).toBeVisible();
  await expect(button).toBeFocused();
});

for (const [width, line, side] of [
  [390, 36, 8],
  [1440, 28, 12],
] as const) {
  test(`at ${width} px a copy button is ${line} px high with ${side} px sides and breaks a long word inside its line`, async ({
    page,
  }) => {
    await open(page, width);
    expect((await box(sessionId(page))).height).toBe(line);
    await expect(sessionId(page)).toHaveCSS("padding-inline", `${side}px`);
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
