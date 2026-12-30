import type { ReactNode } from "react";

import { CONTROL } from "./control-names";
import { PanelTrigger, type PanelTriggerFace, type PanelTriggerOptions } from "./PanelTrigger";

export type ViewPanelOptions = Omit<PanelTriggerOptions, "control">;

export type ViewPanelProps = ViewPanelOptions & PanelTriggerFace;

export function ViewPanel(props: ViewPanelProps): ReactNode {
  return <PanelTrigger {...props} control={CONTROL.viewPanel} />;
}
