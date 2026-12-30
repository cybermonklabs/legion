import { type PreviewCardProps, usePopupLayer } from "@legion/design/ui";
import { type CSSProperties, type ReactNode, type Ref, useEffect, useState } from "react";
import { createPortal } from "react-dom";

import { card } from "../theme/shell-classes";
import { loadPanelParts, usePanelParts } from "./panel-parts-store";
import { waitingPlace } from "./waiting-place";

export interface PanelCardProps
  extends Required<Pick<PreviewCardProps, "aria-label" | "className" | "layer" | "role">> {
  readonly anchor: { readonly getBoundingClientRect: () => DOMRect };
  readonly children: ReactNode;
  readonly "data-define-popover"?: "";
  readonly "data-palette"?: "page";
  readonly ref: Ref<HTMLDivElement>;
  readonly sideOffset: number;
}

export function PanelCard(props: PanelCardProps): ReactNode {
  const parts = usePanelParts();
  const [OpenedAs] = useState(() => parts?.PreviewCard ?? WaitingCard);
  return <OpenedAs {...props} />;
}

function WaitingCard({
  anchor,
  className,
  layer,
  sideOffset,
  ...props
}: PanelCardProps): ReactNode {
  const { container } = usePopupLayer();
  const parent = container != null && "current" in container ? container.current : container;
  useEffect(() => {
    loadPanelParts().catch(() => {});
  }, []);
  const at = anchor.getBoundingClientRect();
  const style: CSSProperties & { readonly "--anchor-width": string } = {
    "--anchor-width": `${at.width}px`,
    ...waitingPlace(at, { gap: sideOffset, width: at.width }),
  };
  return createPortal(
    <div
      {...props}
      className={`fixed overflow-y-auto rounded-lg border shadow-lg ${layer} ${card} ${className}`}
      style={style}
    />,
    parent ?? document.body
  );
}
