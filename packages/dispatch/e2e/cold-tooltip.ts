import { expect, type Locator, type Page } from "@playwright/test";

const TOOLTIP_ASSET = /\/assets\/TooltipPopup-[a-zA-Z0-9_-]+\.js$/;

export function missingDescriptions(target: Locator): Promise<string[]> {
  return target.evaluate((node) =>
    (node.getAttribute("aria-describedby") ?? "")
      .split(/\s+/)
      .filter((id) => id && !document.getElementById(id))
  );
}

export async function failTooltip(page: Page) {
  const failed = Promise.withResolvers<string>();
  await page.route(TOOLTIP_ASSET, async (route) => {
    await route.abort();
    failed.resolve(route.request().url());
  });
  return { failed: failed.promise };
}

export async function holdTooltipRequest(page: Page) {
  const held = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const finished = Promise.withResolvers<string>();
  let requests = 0;
  await page.route(TOOLTIP_ASSET, async (route) => {
    requests++;
    const response = await route.fetch();
    expect(response.ok()).toBe(true);
    held.resolve();
    await release.promise;
    await route.fulfill({ response });
    finished.resolve(route.request().url());
  });

  return {
    finished: finished.promise,
    held: held.promise,
    release: () => release.resolve(),
    requests: () => requests,
  };
}

export async function holdTooltip(page: Page) {
  const popup = await holdTooltipRequest(page);
  return async (target: Locator, landing: Locator) => {
    try {
      await expect(target).toBeFocused();
      await popup.held;
      expect(
        await missingDescriptions(target),
        "unresolved descriptions while the popup loads"
      ).toEqual([]);
      await expect(page.getByRole("tooltip")).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(landing, "Escape while the popup is loading").toBeFocused();
    } finally {
      popup.release();
    }
    await page.evaluate(
      async (src) => {
        await import(src);
        await new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
        );
      },
      await popup.finished
    );
    await expect(page.getByRole("tooltip")).toHaveCount(0);
    await expect(landing, "loading the cancelled popup must not steal focus").toBeFocused();
    expect(popup.requests()).toBe(1);
  };
}
