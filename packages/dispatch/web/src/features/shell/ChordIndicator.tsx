import { innermostModal } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { floatLayer } from "../../components/float-layer";
import { useFloatEdges } from "../../hooks/useColumnEdges";
import { useFootInset } from "../../hooks/useFootInset";
import { card, kbdHint, textMutedOnSurface } from "../../theme/shell-classes";
import { usePendingChord } from "./keymap";

export function ChordIndicator(): ReactNode {
  const pending = usePendingChord();
  const indicatorRef = useRef<HTMLOutputElement>(null);
  useFootInset(indicatorRef, pending !== "", "chord");
  useFloatEdges(indicatorRef, pending !== "");
  if (pending === "") {
    return null;
  }
  return (
    <output
      className={`fixed right-[calc(var(--page-end,0px)_+_1rem)] bottom-[max(var(--foot-floor),calc(var(--foot-layer-inset,0px)_+_1rem))] ${floatLayer("chord", innermostModal())} flex items-center gap-1 rounded-full border px-3 py-1 text-sm shadow-lg [--foot-floor:8rem] xl:[--foot-floor:4rem] ${card} ${textMutedOnSurface}`}
      data-testid="chord-indicator"
      ref={indicatorRef}
    >
      <kbd
        className={`flex min-h-5 min-w-5 items-center justify-center rounded-md px-1 font-mono text-xs font-medium ${kbdHint}`}
      >
        {pending}
      </kbd>
      <span aria-hidden="true">…</span>
      <span className="sr-only">then…</span>
    </output>
  );
}
