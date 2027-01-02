import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useState,
  useSyncExternalStore,
} from "react";

import { type ValueStore, valueStore } from "../../../lib/value-store";
import type { Preset } from "../page-words";

export interface ViewPress {
  readonly from: string;
  readonly handBack: () => void;
  readonly preset: Preset;
  readonly to: string;
}

export interface ViewPresses extends ValueStore<ViewPress | undefined> {
  take: ((preset: Preset, to: string) => boolean) | undefined;
}

function createViewPresses(): ViewPresses {
  return { ...valueStore<ViewPress | undefined>(undefined), take: undefined };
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
  const { get, subscribe } = useViewPresses();
  const press = useSyncExternalStore(subscribe, get);
  return press?.from === following ? press : undefined;
}

export function useTakeViewPress(): (preset: Preset, to: string) => boolean {
  const presses = useViewPresses();
  return useCallback(
    (preset: Preset, to: string) => presses.take?.(preset, to) === true,
    [presses]
  );
}
