import type { ReactNode } from "react";

import { useTooltips } from "../../../components/tooltips";
import { countChipClass } from "./panel-classes";

export interface BlockReferenceRailItem {
  readonly id: string;
  readonly count: number;
  readonly top: number;
}

export function BlockReferenceRail({
  items,
  onFilterBlock,
  onFocusBlock,
}: {
  items: readonly BlockReferenceRailItem[];
  onFilterBlock(blockId: string): void;
  onFocusBlock(blockId: string): void;
}): ReactNode {
  const tooltips = useTooltips();
  const countChip = countChipClass(tooltips);
  const buttons = [];
  for (const { count, id, top } of items) {
    if (count <= 0) continue;
    buttons.push(
      <li key={id}>
        <button
          aria-label={`${count} references on block`}
          className={`pointer-events-auto absolute right-0 flex min-h-11 min-w-11 items-center justify-center rounded-full text-xs font-semibold ${countChip}${tooltips ? "" : " border"}`}
          data-block-references={id}
          onClick={() => {
            onFilterBlock(id);
            onFocusBlock(id);
          }}
          style={{ top: `${top}px` }}
          type="button"
        >
          {count}
        </button>
      </li>
    );
  }
  if (buttons.length === 0) return null;
  return (
    <aside
      aria-label="Block references"
      className="pointer-events-none absolute top-0 right-0 z-10 w-8"
    >
      {/* One item per block, each button placed against the aside at its block's height:
          the items are static, so the aside stays the box each button is placed in. */}
      <ul>{buttons}</ul>
    </aside>
  );
}
