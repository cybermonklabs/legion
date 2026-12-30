import { Button, Field, Input, Popover, PopoverPopup } from "@legion/design/ui";
import { type ComponentProps, type ReactNode, useRef, useState } from "react";

import { timeTitle } from "../../components/list/age";
import { type DateMention, dateMention } from "./date-mention";
import { instantOf } from "./time-link";

export interface OpenDateMention {
  readonly anchor: ComponentProps<typeof PopoverPopup>["anchor"];
  readonly focus: HTMLElement | null;
  readonly keepFocus?: boolean;
  readonly restoreFocus?: () => void;
  readonly popupRef?: ComponentProps<typeof PopoverPopup>["ref"];
  readonly onDismiss?: (event: Event | undefined) => void;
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
      : dateMention(day, time, saved);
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
        if (open) return;
        const restore = detail.reason === "escape-key";
        close(restore);
        if (!restore) request.onDismiss?.(detail.event);
      }}
    >
      <PopoverPopup
        align="start"
        anchor={anchor}
        aria-label="Pick a date"
        className="w-64 p-3"
        initialFocus={input}
        keepFocus={request.keepFocus ?? false}
        ref={request.popupRef}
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
          <Field label="Date">
            <Input
              onChange={(event) => {
                setDay(event.target.value);
                setError(undefined);
              }}
              ref={input}
              required
              type="date"
              value={day}
            />
          </Field>
          <Field label="Time">
            <Input
              onChange={(event) => {
                setTime(event.target.value);
                setError(undefined);
              }}
              type="time"
              value={time}
            />
          </Field>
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
