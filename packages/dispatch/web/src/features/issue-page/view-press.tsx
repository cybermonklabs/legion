import { type Query, type QueryClient, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { flushSync } from "react-dom";

import { afterPaint, askForTask, holdSlices } from "./drawn-in-slices";
import type { Preset } from "./page-words";
import { isFilter } from "./presets";
import { readOut } from "./tree-read/tree-read";

/**
 * A press on the view row (R2; the plan's state table "A press on a view whose rows need a read").
 *
 * The press's handler has sent the reads of the view that no one had sent (`tree-read.ts`'
 * `startPressedViewRead`). Where none of them is out with no answer held, the press moves the
 * address at once, and its commit, in the task of its event, draws the view's first screen from
 * what the page holds, a read the load sent and that is still out included, which the view draws
 * as loading itself. But a filter draws from the outline's whole tree, and draws nothing while
 * that tree is still being built (`useIssueTree.ts`' first screen's prefix and the slices of the
 * rest, during the load): a press on a filter then is made as one whose read is out, with no read
 * to wait on. Where one is out, the press's commit has the control read as current and the
 * view's place read busy, with
 * the view the press left still drawn as it was and drawing no further row (`holdSlices`). Once
 * the press's frame is painted, or once those reads answer where they answer first, the view the
 * press left goes off the page in a task of its own (`ViewPress.left`), its place still busy, and
 * the next task moves the address: one commit takes the busy mark off and draws the view
 * pressed, in its loading state while its read is out, or its first screen where the read has
 * answered. So taking the old view down and drawing the new one are never one task. A press on
 * another view while one waits replaces it, and the answer the first waited on is kept for its
 * view.
 *
 * So no render of the view is split over tasks, between which a read's answer or a slice would
 * start it again. The view pressed and whether the view left is off, while one waits, are a store
 * of their own rather than a context's value: only the view row and the stage's box read them
 * (`usePendingView`, `useViewLeft`), and a change of them makes React walk no other part of the
 * page.
 *
 * While a press waits on its view's reads, what a reader beside the view works out of reads that
 * answer meanwhile - the header's count of what waits on the reader - is held as it was when the
 * press was made (`useHeldWhilePressed`), and let go in one task at background priority once the
 * stage says the view the address moved to has drawn from its reads, painted (`drawn`): so the
 * view pressed is drawn first, and the work of those answers comes after it (load cut 2). The
 * hold is a store of its own too, and a holder is drawn again only as a hold is let go, so a
 * press's commit draws none.
 */
export interface ViewPress {
  /** Turns `to` on by `move`, which moves the address: at once where none of `sent`, the reads the
   *  press sent, is out with no answer held and, where `to` is a filter, the outline's tree is
   *  built (`treeBuilding`); and else in two tasks after the press's frame. */
  readonly press: (to: Preset, move: () => void, sent: readonly Query[]) => void;
  /** The view a press turned on while it waits on that view's reads; undefined while none does. */
  readonly pending: () => Preset | undefined;
  /** Whether the view a waiting press left is off the page, its place empty until the address
   *  moves. */
  readonly left: () => boolean;
  /** Calls `listener` each time `pending`, `left`, `moved` or `letGo` changes; answers how to
   *  stop. */
  readonly subscribe: (listener: () => void) => () => void;
  /** Whether a press holds what readers beside the view work out of reads that answer while it
   *  waits (`useHeldWhilePressed`): from a press that waits on its view's reads until the stage
   *  says the view the address moved to has drawn from its reads, painted (`drawn`). */
  readonly holding: () => boolean;
  /** How many holds have been let go: a holder is drawn again as one is, not as one begins. */
  readonly letGo: () => number;
  /** How many times a press moved the address while one waited, so the stage says `drawn` after
   *  each such move, whichever view it draws. */
  readonly moved: () => number;
  /** The stage's word that the view the address draws has drawn from its reads, painted
   *  (`slots/stage.tsx`' `TellWhenSettled`): a hold no press waits on any more is let go in one
   *  task at background priority (`askForTask`), after the page's work at user-visible priority,
   *  and every holder is drawn again in that task. */
  readonly drawn: () => void;
  /** The page's tree owner says whether the outline's tree is still being built
   *  (`useTellTreeBuilding`), which a press on a filter reads. */
  readonly treeBuilding: (building: boolean) => void;
}

/** The page's press, with how to call its wait off. */
interface PagePress extends ViewPress {
  readonly stop: () => void;
}

const ViewPressContext = createContext<ViewPress | undefined>(undefined);

/** The page's one press on the view row, for the view row's controls and the stage's box. */
export function ViewPressProvider({ children }: { children: ReactNode }): ReactNode {
  const queryClient = useQueryClient();
  const [press] = useState(() => pagePress(queryClient));
  useEffect(
    () => () => {
      press.stop();
      holdSlices(false);
    },
    [press]
  );
  return <ViewPressContext.Provider value={press}>{children}</ViewPressContext.Provider>;
}

/** A press and its one wait. */
function pagePress(queryClient: QueryClient): PagePress {
  let pending: Preset | undefined;
  let left = false;
  let stopWait: (() => void) | undefined;
  // The press's hold (`ViewPress.holding`), the holds let go, the moves a waiting press made, and
  // how to call off the task that lets the hold go.
  let holding = false;
  let letGo = 0;
  let moved = 0;
  let release: (() => void) | undefined;
  // Whether the outline's tree is still being built (`ViewPress.treeBuilding`).
  let building = false;
  const listeners = new Set<() => void>();
  const tell = () => {
    for (const listener of listeners) listener();
  };
  // While a press waits, the view it left draws no row (`holdSlices`).
  const setPending = (to: Preset | undefined) => {
    if (to === pending) return;
    pending = to;
    holdSlices(to !== undefined);
    tell();
  };
  const setLeft = (off: boolean) => {
    if (off === left) return;
    left = off;
    tell();
  };
  const stop = () => {
    stopWait?.();
    stopWait = undefined;
  };
  const press: PagePress = {
    drawn: () => {
      if (!holding || pending !== undefined || release !== undefined) return;
      release = askForTask(() => {
        release = undefined;
        holding = false;
        letGo += 1;
        flushSync(tell);
        performance.mark(HOLD_LET_GO_MARK);
      }, "background");
    },
    holding: () => holding,
    left: () => left,
    letGo: () => letGo,
    moved: () => moved,
    pending: () => pending,
    press: (to, move, sent) => {
      stop();
      const out = sent.filter(readOut);
      if (out.length === 0 && !(building && isFilter(to))) {
        if (pending !== undefined) {
          moved += 1;
          flushSync(() => {
            setPending(undefined);
            setLeft(false);
            move();
          });
        } else {
          move();
        }
        return;
      }
      // What readers beside the view work out of reads that answer while this press waits is held
      // until the view it moves to has drawn (`useHeldWhilePressed`); `setPending` tells them.
      release?.();
      release = undefined;
      holding = true;
      performance.mark(HOLD_BEGUN_MARK);
      setPending(to);
      let leaving = false;
      // The view pressed, in the task after the one that took the view left off the page.
      const arrive = () => {
        leaving = true;
        stopWait = undefined;
        moved += 1;
        flushSync(() => {
          setPending(undefined);
          setLeft(false);
          move();
        });
      };
      // The view left goes off the page in a task of its own, its place still busy, and the view
      // pressed is drawn in the next, ahead of the page's work asked for at background priority -
      // its publication of the tree, its slices, its counts.
      const leave = () => {
        if (leaving) return;
        leaving = true;
        stop();
        flushSync(() => setLeft(true));
        stopWait = askForTask(arrive);
      };
      // Once the press's own loading frame is painted, take the old view down and then mount the
      // new view in its loading state while the read is still in flight, so neither the old view's
      // unmount nor its remaining work runs after the read answers. If the read answers before
      // that frame, take it down in the task of that answer. A read refused before that frame
      // leaves the view no rows to draw, only its failed read's line, so the address moves at
      // once in the task of the refusal, as it did before the split. A press on a filter while
      // the outline's tree is still built has no read out, and waits on that frame alone.
      const cancelLeave = afterPaint(leave);
      const unsubscribe = queryClient.getQueryCache().subscribe((event) => {
        if (event.type !== "updated" || !out.includes(event.query) || out.some(readOut)) return;
        stop();
        const refused = out.some((query) => query.state.data === undefined);
        queueMicrotask(refused ? () => leaving || arrive() : leave);
      });
      stopWait = () => {
        cancelLeave();
        unsubscribe();
      };
    },
    stop,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    treeBuilding: (to) => {
      building = to;
    },
  };
  return press;
}

/** The page's press on the view row, or undefined outside the page (`ViewPressProvider`), where a
 *  press moves the address at once. */
export function useViewPress(): ViewPress | undefined {
  return useContext(ViewPressContext);
}

/** The view a press turned on while it waits on that view's reads (`ViewPress.pending`);
 *  undefined while none does, and outside the page. */
export function usePendingView(): Preset | undefined {
  const press = useViewPress();
  return useSyncExternalStore(press?.subscribe ?? NO_SUBSCRIPTION, press?.pending ?? NO_PENDING);
}

/** Whether the view a waiting press left is off the page (`ViewPress.left`), so the stage's box
 *  draws nothing in its place; false outside the page. */
export function useViewLeft(): boolean {
  const press = useViewPress();
  return useSyncExternalStore(press?.subscribe ?? NO_SUBSCRIPTION, press?.left ?? NOT_LEFT);
}

/**
 * `value` as a reader beside the view works it out: `value` itself while no press holds
 * (`ViewPress.holding`), and while one does, the value it held as the hold began, so what the
 * reader works out of reads that answer while a press waits is worked out once the view pressed
 * has drawn, in the task that lets the hold go (`ViewPress.drawn`), and not in the commits of
 * those answers. A press's own commit draws no holder again: a holder is drawn again as a hold is
 * let go (`letGo`), and not as one begins. Outside the page, and while no press is made, it is
 * `value` itself, in the same render.
 */
export function useHeldWhilePressed<T>(value: T): T {
  const press = useViewPress();
  useSyncExternalStore(press?.subscribe ?? NO_SUBSCRIPTION, press?.letGo ?? NONE);
  const held = useRef(value);
  if (press?.holding() !== true) held.current = value;
  return held.current;
}

/** How many times a press moved the address while one waited (`ViewPress.moved`); none outside
 *  the page. */
export function usePressMoves(): number {
  const press = useViewPress();
  return useSyncExternalStore(press?.subscribe ?? NO_SUBSCRIPTION, press?.moved ?? NONE);
}

/** Tells the page's press whether the outline's tree is still being built
 *  (`ViewPress.treeBuilding`): the page's tree owner calls it with its tree's `building`
 *  (`issue-tree-owner.tsx`), so a press reads it as of the owner's last commit. Nothing outside
 *  the page. */
export function useTellTreeBuilding(building: boolean): void {
  const press = useViewPress();
  useLayoutEffect(() => {
    if (press === undefined) return undefined;
    press.treeBuilding(building);
    return () => press.treeBuilding(false);
  }, [building, press]);
}

const NO_SUBSCRIPTION = () => () => {};
const NO_PENDING = () => undefined;
const NOT_LEFT = () => false;
const NONE = () => 0;

/** The marks the page sets as a press begins to hold what readers beside the view work out
 *  (`useHeldWhilePressed`), in the press's own task, and as it lets that go, in the task that
 *  draws it again (`ViewPress.drawn`): the window in which the load rows read the boxes of the
 *  header and the stage, from a press that holds to the frame that paints what it let go
 *  (`e2e/issue-page-load.e2e.ts`, Row 5). */
export const HOLD_BEGUN_MARK = "view-press-hold";
export const HOLD_LET_GO_MARK = "view-press-hold-let-go";
