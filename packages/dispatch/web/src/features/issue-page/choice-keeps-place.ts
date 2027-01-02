import { useLayoutEffect, useRef } from "react";

import { abortOnReaderAct } from "../../components/reader-acts";
import { holdWhereItStands } from "../../lib/readers-place";

interface HeldPlace {
  readonly element: HTMLElement;
  readonly hold: AbortController;
  readonly top: number;
}

function probe(...words: unknown[]): void {
  console.log("PROBE-CKP", Math.round(performance.now()), ...words);
}

function holdAt(element: HTMLElement, top: number): HeldPlace {
  const hold = abortOnReaderAct();
  hold.signal.addEventListener("abort", () =>
    probe("abort", element.isConnected, document.activeElement === element, new Error().stack)
  );
  holdWhereItStands(element, hold, {
    stays: () => {
      const stays = element.isConnected && document.activeElement === element;
      probe(
        "stays",
        stays,
        element.getBoundingClientRect().top,
        window.scrollY,
        document.activeElement?.tagName
      );
      return stays;
    },
    top,
  });
  probe("held", top, element.getBoundingClientRect().top, window.scrollY);
  return { element, hold, top };
}

export function useChoiceKeepsPlace(choice: string, drawn: string): void {
  const held = useRef<HeldPlace | undefined>(undefined);
  useLayoutEffect(() => {
    probe("e1", choice, drawn, document.activeElement?.tagName);
    if (choice === drawn) return;
    const element = document.activeElement;
    if (!(element instanceof HTMLElement) || element === document.body) return;
    held.current?.hold.abort();
    held.current = holdAt(element, element.getBoundingClientRect().top);
  }, [choice, drawn]);
  useLayoutEffect(() => {
    const kept = held.current;
    probe(
      "e2",
      choice,
      drawn,
      kept !== undefined,
      kept?.hold.signal.aborted,
      kept?.element.isConnected,
      document.activeElement === kept?.element,
      kept?.element.getBoundingClientRect().top,
      kept?.top
    );
    if (choice !== drawn || kept === undefined || kept.hold.signal.aborted) return;
    kept.hold.abort();
    if (!kept.element.isConnected || document.activeElement !== kept.element) return;
    held.current = holdAt(kept.element, kept.top);
  }, [choice, drawn]);
  useLayoutEffect(() => () => held.current?.hold.abort(), []);
}
