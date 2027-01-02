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
  for (const by of [200, 200, 200, 200]) {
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

test("a menu that stays in the window is there whole while a box scrolls its button away, and closes when the button is hidden", async ({
  page,
}) => {
  await load(page);
  const trigger = page.locator("button", { hasText: /^Anchored menu$/ });
  const menu = page.getByRole("menu", { name: "Anchored menu" });
  await trigger.click();
  await menu.getByRole("menuitem", { name: "Pin" }).focus();
  for (const by of [200, 200, 200, 200]) {
    await page.getByRole("region", { name: "Box" }).evaluate((box, step) => {
      box.scrollTop += step;
    }, by);
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => done(null))));
  }
  const bottom = await trigger.evaluate((node) => node.getBoundingClientRect().bottom);
  expect(bottom, "UNKNOWN: the box did not scroll the button above the window").toBeLessThan(0);
  await expect(menu).toBeInViewport({ ratio: 1 });
  await expect(menu.getByRole("menuitem", { name: "Pin" })).toBeFocused();
  await trigger.evaluate((node) => {
    node.style.display = "none";
  });
  await expect(menu).toHaveCount(0);
});

for (const name of ["Anchored", "Anchored menu"]) {
  for (const side of ["above", "below"]) {
    test(`a panel that opens while its button stands ${side} the window is whole inside the window: ${name}`, async ({
      page,
    }) => {
      await load(page);
      const trigger = page.locator("button", { hasText: new RegExp(`^${name}$`) });
      const popup =
        name === "Anchored" ? panel(page, name) : page.getByRole("menu", { exact: true, name });
      if (side === "above") {
        await page.getByRole("region", { name: "Box" }).evaluate((box) => {
          box.scrollTop += 800;
        });
      } else {
        const top = await trigger.evaluate((node) => node.getBoundingClientRect().top);
        await page.setViewportSize({ height: Math.floor(top) - 8, width: 1440 });
      }
      await expect(trigger, `UNKNOWN: the button does not stand ${side}`).not.toBeInViewport();
      await trigger.evaluate((node) => node.focus({ preventScroll: true }));
      await page.keyboard.press("Enter");
      await expect(popup.locator(":focus")).toHaveCount(1);
      await expect(popup).toBeInViewport({ ratio: 1 });
    });
  }
}

for (const side of ["left", "right"] as const) {
  test(`a popover that stays in the window is there whole while a box scrolls its button away to the ${side}`, async ({
    page,
  }) => {
    await load(page);
    const trigger = page.locator("button", { hasText: /^Anchored$/ });
    await trigger.evaluate((node) => {
      node.style.marginInline = "200vw";
      node.scrollIntoView({ block: "center", inline: "center" });
    });
    await open(page, "Anchored");
    const popup = panel(page, "Anchored");
    for (let step = 0; step < 5; step++) {
      await page.getByRole("region", { name: "Box" }).evaluate(
        (box, by) => {
          box.scrollLeft += by;
        },
        side === "left" ? 400 : -400
      );
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => done(null))));
    }
    const past = await trigger.evaluate((node, to) => {
      const { left, right } = node.getBoundingClientRect();
      return to === "left" ? -right : left - window.innerWidth;
    }, side);
    expect(past, `UNKNOWN: the box did not scroll the button out to the ${side}`).toBeGreaterThan(
      0
    );
    await expect(popup).toBeInViewport({ ratio: 1 });
    await expect(popup.locator(":focus")).toHaveCount(1);
  });
}

