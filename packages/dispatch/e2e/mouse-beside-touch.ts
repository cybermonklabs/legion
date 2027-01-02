import { type Browser, type Locator, test } from "./test";

const MOUSE_BESIDE_TOUCH =
  "--blink-settings=primaryPointerType=4,availablePointerTypes=6,primaryHoverType=2,availableHoverTypes=3";

export const besideTouchTest = test.extend<{ besideTouch: Browser }>({
  besideTouch: async ({ channel, headless, launchOptions, playwright }, use) => {
    const browser = await playwright.chromium.launch({
      ...launchOptions,
      args: [...(launchOptions.args ?? []), MOUSE_BESIDE_TOUCH],
      channel,
      headless,
    });
    try {
      await use(browser);
    } finally {
      await browser.close();
    }
  },
});

export function pressedOf44(control: Locator): Promise<number> {
  return control.evaluate((button) => {
    const { height, left, top, width } = button.getBoundingClientRect();
    let pressed = 0;
    for (let by = -21.5; by < 22; by += 1) {
      const met = document.elementFromPoint(left + width / 2, top + height / 2 + by);
      if (button.contains(met)) pressed += 1;
    }
    return pressed;
  });
}

export async function onHover(control: Locator): Promise<{ fills: boolean; title: string | null }> {
  const fills = () =>
    control.evaluate((button) =>
      Array.from(
        button.querySelectorAll("*"),
        (part) => getComputedStyle(part).backgroundColor
      ).join()
    );
  await control.page().mouse.move(0, 0);
  const before = await fills();
  await control.hover();
  const after = await fills();
  const title = await control.evaluate((button) => {
    const { height, left, top, width } = button.getBoundingClientRect();
    const met = document.elementFromPoint(left + width / 2, top + height / 2);
    return met?.closest("[title]")?.getAttribute("title") ?? null;
  });
  return { fills: after !== before, title };
}
