import { Button, type DialogWidth, Field, Input } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { useCloseOnNavigation } from "../../hooks/useDialog";
import { textPrimaryOnSurface } from "../../theme/classes";
<<<<<<< HEAD
import { dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { AppDialog, AppDialogActions, AppDialogTitle } from "./AppDialog";
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import {
  backdrop50,
  borderDefault,
  card,
  dangerText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
=======
import {
  backdrop50,
  borderDefault,
  card,
  dangerText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { BOX_FIELD, BOX_FRAME, BOX_SIDE, ScopeChip } from "../search/ScopeChip";
import type { BarScopeChip } from "../search/useBarScope";
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { loadDialogParts } from "./dialog-parts-store";
import { type EarlyWords, type SayEarly, useLeaveCaret } from "./early-words";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";
<<<<<<< HEAD
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { useCloseOnNavigation, useDialog } from "./useDialog";

const DIALOG_FRAME = "top-0 max-h-dvh p-4 xl:max-w-lg";
const BAR_FRAME = "top-12 max-h-[calc(100dvh-3rem)] rounded-b-lg p-3 xl:max-w-2xl";
=======
import { TOUCH_QUERY, useCloseOnNavigation, useDialog, useMediaQuery } from "./useDialog";

const DIALOG_FRAME = "top-0 max-h-dvh space-y-3 p-4 xl:max-w-lg xl:rounded-lg";
const BAR_FRAME = "top-12 max-h-[calc(100dvh-3rem)] rounded-b-lg md:max-w-180 md:rounded-lg";
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)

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
  onEnter?: () => void;
  placeholder?: string;
  say: SayEarly;
  type: "search" | "text";
  width: DialogWidth;
  words: EarlyWords;
<<<<<<< HEAD
} & ({ bar: true; children: ReactNode } | { bar?: undefined; children?: undefined })): ReactNode {
  const fieldRef = useRef<HTMLInputElement>(null);
  const leaveCaret = useLeaveCaret(words, fieldRef);
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
} & ({ bar: true; children: ReactNode } | { bar?: undefined; children?: undefined })): ReactNode {
  const fieldRef = useRef<HTMLInputElement>(null);
  const { containerRef } = useDialog<HTMLFormElement>({
    initialFocusRef: fieldRef,
    onClose,
    open: true,
  });
=======
}): ReactNode {
  const inputRef = useRef<HTMLInputElement>(null);
  const boxRef = useRef<HTMLTextAreaElement>(null);
  const fieldRef = bar === undefined ? inputRef : boxRef;
  const scopeId = useId();
  const { containerRef } = useDialog<HTMLFormElement>({
    initialFocusRef: fieldRef,
    onClose,
    open: true,
  });
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
    if (!failed) onEnter?.();
  };
  const held = words.sendsTo !== undefined;
  const status = failed ? (
    <NotOpened name={name} onClose={onClose} typed={words.text !== ""} />
  ) : (
    <p className={`text-sm ${textMutedOnSurface}`} role="status">
      {held ? "Creates the issue as soon as the form has loaded…" : "Loading…"}
    </p>
  );
  return (
<<<<<<< HEAD
    <AppDialog
      backdrop={50}
      className={`space-y-3 ${bar ? "p-3" : ""}`}
      initialFocusRef={fieldRef}
      label={name}
      onClose={onClose}
      padded={bar !== true}
      placement={bar ? "under-bar" : "top"}
      render={<form onSubmit={submit} />}
      width={width}
    >
      {bar ? null : <AppDialogTitle>{name}</AppDialogTitle>}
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
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
        className={`fixed inset-x-0 z-(--layer-modal) mx-auto space-y-3 overflow-y-auto border shadow-2xl xl:top-20 xl:rounded-lg ${bar ? BAR_FRAME : DIALOG_FRAME} ${card} ${borderDefault}`}
        onSubmit={submit}
        ref={containerRef}
        role="dialog"
      >
        {bar ? null : <h2 className={`text-xl font-semibold ${textPrimaryOnSurface}`}>{name}</h2>}
        {children == null ? null : <div className="invisible -mx-3 -mt-3">{children}</div>}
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
=======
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
        className={`fixed inset-x-0 z-(--layer-modal) mx-auto overflow-y-auto border shadow-2xl xl:top-20 ${bar === undefined ? DIALOG_FRAME : BAR_FRAME} ${card} ${borderDefault}`}
        onSubmit={submit}
        ref={containerRef}
        role="dialog"
      >
        {bar === undefined ? (
          <>
            <h2 className={`text-xl font-semibold ${textPrimaryOnSurface}`}>{name}</h2>
            <Field label={field} labelHidden>
              <Input
                aria-disabled={held || undefined}
                maxLength={maxLength}
                onChange={(event) => say({ entered: false, text: event.target.value })}
                placeholder={placeholder}
                readOnly={held}
                ref={inputRef}
                type={type}
                value={words.text}
              />
            </Field>
            {status}
          </>
        ) : (
          <>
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
                    if (!failed) onEnter?.();
                  }}
                  placeholder={placeholder}
                  readOnly={held}
                  ref={boxRef}
                  rows={1}
                  spellCheck={false}
                  value={words.text}
                />
              </div>
              {status}
            </div>
          </>
        )}
      </form>
    </>
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
