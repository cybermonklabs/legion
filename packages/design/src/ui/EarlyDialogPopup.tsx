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
import { usePaletteMark } from "./PaletteScope";
import { holdPageModal } from "./page-modal";

export type EarlyDialogPopupProps = ComponentPropsWithRef<"div"> & {
  backdrop?: DialogBackdrop;
  flush?: boolean;
  hidden?: boolean;
  onPressBackdrop: () => void;
  placement?: DialogPlacement;
  render?: ReactElement<ComponentPropsWithRef<"div">>;
  width?: DialogWidth;
};

export function EarlyDialogPopup({
  backdrop,
  children,
  className,
  flush,
  hidden = false,
  onPressBackdrop,
  placement,
  ref,
  render = <div />,
  width,
  ...props
}: EarlyDialogPopupProps) {
  const popupRef = useModalElement(!hidden, ref, holdPageModal);
  const palette = usePaletteMark();
  return createPortal(
    <>
      <div
        {...palette}
        aria-hidden="true"
        className={dialogBackdropLook(backdrop)}
        hidden={hidden}
        onClick={onPressBackdrop}
        onMouseDown={(event) => event.preventDefault()}
        style={{ WebkitUserSelect: "none", userSelect: "none" }}
      />
      {cloneElement(render, {
        ...props,
        ...palette,
        ...PANEL_MARKER,
        ...(hidden ? { "data-closed": "" } : {}),
        "aria-modal": true,
        children: (
          <ModalPortal.Provider value={{ container: undefined }}>{children}</ModalPortal.Provider>
        ),
        className: `${dialogLook(placement, width, flush)} ${className ?? ""}`,
        hidden,
        ref: popupRef,
        role: "dialog",
        tabIndex: -1,
      })}
    </>,
    document.body
  );
}
