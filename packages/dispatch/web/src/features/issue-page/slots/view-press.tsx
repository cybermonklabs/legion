import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useState,
  useSyncExternalStore,
} from "react";

import type { Preset } from "../page-words";

export interface ViewPress {
  readonly from: string;
  readonly handBack: () => void;
  readonly preset: Preset;
  readonly to: string;
}

export interface ViewPresses {
  readonly held: () => ViewPress | undefined;
  readonly set: (press: ViewPress | undefined) => void;
  readonly subscribe: (listener: () => void) => () => void;
  take: ((preset: Preset, to: string) => boolean) | undefined;
}

function createViewPresses(): ViewPresses {
  let held: ViewPress | undefined;
  const listeners = new Set<() => void>();
  return {
    held: () => held,
    set: (press) => {
      if (held === press) return;
      held = press;
      for (const listener of listeners) listener();
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    take: undefined,
  };
}

const ViewPressContext = createContext<ViewPresses | undefined>(undefined);

export function ViewPressProvider({ children }: { children: ReactNode }): ReactNode {
  const [presses] = useState(createViewPresses);
  return <ViewPressContext.Provider value={presses}>{children}</ViewPressContext.Provider>;
}

export function useViewPresses(): ViewPresses {
  const presses = useContext(ViewPressContext);
  if (presses === undefined) {
    throw new Error("the stage or the view row is drawn outside `ViewPressProvider`");
  }
  return presses;
}

export function useViewPress(following: string): ViewPress | undefined {
  const { held, subscribe } = useViewPresses();
  const press = useSyncExternalStore(subscribe, held);
  return press?.from === following ? press : undefined;
}

export function useTakeViewPress(): (preset: Preset, to: string) => boolean {
  const presses = useViewPresses();
  return useCallback(
    (preset: Preset, to: string) => presses.take?.(preset, to) === true,
    [presses]
  );
}
