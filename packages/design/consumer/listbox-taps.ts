import { expect, type Page } from "@playwright/test";
import { expectInsideTheWindow, windowOfThePage } from "./rows";

export async function tapListbox(page: Page, width: number, hybrid: boolean) {
  await page.setViewportSize({ width, height: 900 });
  await page.goto("/#listbox");
  const input = page.getByRole("combobox", { name: "Search labels" });
  await expect(input).toBeVisible();
  await windowOfThePage(page, width);
  expect(
    await page.evaluate(() => ({
      touch: matchMedia("(any-pointer: coarse)").matches,
      mouse: matchMedia("(pointer: fine)").matches,
    }))
  ).toEqual({ touch: true, mouse: hybrid });
  // Playwright's hasTouch switches Chromium's primary pointer to coarse. Dispatch
  // real touch events directly to keep the mixed-pointer launch setting intact.
  const session = hybrid ? await page.context().newCDPSession(page) : undefined;
  const tap = async (x: number, y: number) => {
    await expectInsideTheWindow(page, { x, y }, "the listbox page");
    if (!session) return page.touchscreen.tap(x, y);
    await session.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] });
    await session.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  };
  const api = page.getByRole("option", { name: "api" });
  const docs = page.getByRole("option", { name: "docs" });
  const web = page.getByRole("option", { name: "web" });
  const clear = page.getByRole("button", { name: "Clear labels" });
  for (const row of [api, docs, web, clear]) {
    const hits = await row.evaluate((element) => {
      const box = element.getBoundingClientRect();
      const x = box.left + box.width / 2;
      const y = box.top + box.height / 2;
      return [-21, 0, 21].flatMap((dx) =>
        [-21, 0, 21].map((dy) => element.contains(document.elementFromPoint(x + dx, y + dy)))
      );
    });
    expect(hits.filter(Boolean).length, `44px target of ${await row.innerText()}`).toBe(9);
  }
  await input.fill("documentation");
  await input.blur();
  const search = await input.boundingBox();
  if (!search) throw new Error("No native search field");
  await tap(search.x + 14, search.y + 12);
  await expect(input).toBeFocused();
  expect(
    await input.evaluate((element) => (element as HTMLInputElement).selectionStart)
  ).toBeLessThan(5);
  await page.keyboard.type("X");
  expect(await input.inputValue()).toMatch(/^.{0,4}X/);
  const box = await input.boundingBox();
  if (!box) throw new Error("Search input is not visible");
  await tap(box.x + box.width - 16, box.y + box.height / 2);
  await expect(input).toHaveValue("");
  const first = await api.boundingBox();
  if (!first) throw new Error("First option is not visible");
  await tap(first.x + first.width / 2, first.y + first.height / 2 + 21);
  await expect(api).toHaveAttribute("aria-selected", "true");
  await expect(docs).toHaveAttribute("aria-selected", "true");
  const button = await clear.boundingBox();
  if (!button) throw new Error("No Clear action");
  await tap(button.x + button.width / 2, button.y + button.height / 2);
  const labels = page.getByRole("listbox", { name: "Labels options" });
  await expect(labels.getByRole("option", { selected: true })).toHaveCount(0);
  await session?.detach();
  expect(await page.evaluate(() => matchMedia("(pointer: fine)").matches)).toBe(hybrid);
}
