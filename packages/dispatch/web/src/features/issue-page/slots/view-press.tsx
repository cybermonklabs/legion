import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useState,
  useSyncExternalStore,
} from "react";

import type { Preset } from "../page-words";

/**
 * A press of a view control that the page's stage took (`useTakeViewPress`) and has not followed
 * yet: the view it turns on (`preset`), that view's address (`to`), the following of the address
 * it was made at (`from`, `useFollowing`), and what hands the press back to the browser timings
 * as the start of the navigation its move makes (`handBack`, `takeRoutePress`), which they then
 * time as one made in the press's handler. It holds for that following alone: the address
 * followed anew - by the press's own move, a chord, a link, Back - ends it.
 */
export interface ViewPress {
  readonly from: string;
  readonly handBack: () => void;
  readonly preset: Preset;
  readonly to: string;
}

/**
 * One issue page's press of a view control: the press its stage took and has not followed yet,
 * and what the stage drawn does with a press of one of the page's view controls. The stage reads
 * and writes it outside render, in the press's handler and in what follows the press
 * (`slots/stage.tsx`'s `useTakeViewPresses` and `useFollowPress`); the stage and the view row
 * draw the press they read through `useViewPress`.
 */
export interface ViewPresses {
  /** The press the stage took and has not followed yet, or undefined for none. */
  readonly held: () => ViewPress | undefined;
  /** Sets the press to `press`, or to none where it is undefined, and tells every reader of the
   *  press (`useViewPress`). */
  readonly set: (press: ViewPress | undefined) => void;
  /** Tells `listener` of each change of the press until the function it answers is called. */
  readonly subscribe: (listener: () => void) => () => void;
  /** What the stage drawn does with a press of one of the page's view controls, given the view
   *  it turns on and that view's address, answering whether it took it (`useTakeViewPresses`):
   *  undefined while no stage is drawn. */
  take: ((preset: Preset, to: string) => boolean) | undefined;
}

/** A new store of a page's press, with no press held and no stage's `take`. Its functions hold
 *  no `this`, so each can be passed alone. */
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

/** Holds one issue page's press of a view control (`ViewPresses`) above the two slots that share
 *  it: the stage, which takes and follows it, and the view row, which hands the stage each press
 *  of its controls and draws the view the press turns on. `slots/providers.tsx` draws it anew for
 *  each issue. */
export function ViewPressProvider({ children }: { children: ReactNode }): ReactNode {
  const [presses] = useState(createViewPresses);
  return <ViewPressContext.Provider value={presses}>{children}</ViewPressContext.Provider>;
}

/** The page's press of a view control (`ViewPressProvider`), for the stage, which reads and
 *  writes it outside render. */
export function useViewPresses(): ViewPresses {
  const presses = useContext(ViewPressContext);
  if (presses === undefined) {
    throw new Error("the stage or the view row is drawn outside `ViewPressProvider`");
  }
  return presses;
}

/**
 * The press of a view control that the page's stage took at `following`, the following of the
 * address the caller draws, and has not followed yet: undefined for none, and for one an address
 * followed since has ended. From that press's commit until its move, the view row draws the view
 * it turns on as the one on (`slots/view-row.tsx`) and the stage draws that view's loading line.
 */
export function useViewPress(following: string): ViewPress | undefined {
  const { held, subscribe } = useViewPresses();
  const press = useSyncExternalStore(subscribe, held);
  return press?.from === following ? press : undefined;
}

/**
 * What hands a press of one of the page's view controls - one that turns on `preset`, whose
 * address is `to` - to the page's stage, and answers whether the stage took it. A press the stage
 * takes is acknowledged in its own commit - its control drawn on, its view's loading line - from
 * that press alone, and the stage follows `to` a frame and a task later, in the task that mounts
 * the view, or at the reader's next act where that comes first (`slots/stage.tsx`'s
 * `useViewMount` and `useFollowPress`): neither the router's move nor what reads the address
 * draws in the press's task. Where it answers false - no stage is drawn, or the press draws no
 * loading line (`useTakeViewPresses`) - the caller goes to `to` itself, at once.
 */
export function useTakeViewPress(): (preset: Preset, to: string) => boolean {
  const presses = useViewPresses();
  return useCallback(
    (preset: Preset, to: string) => presses.take?.(preset, to) === true,
    [presses]
  );
}
