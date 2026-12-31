import { expect, type Locator } from "@playwright/test";
import { controlTarget, overlaps } from "./rows";

export async function expectPressAreas(controls: Locator, count: number): Promise<void> {
  await expect(controls).toHaveCount(count);
  const areas: (Awaited<ReturnType<typeof controlTarget>> & { readonly name: string })[] = [];
  for (const control of await controls.all()) {
    const name = (await control.getAttribute("aria-label")) ?? (await control.innerText());
    areas.push({ name, ...(await controlTarget(control)) });
  }
  for (const { bottom, left, name, reached, right, top } of areas) {
    expect(right - left, `${name}: width of its press area`).toBeGreaterThanOrEqual(44);
    expect(bottom - top, `${name}: height of its press area`).toBeGreaterThanOrEqual(44);
    expect(reached, `${name}: answers at each side of its press area`).toEqual({
      bottom: true,
      left: true,
      right: true,
      top: true,
    });
  }
  expect(overlaps(areas), "press areas that lie over each other").toEqual([]);
}
