import {
  createContext,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { useFootInset } from "../../hooks/useFootInset";
import { type AgentPart, AgentParts } from "../refs/AgentName";
import { FootReplySent, InHeldFoot, useInHeldFoot } from "../threads/held-foot-context";

export const HeldFootSlot = createContext<HTMLElement | null>(null);

export function usePaneHoldsFoot(): boolean {
  return useContext(HeldFootSlot) !== null;
}

const NoteReplySent = createContext<(sent: boolean) => void>(() => {});

export function useReplySent(text: string, landedAt: number, held: boolean): boolean {
  const note = useContext(NoteReplySent);
  const [state, setState] = useState({ at: landedAt, sent: false });
  let next = state;
  if (landedAt !== state.at) next = { at: landedAt, sent: landedAt > 0 };
  if (next.sent && text !== "") next = { ...next, sent: false };
  if (next !== state) setState(next);
  const sent = held && next.sent;
  useLayoutEffect(() => {
    note(sent);
    return () => note(false);
  }, [note, sent]);
  return sent;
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

export function HeldFoot({
  children,
  held,
  replySent = false,
}: {
  children: ReactNode;
  held: boolean;
  replySent?: boolean;
}): ReactNode {
  const slot = useContext(HeldFootSlot);
  const holds = held && slot !== null;
  const [foot, setFoot] = useState<HTMLDivElement | null>(null);
  const [notedSent, setNotedSent] = useState(false);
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
    <div className="border-page-hair border-t bg-page-pane" data-held-foot="" ref={setFoot}>
      <NoteReplySent value={setNotedSent}>
        <FootReplySent value={replySent || notedSent}>
          <InHeldFoot value={true}>{children}</InHeldFoot>
        </FootReplySent>
      </NoteReplySent>
    </div>
  );
  return createPortal(footBox, slot);
}

/** The foot's reply field. While it is empty and has no focus it is one line with no Send row, so
 *  the foot takes one row; the focus brings its full height and its Send row. An empty field
 *  names no reason for its Send button to wait. */
export function HeldFootBox({ children }: { children: ReactNode }): ReactNode {
  const inFoot = useInHeldFoot();
  if (!inFoot || children === null || children === undefined) return children;
  return (
    <div
      className="px-4 py-3 max-md:px-3 [&_textarea]:max-h-[calc(6lh+1rem+2px)] touch-floor:[&_textarea]:max-h-[calc(5lh+1rem+2px)] [&:has(textarea:placeholder-shown)_[data-held-foot-send-row]>p]:hidden [&:not(:focus-within):has(textarea:placeholder-shown)]:py-2 [&:not(:focus-within):has(textarea:placeholder-shown)_[data-held-foot-send-row]]:hidden [&:not(:focus-within):has(textarea:placeholder-shown)_textarea]:min-h-9"
      data-held-foot-box=""
    >
      {children}
    </div>
  );
}

/** The foot's conversation line and its reply field (`HeldFootBox`) on one row, the field first,
 *  while nobody types in the field and the conversation is shut; one above the other once the
 *  field has the focus or words, or the conversation is open. */
export function HeldFootRow({ children }: { children: ReactNode }): ReactNode {
  return (
    <div
      className="flex flex-col [&:not(:has([data-foot-conversation=open],[data-held-foot-box]:focus-within,textarea:not(:placeholder-shown)))]:flex-row-reverse [&:not(:has([data-foot-conversation=open],[data-held-foot-box]:focus-within,textarea:not(:placeholder-shown)))]:items-center [&>[data-held-foot-box]]:min-w-0 [&>[data-held-foot-box]]:flex-1"
      data-held-foot-row=""
    >
      {children}
    </div>
  );
}
