import { useEffect, useState } from "react";

import { waitWords } from "./run-states";

/**
 * What a run, its chip or a short answer that waits on a 429 the model service answered says
 * (`waitWords`), while the reader's clock is before `until`, the moment its wait frame named
 * (`waitUntil`); undefined once that moment has passed, and where there is no `until`. The words
 * go at `until` whether or not a later frame comes, so an agent that stopped during the wait, or a
 * resume that sends nothing before its first model call returns, never leaves the page saying it
 * waits until a time already past, and a wait whose `until` has already passed says nothing. The
 * component re-renders at `until` on one timer, set for the time left and cleared when `until`
 * changes or the component unmounts.
 */
export function useWaitWords(until: string | undefined): string | undefined {
  // The `until` whose moment the timer below reached.
  const [reached, setReached] = useState<string>();
  // `until` while it is still to come: the timer has not reached it, and the reader's clock is
  // before it.
  const waited =
    until !== undefined && until !== reached && Date.now() < Date.parse(until) ? until : undefined;
  useEffect(() => {
    if (waited === undefined) return;
    const timer = window.setTimeout(() => setReached(waited), Date.parse(waited) - Date.now());
    return () => window.clearTimeout(timer);
  }, [waited]);
  return waited === undefined ? undefined : waitWords(waited);
}
