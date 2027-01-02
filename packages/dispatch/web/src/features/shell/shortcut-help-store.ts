import { lateParts } from "../../components/late-parts";
import { importShortcutHelp } from "./shortcut-help-loader";

export const {
  load: loadShortcutHelp,
  reset: resetShortcutHelp,
  useParts: useShortcutHelp,
} = lateParts(() => importShortcutHelp());
