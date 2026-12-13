/**
 * Real-browser rendered-colour, opacity-group compositing, SVG-geometry and contrast reader.
 * Compares actual painted styles and pixels against canonical `@legion/design` `SHEET_COLORS`
 * roles without reading element class names.
 */

import { oklchToSrgb8 } from "@legion/design/theme/contrast";
import { SHEET_COLORS } from "@legion/design/theme/tokens";
import { expect, type Locator, type Page } from "@playwright/test";
import { readBoxPixels } from "./issue-page-g";

export type SheetColorRole = keyof typeof SHEET_COLORS;

export type PaletteScheme = "light" | "dark";
export type RgbTriple = readonly [number, number, number];

export const TEXT_CONTRAST_MIN = 4.5;
export const SHAPE_CONTRAST_MIN = 3.0;

/** Canonical sRGB triple for a sheet colour role in the active scheme. */
export function canonicalRoleRgb(role: SheetColorRole, scheme: PaletteScheme): RgbTriple {
  return oklchToSrgb8(SHEET_COLORS[role].pair[scheme].oklch);
}

export function canonicalPaletteRgb(scheme: PaletteScheme): readonly RgbTriple[] {
  return (Object.keys(SHEET_COLORS) as SheetColorRole[]).map((role) =>
    canonicalRoleRgb(role, scheme)
  );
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
  readonly textDecoration: RgbTriple;
  readonly textDecorationLine: string;
  readonly textUnderlineOffset: string;
  readonly borderWidthTop: number;
  readonly borderWidthLeft: number;
  readonly outline: RgbTriple;
  readonly outlineWidth: number;
  readonly outlineStyle: string;
  readonly opacity: number;
  readonly hasBackgroundImage: boolean;
  readonly hasMaskImage: boolean;
}

export function assertSupportedPaint(
  paint: Pick<SampledElementPaint, "hasBackgroundImage" | "hasMaskImage">,
  label: string
): void {
  expect(paint.hasBackgroundImage, `${label}: unsupported background image`).toBe(false);
  expect(paint.hasMaskImage, `${label}: unsupported mask image`).toBe(false);
}

/**
 * Evaluates rendered foreground, composited background (walking non-ancestor fixed/portal layers
 * via `elementsFromPoint` and per-group opacity compositing), border, and outline colours for an
 * element in the live browser. Throws on any unparseable CSS colour value.
 */
