import { useLayoutEffect, useState } from "react";

import { dispatchNow, subscribeDispatchClock } from "../../../api/dispatch-clock";

const MINUTE_MS = 60_000;

export function useDispatchMinute(ticking: boolean): number | undefined {
  const [now, setNow] = useState(dispatchNow);
  useLayoutEffect(() => {
    if (!ticking) return;
    const tick = () => setNow(dispatchNow());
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
