import { useEffect, useState } from "react";

const MINUTE_MS = 60_000;

export function useMinute(ticking: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!ticking) return;
    const timer = window.setInterval(() => setNow(Date.now()), MINUTE_MS);
    return () => window.clearInterval(timer);
  }, [ticking]);
  return now;
}
