import type { CreateIssueDialog } from "../issue/CreateIssueDialog";
import type { ShortcutHelp } from "./ShortcutHelp";

export interface DialogParts {
  readonly CreateIssueDialog: typeof CreateIssueDialog;
  readonly ShortcutHelp: typeof ShortcutHelp;
}

export const importDialogParts = (): Promise<DialogParts> => import("./dialog-parts");
