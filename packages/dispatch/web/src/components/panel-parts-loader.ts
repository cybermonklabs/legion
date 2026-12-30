import type { ComponentType } from "react";

import type { DisplayChoicesProps } from "./DisplayChoices";
import type { MoreMenuBodyProps, MoreMenuItemProps } from "./MoreMenuBody";
import type { PanelPopoverProps } from "./PanelPopoverBody";
import type { PanelItemProps } from "./PanelTrigger";

export interface PanelParts {
  readonly DisplayChoices: ComponentType<DisplayChoicesProps>;
  readonly MoreMenuBody: ComponentType<MoreMenuBodyProps>;
  readonly MoreMenuItem: ComponentType<MoreMenuItemProps>;
  readonly MorePanelItem: ComponentType<PanelItemProps>;
  readonly PanelPopoverBody: ComponentType<PanelPopoverProps>;
}

export const importPanelParts = (): Promise<PanelParts> => import("./panel-parts");
