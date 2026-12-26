import { useEffect, useState } from "react";

export interface DraftReveal {
  readonly markdown: string | undefined;
  readonly revealing: boolean;
}

export function useDraftReveal(
  frame: string | undefined,
  settled: string | undefined,
  settledDrawn: boolean,
  placeReady: boolean
): DraftReveal {
  const [held, setHeld] = useState<string | undefined>(undefined);
  const holding = frame ?? (held === undefined ? undefined : settled);
  const handed = settledDrawn && placeReady;
  useEffect(() => {
    setHeld(holding);
  }, [holding]);
  useEffect(() => {
    if (frame !== undefined || !handed) return;
    setHeld(undefined);
  }, [frame, handed]);
  const markdown = frame ?? (handed ? undefined : held);
  return {
    markdown,
    revealing: markdown !== undefined,
  };
}
