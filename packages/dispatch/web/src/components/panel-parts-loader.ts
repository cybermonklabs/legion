import type { PreviewCardProps, Radio, RadioGroup } from "@legion/design/ui";
import type { ComponentType } from "react";

import type { CreateIssueDialog } from "../features/issue/CreateIssueDialog";
import type { ShortcutHelp } from "../features/shell/ShortcutHelp";
import type { DisplayChoicesProps } from "./DisplayChoices";
import type { PanelPopoverProps } from "./PanelPopoverBody";

export interface PanelParts {
  readonly CreateIssueDialog: typeof CreateIssueDialog;
  readonly DisplayChoices: ComponentType<DisplayChoicesProps>;
  readonly PanelPopoverBody: ComponentType<PanelPopoverProps>;
  readonly PreviewCard: ComponentType<PreviewCardProps>;
  readonly Radio: typeof Radio;
  readonly RadioGroup: typeof RadioGroup;
  readonly ShortcutHelp: typeof ShortcutHelp;
}

export const importPanelParts = (): Promise<PanelParts> => import("./panel-parts");
