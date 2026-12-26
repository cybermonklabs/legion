import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useMemo,
  useRef,
  useState,
} from "react";

import type { OutlineRequest } from "./IssueTree";

interface OutlineRequests {
  readonly ask: (id: string | undefined, focusBranch: boolean) => void;
  readonly focusBranch: boolean;
  readonly request: OutlineRequest | undefined;
  readonly setFocusBranch: (next: boolean) => void;
  readonly taken: RefObject<number>;
}

const OutlineRequestContext = createContext<OutlineRequests | undefined>(undefined);

export function OutlineRequestProvider({ children }: { children: ReactNode }): ReactNode {
  const [request, setRequest] = useState<OutlineRequest | undefined>(undefined);
  const [focusBranch, setFocusBranch] = useState(false);
  const taken = useRef(0);
  const ask = useCallback(
    (id: string | undefined, branch: boolean) =>
      setRequest((held) => ({ focusBranch: branch, id, seq: (held?.seq ?? 0) + 1 })),
    []
  );
  const value = useMemo(
    () => ({ ask, focusBranch, request, setFocusBranch, taken }),
    [ask, focusBranch, request]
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
  const own = useRef(0);
  const taken = useContext(OutlineRequestContext)?.taken ?? own;
  return useCallback(
    (request: OutlineRequest) => {
      if (request.seq <= taken.current) return false;
      taken.current = request.seq;
      return true;
    },
    [taken]
  );
}

function askNothing(): void {}

const FOCUS_BRANCH_OFF: readonly [boolean, (next: boolean) => void] = [false, () => {}];
