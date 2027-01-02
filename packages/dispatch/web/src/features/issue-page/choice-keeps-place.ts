import { useLayoutEffect, useRef } from "react";

import { abortOnReaderAct } from "../../components/reader-acts";
import { holdWhereItStands, moveTheBox, whatScrolls } from "../../lib/readers-place";

interface HeldPlace {
  readonly element: HTMLElement;
  readonly hold: AbortController;
  readonly top: number;
}

export function useChoiceKeepsPlace(choice: string, drawn: string): void {
  const held = useRef<HeldPlace | undefined>(undefined);
  useLayoutEffect(() => {
    if (choice === drawn) return;
    const element = document.activeElement;
    if (!(element instanceof HTMLElement) || element === document.body) return;
    held.current?.hold.abort();
    const hold = abortOnReaderAct();
    const top = element.getBoundingClientRect().top;
    holdWhereItStands(element, hold, {
      stays: () => element.isConnected && document.activeElement === element,
      top,
    });
    held.current = { element, hold, top };
  }, [choice, drawn]);
  useLayoutEffect(() => {
    const kept = held.current;
    if (choice !== drawn || kept === undefined || kept.hold.signal.aborted) return;
    if (!kept.element.isConnected || document.activeElement !== kept.element) return;
    const moved = kept.element.getBoundingClientRect().top - kept.top;
    if (moved !== 0) moveTheBox(whatScrolls(kept.element), moved);
  }, [choice, drawn]);
  useLayoutEffect(() => () => held.current?.hold.abort(), []);
}
