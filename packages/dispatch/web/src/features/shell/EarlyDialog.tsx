import { Button, type DialogWidth, Field, Input } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { TOUCH_QUERY, useCloseOnNavigation, useMediaQuery } from "../../hooks/useDialog";
import { textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { BAR_DIALOG_LOOK, BOX_FIELD, BOX_FRAME, BOX_SIDE, ScopeChip } from "../search/ScopeChip";
import type { BarScopeChip } from "../search/useBarScope";
import { AppDialog, AppDialogActions, AppDialogTitle } from "./AppDialog";
import { loadDialogParts } from "./dialog-parts-store";
import {
  type EarlyWords,
  type EnterKeys,
  PLAIN_ENTER,
  type SayEarly,
  useLeaveCaret,
} from "./early-words";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";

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
  width,
  words,
}: {
  bar?: { readonly scope: BarScopeChip | undefined };
  field: string;
  maxLength?: number;
  name: string;
  onClose: () => void;
  onEnter?: (keys: EnterKeys) => void;
  placeholder?: string;
  say: SayEarly;
  type: "search" | "text";
  width: DialogWidth;
  words: EarlyWords;
}): ReactNode {
  const inputRef = useRef<HTMLInputElement>(null);
  const boxRef = useRef<HTMLTextAreaElement>(null);
  const leaveCaret = useLeaveCaret(words, bar === undefined ? inputRef : boxRef);
  const scopeId = useId();
  useCloseOnNavigation(true, onClose);
  const [failed, setFailed] = useState(false);
  const touch = useMediaQuery(TOUCH_QUERY);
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
    if (!failed) onEnter?.(PLAIN_ENTER);
  };
  const held = words.sendsTo !== undefined;
  const status = failed ? (
    <NotOpened name={name} onClose={onClose} typed={words.text !== ""} />
  ) : (
    <p className={`text-sm ${textMutedOnSurface}`} role="status">
      {held ? "Creates the issue as soon as the form has loaded…" : "Loading…"}
    </p>
  );
  if (bar === undefined) {
    return (
      <AppDialog
        backdrop={50}
        className="space-y-3"
        initialFocusRef={inputRef}
        label={name}
        onClose={onClose}
        placement="top"
        render={<form onSubmit={submit} />}
        width={width}
      >
        <AppDialogTitle>{name}</AppDialogTitle>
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
        {status}
      </AppDialog>
    );
  }
  return (
    <AppDialog
      backdrop={50}
      className={BAR_DIALOG_LOOK}
      initialFocusRef={boxRef}
      label={name}
      onClose={onClose}
      padded={false}
      placement="under-bar"
      render={<form onSubmit={submit} />}
      width={width}
    >
      {failed || !touch ? null : (
        <div
          className={`hidden shrink-0 items-center justify-end border-b px-3 py-2 touch-floor:flex ${borderDefault}`}
        >
          <Button onClick={onClose} variant="secondary-compact">
            Close
          </Button>
        </div>
      )}
      <div className="space-y-3 p-3">
        <div className={BOX_FRAME}>
          {bar.scope === undefined ? null : (
            <div className={`${BOX_SIDE} min-w-0 flex-wrap`} inert>
              <ScopeChip
                chip={bar.scope}
                describes={scopeId}
                onWiden={() => boxRef.current?.focus()}
              />
            </div>
          )}
          {/* biome-ignore lint/plugin/native-control: the first drawing of the bar's box is the textarea that the bar's script draws, so the field stands where that box puts it. */}
          <textarea
            aria-describedby={bar.scope === undefined ? undefined : scopeId}
            aria-disabled={held || undefined}
            aria-label={field}
            className={BOX_FIELD}
            maxLength={maxLength}
            onChange={(event) => say({ entered: false, text: event.target.value })}
            onKeyDown={(event) => {
              if (event.key !== "Enter" || event.shiftKey || event.nativeEvent.isComposing) {
                return;
              }
              event.preventDefault();
              if (!failed) {
                const { altKey, ctrlKey, metaKey, shiftKey } = event;
                onEnter?.({ altKey, ctrlKey, metaKey, shiftKey });
              }
            }}
            placeholder={placeholder}
            readOnly={held}
            ref={leaveCaret}
            rows={1}
            spellCheck={false}
            value={words.text}
          />
        </div>
        {status}
      </div>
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
      <AppDialogActions>
        <Button onClick={onClose}>Close</Button>
        <Button aria-describedby={typed ? lostId : undefined} onClick={reload.press}>
          Reload
        </Button>
      </AppDialogActions>
    </>
  );
}
