/** Moving the reader into a tree of rows, and on to one row: the outline's own keys, which the
 *  plan chart takes as well. Its own module so that a reader of the chart does not load the
 *  outline's whole keymap. */

import { useEffect, useRef } from "react";
import type { KeyBinding } from "../../hooks/keymap";
import { focusOnDocument } from "../../lib/roving";
import { bringOnScreen } from "./identity-block";

export interface TreeEntry {
  armed: boolean;
}

export function useTreeEntry(): TreeEntry {
  const entry = useRef<TreeEntry>({ armed: true }).current;
  useEffect(() => {
    const tabbed = (event: KeyboardEvent): void => {
      if (event.key === "Tab" && !focusOnDocument()) entry.armed = false;
    };
    window.addEventListener("keydown", tabbed, true);
    return () => window.removeEventListener("keydown", tabbed, true);
  }, [entry]);
  return entry;
}

export function treeEnterKey({
  entry,
  moveTo,
  rows,
}: {
  readonly entry: TreeEntry;
  readonly rows: () => readonly HTMLElement[];
  readonly moveTo: (index: number) => void;
}): KeyBinding {
  return {
    effect: "moves the reader",
    id: "tree-enter",
    keys: ["Tab", "Shift+Tab"],
    label: "Move into the tree",
    palette: false,
    run: () => {
      entry.armed = false;
      const stop = rows().findIndex((row) => row.tabIndex === 0);
      moveTo(stop === -1 ? 0 : stop);
    },
    when: () => entry.armed && focusOnDocument() && rows().length > 0,
  };
}

export function moveToRow(target: HTMLElement, options?: FocusOptions): void {
  if (target.contains(document.activeElement)) bringOnScreen(target);
  target.focus(options);
}
