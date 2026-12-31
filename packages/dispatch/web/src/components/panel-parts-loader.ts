import type { Checkbox, Radio, RadioGroup } from "@legion/design/ui";
import type { ComponentType } from "react";

import type { DisplayChoicesProps } from "./DisplayChoices";
import type { PanelPopoverProps } from "./PanelPopoverBody";

export interface PanelParts {
  readonly Checkbox: typeof Checkbox;
  readonly DisplayChoices: ComponentType<DisplayChoicesProps>;
  readonly PanelPopoverBody: ComponentType<PanelPopoverProps>;
  readonly Radio: typeof Radio;
  readonly RadioGroup: typeof RadioGroup;
}

export const importPanelParts = (): Promise<PanelParts> => import("./panel-parts");
