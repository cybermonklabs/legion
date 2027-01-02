import { type ReactNode, useEffect, useRef, useState } from "react";

import { EarlyList, type EarlyListProps } from "./EarlyList";
import type { PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelParts } from "./panel-parts-store";
import { WaitingPanel } from "./WaitingPanel";

type Panel =
  | (Omit<PanelPopoverProps, "heldFocus"> & { readonly childrenAtOnce?: false })
  | (EarlyListProps & Pick<PanelPopoverProps, "open"> & { readonly childrenAtOnce: true });

export function PanelPopover(panel: Panel): ReactNode {
  const { childrenAtOnce = false, ...props } = panel;
  const parts = usePanelParts();
  const [waited, setWaited] = useState(false);
  const heldFocus = useRef(false);
  const waits = props.open && (parts === undefined || (waited && childrenAtOnce));
  if (waits !== waited) setWaited(waits);
  useEffect(() => {
    if (!props.open) heldFocus.current = false;
  }, [props.open]);
  if (waits)
    return panel.childrenAtOnce ? (
      <EarlyList {...panel} />
    ) : (
      <WaitingPanel {...props} heldFocus={heldFocus} />
    );
  return parts === undefined ? null : <parts.PanelPopoverBody {...props} heldFocus={heldFocus} />;
}
