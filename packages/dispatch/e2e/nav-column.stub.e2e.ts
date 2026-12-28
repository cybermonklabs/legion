/** @stack stub The column uses the same routes and counts over recorded answers at every width. */
import { expect } from "@playwright/test";
import * as api from "./api";
import { seedNavColumn, visitNavigation } from "./nav-seed";
import { stubbed } from "./stub/stub-test";
import { navigationShortcuts } from "./tooltip-expected/nav";

const test = stubbed(() => seedNavColumn(api));

for (const width of [1440, 1024, 390]) {
  const phone = width === 390;
  test(`navigation sizes, counts, keyboard hints and drawer at ${width}${phone ? " @phone @phone-only" : ""}`, async ({
    page,
    scene,
  }, info) => {
    await page.setViewportSize({ width, height: phone ? 844 : 900 });
    await visitNavigation(page, "/", width);
    const nav = page.getByRole("navigation", { name: "Navigation" });
    await expect(nav).toBeVisible();
    const quick = page.locator('aside[aria-label="Navigation"] button[aria-keyshortcuts]');
    await expect(quick).toHaveCount(2);
    await expect(quick.locator("kbd")).toHaveCount(0);
    const inbox = nav.getByRole("link", { name: /^Inbox/ });
    await expect(inbox).toContainText("3");
    await expect(nav.locator('[data-slot="attention-mark"]')).toHaveCount(1);
    await expect(inbox.locator('[data-slot="attention-mark"]')).toHaveText("3");
    for (const key of scene.projects) {
      const project = nav.locator(`a[href="/projects/${key}"]`);
      await expect(project).toHaveCount(1);
      await expect(project.getByText(key, { exact: true })).toHaveCount(0);
      await expect(project.getByText(`Project ${key}`, { exact: true })).toHaveCount(1);
      await expect(project.locator('[data-slot="attention-mark"]')).toHaveCount(0);
    }
    for (const key of scene.issues)
      await expect(nav.locator(`a[href="/issues/${key}"] [data-status-glyph]`)).toHaveCount(1);
    await expect(nav.locator('a[href$="/live"]')).toHaveCount(2);
    const rows = nav.locator('[data-slot="nav-row"]');
    expect(await rows.count()).toBeGreaterThanOrEqual(
      scene.projects.length + scene.issues.length + 4
    );
    for (const row of await rows.all()) {
      await row.evaluate((node) => node.scrollIntoView({ block: "center", behavior: "instant" }));
      const size = await row.evaluate((node) => {
        const box = node.getBoundingClientRect();
        const x = box.left + box.width / 2,
          y = box.top + box.height / 2;
        const probes = [-21, 0, 21].flatMap((dx) => [-21, 0, 21].map((dy) => ({ dx, dy })));
        const missed = probes.filter(
          ({ dx, dy }) => !node.contains(document.elementFromPoint(x + dx, y + dy))
        );
        return { height: Math.round(box.height), missed };
      });
      expect(size.height, await row.innerText()).toBe(phone ? 36 : 28);
      if (phone) expect(size.missed, await row.innerText()).toEqual([]);
    }
    for (const theme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: theme });
      await inbox.evaluate((node) =>
        node.closest("aside")?.scrollTo({ top: 0, behavior: "instant" })
      );
      const project = nav.locator('a[href="/projects/CORE"]');
      await expect
        .poll(
          () =>
            project.evaluate((link) => {
              const shell = link.closest("nav");
              if (!shell) throw new Error("Missing navigation surface");
              return getComputedStyle(link).color === getComputedStyle(shell).color;
            }),
          { message: `Navigation link still transitioning to ${theme}` }
        )
        .toBe(true);
      await page.screenshot({
        animations: "disabled",
        path: info.outputPath(`navigation-${width}-${theme}.png`),
      });
      if (phone) {
        await nav.getByRole("link", { name: "Settings" }).scrollIntoViewIfNeeded();
        await page.screenshot({
          animations: "disabled",
          path: info.outputPath(`navigation-bottom-${width}-${theme}.png`),
        });
      }
    }
    for (const [name, key] of [
      ["Inbox", navigationShortcuts.inbox],
      ["Agents", navigationShortcuts.agents],
      ["Settings", navigationShortcuts.settings],
    ] as const) {
      const link = nav.getByRole("link", { name: new RegExp(`^${name}`) });
      for (const action of phone ? ["focus"] : ["hover", "focus"]) {
        if (action === "hover") {
          await link.hover();
        } else {
          for (let stop = 0; stop < 40; stop++) {
            await page.keyboard.press("Tab");
            if (await link.evaluate((node) => document.activeElement === node)) break;
          }
          await expect(link).toBeFocused();
        }
        const tip = page.getByRole("tooltip");
        await expect(tip).toHaveCount(1);
        await expect(tip).toBeVisible();
        await expect(tip.locator("kbd"), `${name}: shortcut on ${action}`).toBeVisible();
        await expect(tip.locator("kbd"), `${name}: shortcut on ${action}`).toHaveText(key);
        const id = await tip.getAttribute("id");
        expect(id, name).toBeTruthy();
        expect((await link.getAttribute("aria-describedby"))?.split(/\s+/u)).toContain(id);
        await page.keyboard.press("Escape");
        await expect(tip).toHaveCount(0);
        await page.mouse.move(0, 0);
      }
    }
  });
}
