import type { CSSProperties, ReactNode } from "react";

import { pageGuideLineBg } from "../../theme/classes";

export const ROW_STEPS =
  "[--row-step:24px] [--row-words:calc(20px_+_0.5rem)] max-[761px]:[--row-step:16px] max-[761px]:[--row-words:calc(16px_+_0.25rem)]";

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
      className={`absolute inset-y-0 w-px left-[calc(var(--guide)*var(--row-step)+10px)] max-[761px]:left-[calc(var(--guide)*var(--row-step)+8px)] ${pageGuideLineBg}`}
      // biome-ignore lint/suspicious/noArrayIndexKey: a guide is its level and nothing else.
      key={guide}
      style={{ "--guide": guide } as CSSProperties}
    />
  ));
}
