import { Button, Popover, PopoverPopup } from "@legion/design/ui";
import { type ComponentProps, type ReactNode, useRef, useState } from "react";

import { timeTitle } from "../../components/list/age";
import { inputClasses } from "../../theme/shell-classes";
import { type DateMention, dateMention } from "./date-mention";
import { instantOf } from "./time-link";

export interface OpenDateMention {
  readonly anchor: ComponentProps<typeof PopoverPopup>["anchor"];
  readonly focus: HTMLElement | null;
  readonly keepFocus?: boolean;
  readonly restoreFocus?: () => void;
  readonly saved?: DateMention;
  readonly onPick: (date: DateMention) => boolean;
}

export function DateMentionPicker({
  request,
  onClose,
}: {
  readonly request: OpenDateMention;
  readonly onClose: () => void;
}): ReactNode {
  const { anchor, focus, saved } = request;
  const input = useRef<HTMLInputElement>(null);
  const [day, setDay] = useState(saved?.day ?? "");
  const [time, setTime] = useState(saved?.time ?? "");
  const [error, setError] = useState<string>();
  const picked =
    saved !== undefined && saved.day === day && saved.time === time
      ? saved
      : dateMention(day, time, saved?.offset);
  const instant = picked === undefined || picked.time === "" ? undefined : instantOf(picked.href);
  const close = (restore: boolean): void => {
    onClose();
    if (!restore) return;
    if (request.restoreFocus !== undefined) request.restoreFocus();
    else if (focus?.isConnected) focus.focus({ preventScroll: true });
  };
  return (
    <Popover
      open
      onOpenChange={(open, detail) => {
        if (!open) close(detail.reason === "escape-key");
      }}
    >
      <PopoverPopup
        align="start"
        anchor={anchor}
        aria-label="Pick a date"
        className="w-64 p-3"
        initialFocus={input}
        keepFocus={request.keepFocus ?? false}
        role="dialog"
        side="bottom"
        staysInWindow
      >
        <form
          className="grid gap-3 text-sm"
          onSubmit={(event) => {
            event.preventDefault();
            event.stopPropagation();
            if (picked === undefined) {
              setError("This time does not occur on the selected date.");
            } else if (request.onPick(picked)) {
              close(true);
            } else {
              setError("The text changed before the date could be inserted.");
            }
          }}
        >
          <label className="grid gap-1">
            Date
            <input
              aria-label="Date"
              className={`w-full rounded-sm border px-2 py-1 ${inputClasses(false)}`}
              onChange={(event) => {
                setDay(event.target.value);
                setError(undefined);
              }}
              ref={input}
              required
              type="date"
              value={day}
            />
          </label>
          <label className="grid gap-1">
            Time
            <input
              aria-label="Time"
              className={`w-full rounded-sm border px-2 py-1 ${inputClasses(false)}`}
              onChange={(event) => {
                setTime(event.target.value);
                setError(undefined);
              }}
              type="time"
              value={time}
            />
          </label>
          {instant === undefined ? null : (
            <output aria-label="Local time">{timeTitle(new Date(instant))}</output>
          )}
          {error === undefined ? null : <p role="alert">{error}</p>}
          <Button type="submit">{saved === undefined ? "Insert date" : "Update date"}</Button>
        </form>
      </PopoverPopup>
    </Popover>
  );
}
