import type { ReactNode } from "react";

import { CONTROL } from "./control-names";
import { PanelTrigger, type PanelTriggerProps } from "./PanelTrigger";

export type ViewPanelProps = Omit<PanelTriggerProps, "control">;

export function ViewPanel(props: ViewPanelProps): ReactNode {
  return <PanelTrigger {...props} control={CONTROL.viewPanel} />;
}
