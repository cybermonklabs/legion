import { createContext, type ReactNode, useCallback, useContext, useState } from "react";

import type { Actor, DisplayTree } from "../../api/types";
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
export const OutlineSidebarOpenContext = createContext(true);

type SetFocusedNode = {
  (node: FocusedNode | undefined): void;
  (node: undefined, onlyIfCurrent: FocusedNode): void;
};

const SetFocusedNodeContext = createContext<SetFocusedNode>(() => {});

const LastFocusedIdContext = createContext<string | undefined>(undefined);

export function FocusedNodeProvider({ children }: { children: ReactNode }): ReactNode {
  const [focused, setFocused] = useState<FocusedNode | undefined>(undefined);
  const [lastId, setLastId] = useState<string | undefined>(undefined);
  const setFocusedNode = useCallback<SetFocusedNode>(
    (node: FocusedNode | undefined, onlyIfCurrent?: FocusedNode) => {
      if (onlyIfCurrent === undefined) {
        setFocused(node);
        if (node !== undefined) setLastId(node.id);
      } else {
        setFocused((current) => (current === onlyIfCurrent ? undefined : current));
      }
    },
    []
  );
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

export function useSetFocusedNode(): SetFocusedNode {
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
