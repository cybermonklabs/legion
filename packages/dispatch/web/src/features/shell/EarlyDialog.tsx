import { Field, Input } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useEffect, useRef, useState } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { backdrop50, borderDefault, card, textMutedOnSurface } from "../../theme/shell-classes";
import { loadDialogParts } from "./dialog-parts-store";
import { type EarlyWords, type SayEarly, useLeaveCaret } from "./early-words";
import { NotOpened } from "./NotOpened";
import { useCloseOnNavigation, useDialog } from "./useDialog";

export function EarlyDialog({
  field,
  maxLength,
  name,
  onClose,
  say,
  sendsTo,
  type,
  words,
}: {
  field: string;
  maxLength: number;
  name: string;
  onClose: () => void;
  say: SayEarly;
  sendsTo?: string | undefined;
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
      say({ sendsTo: undefined });
    });
    return () => {
      waiting = false;
    };
  }, [say]);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!failed && words.text.trim() !== "") say({ sendsTo });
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
        className={`fixed inset-x-0 top-0 z-(--layer-modal) mx-auto max-h-dvh space-y-3 overflow-y-auto border p-4 shadow-2xl xl:top-20 xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
        onSubmit={submit}
        ref={containerRef}
        role="dialog"
      >
        <h2 className={`text-xl font-semibold ${textPrimaryOnSurface}`}>{name}</h2>
        <Field label={field} labelHidden>
          <Input
            aria-disabled={held || undefined}
            maxLength={maxLength}
            onChange={(event) => say({ text: event.target.value })}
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
