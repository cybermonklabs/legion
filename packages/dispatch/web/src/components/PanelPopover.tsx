import type { ListboxSearchProps } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import type { PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelParts } from "./panel-parts-store";
import { WaitingPanel } from "./WaitingPanel";

export function PanelPopover({
  search,
  ...props
}: PanelPopoverProps & { readonly search?: ListboxSearchProps }): ReactNode {
  const parts = usePanelParts();
  const [composing, setComposing] = useState(false);
  if (parts !== undefined && !composing) return <parts.PanelPopoverBody {...props} />;
  if (!props.open) return null;
  return <WaitingPanel {...props} onComposing={setComposing} search={search} />;
}