export async function readElementPaint(element: Locator): Promise<SampledElementPaint> {
  const paint = await element.evaluate((target) => {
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
      if (!CSS.supports("color", trimmed)) throw new Error(`Unparseable CSS colour: ${raw}`);
      ctx.fillStyle = trimmed;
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
    const targetStyle = getComputedStyle(target);
    if (
      rect.width <= 0 ||
      rect.height <= 0 ||
      ![rect.left, rect.top, rect.width, rect.height].every(Number.isFinite) ||
      targetStyle.display === "none" ||
      targetStyle.visibility !== "visible"
    ) {
      throw new Error("the paint target is hidden or has no finite rendered box");
    }
    const cx = rect.left + Math.max(1, rect.width / 2);
    const cy = rect.top + Math.max(1, rect.height / 2);
    const hitStack = document.elementsFromPoint(cx, cy);
    const targetIndex = hitStack.indexOf(target);
    const firstHit = hitStack[0];
    if (targetIndex < 0 || firstHit === undefined || !target.contains(firstHit)) {
      throw new Error("the paint target is covered or off screen");
    }
    const belowStack = hitStack.slice(targetIndex + 1);

    // Build ordered bottom-to-top paint chain: non-ancestor elements below, then ancestors down to target.
    const ancestors: Element[] = [];
    for (let at: Element | null = target; at !== null; at = at.parentElement) {
      ancestors.push(at);
    }
    const ancestorSet = new Set(ancestors);
    const nonAncestorsBelow = belowStack.filter((el) => !ancestorSet.has(el)).reverse();
    const sampledStyles = [...nonAncestorsBelow, ...ancestors].map((el) =>
      getComputedStyle(el)
    );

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
    const textDecoration = compositeAt(0, backdrop, parseCssColor(style.textDecorationColor));

    let totalOpacity = 1;
    for (const el of ancestors) {
      totalOpacity *= Number.parseFloat(getComputedStyle(el).opacity);
    }
    if (!Number.isFinite(totalOpacity) || totalOpacity <= 0) {
      throw new Error("the paint target has no visible opacity");
    }

    return {
      text,
      background,
      borderTop,
      borderLeft,
      textDecoration,
      textDecorationLine: style.textDecorationLine,
      textUnderlineOffset: style.textUnderlineOffset,
      borderWidthTop: Number.parseFloat(style.borderTopWidth) || 0,
      borderWidthLeft: Number.parseFloat(style.borderLeftWidth) || 0,
      outline,
      outlineWidth: Number.parseFloat(style.outlineWidth) || 0,
      outlineStyle: style.outlineStyle,
      opacity: totalOpacity,
      hasBackgroundImage: sampledStyles.some((look) => look.backgroundImage !== "none"),
      hasMaskImage: sampledStyles.some(
        (look) => look.maskImage !== "none" && look.maskImage !== ""
      ),
    };
  });
  assertSupportedPaint(paint, element.toString());
  return paint;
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
  const ground = await readElementPaint(svg);
  const styles = await svg.evaluate((el, bg) => {
    type Rgba = readonly [number, number, number, number];
    const canvas = document.createElement("canvas");
    canvas.width = 1;
    canvas.height = 1;
    const ctx = canvas.getContext("2d", { willReadFrequently: true });
    if (ctx === null) throw new Error("2D canvas unavailable");
    const parse = (raw: string): Rgba => {
      const trimmed = raw.trim();
      if (trimmed === "" || trimmed === "none" || trimmed === "transparent") return [0, 0, 0, 0];
      if (!CSS.supports("color", trimmed)) throw new Error(`Unparseable SVG colour: ${raw}`);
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
    const sampledStyles: CSSStyleDeclaration[] = [];
    for (let at: Element | null = el; at !== null; at = at.parentElement) {
      const look = getComputedStyle(at);
      sampledStyles.push(look);
      if (Number(look.opacity) !== 1) {
        throw new Error("SVG group opacity requires a composited geometry reader");
      }
    }
    const shapeColours: RgbTriple[] = [];
    for (const part of el.querySelectorAll("*")) {
      if (!(part instanceof SVGGeometryElement)) continue;
      const look = getComputedStyle(part);
      if (look.display === "none" || look.visibility !== "visible") continue;
      for (let at: Element | null = part; at !== el; at = at?.parentElement ?? null) {
        if (at === null) throw new Error("SVG shape is outside its sampled root");
        const ancestorStyle = getComputedStyle(at);
        sampledStyles.push(ancestorStyle);
        if (
          ancestorStyle.display === "none" ||
          ancestorStyle.visibility !== "visible" ||
          Number(ancestorStyle.opacity) !== 1
        ) {
          throw new Error("SVG shape has hidden or unsupported group opacity");
        }
      }
      if (part.getTotalLength() <= 0) continue;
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
    return {
      shapeColours,
      background: bg,
      hasBackgroundImage: sampledStyles.some((look) => look.backgroundImage !== "none"),
      hasMaskImage: sampledStyles.some(
        (look) => look.maskImage !== "none" && look.maskImage !== ""
      ),
    };
  }, ground.background);
  assertSupportedPaint(styles, "SVG geometry and ancestors");
  expect(styles.shapeColours.length, "SVG has no painted geometry").toBeGreaterThan(0);
  for (const [index, colour] of styles.shapeColours.entries()) {
    expect(
      wcagContrast(colour, styles.background),
      `SVG painted part ${index} contrast`
    ).toBeGreaterThanOrEqual(SHAPE_CONTRAST_MIN);
  }

  const box = await svg.boundingBox();
  expect(box, "SVG icon has no rendered box").not.toBeNull();
  let matchedPixelCount = 0;
  if (box && box.width > 0 && box.height > 0) {
    const read = await readBoxPixels(svg, {
      x: Math.ceil(box.x),
      y: Math.ceil(box.y),
      width: Math.floor(box.x + box.width) - Math.ceil(box.x),
      height: Math.floor(box.y + box.height) - Math.ceil(box.y),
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
