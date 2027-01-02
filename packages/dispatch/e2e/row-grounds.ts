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

export function groundOf(part: Locator): Promise<string> {
  return part.evaluate((element) => getComputedStyle(element).backgroundColor);
}

export function pinnedGrounds(row: Locator): Promise<string[]> {
  return row.locator("td").evaluateAll((cells) =>
    cells
      .map((cell) => getComputedStyle(cell))
      .filter(({ position }) => position === "sticky")
      .map(({ backgroundColor }) => backgroundColor)
  );
}

export async function expectClear(row: Locator, where: string): Promise<void> {
  expect(await groundOf(row), where).toBe(CLEAR);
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
