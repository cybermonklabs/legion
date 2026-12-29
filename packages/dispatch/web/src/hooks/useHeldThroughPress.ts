import { useEffect, useRef, useState } from "react";

const PRESS_ENDS = ["pointerup", "pointercancel", "contextmenu"] as const;
const LATEST_CLICK_MS = 100;

export function useHeldThroughPress<T>(current: T): {
  readonly drawn: T;
  readonly held: boolean;
  readonly holdThroughPress: () => void;
} {
  const [held, setHeld] = useState<{ readonly drawn: T }>();
  const { drawn } = held ?? { drawn: current };
  const stopFollowing = useRef<(() => void) | undefined>(undefined);
  const holdThroughPress = () => {
    stopFollowing.current?.();
    setHeld({ drawn });
    let release: number | undefined;
    const letGoIn = (ms: number) => {
      window.clearTimeout(release);
      release = window.setTimeout(() => {
        stop();
        setHeld(undefined);
      }, ms);
    };
    const ended = () => letGoIn(LATEST_CLICK_MS);
    const over = () => letGoIn(0);
    const stop = () => {
      window.clearTimeout(release);
      for (const end of PRESS_ENDS) window.removeEventListener(end, ended, true);
      window.removeEventListener("click", over, true);
      window.removeEventListener("blur", over);
      stopFollowing.current = undefined;
    };
    for (const end of PRESS_ENDS) window.addEventListener(end, ended, true);
    window.addEventListener("click", over, true);
    window.addEventListener("blur", over);
    stopFollowing.current = stop;
  };
  useEffect(() => () => stopFollowing.current?.(), []);
  return { drawn, held: held !== undefined, holdThroughPress };
}
