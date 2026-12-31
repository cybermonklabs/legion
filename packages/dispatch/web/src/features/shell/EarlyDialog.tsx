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

export function EarlyDialog({
  field,
  maxLength,
  name,
  onClose,
  say,
  submits = false,
  type,
  words,
}: {
  field: string;
  maxLength: number;
  name: string;
  onClose: () => void;
  say: SayEarly;
  submits?: boolean;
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
      say({ submits: false });
    });
    return () => {
      waiting = false;
    };
  }, [say]);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (submits && !failed && words.text.trim() !== "") say({ submits: true });
  };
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
        className={`fixed inset-x-0 top-0 z-(--layer-modal) mx-auto max-h-dvh space-y-3 overflow-y-auto border p-4 shadow-2xl xl:top-20 xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
        onSubmit={submit}
        ref={containerRef}
        role="dialog"
      >
        <h2 className={`text-xl font-semibold ${textPrimaryOnSurface}`}>{name}</h2>
        {failed ? null : (
        <Field label={field} labelHidden>
          <Input
            aria-disabled={words.submits || undefined}
            maxLength={maxLength}
            onChange={(event) => say({ text: event.target.value })}
            readOnly={words.submits}
            ref={fieldRef}
            type={type}
            value={words.text}
          />
        </Field>
        )}
        {failed ? (
          <NotOpened name={name} onClose={onClose} typed={words.text !== ""} />
        ) : (
          <p className={`text-sm ${textMutedOnSurface}`} role="status">
            {words.submits ? "Creates the issue as soon as the form has loaded…" : "Loading…"}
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
  const close = useRef<HTMLButtonElement>(null);
  useEffect(() => close.current?.focus(), []);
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
        <Button onClick={onClose} ref={close}>
          Close
        </Button>
        <Button aria-describedby={typed ? lostId : undefined} onClick={reload.press}>
          Reload
        </Button>
      </div>
    </>
  );
}
