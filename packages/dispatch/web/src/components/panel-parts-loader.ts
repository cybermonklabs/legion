import type { PreviewCardProps } from "@legion/design/ui";
import type { ComponentType } from "react";

import type { DisplayChoicesProps } from "./DisplayChoices";
import type { PanelPopoverProps } from "./PanelPopoverBody";

export interface PanelParts {
  readonly DisplayChoices: ComponentType<DisplayChoicesProps>;
  readonly PanelPopoverBody: ComponentType<PanelPopoverProps>;
  readonly PreviewCard: ComponentType<PreviewCardProps>;
}

export const importPanelParts = (): Promise<PanelParts> => import("./panel-parts");
