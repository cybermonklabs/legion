import { type ComponentPropsWithRef, cloneElement, type ReactElement } from "react";
import { createPortal } from "react-dom";

import {
  type DialogBackdrop,
  type DialogLook,
  dialogBackdropLook,
  dialogLook,
} from "./dialog-look";
import { ModalPortal, PANEL_MARKER } from "./layers";
import { useModalElement } from "./modals";
import { usePaletteMark } from "./PaletteScope";
import { holdPageModal } from "./page-modal";

export type EarlyDialogPopupProps = ComponentPropsWithRef<"div"> &
  DialogLook & {
    backdrop?: DialogBackdrop;
    hidden?: boolean;
    onPressBackdrop: () => void;
    render?: ReactElement<ComponentPropsWithRef<"div">>;
  };

export function EarlyDialogPopup({
  backdrop,
  children,
  className,
  hidden = false,
  onPressBackdrop,
  padded,
  placement,
  ref,
  render = <div />,
  surface,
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
        className: `${dialogLook({ padded, placement, surface, width })} ${className ?? ""}`,
        hidden,
        ref: popupRef,
        role: "dialog",
        tabIndex: -1,
      })}
    </>,
    document.body
  );
}
