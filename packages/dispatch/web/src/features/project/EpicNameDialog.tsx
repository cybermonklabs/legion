import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { Button, Dialog, DialogPopup, DialogTitle, FieldControl } from "@legion/design";
import { primaryButtonDisabled, textPrimaryOnSurface } from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  inputClasses,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";

/**
 * Naming an epic, in the page: the same small modal create-issue uses, so naming and renaming
 * an epic trap focus, close on Escape and return focus to the row the reader came from. A
 * browser may suppress `window.prompt` outright, and the prompt took the page with it.
 */
export function EpicNameDialog({
  title,
  initial = "",
  submitLabel,
  onCancel,
  onSubmit,
}: {
  /** The dialog's own heading and accessible name. */
  title: string;
  initial?: string;
  submitLabel: string;
  onCancel: () => void;
  /** Runs on the reader's submit with the name they gave and the control that submitted it: the
   *  form's submit button, which a click presses and through which the browser submits Enter in
   *  the field, else the form itself. A caller can arm a hand-off with it before the action runs
   *  (`IssuesTable`). */
  onSubmit: (name: string, control: HTMLElement) => void;
}): ReactNode {
  const nameRef = useRef<HTMLInputElement>(null);
  const nameId = useId();
  const [name, setName] = useState(initial);
  const trimmed = name.trim();
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const { currentTarget, nativeEvent } = event;
    const submitter = nativeEvent instanceof SubmitEvent ? nativeEvent.submitter : null;
    if (trimmed !== "") onSubmit(trimmed, submitter ?? currentTarget);
  };
  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (!next) onCancel();
      }}
    >
      <DialogPopup
        aria-label={title}
        className={`max-h-dvh w-full max-w-lg overflow-y-auto ${card} ${borderDefault}`}
        initialFocus={nameRef}
        render={<form onSubmit={submit} />}
      >
        <DialogTitle className={textPrimaryOnSurface}>{title}</DialogTitle>
        <label
          className={`block type-body font-medium ${textSecondaryOnSurface}`}
          htmlFor={nameId}
        >
          Name
          <FieldControl
            className={`mt-1 block min-h-11 w-full rounded-control border px-3 py-2 type-body font-normal outline-none ${inputClasses(true)}`}
            id={nameId}
            maxLength={ISSUE_TITLE_MAX}
            onChange={(event) => setName(event.target.value)}
            ref={nameRef}
            type="text"
            value={name}
          />
        </label>
        <div className="flex items-center justify-end gap-2">
          <Button
            className={`min-h-11 rounded-control border px-3 py-2 type-body font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
            onClick={onCancel}
            variant="secondary"
          >
            Cancel
          </Button>
          <Button
            className={`min-h-11 rounded-control px-3 py-2 type-body font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
            disabled={trimmed === ""}
            type="submit"
            variant="primary"
          >
            {submitLabel}
          </Button>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
