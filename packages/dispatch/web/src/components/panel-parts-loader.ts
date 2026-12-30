import type { Checkbox } from "@legion/design/ui";
import type { ComponentType } from "react";

import type { DisplayChoicesProps } from "./DisplayChoices";
import type { PanelPopoverProps } from "./PanelPopoverBody";

export interface PanelParts {
  readonly Checkbox: typeof Checkbox;
  readonly DisplayChoices: ComponentType<DisplayChoicesProps>;
  readonly PanelPopoverBody: ComponentType<PanelPopoverProps>;
}

export const importPanelParts = (): Promise<PanelParts> => import("./panel-parts");
