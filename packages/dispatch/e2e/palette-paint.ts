/**
 * Real-browser rendered-colour, opacity-group compositing, SVG-geometry and contrast reader.
 * Compares actual painted styles and pixels against canonical `@legion/design` `SHEET_COLORS`
 * roles without reading element class names.
 */

import { oklchToSrgb8 } from "@legion/design/theme/contrast";
import { SHEET_COLORS } from "@legion/design/theme/tokens";

export type SheetColorRole = keyof typeof SHEET_COLORS;
import { expect, type Locator, type Page } from "@playwright/test";
import { readBoxPixels } from "./issue-page-g";

export type PaletteScheme = "light" | "dark";
export type RgbTriple = readonly [number, number, number];

export const TEXT_CONTRAST_MIN = 4.5;
export const SHAPE_CONTRAST_MIN = 3.0;

/** Canonical sRGB triple for a sheet colour role in the active scheme. */
export function canonicalRoleRgb(role: SheetColorRole, scheme: PaletteScheme): RgbTriple {
  return oklchToSrgb8(SHEET_COLORS[role].pair[scheme].oklch);
}

/** WCAG 2.1 contrast ratio between two opaque 8-bit sRGB colours. */
export function wcagContrast(one: RgbTriple, two: RgbTriple): number {
  const luminance = (rgb: RgbTriple) =>
    rgb.reduce((sum, value, index) => {
      const channel = value / 255;
      const linear = channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
      return sum + (index === 0 ? 0.2126 : index === 1 ? 0.7152 : 0.0722) * linear;
    }, 0);
  const a = luminance(one);
  const b = luminance(two);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

/** True when every RGB channel is within `tolerance` (default 3/255 for sRGB/OKLCH rounding). */
export function rgbMatches(
  actual: readonly number[],
  expected: RgbTriple,
  tolerance = 3
): boolean {
  return [0, 1, 2].every(
    (index) => Math.abs((actual[index] ?? -999) - expected[index]) <= tolerance
  );
}

export interface SampledElementPaint {
  readonly text: RgbTriple;
  readonly background: RgbTriple;
  readonly borderTop: RgbTriple;
  readonly borderLeft: RgbTriple;
  readonly borderWidthTop: number;
  readonly borderWidthLeft: number;
  readonly outline: RgbTriple;
  readonly outlineWidth: number;
  readonly opacity: number;
  readonly hasBackgroundImage: boolean;
  readonly hasMaskImage: boolean;
}

/**
 * Evaluates rendered foreground, composited background (walking non-ancestor fixed/portal layers
 * via `elementsFromPoint` and per-group opacity compositing), border, and outline colours for an
 * element in the live browser. Throws on any unparseable CSS colour value.
 */
export async function readElementPaint(element: Locator): Promise<SampledElementPaint> {
  return element.evaluate((target) => {
    type Rgba = readonly [number, number, number, number];
    const canvas = document.createElement("canvas");
    canvas.width = 1;
    canvas.height = 1;
    const ctx = canvas.getContext("2d", { willReadFrequently: true });
    if (ctx === null) throw new Error("2D canvas unavailable for colour parsing");

    const parseCssColor = (raw: string): Rgba => {
      const trimmed = raw.trim();
      if (trimmed === "" || trimmed === "none" || trimmed === "transparent") {
        return [0, 0, 0, 0];
      }
      // Verify the browser accepts the colour string via CSS.supports / sentinel comparison.
      ctx.clearRect(0, 0, 1, 1);
      ctx.fillStyle = "rgba(1, 2, 3, 0.5)";
      const sentinel = ctx.fillStyle;
      ctx.fillStyle = trimmed;
      if (ctx.fillStyle === sentinel && !/rgba?\(\s*1\s*,\s*2\s*,\s*3/.test(trimmed)) {
        throw new Error(`Unparseable CSS colour: ${raw}`);
      }
      ctx.clearRect(0, 0, 1, 1);
      ctx.fillRect(0, 0, 1, 1);
      const [r = 0, g = 0, b = 0, a = 0] = ctx.getImageData(0, 0, 1, 1).data;
      return [r, g, b, a / 255];
    };

    const over = (fg: Rgba, bg: RgbTriple): RgbTriple => {
      const a = fg[3];
      return [
        Math.round(fg[0] * a + bg[0] * (1 - a)),
        Math.round(fg[1] * a + bg[1] * (1 - a)),
        Math.round(fg[2] * a + bg[2] * (1 - a)),
      ];
    };

    const probe = document.body.appendChild(document.createElement("div"));
    probe.style.backgroundColor = "Canvas";
    const canvasBg = parseCssColor(getComputedStyle(probe).backgroundColor);
    probe.remove();
    const rootBg: RgbTriple = [canvasBg[0], canvasBg[1], canvasBg[2]];

    // Collect stacking layers at the element's centre so fixed backdrops and portal layers are
    // composited underneath, then walk ancestor chain for per-group opacity compositing.
    const rect = target.getBoundingClientRect();
    const cx = rect.left + Math.max(1, rect.width / 2);
    const cy = rect.top + Math.max(1, rect.height / 2);
    const hitStack =
      rect.width > 0 && rect.height > 0 ? document.elementsFromPoint(cx, cy) : [];
    const targetIndex = hitStack.indexOf(target);
    const belowStack = targetIndex >= 0 ? hitStack.slice(targetIndex + 1) : [];

    // Build ordered bottom-to-top paint chain: non-ancestor elements below, then ancestors down to target.
    const ancestors: Element[] = [];
    for (let at: Element | null = target; at !== null; at = at.parentElement) {
      ancestors.push(at);
    }
    const ancestorSet = new Set(ancestors);
    const nonAncestorsBelow = belowStack.filter((el) => !ancestorSet.has(el)).reverse();

    let backdrop: RgbTriple = rootBg;
    for (const el of nonAncestorsBelow) {
      const style = getComputedStyle(el);
      const bg = parseCssColor(style.backgroundColor);
      const op = Number.parseFloat(style.opacity);
      if (bg[3] > 0 && op > 0) {
        backdrop = over([bg[0], bg[1], bg[2], bg[3] * op], backdrop);
      }
    }

    // Per-group opacity compositing from root ancestor down to target.
    const paintAncestors = [...ancestors].reverse();
    const compositeAt = (index: number, base: RgbTriple, fgPaint?: Rgba): RgbTriple => {
      if (index >= paintAncestors.length) {
        return fgPaint ? over(fgPaint, base) : base;
      }
      const el = paintAncestors[index];
      const style = getComputedStyle(el);
      const op = Number.parseFloat(style.opacity);
      const bg = parseCssColor(style.backgroundColor);
      if (op < 1) {
        // Composite the subtree inside its own group first, then blend the group at `op` over `base`.
        const groupBg = bg[3] > 0 ? over(bg, base) : base;
        const inner = compositeAt(index + 1, groupBg, fgPaint);
        return over([inner[0], inner[1], inner[2], op], base);
      }
      const nextBase = bg[3] > 0 ? over(bg, base) : base;
      return compositeAt(index + 1, nextBase, fgPaint);
    };

    const style = getComputedStyle(target);
    const background = compositeAt(0, backdrop);
    const text = compositeAt(0, backdrop, parseCssColor(style.color));
    const borderTop = compositeAt(0, backdrop, parseCssColor(style.borderTopColor));
    const borderLeft = compositeAt(0, backdrop, parseCssColor(style.borderLeftColor));
    const outline = compositeAt(0, backdrop, parseCssColor(style.outlineColor));

    let totalOpacity = 1;
    for (const el of ancestors) {
      totalOpacity *= Number.parseFloat(getComputedStyle(el).opacity);
    }

    return {
      text,
      background,
      borderTop,
      borderLeft,
      borderWidthTop: Number.parseFloat(style.borderTopWidth) || 0,
      borderWidthLeft: Number.parseFloat(style.borderLeftWidth) || 0,
      outline,
      outlineWidth: Number.parseFloat(style.outlineWidth) || 0,
      opacity: totalOpacity,
      hasBackgroundImage: style.backgroundImage !== "none",
      hasMaskImage: style.maskImage !== "none" && style.maskImage !== "",
    };
  });
}

export interface SampledSvgPaint {
  readonly shapeColours: readonly RgbTriple[];
  readonly background: RgbTriple;
  readonly matchedPixelCount: number;
}

/**
 * Reads actual painted SVG geometry (`SVGGeometryElement` stroke and fill, NOT merely inherited
 * `color`) AND samples the actual rendered pixels in the SVG bounding box to confirm the expected
 * role colour is genuinely painted on screen.
 */
export async function readSvgPaint(
  svg: Locator,
  expected: RgbTriple,
  tolerance = 3
): Promise<SampledSvgPaint> {
  const styles = await svg.evaluate((el) => {
    type Rgba = readonly [number, number, number, number];
    const canvas = document.createElement("canvas");
    canvas.width = 1;
    canvas.height = 1;
    const ctx = canvas.getContext("2d", { willReadFrequently: true });
    if (ctx === null) throw new Error("2D canvas unavailable");
    const parse = (raw: string): Rgba => {
      const trimmed = raw.trim();
      if (trimmed === "" || trimmed === "none" || trimmed === "transparent") return [0, 0, 0, 0];
      ctx.clearRect(0, 0, 1, 1);
      ctx.fillStyle = trimmed;
      ctx.fillRect(0, 0, 1, 1);
      const [r = 0, g = 0, b = 0, a = 0] = ctx.getImageData(0, 0, 1, 1).data;
      return [r, g, b, a / 255];
    };
    const over = (fg: Rgba, bg: RgbTriple): RgbTriple => {
      const a = fg[3];
      return [
        Math.round(fg[0] * a + bg[0] * (1 - a)),
        Math.round(fg[1] * a + bg[1] * (1 - a)),
        Math.round(fg[2] * a + bg[2] * (1 - a)),
      ];
    };
    const probe = document.body.appendChild(document.createElement("div"));
    probe.style.backgroundColor = "Canvas";
    const c = parse(getComputedStyle(probe).backgroundColor);
    probe.remove();
    let bg: RgbTriple = [c[0], c[1], c[2]];
    const chain: Element[] = [];
    for (let at: Element | null = el; at !== null; at = at.parentElement) chain.push(at);
    for (const node of chain.reverse()) {
      const layer = parse(getComputedStyle(node).backgroundColor);
      if (layer[3] > 0) bg = over(layer, bg);
    }
    const shapeColours: RgbTriple[] = [];
    for (const part of el.querySelectorAll("*")) {
      if (!(part instanceof SVGGeometryElement)) continue;
      const look = getComputedStyle(part);
      if (look.display === "none" || look.visibility !== "visible") continue;
      if (look.stroke !== "none" && Number.parseFloat(look.strokeWidth) > 0) {
        const sc = parse(look.stroke);
        const so = Number.parseFloat(look.strokeOpacity);
        if (sc[3] * so > 0) shapeColours.push(over([sc[0], sc[1], sc[2], sc[3] * so], bg));
      }
      if (look.fill !== "none") {
        const fc = parse(look.fill);
        const fo = Number.parseFloat(look.fillOpacity);
        if (fc[3] * fo > 0) shapeColours.push(over([fc[0], fc[1], fc[2], fc[3] * fo], bg));
      }
    }
    return { shapeColours, background: bg };
  });

  const box = await svg.boundingBox();
  expect(box, "SVG icon has no rendered box").not.toBeNull();
  let matchedPixelCount = 0;
  if (box && box.width > 0 && box.height > 0) {
    const read = await readBoxPixels(svg, {
      x: Math.floor(box.x),
      y: Math.floor(box.y),
      width: Math.max(1, Math.ceil(box.width)),
      height: Math.max(1, Math.ceil(box.height)),
    });
    const [bgR, bgG, bgB] = styles.background;
    const [exR, exG, exB] = expected;
    const dx = exR - bgR;
    const dy = exG - bgG;
    const dz = exB - bgB;
    const segLenSq = dx * dx + dy * dy + dz * dz;
    for (let at = 0; at < read.pixels.length; at += 4) {
      if (read.pixels[at + 3] === 0) continue;
      const r = read.pixels[at] ?? 0;
      const g = read.pixels[at + 1] ?? 0;
      const b = read.pixels[at + 2] ?? 0;
      if (rgbMatches([r, g, b], expected, tolerance)) {
        matchedPixelCount += 1;
        continue;
      }
      if (segLenSq > 0) {
        const t = ((r - bgR) * dx + (g - bgG) * dy + (b - bgB) * dz) / segLenSq;
        if (t >= 0.4 && t <= 1.05) {
          const pred: RgbTriple = [
            Math.round(bgR + t * dx),
            Math.round(bgG + t * dy),
            Math.round(bgB + t * dz),
          ];
          if (rgbMatches([r, g, b], pred, tolerance)) {
            matchedPixelCount += 1;
          }
        }
      }
    }
  }
  return {
    shapeColours: styles.shapeColours,
    background: styles.background,
    matchedPixelCount,
  };
}

/** Switches colour scheme with transitions disabled so rendered colours settle deterministically. */
export async function setScheme(page: Page, scheme: PaletteScheme): Promise<void> {
  await page.emulateMedia({ colorScheme: scheme });
  await page.addStyleTag({ content: "*, *::before, *::after { transition: none !important; }" });
}
