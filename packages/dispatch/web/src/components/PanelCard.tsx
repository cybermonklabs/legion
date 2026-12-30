import { type PreviewCardProps, usePaletteMark, usePopupLayer } from "@legion/design/ui";
import {
  type CSSProperties,
  type ReactNode,
  type Ref,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { card } from "../theme/shell-classes";
import { loadPanelParts, usePanelParts } from "./panel-parts-store";
import { placeWaiting } from "./waiting-place";

export interface PanelCardProps
  extends Required<Pick<PreviewCardProps, "aria-label" | "className" | "layer" | "role">> {
  readonly anchor: { readonly getBoundingClientRect: () => DOMRect };
  readonly children: ReactNode;
  readonly "data-define-popover"?: "";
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
  ref,
  sideOffset,
  ...props
}: PanelCardProps): ReactNode {
  const { container } = usePopupLayer();
  const box = useRef<HTMLDivElement>(null);
  useImperativeHandle(ref, () => box.current as HTMLDivElement);
  const parent = container != null && "current" in container ? container.current : container;
  useEffect(() => {
    loadPanelParts().catch(() => {});
  }, []);
  const at = anchor.getBoundingClientRect();
  const style: CSSProperties & { readonly "--anchor-width": string } = {
    "--anchor-width": `${at.width}px`,
  };
  useLayoutEffect(() => {
    if (box.current !== null) placeWaiting(box.current, at, { gap: sideOffset });
  });
  return createPortal(
    <div
      {...props}
      {...usePaletteMark()}
      className={`fixed max-h-(--available-height) overflow-y-auto rounded-lg border shadow-lg ${layer} ${card} ${className}`}
      ref={box}
      style={style}
    />,
    parent ?? document.body
  );
}
