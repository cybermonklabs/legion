import { type ComponentPropsWithRef, cloneElement, type ReactElement } from "react";
import { createPortal } from "react-dom";

import {
  type DialogBackdrop,
  type DialogPlacement,
  type DialogWidth,
  dialogBackdropLook,
  dialogLook,
} from "./dialog-look";
import { ModalPortal, PANEL_MARKER } from "./layers";
import { useModalElement } from "./modals";
import { holdPageModal } from "./page-modal";

export type EarlyDialogPopupProps = ComponentPropsWithRef<"div"> & {
  backdrop?: DialogBackdrop;
  hidden?: boolean;
  onPressBackdrop: () => void;
  placement?: DialogPlacement;
  render?: ReactElement<ComponentPropsWithRef<"div">>;
  surface?: boolean;
  width?: DialogWidth;
};

export function EarlyDialogPopup({
  backdrop,
  children,
  className,
  hidden = false,
  onPressBackdrop,
  placement,
  ref,
  render = <div />,
  surface,
  width,
  ...props
}: EarlyDialogPopupProps) {
  const popupRef = useModalElement(!hidden, ref, holdPageModal);
  return createPortal(
    <>
      <div
        aria-hidden="true"
        className={dialogBackdropLook(backdrop)}
        hidden={hidden}
        onClick={onPressBackdrop}
        onMouseDown={(event) => event.preventDefault()}
        style={{ WebkitUserSelect: "none", userSelect: "none" }}
      />
      {cloneElement(render, {
        ...props,
        ...PANEL_MARKER,
        ...(hidden ? { "data-closed": "" } : {}),
        "aria-modal": true,
        children: (
          <ModalPortal.Provider value={{ container: undefined }}>{children}</ModalPortal.Provider>
        ),
        className: `${dialogLook(placement, width, surface)} ${className ?? ""}`,
        hidden,
        ref: popupRef,
        role: "dialog",
        tabIndex: -1,
      })}
    </>,
    document.body
  );
}
