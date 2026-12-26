import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import type { PointerEventHandler } from "react";
import { Kbd } from "./Kbd";
import { usePopupLayer } from "./layers";

export interface TooltipPopupProps {
  readonly anchor?: HTMLElement;
  readonly id: string;
  readonly label: string;
  readonly shortcut?: string | undefined;
  readonly onPointerEnter?: PointerEventHandler<HTMLDivElement>;
  readonly onPointerLeave?: PointerEventHandler<HTMLDivElement>;
}

export function TooltipPopup({
  anchor,
  id,
  label,
  shortcut,
  onPointerEnter,
  onPointerLeave,
}: TooltipPopupProps) {
  const placement = usePopupLayer();
  return (
    <BaseTooltip.Portal container={placement.container}>
      <BaseTooltip.Positioner anchor={anchor} className={placement.layer} sideOffset={4}>
        <BaseTooltip.Popup
          className="flex items-center gap-2 rounded-lg border border-border bg-surface px-2 py-1 text-xs text-text"
          id={id}
          onPointerEnter={onPointerEnter}
          onPointerLeave={onPointerLeave}
          role="tooltip"
        >
          {label}
          {shortcut === undefined ? null : <Kbd>{shortcut}</Kbd>}
        </BaseTooltip.Popup>
      </BaseTooltip.Positioner>
    </BaseTooltip.Portal>
  );
}

interface AnchoredTooltipProps extends TooltipPopupProps {
  readonly open: boolean;
  readonly onDismiss: () => void;
}

export function AnchoredTooltip({ open, onDismiss, ...props }: AnchoredTooltipProps) {
  return (
    <BaseTooltip.Root
      onOpenChange={(next) => {
        if (!next) onDismiss();
      }}
      open={open}
    >
      <TooltipPopup {...props} />
    </BaseTooltip.Root>
  );
}
