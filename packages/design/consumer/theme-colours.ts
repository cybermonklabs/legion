import type { Page } from "@playwright/test";

export function themeColours<Name extends string>(
  page: Page,
  roles: Readonly<Record<Name, string>>
): Promise<Record<Name, string>> {
  return page.evaluate((named) => {
    const probe = document.createElement("span");
    document.body.append(probe);
    const found = named.map(([name, role]) => {
      probe.style.color = `var(--color-${role})`;
      return [name, getComputedStyle(probe).color];
    });
    probe.remove();
    return Object.fromEntries(found);
  }, Object.entries<string>(roles));
}
