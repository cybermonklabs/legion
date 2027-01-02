import { useLayoutEffect, useState } from "react";

import { dispatchNow, subscribeDispatchClock } from "../../../api/dispatch-clock";

const MINUTE_MS = 60_000;

/** Now on the clock of the server's answers, or on the page's own clock until one has come. */
function readNow(): number {
  return dispatchNow() ?? Date.now();
}

export function useMinute(ticking = true): number {
  const [now, setNow] = useState(readNow);
  useLayoutEffect(() => {
    if (!ticking) return;
    const tick = () => setNow(readNow());
    tick();
    const timer = window.setInterval(tick, MINUTE_MS);
    const stop = subscribeDispatchClock(tick);
    return () => {
      window.clearInterval(timer);
      stop();
    };
  }, [ticking]);
  return now;
}
