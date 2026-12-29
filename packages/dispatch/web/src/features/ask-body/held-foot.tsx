import { createContext, type ReactNode, useContext, useLayoutEffect, useState } from "react";
import { createPortal } from "react-dom";

export const HeldFootSlot = createContext<HTMLElement | null>(null);

export function usePaneHoldsFoot(): boolean {
  return useContext(HeldFootSlot) !== null;
}

const NO_HOLD = () => () => {};

export const HoldReadersLine = createContext<() => () => void>(NO_HOLD);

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
  const hold = useContext(HoldReadersLine);
  useLayoutEffect(() => hold(), [hold]);
  return (
    <span className={`min-w-0 flex-1 basis-0 truncate text-sm ${className}`} role="status">
      Reply sent
    </span>
  );
}

export function HeldFoot({ children, held }: { children: ReactNode; held: boolean }): ReactNode {
  const slot = useContext(HeldFootSlot);
  if (!held || slot === null) {
    return (
      <div>
        <InHeldFoot value={false}>{children}</InHeldFoot>
      </div>
    );
  }
  const foot = (
    <div
      className="border-page-hair border-t bg-page-pane px-4 py-3 max-md:px-3 [&_textarea]:max-h-[calc(6lh+1rem+2px)] touch-floor:[&_textarea]:max-h-[calc(5lh+1rem+2px)]"
      data-held-foot=""
    >
      <InHeldFoot value={true}>{children}</InHeldFoot>
    </div>
  );
  return createPortal(foot, slot);
}
