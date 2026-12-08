import { oklchToSrgb8 } from "../theme/contrast";
import * as P from "../theme/palette";
import { type ColorNotation, type ColorUse, findColors } from "./css-colors";
import type { DesignApp, Finding } from "./design-app";
import { stylesheetSources } from "./stylesheet-sources";

const PINNED_NOTATIONS: readonly ColorNotation[] = ["hex6", "rgb"];

/** The colours that fail the pin: an unannotated one, or one in a notation it cannot check. */
export function unpinned(uses: readonly ColorUse[]): readonly ColorUse[] {
  return uses.filter((use) => use.annotation === null || !PINNED_NOTATIONS.includes(use.notation));
}

function hexToRgb(hex: string): readonly [number, number, number] {
  const value = Number.parseInt(hex.slice(1), 16);
  return [(value >> 16) & 0xff, (value >> 8) & 0xff, value & 0xff];
}

function rgbFunctionToRgb(value: string): readonly [number, number, number] {
  const [r, g, b] = value
    .slice(4, -1)
    .split("/")[0]
    .trim()
    .split(/[\s,]+/)
    .map(Number);
  return [r, g, b];
}

export async function stylePins(app: DesignApp) {
  const swatchByName = new Map<string, P.Swatch>();
  const modules: Readonly<Record<string, unknown>>[] = [P];
  // Swatch modules are selected by each application's configuration.
  for (const file of app.exemptions.swatchModules ?? []) modules.push(await import(file));
  for (const module of modules)
    for (const value of Object.values(module)) {
      if (typeof value === "object" && value !== null && "name" in value && "oklch" in value)
        swatchByName.set((value as P.Swatch).name, value as P.Swatch);
    }
  const stylesCss = stylesheetSources(app.stylesheet)
    .map(({ text }) => text)
    .join("\n");
  const colorUses = findColors(stylesCss);
  const annotations = colorUses.flatMap((use) =>
    use.annotation === null
      ? []
      : [
          {
            actual: use.literal.startsWith("#")
              ? hexToRgb(use.literal)
              : rgbFunctionToRgb(use.literal),
            swatchName: use.annotation,
          },
        ]
  );
  return { stylesCss, colorUses, annotations, swatchByName };
}
export async function checkStylesPin(app: DesignApp): Promise<Finding[]> {
  const { colorUses, swatchByName } = await stylePins(app);
  const findings: Finding[] = unpinned(colorUses).map((use) => ({
    file: app.stylesheet,
    message: `${use.line}: ${use.property}: unpinned ${use.literal}`,
  }));
  for (const use of colorUses) {
    if (use.annotation === null || unpinned([use]).length > 0) continue;
    const swatch = swatchByName.get(use.annotation);
    const actual = use.literal.startsWith("#")
      ? hexToRgb(use.literal)
      : rgbFunctionToRgb(use.literal);
    if (
      swatch === undefined ||
      actual.some((value, index) => value !== oklchToSrgb8(swatch.oklch)[index])
    )
      findings.push({
        file: app.stylesheet,
        message: `${use.line}: ${use.literal} differs from swatch ${use.annotation}`,
      });
  }
  return findings;
}
