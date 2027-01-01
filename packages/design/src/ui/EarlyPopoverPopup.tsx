import type { ComponentPropsWithRef } from "react";
import { createPortal } from "react-dom";

import { usePopupLayer } from "./layers";
import { POPUP_SURFACE } from "./list-row";
import { usePaletteMark } from "./PaletteScope";

export type EarlyPopoverPopupProps = ComponentPropsWithRef<"div"> & {
  readonly layer?: string;
  readonly waits?: boolean;
};

export function EarlyPopoverPopup({
  className,
  layer,
  waits = false,
  ...props
}: EarlyPopoverPopupProps) {
  const own = usePopupLayer();
  const palette = usePaletteMark();
  const { container } = own;
  const parent = container != null && "current" in container ? container.current : container;
  if (waits) return null;
  return createPortal(
    <div
      {...props}
      {...palette}
      className={`fixed max-h-(--available-height) overflow-y-auto ${POPUP_SURFACE} ${layer ?? own.layer} ${className ?? ""}`}
    />,
    parent ?? document.body
  );
}
