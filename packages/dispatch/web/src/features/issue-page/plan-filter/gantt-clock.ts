import { useEffect, useState } from "react";

/** How often the Gantt chart takes now again (dispatch://INFRA-5519 R4). */
export const MINUTE_MS = 60_000;

/**
 * Now, in epoch milliseconds, taken as the caller mounts and again each minute after
 * (dispatch://INFRA-5519 R4): the Plan view hands it to `planChart` as `now`, so the now line,
 * each overrun and each open row's end move with the clock while the page stays open. It reads
 * the clock only on its own timer, so a render for any other reason draws the chart at the same
 * now and moves nothing.
 */
export function useMinute(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), MINUTE_MS);
    return () => window.clearInterval(timer);
  }, []);
  return now;
}
