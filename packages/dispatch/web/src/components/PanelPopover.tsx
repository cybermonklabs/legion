import type { ReactNode } from "react";

import type { PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelParts } from "./panel-parts-store";
import { WaitingPanel } from "./WaitingPanel";

export function PanelPopover(props: PanelPopoverProps): ReactNode {
  const parts = usePanelParts();
  if (parts !== undefined) return <parts.PanelPopoverBody {...props} />;
  if (!props.open) return null;
  const { align, anchorRef, focusOnOpen, label, onOpenChange, returnFocusRef } = props;
  return (
    <WaitingPanel
      align={align}
      anchorRef={anchorRef}
      focusOnOpen={focusOnOpen}
      label={label}
      onOpenChange={onOpenChange}
      returnFocusRef={returnFocusRef}
    />
  );
}
