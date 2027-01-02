import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { Field, IconButton, Input, PaletteScope } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { writeMilestoneDue } from "./milestone-due-write";
import { TIMELINE_WORDS } from "./timeline-words";

export function MilestoneDueControl({
  issueKey,
  milestone,
}: {
  readonly issueKey: string;
  readonly milestone: MilestoneRead;
}) {
  const client = useQueryClient();
  const [draft, setDraft] = useState<string | null>(null);
  const send = (value: string | null) => {
    setDraft(null);
    if (value === milestone.due_date) return;
    writeMilestoneDue(client, { issueKey, milestoneId: milestone.id, value }, milestone.name);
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
            onBlur={commit}
            onChange={(event) => setDraft(event.target.value)}
            onKeyDown={(event) => {
              if (inputMethodKey(event)) return;
              if (event.key === "Enter") {
                event.preventDefault();
                commit();
              } else if (event.key === "Escape") {
                setDraft(null);
              }
            }}
            tabIndex={-1}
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
            tabIndex={-1}
          />
        )}
      </div>
    </PaletteScope>
  );
}
