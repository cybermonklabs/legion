import { Button, type DialogWidth, Field, Input } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { AppDialog } from "./AppDialog";
import { loadDialogParts } from "./dialog-parts-store";
import { type EarlyWords, type SayEarly, useLeaveCaret } from "./early-words";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";
import { useCloseOnNavigation } from "./useDialog";

export function EarlyDialog({
  bar,
  children,
  field,
  maxLength,
  name,
  onClose,
  onEnter,
  placeholder,
  say,
  type,
  width,
  words,
}: {
  field: string;
  maxLength?: number;
  name: string;
  onClose: () => void;
  onEnter?: () => void;
  placeholder?: string;
  say: SayEarly;
  type: "search" | "text";
  width: DialogWidth;
  words: EarlyWords;
} & ({ bar: true; children: ReactNode } | { bar?: undefined; children?: undefined })): ReactNode {
  const fieldRef = useRef<HTMLInputElement>(null);
  const leaveCaret = useLeaveCaret(words, fieldRef);
  useCloseOnNavigation(true, onClose);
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
    <AppDialog
      backdrop={50}
      className={`space-y-3 ${bar ? "p-3!" : ""}`}
      initialFocusRef={fieldRef}
      label={name}
      onClose={onClose}
      placement={bar ? "under-bar" : "top"}
      render={<form onSubmit={submit} />}
      width={width}
    >
      {bar ? null : (
        // biome-ignore lint/plugin: the titles of the app's dialogs are 16 px, a step the scale does not have
        <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>{name}</h2>
      )}
      {children == null ? null : <div className="invisible -mx-3 -mt-3">{children}</div>}
      <Field label={field} labelHidden>
        <Input
          aria-disabled={held || undefined}
          maxLength={maxLength}
          onChange={(event) => say({ entered: false, text: event.target.value })}
          placeholder={placeholder}
          readOnly={held}
          ref={leaveCaret}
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
    </AppDialog>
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
