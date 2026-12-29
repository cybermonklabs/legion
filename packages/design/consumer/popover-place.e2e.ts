import { expect, type Page, test } from "@playwright/test";
import { openPage } from "./rows";

const load = (page: Page) =>
  openPage(page, { hash: "popover-place", heading: "Popover place", scheme: "light", width: 1440 });
const button = (page: Page, name: string) => page.getByRole("button", { exact: true, name });
const panel = (page: Page, name: string) => page.getByRole("dialog", { name: `${name} panel` });

async function open(page: Page, name: string) {
  await button(page, name).focus();
  await page.keyboard.press("Enter");
  await expect(panel(page, name).locator(":focus")).toHaveCount(1);
}

test("a control that a key focuses in a popover stands whole above the popover's sticky foot", async ({
  page,
}) => {
  await load(page);
  await open(page, "Triggered");
  const popup = panel(page, "Triggered");
  const cut: string[] = [];
  for (let choice = 1; choice <= 8; choice++) {
    await expect(popup.getByRole("button", { name: `Choice ${choice}` })).toBeFocused();
    const { foot, focus, top } = await popup.evaluate((box) => {
      const active = document.activeElement?.getBoundingClientRect();
      return {
        foot: box.lastElementChild?.getBoundingClientRect().top ?? 0,
        focus: { bottom: active?.bottom ?? 0, top: active?.top ?? 0 },
        top: box.getBoundingClientRect().top,
      };
    });
    if (focus.top < top || focus.bottom > foot)
      cut.push(`Choice ${choice}: ${focus.top} to ${focus.bottom} in ${top} to ${foot}`);
    await page.keyboard.press("Tab");
  }
  expect(cut).toEqual([]);
  await expect(popup.getByRole("button", { name: "Apply" })).toBeFocused();
});

for (const name of ["Triggered", "Anchored"]) {
  for (const place of ["in", "out of"]) {
    test(`a popover closes when its button is hidden: ${name}, the button ${place} the window`, async ({
      page,
    }) => {
      await load(page);
      await open(page, name);
      const trigger = page.locator("button", { hasText: new RegExp(`^${name}$`) });
      if (place === "out of") {
        await page.evaluate(() => window.scrollTo(0, 700));
        await expect(trigger).not.toBeInViewport();
      }
      await expect(panel(page, name)).toHaveCount(1);
      await trigger.evaluate((node) => {
        node.style.display = "none";
      });
      await expect(panel(page, name)).toHaveCount(0);
    });
  }
}

test("a popover that stays in the window is there whole while a box scrolls its button away", async ({
  page,
}) => {
  await load(page);
  await open(page, "Anchored");
  const popup = panel(page, "Anchored");
  for (const by of [150, 150, 150, 150]) {
    await page.getByRole("region", { name: "Box" }).evaluate((box, step) => {
      box.scrollTop += step;
    }, by);
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => done(null))));
  }
  const bottom = await button(page, "Anchored").evaluate(
    (node) => node.getBoundingClientRect().bottom
  );
  expect(bottom, "UNKNOWN: the box did not scroll the button above the window").toBeLessThan(0);
  await expect(popup).toBeInViewport({ ratio: 1 });
  await expect(popup.locator(":focus")).toHaveCount(1);
});

test("Tab goes from the button of an open popover that has no trigger to the control after it, and closes the popover", async ({
  page,
}) => {
  await load(page);
  const usage = button(page, "Usage");
  await usage.focus();
  await page.keyboard.press("Enter");
  await expect(panel(page, "Usage")).toBeVisible();
  await expect(usage).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(button(page, "After the usage")).toBeFocused();
  await expect(panel(page, "Usage")).toHaveCount(0);
  await page.keyboard.press("Shift+Tab");
  await expect(usage).toBeFocused();
});

test("a popover cut by a window that gets shorter keeps the focused control in sight, unless the person scrolled away from it", async ({
  page,
}) => {
  await load(page);
  await open(page, "Usual");
  const popup = panel(page, "Usual");
  for (let choice = 1; choice < 8; choice++) await page.keyboard.press("Tab");
  const last = popup.getByRole("button", { name: "Choice 8" });
  await expect(last).toBeFocused();
  await page.setViewportSize({ height: 260, width: 1440 });
  const cut = () => popup.evaluate((box) => box.scrollHeight - box.clientHeight);
  await expect.poll(cut, "UNKNOWN: the shorter window did not cut the popover").toBeGreaterThan(0);
  const underFoot = () =>
    last.evaluate((control) => {
      const foot = control.parentElement?.lastElementChild?.getBoundingClientRect().top ?? 0;
      return control.getBoundingClientRect().bottom - foot;
    });
  await expect.poll(underFoot).toBeLessThanOrEqual(0);
  await popup.hover();
  await page.mouse.wheel(0, -1000);
  await expect.poll(() => popup.evaluate((box) => box.scrollTop)).toBe(0);
  await page.setViewportSize({ height: 240, width: 1440 });
  await page.evaluate(
    () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
  );
  expect(await popup.evaluate((box) => box.scrollTop), "the popover scrolled back").toBe(0);
});
