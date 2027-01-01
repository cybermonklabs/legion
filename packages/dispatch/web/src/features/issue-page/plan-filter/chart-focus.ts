import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef } from "react";

import { moveTheScroll } from "../../doc/readers-place";
import type { KeyBinding } from "../../shell/keymap";
import { focusOnDocument } from "../../shell/roving";
import { isBlurringKeptSlot } from "../focused-node";
import { bringOnScreen, partToPlace, useHeldInRoom } from "../identity-block";
import { DETAILS_ATTRIBUTE } from "../margin-slot";
import { type Press, trackPress } from "../press-focus";

export function useReleaseFocus(
  onLeave: () => void
): (event: { currentTarget: HTMLElement; relatedTarget: EventTarget | null }) => void {
  const left = useRef<HTMLElement | null>(null);
  const press = useRef<Press | undefined>(undefined);
  useEffect(() => {
    const release = () => {
      const tree = left.current;
      if (tree === null) return;
      left.current = null;
      if (!tree.contains(document.activeElement)) onLeave();
    };
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape") release();
    };
    const listening = new AbortController();
    window.addEventListener("keydown", closeOnEscape, { capture: true, signal: listening.signal });
    press.current = trackPress({ onEnd: release, signal: listening.signal, starts: ["mousedown"] });
    return () => listening.abort();
  }, [onLeave]);
  return useCallback(
    ({ currentTarget: tree, relatedTarget: to }) => {
      if (isBlurringKeptSlot() || (to instanceof Node && tree.contains(to))) return;
      if (press.current?.pressing === true) {
        left.current = tree;
        return;
      }
      left.current = null;
      onLeave();
    },
    [onLeave]
  );
}

export function useRowOnScreen(row: RefObject<HTMLElement | null>, focused: boolean): () => void {
  const seen = useHeldInRoom(row, focused);
  const pressed = useRef(false);
  const press = () => {
    pressed.current = true;
    const ended = new AbortController();
    const release = () => {
      pressed.current = false;
      ended.abort();
    };
    window.addEventListener("pointerup", release, { capture: true, signal: ended.signal });
    window.addEventListener("pointercancel", release, { capture: true, signal: ended.signal });
  };
  useLayoutEffect(() => {
    const element = row.current;
    if (!focused || element === null) return;
    const place = () => {
      if (pressed.current) return;
      const part = partToPlace(element, seen.current);
      bringOnScreen(part);
      belowWhatStays(part);
    };
    place();
    if (typeof ResizeObserver === "undefined") return;
    const grown = new ResizeObserver(place);
    grown.observe(element);
    return () => grown.disconnect();
  }, [focused, row, seen]);
  return press;
}

const BELOW_WHAT_STAYS = 8;

function belowWhatStays(element: HTMLElement): void {
  if (element.closest(`aside[${DETAILS_ATTRIBUTE}]`) !== null) return;
  const stays = Number.parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop);
  if (!Number.isFinite(stays)) return;
  const top = element.getBoundingClientRect().top;
  if (top < stays) moveTheScroll(element, top - stays - BELOW_WHAT_STAYS);
}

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
