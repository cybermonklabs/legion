import { expect, type Locator, type Page } from "./test";

const LEAST_TEXT_CONTRAST = 4.5;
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

export async function expectReadable(row: Locator, where: string): Promise<void> {
  const read = await row.evaluate((element, least) => {
    const pen = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
    if (pen === null) throw new Error("no canvas to read a colour from");
    const paint = (colours: readonly string[]): number => {
      pen.clearRect(0, 0, 1, 1);
      for (const colour of colours) {
        if (!CSS.supports("color", colour)) throw new Error(`no colour: "${colour}"`);
        pen.fillStyle = colour;
        pen.fillRect(0, 0, 1, 1);
      }
      const [red = 0, green = 0, blue = 0, alpha = 0] = pen.getImageData(0, 0, 1, 1).data;
      if (alpha !== 255) throw new Error("the words stand on no painted ground");
      const light = [red, green, blue].map((value) => {
        const part = value / 255;
        return part <= 0.04045 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4;
      });
      return 0.2126 * (light[0] ?? 0) + 0.7152 * (light[1] ?? 0) + 0.0722 * (light[2] ?? 0);
    };
    const faint: string[] = [];
    let words = 0;
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const holder = node.parentElement;
      const text = node.textContent?.trim() ?? "";
      if (holder === null || text === "") continue;
      if (!holder.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue;
      if (holder.closest("[aria-disabled=true], :disabled, .sr-only") !== null) continue;
      const grounds: string[] = [];
      for (let at: Element | null = holder; at !== null; at = at.parentElement) {
        grounds.unshift(getComputedStyle(at).backgroundColor);
      }
      const paper = paint(grounds);
      const ink = paint([...grounds, getComputedStyle(holder).color]);
      const contrast = (Math.max(ink, paper) + 0.05) / (Math.min(ink, paper) + 0.05);
      words++;
      if (contrast < least) faint.push(`${text}: ${contrast.toFixed(2)}`);
    }
    return { faint, words };
  }, LEAST_TEXT_CONTRAST);
  expect(read.words, `words read ${where}`).toBeGreaterThan(1);
  expect(read.faint, `words under ${LEAST_TEXT_CONTRAST} ${where}`).toEqual([]);
}

export async function expectClear(row: Locator, where: string): Promise<void> {
  expect(await rowGround(row), where).toBe(CLEAR);
}
