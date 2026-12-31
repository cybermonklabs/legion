import { PreviewCard as BasePreviewCard } from "@base-ui/react/preview-card";
import { usePopupLayer } from "./layers";
import { POPUP_SURFACE } from "./list-row";
import { usePaletteMark } from "./PaletteScope";

const COLLISION = { align: "shift", fallbackAxisSide: "none", side: "flip" } as const;

export type PreviewCardProps = Omit<BasePreviewCard.Popup.Props, "className"> &
  Required<Pick<BasePreviewCard.Positioner.Props, "anchor">> &
  Pick<BasePreviewCard.Positioner.Props, "align" | "side" | "sideOffset"> & {
    readonly className?: string;
    readonly layer?: string;
  };

export function PreviewCard({
  align = "start",
  anchor,
  className = "",
  layer,
  side,
  sideOffset = 4,
  ...props
}: PreviewCardProps) {
  const placement = usePopupLayer();
  return (
    <BasePreviewCard.Root open>
      <BasePreviewCard.Portal container={placement.container}>
        <BasePreviewCard.Positioner
          align={align}
          anchor={anchor}
          className={layer ?? placement.layer}
          collisionAvoidance={COLLISION}
          collisionPadding={8}
          side={side}
          sideOffset={sideOffset}
        >
          <BasePreviewCard.Popup
            {...props}
            {...usePaletteMark()}
            className={`${POPUP_SURFACE} max-h-(--available-height) overflow-y-auto ${className}`}
          />
        </BasePreviewCard.Positioner>
      </BasePreviewCard.Portal>
    </BasePreviewCard.Root>
  );
}
