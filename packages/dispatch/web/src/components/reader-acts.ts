import { useCallback, useEffect, useMemo, useRef } from "react";

import { watchFocusLeaving } from "../features/shell/roving";

/** A key, press, wheel or touch ends the page's own placing of the focus.
 *  See the module doc of `components/focus-place.ts`. */
export const READER_ACTS = ["keydown", "pointerdown", "wheel", "touchstart"] as const;

/** The reader's first act aborts this controller, then calls `then`; any other abort calls nothing.
 *  See the module doc of `components/focus-place.ts`. */
export function abortOnReaderAct(then?: () => void): AbortController {
  const acts = new AbortController();
  for (const type of READER_ACTS) {
    window.addEventListener(
      type,
      () => {
        acts.abort();
        then?.();
      },
      { capture: true, signal: acts.signal }
    );
  }
  return acts;
}

/** Ends on a reader act or a focus outside `stays`, then calls `onEnd`. Aborting the answer
 *  stops both watches without calling `onEnd`. */
export function watchReaderFocus(
  stays: (into: Node) => boolean,
  onEnd?: () => void
): AbortController {
  const acts = abortOnReaderAct(onEnd);
  const stop = watchFocusLeaving(stays, () => {
    acts.abort();
    onEnd?.();
  });
  acts.signal.addEventListener("abort", stop, { once: true });
  return acts;
}

/** One focus landing a reader's own act grants, taken at most once.
 *  See the module doc of `components/focus-place.ts`. */
export interface FocusGrant {
  /** Opens the landing, ending the one before; its signal ends at expiry or consumption so an
   *  opening gesture can share that lifetime. `destination` accepts its own opening stops. */
  readonly grant: (destination?: (into: Node) => boolean) => AbortSignal;
  /** True once while the landing is open, which spends it; false after that. */
  readonly take: () => boolean;
}

/** Grants one landing to what the reader's act draws, watching its source and opening stops.
 *  See the module doc of `components/focus-place.ts`. */
export function useFocusGrant(): FocusGrant {
  const granted = useRef<AbortController | undefined>(undefined);
  const watch = useDelayedFocus();
  return useMemo<FocusGrant>(
    () => ({
      grant: (destination) => {
        const landing = watch((into) => destination?.(into) === true);
        granted.current = landing;
        return landing.signal;
      },
      take: () => {
        const open = granted.current;
        if (open === undefined || open.signal.aborted) return false;
        open.abort();
        return true;
      },
    }),
    [watch]
  );
}

/** Starts a landing at its act and ends the previous one, or the last at unmount; its following's
 *  signal also ends it. `destination` names its stops; see `components/focus-place.ts`'s module doc. */
export function useDelayedFocus(): (
  destination: (into: Node) => boolean,
  following?: AbortSignal
) => AbortController {
  const pending = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => pending.current?.abort(), []);
  return useCallback((destination, following) => {
    pending.current?.abort();
    const source = document.activeElement;
    const landing = watchReaderFocus(
      (into) =>
        into === source || isFollowingFocus(following ?? landing.signal, into) || destination(into)
    );
    pending.current = landing;
    if (following?.aborted === true) landing.abort();
    else {
      following?.addEventListener("abort", () => landing.abort(), {
        once: true,
        signal: landing.signal,
      });
    }
    return landing;
  }, []);
}

let focusingFollowing: AbortSignal | undefined;
let followingTarget: HTMLElement | undefined;

/** Marks a view's synchronous placement for its following's watch, without renewing permission;
 * see the module doc of `components/focus-place.ts`. */
export function focusForFollowing(
  following: AbortSignal | undefined,
  element: HTMLElement,
  options?: FocusOptions
): void {
  const previousFollowing = focusingFollowing;
  const previousTarget = followingTarget;
  focusingFollowing = following;
  followingTarget = element;
  try {
    element.focus(options);
  } finally {
    focusingFollowing = previousFollowing;
    followingTarget = previousTarget;
  }
}

function isFollowingFocus(following: AbortSignal | undefined, element: Node): boolean {
  return following !== undefined && following === focusingFollowing && element === followingTarget;
}
