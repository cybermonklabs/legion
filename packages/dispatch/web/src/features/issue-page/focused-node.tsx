import { createContext, type ReactNode, useCallback, useContext, useRef, useState } from "react";

import type { FocusedNode, OnRowFocus } from "../conversation-tree/focused-row";
import { FOOT_BOX } from "./identity-block";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

const FocusedNodeContext = createContext<FocusedNode | undefined>(undefined);

const SetFocusedNodeContext = createContext<(node: FocusedNode | undefined) => void>(() => {});

const LastFocusedIdContext = createContext<string | undefined>(undefined);

export function FocusedNodeProvider({ children }: { children: ReactNode }): ReactNode {
  const [focused, setFocused] = useState<FocusedNode | undefined>(undefined);
  const [lastId, setLastId] = useState<string | undefined>(undefined);
  const setFocusedNode = useCallback((node: FocusedNode | undefined) => {
    setFocused(node);
    if (node !== undefined) setLastId(node.id);
  }, []);
  return (
    <SetFocusedNodeContext.Provider value={setFocusedNode}>
      <FocusedNodeContext.Provider value={focused}>
        <LastFocusedIdContext.Provider value={lastId}>{children}</LastFocusedIdContext.Provider>
      </FocusedNodeContext.Provider>
    </SetFocusedNodeContext.Provider>
  );
}

export function useFocusedNode(): FocusedNode | undefined {
  return useContext(FocusedNodeContext);
}

export function useLastFocusedNodeId(): string | undefined {
  return useContext(LastFocusedIdContext);
}

export function useSetFocusedNode(): (node: FocusedNode | undefined) => void {
  return useContext(SetFocusedNodeContext);
}

export function useOnRowFocus(): OnRowFocus {
  const setFocusedNode = useSetFocusedNode();
  const inBox = useRef<AbortController | undefined>(undefined);
  return useCallback(
    function keep(row: FocusedNode | undefined, to?: EventTarget | null) {
      inBox.current?.abort();
      if (row !== undefined) {
        setFocusedNode(row);
        return;
      }
      if (isBlurringKeptSlot()) return;
      if (to instanceof Element && to.closest(`[${DETAILS_ATTRIBUTE}]`) !== null) return;
      const box = to instanceof Element ? to.closest<HTMLElement>(FOOT_BOX) : null;
      if (box === null) {
        setFocusedNode(undefined);
        return;
      }
      const watch = new AbortController();
      inBox.current = watch;
      box.addEventListener(
        "focusout",
        (event) => {
          const next = event.relatedTarget;
          if (!(next instanceof Node && box.contains(next))) keep(undefined, next);
        },
        { signal: watch.signal }
      );
    },
    [setFocusedNode]
  );
}

let keptSlotBlurCount = 0;

export function blurForKeptSlot(element: HTMLElement): void {
  try {
    keptSlotBlurCount += 1;
    element.blur();
  } finally {
    keptSlotBlurCount -= 1;
  }
}

export function isBlurringKeptSlot(): boolean {
  return keptSlotBlurCount > 0;
}
