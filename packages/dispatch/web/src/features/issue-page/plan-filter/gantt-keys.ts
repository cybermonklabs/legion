import type { RefObject } from "react";

import { useKeymap } from "../../shell/keymap";
import { moveToRow, treeEnterKey } from "../useTreeKeymap";
import type { GanttLine } from "./plan-order";

export const CHART_ROW = "[data-plan-bar-row], [data-plan-cycle-row]";

export interface DrawnPlace {
  readonly key: string;
  readonly line: GanttLine;
  readonly stands: string;
}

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
  const items = (): HTMLElement[] => [
    ...(chart.current?.querySelectorAll<HTMLElement>(CHART_ROW) ?? []),
  ];
  const at = (held: readonly HTMLElement[]): number => {
    const active = document.activeElement;
    return active === null ? -1 : held.findIndex((row) => row === active || row.contains(active));
  };
  const reading = (): boolean =>
    document.activeElement === null ||
    document.activeElement === document.body ||
    at(items()) !== -1;
  const barFrom = (held: readonly HTMLElement[], from: number, by: 1 | -1): number => {
    for (let index = from + by; index >= 0 && index < held.length; index += by) {
      if (held[index]?.hasAttribute("data-plan-bar-row") === true) return index;
    }
    return from;
  };
  const moveTo = (held: readonly HTMLElement[], index: number): void => {
    const target = held[index];
    if (target !== undefined) moveToRow(target, { preventScroll: true });
  };
  useKeymap("issue", [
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
