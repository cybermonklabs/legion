import type { Actor, DisplayTree } from "@legion/contracts";
import { createContext, type ReactNode, useCallback, useContext, useState } from "react";
import type { TextSource } from "../refs/text-references";
import type { NodeType } from "./page-words";

export interface FocusedNode {
  readonly author?: Actor;
  readonly id: string;
  readonly item?: { readonly id: string; readonly kind: "ask" | "comment" | "message" };
  readonly reference?: string;
  readonly source?: TextSource;
  readonly state?: string;
  readonly text: string;
  readonly tree?: DisplayTree;
  readonly type: NodeType;
}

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
