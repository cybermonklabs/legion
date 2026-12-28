import { type ReactNode, useState } from "react";

import type { AskUrgency, InboxThreadType } from "../../api/types";
import { PriorityErrorTarget } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { UrgencyBadge } from "../../components/list/urgency";
import { RowKindIcon } from "./RowMarks";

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
