import type { ListboxSearchProps } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import type { PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelParts } from "./panel-parts-store";
import { WaitingPanel } from "./WaitingPanel";

export function PanelPopover({
  childrenAtOnce = false,
  search,
  ...props
}: PanelPopoverProps & {
  readonly childrenAtOnce?: boolean;
  readonly search?: ListboxSearchProps;
}): ReactNode {
  const parts = usePanelParts();
  const [composing, setComposing] = useState(false);
  const [pressedOutside, setPressedOutside] = useState(false);
  if (parts !== undefined && !composing && !pressedOutside)
    return <parts.PanelPopoverBody {...props} />;
  if (!props.open) return null;
  return (
    <WaitingPanel
      {...props}
      childrenAtOnce={childrenAtOnce}
      onComposing={setComposing}
      onPressOutside={setPressedOutside}
      search={search}
    />
  );
}
