import { useEffect, useState } from "react";

export function useNow(everyMs: number | undefined): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (everyMs === undefined) return;
    setNow(Date.now());
    const clock = window.setInterval(() => setNow(Date.now()), everyMs);
    return () => window.clearInterval(clock);
  }, [everyMs]);
  return now;
}
