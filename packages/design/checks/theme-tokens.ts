import { parseCss } from "./css";

const LAYER = "--layer-";

export interface ThemeTokens {
  readonly names: ReadonlySet<string>;
  readonly layers: ReadonlySet<string>;
}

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

export const namesOne = (value: string, names: ReadonlySet<string>) =>
  names.has(/^var\(\s*(--[\w-]+)\s*\)$/.exec(value)?.[1] ?? "");
