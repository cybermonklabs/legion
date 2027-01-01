import {
  Icon,
  PaletteScope,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
} from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import { openIssueStatuses, statusLabel, statusText } from "../../features/project/board-model";
import { dsPageGhostTrigger } from "../design-controls";
import { StatusMark } from "./status";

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
  if (open && isClosed) setOpen(false);
  return (
    <PaletteScope name="page">
      <Select
        onOpenChange={setOpen}
        onValueChange={(picked) => {
          if (picked === null || picked === status) return;
          onPick(picked);
        }}
        open={open}
        readOnly={isClosed}
        value={status}
      >
        <SelectTrigger
          aria-disabled={isClosed || undefined}
          aria-label={`${label} ${statusText(status)}`}
          data-acts-at-once=""
          render={
            <button
              className={dsPageGhostTrigger}
              data-list-form="ghost"
              data-list-part="status"
              type="button"
            />
          }
          tabIndex={isClosed ? -1 : undefined}
        >
          <StatusMark status={status} />
          {isClosed ? null : <Icon name="chevron-down" />}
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
