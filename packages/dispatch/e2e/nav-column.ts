import { expect, type Locator, type Page } from "@playwright/test";

export const navWidths = [1440, 1024, 390] as const;
export type NavWidth = (typeof navWidths)[number];
export const navRoot = 'nav[aria-label="Navigation"]';

export async function openNav(page: Page, width: NavWidth, path = "/"): Promise<Locator> {
  await page.setViewportSize({ width, height: 900 });
  await page.goto(path);
  if (width < 1280) await page.getByRole("button", { name: "Open navigation" }).click();
  const navigation = page.getByRole("navigation", { name: "Navigation", exact: true });
  await expect(navigation).toBeVisible();
  return navigation;
}

export async function describedTooltip(page: Page, trigger: Locator, name: string): Promise<Locator> {
  const tooltip = page.getByRole("tooltip");
  await expect(tooltip, `${name}: tooltip role`).toBeVisible();
  await expect(tooltip, `${name}: tooltip id`).toHaveAttribute("id", /.+/);
  const id = await tooltip.getAttribute("id");
  await expect(trigger, `${name}: tooltip description link`).toHaveAttribute(
    "aria-describedby", new RegExp(`(?:^|\\s)${id?.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?:$|\\s)`)
  );
  return tooltip;
}
