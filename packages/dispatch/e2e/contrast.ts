import { expect, type Locator } from "@playwright/test";

const LEAST_TEXT_CONTRAST = 4.5;

function readContrasts(
  root: Element,
  { colour, words }: { readonly colour?: string | undefined; readonly words: boolean }
): { readonly contrast: number; readonly text: string }[] {
  const pen = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
  if (pen === null) throw new Error("no canvas to read a colour from");
  type Layer = readonly [red: number, green: number, blue: number, alpha: number];
  const layerOf = (name: string): Layer => {
    if (!CSS.supports("color", name)) throw new Error(`no colour: "${name}"`);
    pen.clearRect(0, 0, 1, 1);
    pen.fillStyle = name;
    pen.fillRect(0, 0, 1, 1);
    const [red = 0, green = 0, blue = 0, alpha = 0] = pen.getImageData(0, 0, 1, 1).data;
    const share = alpha / 255;
    return [(red / 255) * share, (green / 255) * share, (blue / 255) * share, share];
  };
  const linear = (part: number) =>
    part <= 0.04045 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4;
  const lightOf = (holder: Element, ink: string): number => {
    let [red, green, blue, alpha] = layerOf(ink);
    for (let at: Element | null = holder; at !== null; at = at.parentElement) {
      const style = getComputedStyle(at);
      const ground = layerOf(style.backgroundColor);
      const open = 1 - alpha;
      const opacity = Number(style.opacity);
      red = (red + ground[0] * open) * opacity;
      green = (green + ground[1] * open) * opacity;
      blue = (blue + ground[2] * open) * opacity;
      alpha = (alpha + ground[3] * open) * opacity;
    }
    if (alpha < 0.999) throw new Error("nothing is painted behind it");
    return 0.2126 * linear(red) + 0.7152 * linear(green) + 0.0722 * linear(blue);
  };
  const read = (holder: Element, text: string) => {
    const [dark = 0, light = 0] = [
      lightOf(holder, colour ?? getComputedStyle(holder).color),
      lightOf(holder, "transparent"),
    ].sort((one, other) => one - other);
    return { contrast: (light + 0.05) / (dark + 0.05), text };
  };
  if (!words) return [read(root, "")];
  const readings: { contrast: number; text: string }[] = [];
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const holder = node.parentElement;
    const text = node.textContent?.trim() ?? "";
    if (holder === null || text === "") continue;
    if (!holder.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue;
    if (holder.closest("[aria-disabled=true], :disabled, .sr-only") !== null) continue;
    readings.push(read(holder, text));
  }
  return readings;
}

export async function contrastOf(element: Locator, colour?: string): Promise<number> {
  const [read] = await element.evaluate(readContrasts, { colour, words: false });
  return read?.contrast ?? 1;
}

export async function expectReadable(part: Locator, where: string): Promise<number> {
  const readings = await part.evaluate(readContrasts, { words: true });
  expect(readings.length, `words read ${where}`).toBeGreaterThan(1);
  expect(
    readings
      .filter(({ contrast }) => contrast < LEAST_TEXT_CONTRAST)
      .map(({ contrast, text }) => `${text}: ${contrast.toFixed(2)}`),
    `words under ${LEAST_TEXT_CONTRAST} ${where}`
  ).toEqual([]);
  return readings.length;
}
