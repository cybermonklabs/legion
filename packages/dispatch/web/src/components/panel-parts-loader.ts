import type { Radio, RadioGroup } from "@legion/design/ui";
import type { ComponentType } from "react";

import type { AppDialogProps } from "../features/shell/AppDialogBody";
import type { DisplayChoicesProps } from "./DisplayChoices";
import type { PanelPopoverProps } from "./PanelPopoverBody";

export interface PanelParts {
  readonly AppDialogBody: ComponentType<AppDialogProps>;
  readonly DisplayChoices: ComponentType<DisplayChoicesProps>;
  readonly PanelPopoverBody: ComponentType<PanelPopoverProps>;
  readonly Radio: typeof Radio;
  readonly RadioGroup: typeof RadioGroup;
}

export const importPanelParts = (): Promise<PanelParts> => import("./panel-parts");
