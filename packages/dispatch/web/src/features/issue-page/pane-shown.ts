import {
  createContext,
  type EffectCallback,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useState,
} from "react";

/**
 * Whether the Contents pane that holds the caller is shown (`contents-frame.tsx` provides it):
 * false while the pane stands hidden under a view that draws none, in the document with its
 * layout kept, and true everywhere else, the Outline sheet and every part of the page outside the
 * pane included. It is read and heard without a render, so the pane hides and shows again with
 * nothing in it drawn again for that: while it is hidden, what it holds draws nothing at all (the
 * architect's ruling, dispatch://INFRA-6968/comment/1abef78c-6c52-498e-93de-e3b3dccdd366), and a
 * value read as a render that it hid would draw every list it holds again at the press of
 * Threads. Each hook inside the pane that observes, listens or schedules work does none while it
 * is false, and starts again as the pane shows (`whileShown`): the lists' reading of their width
 * (`one-line.ts`'s `useOneLineBox`), the Contents list's chunks (`useRowChunks.ts`) and its
 * scroller's placing (`IssueContents.tsx`'s `useScrollerPlace`). Each store it reads hears no
 * change while it is false (`useSubscribeWhileShown`): the reader's place, the heading line's
 * group and the sections' folds. It is a file of its own, importing nothing of the page, because
 * those hooks serve the views' lists and the page's stores as well as the pane.
 */
export interface PaneShownSignal {
  /** Whether the pane is shown now. */
  readonly shown: () => boolean;
  /** Tells `listener` each time the pane hides or shows again, until the function it returns is
   *  called. */
  readonly subscribe: (listener: () => void) => () => void;
}

/** Outside a pane: shown, and never otherwise. */
const ALWAYS_SHOWN: PaneShownSignal = { shown: () => true, subscribe: () => () => undefined };

export const PaneShown = createContext<PaneShownSignal>(ALWAYS_SHOWN);

/** Whether the Contents pane that holds the caller is shown (`PaneShown`): always outside it. */
export function usePaneShown(): PaneShownSignal {
  return useContext(PaneShown);
}

/**
 * The signal the pane provides (`PaneShown`), shown while `shown`, one for the pane's life. It
 * hides in a layout effect, before the browser paints and before any timer of what the pane holds
 * runs again. It shows again in a passive effect, the pane's own, which runs after every effect of
 * what it holds: so each hook that starts as the pane shows starts with what it drew in the render
 * that showed the pane, and not with what it drew as the pane hid.
 */
export function usePaneShownSignal(shown: boolean): PaneShownSignal {
  const [signal] = useState(() => {
    let now = shown;
    const listeners = new Set<() => void>();
    return {
      set: (next: boolean) => {
        if (next === now) return;
        now = next;
        for (const listener of [...listeners]) listener();
      },
      shown: () => now,
      subscribe: (listener: () => void) => {
        listeners.add(listener);
        return () => {
          listeners.delete(listener);
        };
      },
    };
  });
  useLayoutEffect(() => {
    if (!shown) signal.set(false);
  }, [shown, signal]);
  useEffect(() => {
    if (shown) signal.set(true);
  }, [shown, signal]);
  return signal;
}

/**
 * Runs `start`, an effect's own body, while `pane` is shown: at once where it is shown now, and
 * again each time it shows after it hid; the cleanup `start` returns stops what it started, as the
 * pane hides. The function returned stops it and hears the pane no more, for the cleanup of the
 * effect that calls it.
 */
export function whileShown(pane: PaneShownSignal, start: EffectCallback): () => void {
  let stop: (() => void) | undefined;
  let running = false;
  const follow = () => {
    if (pane.shown() === running) return;
    running = !running;
    if (running) {
      const cleanup = start();
      stop = typeof cleanup === "function" ? cleanup : undefined;
      return;
    }
    stop?.();
    stop = undefined;
  };
  follow();
  const unsubscribe = pane.subscribe(follow);
  return () => {
    unsubscribe();
    stop?.();
  };
}

/**
 * `subscribe`, a store's, as `useSyncExternalStore` takes it, for a reader inside the Contents
 * pane: subscribed only while the pane is shown, so a change of the store while it is hidden draws
 * nothing of the pane again, and telling the reader as the pane shows again, so it reads the store
 * as it is then and draws again only where that differs from what it drew. Outside a pane it is
 * `subscribe` itself. `subscribe` is held by identity, so it is the store's own, never a new one
 * at each render.
 */
export function useSubscribeWhileShown(
  subscribe: (listener: () => void) => () => void
): (listener: () => void) => () => void {
  const pane = usePaneShown();
  return useCallback(
    (listener: () => void) => {
      let subscribing = true;
      const stop = whileShown(pane, () => {
        const unsubscribe = subscribe(listener);
        // Shown again: the store may have changed while it was not heard.
        if (!subscribing) listener();
        return unsubscribe;
      });
      subscribing = false;
      return stop;
    },
    [pane, subscribe]
  );
}
