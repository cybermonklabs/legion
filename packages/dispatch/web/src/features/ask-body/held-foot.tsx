import { createContext, type ReactNode, useContext, useMemo, useState } from "react";
import { createPortal } from "react-dom";

import { useFootInset } from "../../hooks/useFootInset";
import { type AgentPart, AgentParts } from "../refs/AgentName";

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

export function ReplySent({
  className,
  unsent,
}: {
  className: string;
  unsent?: readonly AgentPart[];
}): ReactNode {
  return (
    <span
      className={`min-w-0 text-sm ${unsent === undefined ? "flex-1 basis-0 truncate" : "mt-1 block wrap-anywhere"} ${className}`}
      role="status"
    >
      {unsent === undefined ? "Reply sent" : <AgentParts parts={unsent} />}
    </span>
  );
}

export function HeldFoot({ children, held }: { children: ReactNode; held: boolean }): ReactNode {
  const slot = useContext(HeldFootSlot);
  const holds = held && slot !== null;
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
