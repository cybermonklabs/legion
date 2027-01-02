import { useMemo, useState, useSyncExternalStore } from "react";

import { waitWords } from "./run-states";

class WaitDeadline {
  #reached: string | undefined;

  waiting(until: string | undefined): boolean {
    return until !== undefined && until !== this.#reached && Date.now() < Date.parse(until);
  }

  follow(until: string | undefined, passed: () => void): () => void {
    if (until === undefined || until === this.#reached) return () => {};
    const timer = window.setTimeout(() => {
      this.#reached = until;
      passed();
    }, Date.parse(until) - Date.now());
    return () => window.clearTimeout(timer);
  }
}

export function useWaitWords(until: string | undefined): string | undefined {
  const [deadline] = useState(() => new WaitDeadline());
  const { subscribe, waiting } = useMemo(
    () => ({
      subscribe: (passed: () => void) => deadline.follow(until, passed),
      waiting: () => deadline.waiting(until),
    }),
    [deadline, until]
  );
  const waited = useSyncExternalStore(subscribe, waiting, waiting) ? until : undefined;
  return waited === undefined ? undefined : waitWords(waited);
}
