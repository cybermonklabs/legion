import { dialogBackdropLook, dialogLook, innermostModal } from "@legion/design/ui";
import { type ReactNode, useEffect, useEffectEvent, useState } from "react";
import { createPortal } from "react-dom";

import { focusLost } from "../../components/focus-place";
import { loadPanelParts } from "../../components/panel-parts-store";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { textPrimaryOnSurface } from "../../theme/classes";
import type { AppDialogProps } from "./AppDialogBody";
import { DIALOG_SCOPE, MODIFIER_KEYS, takesText, useKeymapScope } from "./keymap";
import { NotOpened } from "./NotOpened";
import { focusReturnTarget, type ReturnTarget, useDialog } from "./useDialog";

export type FailedDialogProps = Pick<
  AppDialogProps,
  "backdrop" | "label" | "onClose" | "placement" | "width"
>;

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
  useKeymapScope(DIALOG_SCOPE);

  const focusOpener = () => {
    if (opener === null) return;
    const { element, readLoss } = opener;
    if (!element.isConnected && !tabCameBack && (!focusLost() || readLoss?.() === true)) return;
    focusReturnTarget(opener);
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
    if (MODIFIER_KEYS[event.key] === true || event.key === "Tab") return;
    if (event.key !== "Escape") {
      if (event.target !== document.body) moveOn(event);
      return;
    }
    if (inputMethodKey(event)) return;
    event.preventDefault();
    event.stopPropagation();
    focusOpener();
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

  if (failed) return createPortal(<FailedDialog {...dialog} />, document.body);
  return createPortal(
    <p className="sr-only" role="status">
      Loading “{label}”…
    </p>,
    under ?? document.body
  );
}

function FailedDialog({
  backdrop,
  label,
  onClose,
  placement,
  width,
}: FailedDialogProps): ReactNode {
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
        <NotOpened name={label} onClose={onClose} typed={false} />
      </div>
    </>
  );
}
