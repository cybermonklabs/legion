/** Letting go of the focused row when the reader leaves the issue page's outline, its plan chart
 *  or one of its filters. Its own module so that a reader of the chart alone does not load the
 *  whole outline. */
import { useCallback, useEffect, useRef } from "react";

import { isBlurringKeptSlot, useSetFocusedNode } from "./focused-node";
import { KEEPS_FACTS } from "./identity-block";
import { DETAILS_OR_PHONE_THREAD } from "./margin-slot";
import { type Press, trackPress } from "./press-focus";

export function useReleaseFocus({
  editing,
  onLeave,
}: {
  readonly editing: boolean;
  readonly onLeave: () => void;
}): (event: { currentTarget: HTMLElement; relatedTarget: EventTarget | null }) => void {
  const setFocusedNode = useSetFocusedNode();
  const left = useRef<HTMLElement | null>(null);
  const leave = useRef(onLeave);
  leave.current = onLeave;
  const leftEditing = useRef<HTMLElement | null>(null);
  const press = useRef<Press | undefined>(undefined);
  const inBox = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    const release = () => {
      const tree = left.current;
      if (tree === null) return;
      left.current = null;
      if (!tree.contains(document.activeElement)) leave.current();
    };
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape") release();
    };
    const listening = new AbortController();
    window.addEventListener("keydown", closeOnEscape, { capture: true, signal: listening.signal });
    press.current = trackPress({ onEnd: release, signal: listening.signal, starts: ["mousedown"] });
    return () => {
      listening.abort();
      inBox.current?.abort();
    };
  }, []);
  const keepFacts = useCallback(
    function keep(tree: HTMLElement, to: EventTarget | null) {
      inBox.current?.abort();
      if (to instanceof Node && tree.contains(to)) return;
      if (to instanceof Element && to.closest(DETAILS_OR_PHONE_THREAD) !== null) return;
      const box = to instanceof Element ? to.closest<HTMLElement>(KEEPS_FACTS) : null;
      if (box === null) {
        setFocusedNode(undefined);
        return;
      }
      const watch = new AbortController();
      inBox.current = watch;
      const inTheBox = (next: EventTarget | null) => next instanceof Node && box.contains(next);
      box.addEventListener(
        "focusout",
        (event) => {
          const next = event.relatedTarget;
          if (inTheBox(next)) return;
          if (next !== null) {
            keep(tree, next);
            return;
          }
          queueMicrotask(() => {
            const settled = document.activeElement;
            if (!watch.signal.aborted && !inTheBox(settled)) keep(tree, settled);
          });
        },
        { signal: watch.signal }
      );
    },
    [setFocusedNode]
  );
  const letGo = useCallback(
    (tree: HTMLElement, to: EventTarget | null) => {
      if (to instanceof Node && tree.contains(to)) return;
      if (press.current?.pressing !== true) {
        left.current = null;
        onLeave();
      } else {
        left.current = tree;
      }
      keepFacts(tree, to);
    },
    [keepFacts, onLeave]
  );
  useEffect(() => {
    const tree = leftEditing.current;
    if (editing || tree === null) return;
    leftEditing.current = null;
    letGo(tree, document.activeElement);
  }, [editing, letGo]);
  return useCallback(
    (event: { currentTarget: HTMLElement; relatedTarget: EventTarget | null }) => {
      if (isBlurringKeptSlot()) return;
      if (editing) {
        leftEditing.current = event.currentTarget;
        return;
      }
      letGo(event.currentTarget, event.relatedTarget);
    },
    [editing, letGo]
  );
}
