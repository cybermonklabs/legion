import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { type FormEvent, type ReactNode, useRef, useState } from "react";

import { primaryButtonDisabled } from "../../theme/classes";
import {
  inputClasses,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ModalForm } from "../shell/ModalForm";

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
  const [name, setName] = useState(initial);
  const trimmed = name.trim();
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const { currentTarget, nativeEvent } = event;
    const submitter = nativeEvent instanceof SubmitEvent ? nativeEvent.submitter : null;
    if (trimmed !== "") onSubmit(trimmed, submitter ?? currentTarget);
  };
  return (
    <ModalForm initialFocusRef={nameRef} onCancel={onCancel} onSubmit={submit} title={title}>
      <label className={`block text-sm font-medium ${textSecondaryOnSurface}`}>
        Name
        <input
          className={`mt-1 block min-h-11 w-full rounded-lg border px-3 py-2 text-sm font-normal outline-none ${inputClasses(true)}`}
          maxLength={ISSUE_TITLE_MAX}
          onChange={(event) => setName(event.target.value)}
          ref={nameRef}
          type="text"
          value={name}
        />
      </label>
      <div className="flex items-center justify-end gap-2">
        <button
          className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
          onClick={onCancel}
          type="button"
        >
          Cancel
        </button>
        <button
          className={`min-h-11 rounded-lg px-3 py-2 text-sm font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
          disabled={trimmed === ""}
          type="submit"
        >
          {submitLabel}
        </button>
      </div>
    </ModalForm>
  );
}
