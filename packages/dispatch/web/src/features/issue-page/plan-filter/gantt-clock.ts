import { useLayoutEffect, useState } from "react";

import { dispatchNow, subscribeDispatchClock } from "../../../api/dispatch-clock";

/** How often the Gantt chart takes now again. */
const MINUTE_MS = 60_000;

/** Now on the clock of the server's answers, or on the page's own clock until one has come. */
function readNow(): number {
  return dispatchNow() ?? Date.now();
}

/**
 * Now, in epoch milliseconds, on the clock of the server's answers (`dispatchNow`), taken as the
 * caller mounts, again each minute after and whenever that clock is set again: the timeline
 * draws its now line, its forecasts and each open run's end at it, so they move while the page
 * stays open. It reads the clock only then, so a render for any other reason draws the chart at
 * the same now. It stops while `ticking` is false: a closed issue's chart stands at its close.
 */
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
