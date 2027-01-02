import type { ReactNode } from "react";

import type { DropLine } from "./useBulletDrag";

export function TreeDropLine({ line }: { readonly line: DropLine | null }): ReactNode {
  if (line === null) return null;
  return (
    <div
      aria-hidden
      className="pointer-events-none absolute right-2 h-0.5 -translate-y-px rounded-full bg-page-bullet"
      data-tree-drop-line=""
      style={{ left: line.left, top: line.top }}
    />
  );
}
