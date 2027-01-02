import type { ReactNode } from "react";

const FIGURE = "ml-1 inline-block text-xs leading-4 font-normal tabular-nums text-text-muted";

const ROOM: Readonly<Record<number, string>> = {
  2: "min-w-[2ch]",
  3: "min-w-[3ch]",
  4: "min-w-[4ch]",
};

function roomOf(figures: number): string {
  return ROOM[Math.min(Math.max(figures, 2), 4)] ?? "min-w-[2ch]";
}

export function TabCount({
  count,
  kept,
}: {
  count: number | undefined;
  kept?: string | undefined;
}): ReactNode {
  if (count !== undefined && count > 0) {
    return (
      <>
        <span className="sr-only"> </span>
        <span className={`${FIGURE} ${roomOf(2)}`} data-tab-count="">
          {count}
        </span>
      </>
    );
  }
  return (
    <span
      aria-hidden="true"
      className={`${FIGURE} ${roomOf(kept?.length ?? 2)}`}
      data-count-room=""
      data-kept={kept ?? ""}
    />
  );
}
