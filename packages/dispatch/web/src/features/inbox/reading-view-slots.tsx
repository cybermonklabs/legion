import { createContext, type ReactNode, useContext, useState } from "react";
import { createPortal } from "react-dom";

import type { AskUrgency, InboxThreadType } from "../../api/types";
import { PriorityErrorTarget } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { UrgencyBadge } from "../../components/list/urgency";
import { EnclosingPanel, type HoldPanel } from "../../components/panel-nesting";
import { RowKindIcon } from "./RowMarks";

export interface ReadingViewSlots {
  readonly closeMenu: () => void;
  readonly holdPanels: HoldPanel;
  readonly mark: HTMLElement | null;
  readonly menu: HTMLElement | null;
}

export const ReadingViewSlotsContext = createContext<ReadingViewSlots | null>(null);
export const CardReferenceInHead = createContext<string | undefined>(undefined);

export function StripMark({ children }: { children: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null || slots.mark === null) return null;
  return createPortal(children, slots.mark);
}

export function PaneHead({ children }: { children: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null) {
    return <header className="relative flex flex-wrap items-center gap-x-2 gap-y-1">{children}</header>;
  }
  return slots.menu === null
    ? null
    : createPortal(
        <EnclosingPanel.Provider value={slots.holdPanels}>
          <header className="flex flex-wrap items-center gap-x-3 gap-y-2">{children}</header>
        </EnclosingPanel.Provider>,
        slots.menu
      );
}

export function CardHeading({
  kind,
  owner,
  priority,
  status,
  urgency,
}: {
  kind: InboxThreadType;
  owner: ReactNode;
  priority: ReactNode;
  status: string | undefined;
  urgency?: AskUrgency;
}): ReactNode {
  const [priorityError, setPriorityError] = useState<HTMLDivElement | null>(null);
  return (
    <div className="min-w-0 grow basis-full">
      <div className="flex min-w-0 items-center gap-2">
        <div className="min-w-0 grow">{owner}</div>
        <div className="inline-flex shrink-0 items-center gap-1">
          <PriorityErrorTarget value={priorityError}>{priority}</PriorityErrorTarget>
          <UrgencyBadge urgency={urgency ?? null} />
        </div>
        {status === undefined ? null : <StatusGlyph status={status} />}
        <RowKindIcon inCard type={kind} />
      </div>
      <div className="min-w-0 [overflow-wrap:anywhere]" ref={setPriorityError} />
    </div>
  );
}
