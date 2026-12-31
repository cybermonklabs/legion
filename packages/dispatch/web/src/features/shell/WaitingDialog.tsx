import { Button, dialogBackdropLook, dialogLook, innermostModal } from "@legion/design/ui";
import { type ReactNode, useEffect, useEffectEvent, useState } from "react";
import { createPortal } from "react-dom";

import { LONE_MODIFIERS } from "../../components/focus-place";
import { loadPanelParts } from "../../components/panel-parts-store";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import type { AppDialogProps } from "./AppDialogBody";
import { appKeymap, takesText } from "./keymap";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";
import { focusPressedControl, type ReturnTarget, useDialog } from "./useDialog";

type FailedDialogProps = Pick<
  AppDialogProps,
  "backdrop" | "label" | "onClose" | "placement" | "width"
>;

const PRESSES: Readonly<Record<string, true>> = { " ": true, Enter: true };

function pressesAgain({ altKey, ctrlKey, key, metaKey, repeat }: KeyboardEvent): boolean {
  return repeat || (PRESSES[key] === true && !altKey && !ctrlKey && !metaKey);
}

export function WaitingDialog({
  onArrive,
  opener,
  tabCameBack,
  ...dialog
}: FailedDialogProps & {
  onArrive: () => void;
  opener: ReturnTarget | null;
  tabCameBack: boolean;
}): ReactNode {
  const { label, onClose } = dialog;
  const [failed, setFailed] = useState(false);
  const [under] = useState(innermostModal);

  const focusOpener = () => {
    if (opener !== null) focusPressedControl(opener, tabCameBack);
  };
  const end = useEffectEvent((loaded: boolean) => {
    if (innermostModal() !== under) {
      onClose();
      return;
    }
    focusOpener();
    if (loaded) onArrive();
    else setFailed(true);
  });
  const moveOn = useEffectEvent((event: Event) => {
    const { target, type } = event;
    if (!(target instanceof Element) || opener?.element.contains(target) === true) return;
    if (type === "focusin" && !takesText(target)) return;
    onClose();
  });
  const press = useEffectEvent((event: KeyboardEvent) => {
    if (innermostModal() !== under) {
      onClose();
      return;
    }
    if (LONE_MODIFIERS[event.key] === true || event.key === "Tab") return;
    if (event.key !== "Escape") {
      if (!pressesAgain(event) && appKeymap.effectOf(event) !== undefined) onClose();
      else if (event.target !== document.body) moveOn(event);
      return;
    }
    if (inputMethodKey(event)) return;
    event.preventDefault();
    event.stopPropagation();
    if (document.activeElement === null || !takesText(document.activeElement)) focusOpener();
    onClose();
  });

  useEffect(() => {
    const wait = new AbortController();
    const listens = { capture: true, signal: wait.signal };
    window.addEventListener("pointerdown", moveOn, listens);
    window.addEventListener("click", moveOn, listens);
    window.addEventListener("focusin", moveOn, listens);
    window.addEventListener("keydown", press, listens);
    const settle = (loaded: boolean) => {
      if (wait.signal.aborted) return;
      wait.abort();
      end(loaded);
    };
    loadPanelParts().then(
      () => settle(true),
      () => settle(false)
    );
    return () => wait.abort();
  }, []);

  return createPortal(
    failed ? (
      <FailedDialog {...dialog} />
    ) : (
      <p className="sr-only" role="status">
        Loading “{label}”…
      </p>
    ),
    document.body
  );
}

function FailedDialog({
  backdrop,
  label,
  onClose,
  placement,
  width,
}: FailedDialogProps): ReactNode {
  const reload = usePersonReload();
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <>
      <div aria-hidden="true" className={dialogBackdropLook(backdrop)} onClick={onClose} />
      {/* biome-ignore lint/plugin: the code of the package's dialog is what could not load */}
      <div
        aria-label={label}
        aria-modal="true"
        className={`${dialogLook(placement, width)} space-y-3`}
        ref={dialog.containerRef}
        role="dialog"
      >
        <h2 className={`text-sm font-semibold wrap-anywhere ${textPrimaryOnSurface}`}>{label}</h2>
        <p className={`text-sm ${textPrimaryOnSurface}`} role="alert">
          Could not load this dialog. Check your connection, then reload the page and try again.
        </p>
        {reload.held ? (
          <p className={`text-sm ${dangerText}`} role="status">
            {UNSAVED_HOLD_WORDS}
          </p>
        ) : null}
        <div className="flex items-center justify-end gap-2">
          <Button onClick={onClose}>Close</Button>
          <Button onClick={reload.press}>Reload to retry</Button>
        </div>
      </div>
    </>
  );
}
