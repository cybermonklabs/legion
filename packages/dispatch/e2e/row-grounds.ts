import { expect, type Locator, type Page } from "./test";

const CLEAR = "rgba(0, 0, 0, 0)";

export async function themeGround(page: Page, token: string): Promise<string> {
  return page.evaluate((name) => {
    const probe = document.createElement("div");
    probe.style.backgroundColor = `var(${name})`;
    document.body.append(probe);
    const colour = getComputedStyle(probe).backgroundColor;
    probe.remove();
    return colour;
  }, token);
}

export async function rowGround(row: Locator): Promise<string> {
  return row.evaluate((element) => getComputedStyle(element).backgroundColor);
}

export async function pinnedGrounds(row: Locator): Promise<string[]> {
  return row.evaluate((element) => {
    const pinned = [...element.querySelectorAll("td")].filter(
      (cell) => getComputedStyle(cell).position === "sticky"
    );
    return [...new Set(pinned.map((cell) => getComputedStyle(cell).backgroundColor))];
  });
}

export async function expectClear(row: Locator, where: string): Promise<void> {
  expect(await rowGround(row), where).toBe(CLEAR);
}

export async function expectClearByTouch(row: Locator, where: string): Promise<void> {
  await expect
    .poll(
      async () => {
        await row.hover({ position: { x: 4, y: 4 } });
        return row.evaluate((element) => ({
          ground: getComputedStyle(element).backgroundColor,
          pointed: element.matches(":hover"),
        }));
      },
      { message: where }
    )
    .toEqual({ ground: CLEAR, pointed: true });
}
