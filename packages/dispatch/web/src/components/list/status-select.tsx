import {
  CONTROL_TARGET,
  PaletteScope,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
} from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";

import { HEADER_TOUCH_ROOM } from "../../features/issue/badge-select";
import { openIssueStatuses, statusLabel, statusText } from "../../features/project/board-model";
import { armPickFrom } from "../focus-place";
import { StatusGlyph } from "./status";
import { statusTone } from "./status-glyph";

export const STATUS_TRIGGER_SELECTOR = '[role="combobox"][data-list-part="status"]';

export function StatusSelect({
  isClosed,
  label,
  onPick,
  status,
}: {
  isClosed: boolean;
  label: string;
  onPick: (status: string) => void;
  status: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  if (open && isClosed) setOpen(false);
  return (
    <PaletteScope name="page">
      <Select
        onOpenChange={setOpen}
        onValueChange={(picked) => {
          if (picked === null || picked === status) return;
          if (trigger.current !== null) armPickFrom(trigger.current);
          onPick(picked);
        }}
        open={open}
        readOnly={isClosed}
        value={status}
      >
        <SelectTrigger
          aria-disabled={isClosed || undefined}
          aria-label={label}
          data-acts-at-once=""
          ref={trigger}
          render={
            <button
              className={`${CONTROL_TARGET} ${HEADER_TOUCH_ROOM} inline-flex min-h-6 shrink-0 cursor-pointer items-center gap-1 rounded-full px-2 text-xs font-semibold inset-ring inset-ring-current refused:cursor-not-allowed ${statusTone(status)}`}
              data-list-form="outline"
              data-list-part="status"
              type="button"
            />
          }
          tabIndex={isClosed ? -1 : undefined}
        >
          <StatusGlyph decorative status={status} />
          <span className={isClosed ? "opacity-50" : undefined}>{statusText(status)}</span>
        </SelectTrigger>
        <SelectPopup align="start" aria-label={label}>
          {openIssueStatuses.map((choice) => (
            <SelectItem key={choice} value={choice}>
              {statusLabel(choice)}
            </SelectItem>
          ))}
        </SelectPopup>
      </Select>
    </PaletteScope>
  );
}
