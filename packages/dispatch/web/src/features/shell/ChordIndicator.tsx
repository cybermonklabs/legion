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
      // biome-ignore lint/plugin: the indicator keeps its 6 px gap; the scale has no such step
      className={`fixed right-[calc(var(--page-end,0px)_+_1rem)] bottom-[max(var(--foot-floor),calc(var(--foot-layer-inset,0px)_+_1rem))] ${floatLayer("chord", innermostModal())} flex items-center gap-1.5 rounded-full border px-3 py-1.5 text-sm shadow-lg [--foot-floor:8rem] xl:[--foot-floor:4rem] ${card} ${textMutedOnSurface}`}
      data-testid="chord-indicator"
      ref={indicatorRef}
    >
      <kbd className={`rounded px-1.5 py-0.5 font-mono text-xs font-medium ${kbdHint}`}>
        {pending}
      </kbd>
      <span aria-hidden="true">…</span>
      <span className="sr-only">then…</span>
    </output>
  );
}
