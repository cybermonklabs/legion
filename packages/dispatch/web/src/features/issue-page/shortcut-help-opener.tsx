import { createContext, useContext } from "react";

export const ShortcutHelpOpener = createContext<(() => void) | undefined>(undefined);

export function useShortcutHelpOpener(): (() => void) | undefined {
  return useContext(ShortcutHelpOpener);
}
