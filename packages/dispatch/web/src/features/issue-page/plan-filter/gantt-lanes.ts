import type { OneLineBox } from "../one-line-box";
import type { GanttAxis, GanttTick } from "./gantt-time";

export type HeadMark = "checked" | "due" | "finish" | "now";

/** Where a mark's words stand on an axis `axis` px wide, in px: they end at the mark's line `at`,
 *  or start at it where the line stands in the axis's first third, and stay inside the axis. */
export function wordsSpan(
  at: number,
  width: number,
  axis: number
): { readonly from: number; readonly to: number } {
  if (at < axis / 3) {
    const from = Math.max(0, at);
    return { from, to: from + width };
  }
  const to = Math.min(at, axis);
  return { from: Math.max(0, to - width), to };
}

/** The ticks whose words a pane's one-line head row `box` wide draws: those that meet, within a
 *  quarter of a rem, none of the marks' words (`marks`, each at its time with its words), which
 *  stand where `wordsSpan` puts them. A tick's words end at its line. */
export function paneTicks(
  axis: GanttAxis,
  box: OneLineBox,
  wordsOf: (tick: GanttTick) => string,
  marks: readonly (readonly [number, string])[]
): readonly GanttTick[] {
  const x = (at: number) => ((at - axis.from) / (axis.to - axis.from)) * box.width;
  const gap = box.rem / 4;
  const held = marks.map(([at, words]) =>
    wordsSpan(x(at), box.widthOf(words, 0.75, 600) + box.rem / 2, box.width)
  );
  return axis.ticks.filter((tick) => {
    const to = x(tick.at);
    const from = to - box.widthOf(wordsOf(tick), 0.75) - box.rem / 2;
    return held.every((span) => to + gap <= span.from || from >= span.to + gap);
  });
}
