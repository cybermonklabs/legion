import type { CreateIssueDialog } from "../issue/CreateIssueDialog";
import type { SearchPalette } from "../search/SearchPalette";
import type { ShortcutHelp } from "./ShortcutHelp";

export interface DialogParts {
  readonly CreateIssueDialog: typeof CreateIssueDialog;
  readonly SearchPalette: typeof SearchPalette;
  readonly ShortcutHelp: typeof ShortcutHelp;
}

export const importDialogParts = (): Promise<DialogParts> => import("./dialog-parts");
