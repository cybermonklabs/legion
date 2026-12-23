import { useEffect, useState } from "react";

export function useFrameCoalesced<T>(value: T): T {
  const hasFrames = typeof requestAnimationFrame === "function";
  const [settled, setSettled] = useState(value);
  useEffect(() => {
    if (!hasFrames || Object.is(settled, value)) {
      return;
    }
    const frame = requestAnimationFrame(() => setSettled(value));
    return () => cancelAnimationFrame(frame);
  }, [hasFrames, settled, value]);
  return hasFrames ? settled : value;
}
