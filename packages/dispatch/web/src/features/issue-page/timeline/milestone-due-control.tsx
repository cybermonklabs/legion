import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { Field, IconButton, Input, PaletteScope } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { CHART_ROW } from "../plan-filter/gantt-keys";
import { moveToRow } from "../useTreeKeymap";
import { writeMilestoneDue } from "./milestone-due-write";
import { TIMELINE_WORDS } from "./timeline-words";

export function MilestoneDueControl({
  issueKey,
  milestone,
  tabbable,
}: {
  readonly issueKey: string;
  readonly milestone: MilestoneRead;
  readonly tabbable: boolean;
}) {
  const client = useQueryClient();
  const [draft, setDraft] = useState<string | null>(null);
  const dropped = useRef(false);
  const send = (value: string | null) => {
    setDraft(null);
    if (value === milestone.due_date) return;
    writeMilestoneDue(
      client,
      { issueKey, milestoneId: milestone.id, value },
      TIMELINE_WORDS.milestone_due_write(milestone.name, issueKey)
    );
  };
  const commit = () => {
    if (draft !== null) send(draft === "" ? null : draft);
  };
  return (
    <PaletteScope name="page">
      <div
        className="flex items-center gap-2"
        data-plan-control=""
        data-timeline-milestone-due-control=""
      >
        <span aria-hidden="true">{TIMELINE_WORDS.milestone_due_label}</span>
        <Field label={TIMELINE_WORDS.milestone_due_control(milestone.name)} labelHidden>
          <Input
            data-plan-stop=""
            onBlur={() => {
              if (dropped.current) dropped.current = false;
              else commit();
            }}
            onChange={(event) => setDraft(event.target.value)}
            onKeyDown={(event) => {
              if (inputMethodKey(event)) return;
              if (event.key === "Enter") {
                event.preventDefault();
                commit();
              } else if (event.key === "Escape") {
                event.preventDefault();
                setDraft(null);
                const row = event.currentTarget.closest<HTMLElement>(CHART_ROW);
                if (row === null) return;
                dropped.current = true;
                moveToRow(row, { preventScroll: true });
              }
            }}
            tabIndex={tabbable ? 0 : -1}
            type="date"
            value={draft ?? milestone.due_date ?? ""}
          />
        </Field>
        {milestone.due_date === null ? null : (
          <IconButton
            data-plan-stop=""
            icon="close"
            label={TIMELINE_WORDS.milestone_due_clear(milestone.name)}
            onClick={() => send(null)}
            onMouseDown={(event) => event.preventDefault()}
            tabIndex={tabbable ? 0 : -1}
          />
        )}
      </div>
    </PaletteScope>
  );
}
