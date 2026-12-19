import type { CSSProperties, ReactNode } from "react";

import { pageGuideLineBg } from "../../theme/classes";

/** One faint guide for each level above a row, through the middle of that level's bullet:
 *  9 px into a 23 px level, or 8 px into a 17 px level on a phone. Adjacent rows' guides join
 *  into the line down their branch. Both a node and a folded branch draw these same elements. */
export function rowDepthGuides(depth: number): ReactNode {
  return Array.from({ length: depth }, (_unused, guide) => (
    <span
      aria-hidden="true"
      className={`absolute inset-y-0 w-px left-[calc(var(--guide)*23px+9px)] max-[761px]:left-[calc(var(--guide)*17px+8px)] ${pageGuideLineBg}`}
      // biome-ignore lint/suspicious/noArrayIndexKey: a guide is its level and nothing else.
      key={guide}
      style={{ "--guide": guide } as CSSProperties}
    />
  ));
}
