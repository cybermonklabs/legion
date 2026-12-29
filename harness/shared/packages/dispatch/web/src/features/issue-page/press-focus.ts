import { useEffect, useMemo, useRef } from "react";

const PRESS_ENDS = ["mouseup", "dragend", "pointercancel", "keydown"] as const;

export interface Press {
  readonly pressing: boolean;
  readonly start: () => void;
}

export function trackPress({
  onEnd,
  signal,
  starts = [],
}: {
  readonly onEnd: () => void;
  readonly signal: AbortSignal;
  readonly starts?: readonly "mousedown"[];
}): Press {
  let pressing = false;
  let ending: number | undefined;
  const start = () => {
    window.clearTimeout(ending);
    pressing = true;
  };
  const ended = () => {
    if (!pressing) return;
    window.clearTimeout(ending);
    ending = window.setTimeout(() => {
      pressing = false;
      onEnd();
    }, 0);
  };
  const options = { capture: true, signal };
  for (const type of starts) window.addEventListener(type, start, options);
  for (const type of PRESS_ENDS) window.addEventListener(type, ended, options);
  signal.addEventListener("abort", () => window.clearTimeout(ending), { once: true });
  return {
    get pressing() {
      return pressing;
    },
    start,
  };
}

export interface PressFocus<T> {
  readonly focus: (item: T) => void;
  readonly onMouseDown: () => void;
}

export function usePressFocus<T>(
  take: (item: T) => void,
  holds: (item: T) => boolean
): PressFocus<T> {
  const latest = useRef({ holds, take });
  latest.current = { holds, take };
  const press = useRef<Press | undefined>(undefined);
  const pending = useRef<{ readonly item: T } | undefined>(undefined);
  useEffect(() => {
    const listening = new AbortController();
    press.current = trackPress({
      onEnd: () => {
        const held = pending.current;
        pending.current = undefined;
        if (held !== undefined && latest.current.holds(held.item)) latest.current.take(held.item);
      },
      signal: listening.signal,
    });
    return () => listening.abort();
  }, []);
  return useMemo(
    () => ({
      focus: (item: T) => {
        if (press.current?.pressing === true) pending.current = { item };
        else latest.current.take(item);
      },
      onMouseDown: () => press.current?.start(),
    }),
    []
  );
}
