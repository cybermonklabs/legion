import { Button, Field, Input } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  dangerText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { loadDialogParts } from "./dialog-parts-store";
import { type EarlyWords, type SayEarly, useLeaveCaret } from "./early-words";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";
import { useCloseOnNavigation, useDialog } from "./useDialog";

const DIALOG_FRAME = "top-0 max-h-dvh p-4 xl:max-w-lg";
const BAR_FRAME = "top-12 max-h-[calc(100dvh-3rem)] rounded-b-lg p-3 xl:max-w-2xl";

export function EarlyDialog({
  bar,
  field,
  maxLength,
  name,
  onClose,
  onEnter,
  placeholder,
  say,
  type,
  words,
}: {
  bar?: "issue" | "plain" | "project";
  field: string;
  maxLength?: number;
  name: string;
  onClose: () => void;
  onEnter?: () => void;
  placeholder?: string;
  say: SayEarly;
  type: "search" | "text";
  words: EarlyWords;
}): ReactNode {
  const fieldRef = useRef<HTMLInputElement>(null);
  const { containerRef } = useDialog<HTMLFormElement>({
    initialFocusRef: fieldRef,
    onClose,
    open: true,
  });
  useCloseOnNavigation(true, onClose);
  useLeaveCaret(words, fieldRef);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let waiting = true;
    loadDialogParts().catch(() => {
      if (!waiting) return;
      setFailed(true);
      say({ entered: false, sendsTo: undefined });
    });
    return () => {
      waiting = false;
    };
  }, [say]);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!failed) onEnter?.();
  };
  const held = words.sendsTo !== undefined;
  return (
    <>
      <div
        aria-hidden="true"
        className={`fixed inset-0 z-(--layer-modal) ${backdrop50}`}
        onClick={onClose}
      />
      {/* biome-ignore lint/plugin: the package's dialog is not in the first script, and this frame stands until the script that draws the dialog has come */}
      <form
        aria-label={name}
        aria-modal="true"
        className={`fixed inset-x-0 z-(--layer-modal) mx-auto space-y-3 overflow-y-auto border shadow-2xl xl:top-20 xl:rounded-lg ${bar === undefined ? DIALOG_FRAME : BAR_FRAME} ${card} ${borderDefault}`}
        onSubmit={submit}
        ref={containerRef}
        role="dialog"
      >
        {bar === undefined ? (
          <h2 className={`text-xl font-semibold ${textPrimaryOnSurface}`}>{name}</h2>
        ) : null}
        {bar === "issue" || bar === "project" ? (
          <div
            aria-hidden="true"
            className={`-mx-3 -mt-3 border-b px-3 py-2 ${bar === "issue" ? "text-sm" : "text-xs"} ${borderDefault}`}
          >
            &nbsp;
          </div>
        ) : null}
        <Field label={field} labelHidden>
          <Input
            aria-disabled={held || undefined}
            maxLength={maxLength}
            onChange={(event) => say({ entered: false, text: event.target.value })}
            placeholder={placeholder}
            readOnly={held}
            ref={fieldRef}
            type={type}
            value={words.text}
          />
        </Field>
        {failed ? (
          <NotOpened name={name} onClose={onClose} typed={words.text !== ""} />
        ) : (
          <p className={`text-sm ${textMutedOnSurface}`} role="status">
            {held ? "Creates the issue as soon as the form has loaded…" : "Loading…"}
          </p>
        )}
      </form>
    </>
  );
}

function NotOpened({
  name,
  onClose,
  typed,
}: {
  name: string;
  onClose: () => void;
  typed: boolean;
}): ReactNode {
  const reload = usePersonReload();
  const lostId = useId();
  return (
    <>
      <p className={`text-sm ${textPrimaryOnSurface}`} role="alert">
        Could not open {name}.
      </p>
      {typed ? (
        <p className={`text-sm ${textMutedOnSurface}`} id={lostId}>
          Reload loses what you typed here.
        </p>
      ) : null}
      {reload.held ? (
        <p className={`text-sm ${dangerText}`} role="status">
          {UNSAVED_HOLD_WORDS}
        </p>
      ) : null}
      <div className="flex items-center justify-end gap-2">
        <Button onClick={onClose}>Close</Button>
        <Button aria-describedby={typed ? lostId : undefined} onClick={reload.press}>
          Reload
        </Button>
      </div>
    </>
  );
}
