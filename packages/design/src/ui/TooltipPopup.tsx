import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import type { PointerEventHandler, Ref } from "react";
import { Kbd } from "./Kbd";
import { usePopupLayer } from "./layers";

export interface TooltipPopupProps {
  readonly anchor?: HTMLElement;
  readonly popupRef?: Ref<HTMLDivElement>;
  readonly id: string;
  readonly label: string;
  readonly shortcut?: string | undefined;
  readonly onPointerEnter?: PointerEventHandler<HTMLDivElement>;
  readonly onPointerLeave?: PointerEventHandler<HTMLDivElement>;
}

export function TooltipPopup({
  anchor,
  popupRef,
  id,
  label,
  shortcut,
  onPointerEnter,
  onPointerLeave,
}: TooltipPopupProps) {
  const placement = usePopupLayer();
  // Keep the visual gap inside the hover target when we own the trigger outside Base UI.
  const bridge =
    anchor === undefined
      ? ""
      : "data-[side=bottom]:pt-1 data-[side=left]:pr-1 data-[side=right]:pl-1 data-[side=top]:pb-1";
  return (
    <BaseTooltip.Portal container={placement.container}>
      <BaseTooltip.Positioner
        anchor={anchor}
        className={bridge === "" ? placement.layer : `${placement.layer} ${bridge}`}
        onPointerEnter={onPointerEnter}
        onPointerLeave={onPointerLeave}
        sideOffset={anchor === undefined ? 4 : 0}
      >
        <BaseTooltip.Popup
          className="flex max-w-(--available-width) items-center gap-2 rounded-lg border border-border bg-surface px-2 py-1 text-xs text-text"
          id={id}
          ref={popupRef}
          role="tooltip"
        >
          <span className="min-w-0 wrap-anywhere">{label}</span>
          {shortcut === undefined ? null : <Kbd>{shortcut}</Kbd>}
        </BaseTooltip.Popup>
      </BaseTooltip.Positioner>
    </BaseTooltip.Portal>
  );
}
