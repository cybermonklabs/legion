import { PAGE_COLORS } from "../web/src/theme/classes";
import { expect, type Locator } from "./test";

function offPalette(region: Locator): Promise<{ items: string[]; off: string[] }> {
  return region.evaluate((root, tokens) => {
    const probe = document.createElement("i");
    root.append(probe);
    const palette = new Set(
      tokens.map((token) => {
        probe.style.color = `var(--color-${token})`;
        return getComputedStyle(probe).color;
      })
    );
    probe.remove();
    const items = [...root.querySelectorAll('[data-testid^="dashboard-item-"]')];
    const off: string[] = [];
    for (const element of [root, ...root.querySelectorAll("*")]) {
      if (element.getClientRects().length === 0) continue;
      const style = getComputedStyle(element);
      const words = (element.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
      const item = element.closest('[data-testid^="dashboard-item-"]');
      const colours = {
        text: style.color,
        ground: style.backgroundColor,
        "top border": style.borderTopColor,
        "right border": style.borderRightColor,
        "bottom border": style.borderBottomColor,
        "left border": style.borderLeftColor,
      };
      for (const [what, value] of Object.entries(colours)) {
        if (palette.has(value) || /^rgba\(\d+, \d+, \d+, 0\)$|\/ 0\)$/.test(value)) continue;
        off.push(
          `${item?.getAttribute("data-testid") ?? "outside an item"} <${element.localName}> "${words}": ${what} ${value}`
        );
      }
    }
    return { items: items.map((item) => item.getAttribute("data-testid") ?? ""), off };
  }, Object.keys(PAGE_COLORS));
}

export async function expectPageColours(
  region: Locator,
  where: string,
  items: readonly string[] = []
): Promise<void> {
  for (const colorScheme of ["light", "dark"] as const) {
    await region.page().emulateMedia({ colorScheme });
    await expect
      .poll(() => offPalette(region), {
        message: `in ${colorScheme} ${where} draws a colour off the page's palette`,
      })
      .toEqual({ items, off: [] });
  }
}
