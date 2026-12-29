import { useEffect, useState } from "react";

export function useSettled<T>(value: T, delayMs: number): T {
  const [settled, setSettled] = useState(value);
  const atOnce = delayMs === 0;
  if (atOnce && !Object.is(settled, value)) setSettled(value);
  useEffect(() => {
    if (atOnce || Object.is(settled, value)) return;
    const timer = window.setTimeout(() => setSettled(value), delayMs);
    return () => window.clearTimeout(timer);
  }, [atOnce, delayMs, settled, value]);
  return atOnce ? value : settled;
}
