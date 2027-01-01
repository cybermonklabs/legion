import { createContext, type ReactNode, useCallback, useContext, useMemo, useState } from "react";

import type { OutlineRequest } from "./IssueTree";

interface OutlineRequests {
  readonly ask: (id: string | undefined, focusBranch: boolean) => void;
  readonly focusBranch: boolean;
  readonly request: OutlineRequest | undefined;
  readonly setFocusBranch: (next: boolean) => void;
  readonly take: (request: OutlineRequest) => boolean;
}

const OutlineRequestContext = createContext<OutlineRequests | undefined>(undefined);

export function OutlineRequestProvider({ children }: { children: ReactNode }): ReactNode {
  const [request, setRequest] = useState<OutlineRequest | undefined>(undefined);
  const [focusBranch, setFocusBranch] = useState(false);
  const [take] = useState(takeOnce);
  const ask = useCallback(
    (id: string | undefined, branch: boolean) =>
      setRequest((held) => ({ focusBranch: branch, id, seq: (held?.seq ?? 0) + 1 })),
    []
  );
  const value = useMemo(
    () => ({ ask, focusBranch, request, setFocusBranch, take }),
    [ask, focusBranch, request, take]
  );
  return <OutlineRequestContext.Provider value={value}>{children}</OutlineRequestContext.Provider>;
}

export function useAskOutline(): (id: string | undefined, focusBranch: boolean) => void {
  return useContext(OutlineRequestContext)?.ask ?? askNothing;
}

export function useOutlineRequest(): OutlineRequest | undefined {
  return useContext(OutlineRequestContext)?.request;
}

export function useFocusBranch(): readonly [boolean, (next: boolean) => void] {
  const held = useContext(OutlineRequestContext);
  return held === undefined ? FOCUS_BRANCH_OFF : [held.focusBranch, held.setFocusBranch];
}

export function useTakeOutlineRequest(): (request: OutlineRequest) => boolean {
  const [own] = useState(takeOnce);
  return useContext(OutlineRequestContext)?.take ?? own;
}

function takeOnce(): (request: OutlineRequest) => boolean {
  let taken = 0;
  return (request) => {
    if (request.seq <= taken) return false;
    taken = request.seq;
    return true;
  };
}

function askNothing(): void {}

const FOCUS_BRANCH_OFF: readonly [boolean, (next: boolean) => void] = [false, () => {}];
