import { createContext, type ReactNode, useContext, useMemo, useState } from "react";
import { createPortal } from "react-dom";

import { useFootInset } from "../../hooks/useFootInset";

export const HeldFootSlot = createContext<HTMLElement | null>(null);

export function usePaneHoldsFoot(): boolean {
  return useContext(HeldFootSlot) !== null;
}

const InHeldFoot = createContext(false);

export function useInHeldFoot(): boolean {
  return useContext(InHeldFoot);
}

export function useReplySent(text: string, landedAt: number, held: boolean): boolean {
  const [state, setState] = useState({ at: landedAt, sent: false });
  let next = state;
  if (landedAt !== state.at) next = { at: landedAt, sent: landedAt > 0 };
  if (next.sent && text !== "") next = { ...next, sent: false };
  if (next !== state) setState(next);
  return held && next.sent;
}

export function ReplySent({ className }: { className: string }): ReactNode {
  return (
    <span className={`min-w-0 flex-1 basis-0 truncate text-sm ${className}`} role="status">
      Reply sent
    </span>
  );
}

export function HeldFoot({ children, held }: { children: ReactNode; held: boolean }): ReactNode {
  const slot = useContext(HeldFootSlot);
  const holds = held && slot !== null;
  // The held foot stands at the pane's bottom, so it is a page foot: the floats at the screen's
  // foot (Pending changes, the update banner, the chord hint) stand above it, never over its box
  // and buttons. A new slot draws a new foot, so the ref follows the element.
  const [foot, setFoot] = useState<HTMLDivElement | null>(null);
  const footRef = useMemo(() => ({ current: foot }), [foot]);
  useFootInset(footRef, holds, "page");
  if (!holds) {
    return (
      <div>
        <InHeldFoot value={false}>{children}</InHeldFoot>
      </div>
    );
  }
  const footBox = (
    <div
      className="border-page-hair border-t bg-page-pane px-4 py-3 max-md:px-3 [&_textarea]:max-h-[calc(6lh+1rem+2px)] touch-floor:[&_textarea]:max-h-[calc(5lh+1rem+2px)]"
      data-held-foot=""
      ref={setFoot}
    >
      <InHeldFoot value={true}>{children}</InHeldFoot>
    </div>
  );
  return createPortal(footBox, slot);
}
