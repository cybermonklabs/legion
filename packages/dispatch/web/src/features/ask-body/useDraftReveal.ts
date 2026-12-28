import { useEffect, useLayoutEffect, useState } from "react";

const SETTLE_HOLD_MS = 450;

interface HeldDraft {
  readonly run: string;
  readonly text: string;
}

export function useDraftReveal(
  frame: string | undefined,
  settled: string | undefined,
  run: string,
  block?: "hold" | "release" | "stream"
): { readonly markdown: string | undefined; readonly revealing: boolean } {
  const [held, setHeld] = useState<HeldDraft>();
  const previous = held?.run === run ? held : undefined;
  const plain = block === undefined;
  const heldWords = plain ? settled : block === "hold" ? previous?.text : undefined;
  const markdown = block === "release" ? undefined : (frame ?? (previous && heldWords));
  useLayoutEffect(() => {
    if (markdown === undefined || block === "stream") {
      if (held !== undefined) setHeld(undefined);
    } else if (previous?.text !== markdown) {
      setHeld({ run, text: markdown });
    }
  }, [block, held, markdown, previous, run]);
  const settling = plain && frame === undefined && markdown !== undefined;
  useEffect(() => {
    if (!settling || previous === undefined) return undefined;
    const release = window.setTimeout(
      () => setHeld((current) => (current === previous ? undefined : current)),
      SETTLE_HOLD_MS
    );
    return () => window.clearTimeout(release);
  }, [previous, settling]);
  return { markdown, revealing: markdown !== undefined && !settling };
}
