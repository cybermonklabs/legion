import { useEffect, useState } from "react";

const SETTLE_HOLD_MS = 450;

export interface DraftReveal {
  readonly markdown: string | undefined;
  readonly revealing: boolean;
}

export function useDraftReveal(
  frame: string | undefined,
  settled: string | undefined,
  holds = true
): DraftReveal {
  const [shown, setShown] = useState<string | undefined>(undefined);
  const target = holds ? (frame ?? (shown === undefined ? undefined : settled)) : frame;
  const done = frame === undefined && shown !== undefined && shown === target;
  useEffect(() => {
    setShown(target);
  }, [target]);
  useEffect(() => {
    if (!done) return undefined;
    const release = window.setTimeout(() => setShown(undefined), SETTLE_HOLD_MS);
    return () => window.clearTimeout(release);
  }, [done]);
  const markdown = holds ? (frame ?? shown) : frame;
  return {
    markdown,
    revealing: markdown !== undefined && target !== undefined && !done,
  };
}
