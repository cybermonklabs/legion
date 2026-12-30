import type { PreviewCardProps } from "@legion/design/ui";
import {
  type CSSProperties,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useState,
} from "react";

import { card } from "../theme/shell-classes";
import { loadPanelParts, usePanelParts } from "./panel-parts-store";
import { WaitingBox } from "./waiting-box";
import { placeWaiting } from "./waiting-place";

export interface PanelCardProps
  extends Required<Pick<PreviewCardProps, "aria-label" | "className" | "layer" | "role">> {
  readonly anchor: { readonly getBoundingClientRect: () => DOMRect };
  readonly children: ReactNode;
  readonly "data-define-popover"?: "";
  readonly ref: RefObject<HTMLDivElement | null>;
  readonly sideOffset: number;
}

export function PanelCard(props: PanelCardProps): ReactNode {
  const parts = usePanelParts();
  const [OpenedAs] = useState(() => parts?.PreviewCard ?? WaitingCard);
  return <OpenedAs {...props} />;
}

function WaitingCard({ anchor, className, ref, sideOffset, ...props }: PanelCardProps): ReactNode {
  useEffect(() => {
    loadPanelParts().catch(() => {});
  }, []);
  const at = anchor.getBoundingClientRect();
  const style: CSSProperties & { readonly "--anchor-width": string } = {
    "--anchor-width": `${at.width}px`,
  };
  useLayoutEffect(() => {
    if (ref.current !== null) placeWaiting(ref.current, at, { gap: sideOffset });
  });
  return (
    <WaitingBox {...props} className={`border ${card} ${className}`} ref={ref} style={style} />
  );
}