test("the focus in a popover that stays in the window scrolls no page under it, where the page keeps its foot clear", async ({
  page,
}) => {
  await load(page);
  await page.addStyleTag({ content: "html { scroll-padding-bottom: 80px }" });
  await open(page, "Anchored");
  const first = button(page, "First");
  const bottom = await first.evaluate((node) => node.getBoundingClientRect().bottom);
  await page.setViewportSize({ height: Math.ceil(bottom) + 24, width: 1440 });
  await button(page, "Anchored").evaluate((node) => node.focus({ preventScroll: true }));
  const place = () =>
    page.evaluate(() => {
      const { scrollHeight } = document.documentElement;
      return { left: scrollHeight - window.innerHeight - window.scrollY, y: window.scrollY };
    });
  const before = await place();
  expect(before.left, "UNKNOWN: the page has no room to scroll").toBeGreaterThan(80);
  await first.focus();
  await expect(first).toBeFocused();
  expect(await place()).toEqual(before);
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

test("a popover beside a mark of no size stays open", async ({ page }) => {
  await load(page);
  await open(page, "Marked");
  await page.evaluate(
    () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
  );
  await expect(panel(page, "Marked")).toBeVisible();
});

test("a preview card opens beside its words, takes no focus and adds no stop between the controls of the page", async ({
  page,
}) => {
  await load(page);
  const words = button(page, "Previewed");
  await words.focus();
  await page.keyboard.press("Enter");
  const card = panel(page, "Previewed");
  await expect(card).toBeInViewport({ ratio: 1 });
  await expect(words).toBeFocused();
  const [at, drawn] = await Promise.all([words.boundingBox(), card.boundingBox()]);
  expect((drawn?.y ?? 0) - (at?.y ?? 0) - (at?.height ?? 0)).toBeCloseTo(4, 0);
  expect(drawn?.x).toBeCloseTo(at?.x ?? 0, 0);
  await page.keyboard.press("Tab");
  await expect(button(page, "After the words")).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(words).toBeFocused();
  await expect(card).toBeVisible();
});

test("a popover that Tab leaves to its trigger closes at either end with the focus on the trigger, and the next Tab goes on from there", async ({
  page,
}) => {
  await load(page);
  const trigger = button(page, "Filters");
  for (const keys of [["Tab", "Tab", "Tab"], ["Shift+Tab"]]) {
    await open(page, "Filters");
    for (const key of keys) await page.keyboard.press(key);
    await expect(trigger, keys.join(", ")).toBeFocused();
    await expect(panel(page, "Filters"), keys.join(", ")).toHaveCount(0);
  }
  await page.keyboard.press("Tab");
  await expect(button(page, "After the filters")).toBeFocused();
});

test("Tab in a dialog inside a popover goes round in the dialog, and both stay open", async ({
  page,
}) => {
  await load(page);
  await open(page, "Filters");
  await button(page, "Rename").focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Rename the filter" });
  await expect(dialog.locator(":focus")).toHaveCount(1);
  for (const [from, key, to] of [
    ["Save", "Tab", "Keep"],
    ["Keep", "Shift+Tab", "Save"],
  ] as const) {
    await dialog.getByRole("button", { name: from }).focus();
    await page.keyboard.press(key);
    await expect(dialog.getByRole("button", { name: to }), key).toBeFocused();
    await expect(page.locator("[role=dialog]"), key).toHaveCount(2);
  }
});

test("Tab past the button of a popover open inside another goes to the control after that button, and the outer one stays open", async ({
  page,
}) => {
  await load(page);
  await open(page, "Filters");
  await button(page, "Status").focus();
  await page.keyboard.press("Enter");
  await expect(panel(page, "Status")).toBeVisible();
  await expect(button(page, "Status")).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(button(page, "Rename")).toBeFocused();
  await expect(panel(page, "Filters")).toBeVisible();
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

test("the item with the focus stays whole in a long menu while the window gets lower", async ({
  page,
}) => {
  await load(page);
  await page.setViewportSize({ height: 900, width: 1440 });
  const trigger = button(page, "Long menu");
  await trigger.evaluate((node) => node.scrollIntoView({ block: "start" }));
  await trigger.press("Enter");
  const menu = page.getByRole("menu", { name: "Long menu" });
  await expect(menu.getByRole("menuitem", { exact: true, name: "Item 1" })).toBeFocused();
  await page.keyboard.press("End");
  const last = menu.getByRole("menuitem", { exact: true, name: "Item 30" });
  await expect(last).toBeFocused();
  await page.setViewportSize({ height: 400, width: 1440 });
  const place = () =>
    last.evaluate((item) => {
      const box = item.closest('[role="menu"]');
      if (box === null) return "no menu";
      const { bottom, top } = item.getBoundingClientRect();
      const edge = box.getBoundingClientRect();
      return {
        cut: top < edge.top || bottom > edge.bottom,
        scrolls: box.scrollHeight > box.clientHeight,
      };
    });
  await expect.poll(place).toEqual({ cut: false, scrolls: true });
  await expect(last).toBeFocused();
});
