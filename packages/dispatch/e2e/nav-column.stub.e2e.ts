/** @stack stub */
import { expect } from "@playwright/test";
import { designFindings } from "./design-audits";
import { describedTooltip, navRoot, navWidths, openNav } from "./nav-column";
import { navProjects, seedNavColumn } from "./nav-seed";
import { stubbed } from "./stub/stub-test";

const test = stubbed(() => seedNavColumn());

for (const width of navWidths) {
  const tag = width === 390 ? " @phone @phone-only" : "";
  test(`rows take the control sizes at ${width}${tag}`, async ({ page, scene }, info) => {
    const nav = await openNav(page, width);
    await expect(nav.locator(`a[href="/issues/${scene.issues[0]}"]`)).toBeVisible();
    const touch = await page.context().newCDPSession(page);
    for (const enabled of [false, true]) {
      await touch.send("Emulation.setTouchEmulationEnabled", { enabled });
      expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(enabled);
      const rows = nav.getByRole("link").or(nav.getByRole("button"));
      expect(await rows.count()).toBeGreaterThan(navProjects.length + scene.issues.length);
      for (const row of await rows.all()) {
        const { label, face } = await row.evaluate((control) => ({
          label: control.textContent,
          face: control.getBoundingClientRect().height,
        }));
        expect.soft(face, `${label}: visible row height with touch=${enabled}`).toBe(width === 390 ? 36 : 28);
      }
      if (enabled) {
        expect.soft(await designFindings(page, navRoot, "presses"), `${width} px touch hit targets`).toEqual([]);
      }
    }
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await nav.screenshot({ path: info.outputPath(`navigation-${width}-${colorScheme}.png`) });
    }
  });

  test(`only what waits on the reader carries the attention mark at ${width}${tag}`, async ({ page, scene }) => {
    const nav = await openNav(page, width);
    const inbox = nav.getByRole("link", { name: /^Inbox/ });
    await expect(inbox).toContainText("3");
    const attention = inbox.locator(".text-attention, .bg-attention");
    await expect(attention).toHaveCount(1);
    await expect(nav.locator(".text-attention, .bg-attention")).toHaveCount(1);
    for (const project of navProjects) {
      const row = nav.locator(`a[href="/projects/${project.key}"]`);
      await expect(row).toContainText(project.name);
      await expect(row.getByText(project.name, { exact: true })).toHaveCount(1);
    }
    await expect(nav.locator('a[href="/projects/NAV"] .text-text-muted')).toHaveText("1");
    await expect(nav.locator(`a[href="/issues/${scene.issues[0]}"]`)).toBeVisible();
  });

  test(`each row's key is in its tooltip at ${width}${tag}`, async ({ page, scene }) => {
    const nav = await openNav(page, width);
    await expect(nav.locator(`a[href="/issues/${scene.issues[0]}"]`)).toBeVisible();
    for (const [name, key] of [["Inbox", "g i"], ["Agents", "g a"]] as const) {
      const trigger = nav.getByRole("link", { name: new RegExp(`^${name}\\b`) });
      if (await page.evaluate(() => matchMedia("(any-hover: hover)").matches)) {
        await trigger.hover();
        const tip = await describedTooltip(page, trigger, name);
        await expect(tip).toContainText(new RegExp(key.replace(" ", "\\s*")));
        await page.mouse.move(width - 1, 0);
        await expect(tip).toBeHidden();
      }
      await trigger.focus();
      await trigger.press("Shift+Tab");
      await page.keyboard.press("Tab");
      await expect(trigger).toBeFocused();
      const tip = await describedTooltip(page, trigger, name);
      await expect(tip).toContainText(new RegExp(key.replace(" ", "\\s*")));
      await page.keyboard.press("Tab");
    }
  });
}

test("on the Inbox at 1024 px the column is the drawer", async ({ page, scene }) => {
  await page.setViewportSize({ width: 1024, height: 900 });
  await page.goto("/");
  const opener = page.getByRole("button", { name: "Open navigation" });
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  await expect(drawer).toBeHidden();
  await opener.click();
  await expect(drawer.locator(`a[href="/issues/${scene.issues[0]}"]`)).toBeVisible();
  await expect(page.getByRole("navigation", { name: "Navigation", exact: true })).toHaveCount(1);
  await page.keyboard.press("Escape");
  await expect(drawer).toBeHidden();
  await expect(opener).toBeFocused();
});
