import type {
  Checkbox,
  Dialog,
  DialogPopup,
  PreviewCardProps,
  Radio,
  RadioGroup,
} from "@legion/design/ui";
import type { ComponentType } from "react";

import type { DisplayChoicesProps } from "./DisplayChoices";
import type { FieldMenuProps } from "./FieldMenu";
import type { MoreMenuBodyProps, MoreMenuItemProps } from "./MoreMenuBody";
import type { PanelPopoverProps } from "./PanelPopoverBody";
import type { PanelItemProps } from "./panel-item";
import type { SplitButtonMenuProps } from "./SplitButtonMenu";

export interface PanelParts {
  readonly Checkbox: typeof Checkbox;
  readonly Dialog: typeof Dialog;
  readonly DialogPopup: typeof DialogPopup;
  readonly DisplayChoices: ComponentType<DisplayChoicesProps>;
  readonly FieldMenu: ComponentType<FieldMenuProps>;
  readonly MoreMenuBody: ComponentType<MoreMenuBodyProps>;
  readonly MoreMenuItem: ComponentType<MoreMenuItemProps>;
  readonly MorePanelItem: ComponentType<PanelItemProps>;
  readonly PanelPopoverBody: ComponentType<PanelPopoverProps>;
  readonly PreviewCard: ComponentType<PreviewCardProps>;
  readonly Radio: typeof Radio;
  readonly RadioGroup: typeof RadioGroup;
  readonly SplitButtonMenu: ComponentType<SplitButtonMenuProps>;
}

export const importPanelParts = (): Promise<PanelParts> => import("./panel-parts");
