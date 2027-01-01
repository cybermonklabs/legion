import type { CSSProperties, ReactNode } from "react";

import { pageGuideLineBg } from "../../theme/classes";

export const ROW_STEPS =
  "[--row-bullet:20px] [--row-step:24px] [--row-words:calc(var(--row-bullet)_+_0.5rem)] max-[761px]:[--row-bullet:16px] max-[761px]:[--row-step:16px] max-[761px]:[--row-words:calc(var(--row-bullet)_+_0.25rem)] any-pointer-coarse:[--row-bullet:36px]";

export function rowEdges(depth: number): CSSProperties {
  return {
    "--row-depth": depth,
    "--row-edge": "calc(var(--row-depth) * var(--row-step))",
    "--row-words-edge": "calc(var(--row-edge) + var(--row-words))",
  } as CSSProperties;
}

export function rowDepthGuides(depth: number): ReactNode {
  return Array.from({ length: depth }, (_unused, guide) => (
    <span
      aria-hidden="true"
      className={`absolute inset-y-0 w-px left-[calc(var(--guide)*var(--row-step)+var(--row-bullet)/2)] ${pageGuideLineBg}`}
      // biome-ignore lint/suspicious/noArrayIndexKey: a guide is its level and nothing else.
      key={guide}
      style={{ "--guide": guide } as CSSProperties}
    />
  ));
}
