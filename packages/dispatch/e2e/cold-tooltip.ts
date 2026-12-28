import { expect, type Locator, type Page } from "@playwright/test";

export async function holdTooltip(page: Page) {
  const held = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const finished = Promise.withResolvers<string>();
  const asset = /\/assets\/TooltipPopup-[a-zA-Z0-9_-]+\.js$/;
  let requests = 0;
  await page.route(asset, async (route) => {
    requests++;
    const response = await route.fetch();
    expect(response.ok()).toBe(true);
    held.resolve();
    await release.promise;
    await route.fulfill({ response });
    finished.resolve(route.request().url());
  });

  return async (target: Locator, landing: Locator) => {
    try {
      await expect(target).toBeFocused();
      await held.promise;
      const missing = await target.evaluate((node) =>
        (node.getAttribute("aria-describedby") ?? "")
          .split(/\s+/)
          .filter((id) => id && !document.getElementById(id))
      );
      expect(missing, "unresolved descriptions while the popup loads").toEqual([]);
      await expect(page.getByRole("tooltip")).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(landing, "Escape while the popup is loading").toBeFocused();
    } finally {
      release.resolve();
    }
    await page.evaluate(
      async (src) => {
        await import(src);
        await new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
        );
      },
      await finished.promise
    );
    await expect(page.getByRole("tooltip")).toHaveCount(0);
    await expect(landing, "loading the cancelled popup must not steal focus").toBeFocused();
    expect(requests).toBe(1);
  };
}
