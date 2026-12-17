import { parseCss } from "./css";

/** A layer token's prefix: `z-(--layer-popup)` reads `--layer-popup`. */
export const LAYER = "--layer-";

/** The names a rule lets a value read. */
export interface ThemeTokens {
  /** Every custom property the theme and the app's own stylesheets declare: a colour names one. */
  readonly names: ReadonlySet<string>;
  /** The layer tokens the theme declares: a z-index names one. A layer the app declares is none. */
  readonly layers: ReadonlySet<string>;
}

/** The tokens of `themeCss`, the design package's theme, and of `own`, the app's stylesheets. */
export function themeTokens(themeCss: string, ...own: string[]): ThemeTokens {
  const names = new Set<string>();
  const layers = new Set<string>();
  for (const [index, css] of [themeCss, ...own].entries()) {
    for (const { property } of parseCss(css).declarations) {
      if (!property.startsWith("--")) continue;
      names.add(property);
      if (index === 0 && property.startsWith(LAYER)) layers.add(property);
    }
  }
  return { names, layers };
}

/** Whether `value` is `var(...)` of one of `names`, with no fallback and nothing around it. */
export const namesOne = (value: string, names: ReadonlySet<string>) =>
  names.has(/^var\(\s*(--[\w-]+)\s*\)$/.exec(value)?.[1] ?? "");
