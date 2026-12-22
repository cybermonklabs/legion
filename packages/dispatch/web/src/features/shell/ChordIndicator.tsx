import { type ReactNode, useRef } from "react";

import { useFloatEdges } from "../../hooks/useColumnEdges";
import { useFootInset } from "../../hooks/useFootInset";
import { card, kbdHint, textMutedOnSurface } from "../../theme/shell-classes";
import { usePendingChord } from "./keymap";

/** Shows a half-typed chord (`g …`) so the pending key is visible until it completes or times out.
 *  It is the float of the foot's chord layer (`hooks/useFootInset.ts` lists the foot's layers and
 *  the elements in each): it stands 1rem above the top layer's property, which the hook chooses so
 *  the indicator lies over no foot element, `Jump to latest` among them, and stays on the screen,
 *  and never lower than its floor (`--foot-floor`, which its classes set per breakpoint). It keeps
 *  1rem from the right edge of the page's region (`--page-end`, `hooks/useColumnEdges.ts`), as the
 *  status corner does: the window's edge where nothing stands beside the page, and beside the
 *  margin, its collapsed rail or Details rather than over them. */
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
      className={`fixed right-[calc(var(--page-end,0px)_+_1rem)] bottom-[max(var(--foot-floor),calc(var(--foot-layer-inset,0px)_+_1rem))] z-40 flex items-center gap-1.5 rounded-full border px-3 py-1.5 text-sm shadow-lg [--foot-floor:8rem] xl:[--foot-floor:4rem] ${card} ${textMutedOnSurface}`}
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
