import { type RefObject, useEffect, useState } from "react";

import { useKeymap } from "../../shell/keymap";
import { bringOnScreen } from "../identity-block";
import { treeEnterKey, useTreeEntry } from "./tree-entry";

export const TIMELINE_ROW = "[data-timeline-task]";

const ROW_STOPS = "a[href], [data-timeline-run]";

const MODIFIER_KEYS = new Set(["Alt", "AltGraph", "CapsLock", "Control", "Meta", "Shift"]);

export function useKeysPressed(): boolean {
  const [pressed, setPressed] = useState(false);
  useEffect(() => {
    const keyDown = (event: KeyboardEvent) => {
      if (event.altKey || event.ctrlKey || event.metaKey || MODIFIER_KEYS.has(event.key)) return;
      setPressed(true);
    };
    const pointerDown = () => setPressed(false);
    window.addEventListener("keydown", keyDown, true);
    window.addEventListener("pointerdown", pointerDown, true);
    return () => {
      window.removeEventListener("keydown", keyDown, true);
      window.removeEventListener("pointerdown", pointerDown, true);
    };
  }, []);
  return pressed;
}

export function useTimelineKeys({
  holdsEscape,
  list,
  onEnter,
  pageKeys,
}: {
  readonly holdsEscape: boolean;
  readonly list: RefObject<HTMLDivElement | null>;
  readonly onEnter: (key: string) => void;
  readonly pageKeys: boolean;
}): void {
  const rows = (): HTMLElement[] => [
    ...(list.current?.querySelectorAll<HTMLElement>(TIMELINE_ROW) ?? []),
  ];
  const at = (held: readonly HTMLElement[]): number => {
    const active = document.activeElement;
    return active === null ? -1 : held.findIndex((row) => row === active || row.contains(active));
  };
  const reading = (): boolean =>
    at(rows()) !== -1 ||
    (pageKeys && (document.activeElement === null || document.activeElement === document.body));
  const entry = useTreeEntry();
  const moveTo = (held: readonly HTMLElement[], index: number): void => {
    const target = held[Math.max(0, Math.min(held.length - 1, index))];
    if (target === undefined) return;
    target.focus({ preventScroll: true });
    bringOnScreen(target);
  };
  useKeymap("issue", [
    ...(pageKeys ? [treeEnterKey({ entry, moveTo: (index) => moveTo(rows(), index), rows })] : []),
    {
      effect: "moves the reader",
      id: "tree-next",
      keys: ["j", "ArrowDown"],
      label: "Move to the next row",
      palette: false,
      run: () => {
        const held = rows();
        moveTo(held, at(held) + 1);
      },
      when: () => reading() && rows().length > 0,
    },
    {
      effect: "moves the reader",
      id: "tree-previous",
      keys: ["k", "ArrowUp"],
      label: "Move to the previous row",
      palette: false,
      run: () => {
        const held = rows();
        const on = at(held);
        moveTo(held, on === -1 ? 0 : on - 1);
      },
      when: () => reading() && rows().length > 0,
    },
    {
      effect: "moves the reader",
      id: "tree-first",
      keys: "Home",
      label: "Move to the first row",
      palette: false,
      run: () => moveTo(rows(), 0),
      when: () => at(rows()) !== -1,
    },
    {
      effect: "moves the reader",
      id: "tree-last",
      keys: "End",
      label: "Move to the last row",
      palette: false,
      run: () => {
        const held = rows();
        moveTo(held, held.length - 1);
      },
      when: () => at(rows()) !== -1,
    },
    {
      effect: "moves the reader",
      id: "tree-link",
      keys: "f",
      label: "Move to the next link or run on the focused row",
      palette: false,
      run: () => {
        const held = rows();
        const stops = [...(held[at(held)]?.querySelectorAll<HTMLElement>(ROW_STOPS) ?? [])];
        const on = stops.indexOf(document.activeElement as HTMLElement);
        stops[(on + 1) % stops.length]?.focus();
      },
      when: () => {
        const held = rows();
        return (held[at(held)]?.querySelector(ROW_STOPS) ?? null) !== null;
      },
    },
    {
      effect: "moves the reader",
      id: "tree-edit",
      keys: "Enter",
      label: "Go to the focused step in the conversation",
      palette: false,
      run: () => {
        const key = (document.activeElement as HTMLElement | null)?.dataset.timelineTask;
        if (key !== undefined) onEnter(key);
      },
      when: () => rows().includes(document.activeElement as HTMLElement),
    },
    {
      effect: "moves the reader",
      id: "tree-leave",
      keys: "Escape",
      label: "Leave the control, then the tree",
      palette: false,
      run: () => {
        const held = rows();
        const active = document.activeElement as HTMLElement | null;
        if (active !== null && held.includes(active)) {
          entry.armed = true;
          active.blur();
          return;
        }
        moveTo(held, at(held));
      },
      when: () => {
        const held = rows();
        const onRow = held.includes(document.activeElement as HTMLElement);
        return at(held) !== -1 && !(holdsEscape && onRow);
      },
    },
  ]);
}
