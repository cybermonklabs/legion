import { useLayoutEffect, useRef } from "react";

import { abortOnReaderAct } from "../../components/reader-acts";
import { holdWhereItStands } from "../../lib/readers-place";

interface HeldPlace {
  readonly element: HTMLElement;
  readonly hold: AbortController;
  readonly top: number;
}

function holdAt(element: HTMLElement, top: number): HeldPlace {
  const hold = abortOnReaderAct();
  holdWhereItStands(element, hold, {
    stays: () => element.isConnected && document.activeElement === element,
    top,
  });
  return { element, hold, top };
}

export function useChoiceKeepsPlace(choice: string, drawn: string): void {
  const held = useRef<HeldPlace | undefined>(undefined);
  useLayoutEffect(() => {
    if (choice === drawn) return;
    const element = document.activeElement;
    if (!(element instanceof HTMLElement) || element === document.body) return;
    held.current?.hold.abort();
    held.current = holdAt(element, element.getBoundingClientRect().top);
  }, [choice, drawn]);
  useLayoutEffect(() => {
    const kept = held.current;
    if (choice !== drawn || kept === undefined || kept.hold.signal.aborted) return;
    kept.hold.abort();
    if (!kept.element.isConnected || document.activeElement !== kept.element) return;
    held.current = holdAt(kept.element, kept.top);
  }, [choice, drawn]);
  useLayoutEffect(() => () => held.current?.hold.abort(), []);
}
