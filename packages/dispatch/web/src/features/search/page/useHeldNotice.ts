import { type DOMAttributes, useEffect, useEffectEvent, useState } from "react";

export type NoticeHold = Pick<
  DOMAttributes<HTMLElement>,
  "onBlur" | "onFocus" | "onMouseEnter" | "onMouseLeave"
>;

export function useHeldNotice(
  shown: boolean,
  ms: number,
  onEnd: () => void,
  restart?: unknown
): NoticeHold {
  const [held, setHeld] = useState(false);
  const end = useEffectEvent(onEnd);
  useEffect(() => {
    void restart;
    if (!shown || held) return;
    const timer = window.setTimeout(() => end(), ms);
    return () => window.clearTimeout(timer);
  }, [held, ms, restart, shown]);
  return {
    onBlur: (event) => {
      if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setHeld(false);
    },
    onFocus: () => setHeld(true),
    onMouseEnter: () => setHeld(true),
    onMouseLeave: () => setHeld(false),
  };
}
