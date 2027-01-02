import { useCallback, useEffect, useMemo, useRef } from "react";

import { watchFocusLeaving } from "../lib/roving";

export const READER_ACTS = ["keydown", "pointerdown", "wheel", "touchstart"] as const;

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

export function claimUnacted(acted: AbortController): boolean {
  const unacted = !acted.signal.aborted;
  acted.abort();
  return unacted;
}

export interface FocusGrant {
  readonly grant: (destination?: (into: Node) => boolean) => AbortSignal;
  readonly take: () => boolean;
}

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

export function useDelayedFocus(): (
  destination: (into: Node) => boolean,
  following?: AbortSignal
) => AbortController {
  const pending = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => pending.current?.abort(), []);
  return useCallback((destination, following) => {
    pending.current?.abort();
    const source = document.activeElement;
    const landing = abortOnReaderAct();
    pending.current = landing;
    const stop = watchFocusLeaving(
      (into) =>
        into === source || isFollowingFocus(following ?? landing.signal, into) || destination(into),
      () => landing.abort()
    );
    landing.signal.addEventListener("abort", stop, { once: true });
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
let lastFollowed: { readonly following: AbortSignal; readonly element: HTMLElement } | undefined;

export function focusForFollowing(
  following: AbortSignal | undefined,
  element: HTMLElement,
  options?: FocusOptions
): void {
  const previousFollowing = focusingFollowing;
  const previousTarget = followingTarget;
  focusingFollowing = following;
  followingTarget = element;
  lastFollowed = following === undefined ? undefined : { element, following };
  try {
    element.focus(options);
  } finally {
    focusingFollowing = previousFollowing;
    followingTarget = previousTarget;
  }
}

export function focusedByFollowing(
  following: AbortSignal | undefined,
  element: Element | null
): boolean {
  return (
    lastFollowed !== undefined &&
    lastFollowed.following === following &&
    lastFollowed.element === element
  );
}

function isFollowingFocus(following: AbortSignal | undefined, element: Node): boolean {
  return following !== undefined && following === focusingFollowing && element === followingTarget;
}
