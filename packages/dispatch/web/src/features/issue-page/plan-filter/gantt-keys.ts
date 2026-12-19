import type { RefObject } from "react";

import { useKeymap } from "../../shell/keymap";
import { moveToRow, treeEnterKey } from "../useTreeKeymap";
import type { GanttLine } from "./plan-order";

/**
 * The Gantt chart's keys (`GanttChart.tsx`), over its rows as the browser holds them: the
 * outline's own keys, under the ids the outline registers them with (`useTreeKeymap.ts`), so `?`
 * names each once.
 */

/** Every row of the chart, a bar row and a cycle's, in the order it is drawn. */
export const CHART_ROW = "[data-plan-bar-row], [data-plan-cycle-row]";

/** One place the chart draws: its line, the key its focus and its tab stop are held under, and
 *  the key of the row it stands for, which is the row's own, or for a cycle the row its row gives
 *  to the caller's handlers. */
export interface DrawnPlace {
  readonly key: string;
  readonly line: GanttLine;
  readonly stands: string;
}

/** The chart's keys over `places`, the rows `chart` draws, in their order. Enter on a row is
 *  `onEnterRow`'s, by the row it stands for, and Escape from a row is the page's while
 *  `holdsEscape`. */
export function useGanttKeys({
  chart,
  holdsEscape,
  onEnterRow,
  places,
}: {
  readonly chart: RefObject<HTMLDivElement | null>;
  readonly holdsEscape: boolean;
  readonly onEnterRow: (key: string) => void;
  readonly places: readonly DrawnPlace[];
}): void {
  /** The chart's rows as the browser holds them, bar rows and cycles, in the order of `places`. */
  const items = (): HTMLElement[] => [
    ...(chart.current?.querySelectorAll<HTMLElement>(CHART_ROW) ?? []),
  ];
  /** Which of `held` the reader is on, a link inside it included, or -1 when on none. */
  const at = (held: readonly HTMLElement[]): number => {
    const active = document.activeElement;
    return active === null ? -1 : held.findIndex((row) => row === active || row.contains(active));
  };
  /** Whether the reader is reading: on the page itself, or on a row of the chart. */
  const reading = (): boolean =>
    document.activeElement === null ||
    document.activeElement === document.body ||
    at(items()) !== -1;
  /** The first bar row of `held` past `from`, going `by` rows at a time, or `from` itself where
   *  there is none, so a move key at the chart's end stays on the row it is on, as the outline's
   *  move keys stop at its ends: the keys that move the reader pass over a cycle's row. */
  const barFrom = (held: readonly HTMLElement[], from: number, by: 1 | -1): number => {
    for (let index = from + by; index >= 0 && index < held.length; index += by) {
      if (held[index]?.hasAttribute("data-plan-bar-row") === true) return index;
    }
    return from;
  };
  /** The outline's move to the `index`th of `held` (`useTreeKeymap.ts`'s `moveToRow`). */
  const moveTo = (held: readonly HTMLElement[], index: number): void => {
    const target = held[index];
    if (target !== undefined) moveToRow(target, { preventScroll: true });
  };
  useKeymap("issue", [
    // The chart is one tab stop: Tab from the page itself enters it at that stop, the row the
    // reader last stood on, by the outline's own key (`useTreeKeymap.ts`'s `treeEnterKey`), so
    // after Escape the same Tab goes back to the row under either drawing.
    treeEnterKey({ moveTo: (index) => moveTo(items(), index), rows: items }),
    {
      effect: "moves the reader",
      id: "tree-next",
      keys: ["j", "ArrowDown"],
      label: "Move to the next row",
      palette: false,
      run: () => {
        const held = items();
        moveTo(held, barFrom(held, at(held), 1));
      },
      when: () => reading() && items().length > 0,
    },
    {
      // Up from the page itself goes to the first bar row, as down does.
      effect: "moves the reader",
      id: "tree-previous",
      keys: ["k", "ArrowUp"],
      label: "Move to the previous row",
      palette: false,
      run: () => {
        const held = items();
        const on = at(held);
        moveTo(held, on === -1 ? barFrom(held, -1, 1) : barFrom(held, on, -1));
      },
      when: () => reading() && items().length > 0,
    },
    {
      effect: "moves the reader",
      id: "tree-first",
      keys: "Home",
      label: "Move to the first row",
      palette: false,
      run: () => {
        const held = items();
        moveTo(held, barFrom(held, -1, 1));
      },
      when: () => at(items()) !== -1,
    },
    {
      effect: "moves the reader",
      id: "tree-last",
      keys: "End",
      label: "Move to the last row",
      palette: false,
      run: () => {
        const held = items();
        moveTo(held, barFrom(held, held.length, -1));
      },
      when: () => at(items()) !== -1,
    },
    {
      // The links of a row - a statement a step serves, a task a cycle lists - are in no tab
      // order of their own and the chart is one tab stop, so a key reaches them; Enter on the
      // link it left the focus on is the browser's own. The link is focused as the outline's f
      // focuses one, letting the browser bring it on screen, so a row the reader scrolled away
      // does not keep its link off screen.
      effect: "moves the reader",
      id: "tree-link",
      keys: "f",
      label: "Move to the next link on the focused row",
      palette: false,
      run: () => {
        const held = items();
        const links = [...(held[at(held)]?.querySelectorAll<HTMLElement>("a[href]") ?? [])];
        const on = links.indexOf(document.activeElement as HTMLElement);
        links[(on + 1) % links.length]?.focus();
      },
      when: () => {
        const held = items();
        return (held[at(held)]?.querySelector("a[href]") ?? null) !== null;
      },
    },
    {
      // Enter on a row is the caller's, by the row it stands for: the Plan view goes to a task in
      // the conversation, where it is edited, and nowhere from any other row. On a link inside
      // the row Enter is the link's own.
      effect: "moves the reader",
      id: "tree-edit",
      keys: "Enter",
      label: "Go to the focused step in the conversation",
      palette: false,
      run: () => {
        const place = places[items().indexOf(document.activeElement as HTMLElement)];
        if (place !== undefined) onEnterRow(place.stands);
      },
      when: () => items().includes(document.activeElement as HTMLElement),
    },
    {
      // From a link the reader reached inside a row, Escape gives the row back, since the row
      // is where the keys that move through the chart are; from the row itself it leaves the
      // chart, once the page has taken Escape for itself, which comes first in the key table's
      // order. The outline's own Escape, under its id (`useTreeKeymap.ts`'s `tree-leave`).
      effect: "moves the reader",
      id: "tree-leave",
      keys: "Escape",
      label: "Leave the control, then the tree",
      palette: false,
      run: () => {
        const held = items();
        const active = document.activeElement as HTMLElement | null;
        if (active !== null && held.includes(active)) {
          active.blur();
          return;
        }
        moveTo(held, at(held));
      },
      when: () => {
        const held = items();
        const onRow = held.includes(document.activeElement as HTMLElement);
        return at(held) !== -1 && !(holdsEscape && onRow);
      },
    },
  ]);
}
