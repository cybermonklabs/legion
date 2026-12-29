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

/** The part of a framed item that stands under its scroller in the Inbox's pane: the item's
 *  conversation (`conversation`, edge to edge, newest reply last) and under it the box and its
 *  buttons (`children`). Outside the pane, or with `held` false, both stand in place. */
export function HeldFoot({
  children,
  conversation,
  held,
}: {
  children: ReactNode;
  conversation?: ReactNode;
  held: boolean;
}): ReactNode {
  const slot = useContext(HeldFootSlot);
  const holds = held && slot !== null;
  const [foot, setFoot] = useState<HTMLDivElement | null>(null);
  const footRef = useMemo(() => ({ current: foot }), [foot]);
  useFootInset(footRef, holds, "page");
  if (!holds) {
    return (
      <div>
        <InHeldFoot value={false}>
          {conversation}
          {children}
        </InHeldFoot>
      </div>
    );
  }
  const footBox = (
    <div className="border-page-hair border-t bg-page-pane" data-held-foot="" ref={setFoot}>
      <InHeldFoot value={true}>
        {conversation}
        {children === null || children === undefined ? null : (
          <div
            className="px-4 py-3 max-md:px-3 [&_textarea]:max-h-[calc(6lh+1rem+2px)] touch-floor:[&_textarea]:max-h-[calc(5lh+1rem+2px)]"
            data-held-foot-box=""
          >
            {children}
          </div>
        )}
      </InHeldFoot>
    </div>
  );
  return createPortal(footBox, slot);
}
