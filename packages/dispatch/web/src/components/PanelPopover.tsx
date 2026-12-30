import { type ReactNode, useEffect, useRef, useState } from "react";

import type { PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelParts } from "./panel-parts-store";
import { WaitingList } from "./WaitingList";
import { WaitingPanel } from "./WaitingPanel";

export function PanelPopover({
  childrenAtOnce = false,
  ...props
}: Omit<PanelPopoverProps, "heldFocus"> & { readonly childrenAtOnce?: boolean }): ReactNode {
  const parts = usePanelParts();
  const [waited, setWaited] = useState(false);
  const heldFocus = useRef(false);
  const waits = props.open && (parts === undefined || (waited && childrenAtOnce));
  if (waits !== waited) setWaited(waits);
  useEffect(() => {
    if (!props.open) heldFocus.current = false;
  }, [props.open]);
  if (waits)
    return childrenAtOnce ? (
      <WaitingList {...props} />
    ) : (
      <WaitingPanel {...props} heldFocus={heldFocus} />
    );
  return parts === undefined ? null : <parts.PanelPopoverBody {...props} heldFocus={heldFocus} />;
}
