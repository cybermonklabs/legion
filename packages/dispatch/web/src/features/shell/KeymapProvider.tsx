import { type ReactNode, useLayoutEffect } from "react";

import { useInnermostModal } from "../../hooks/useInnermostModal";
import { ChordIndicator } from "./ChordIndicator";
import { appKeymap, DIALOG_SCOPE, useKeymapScope } from "./keymap";

export function KeymapProvider({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope(useInnermostModal() === null ? null : DIALOG_SCOPE);
  useLayoutEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => appKeymap.handleKeyDown(event);
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, []);

  return (
    <>
      {children}
      <ChordIndicator />
    </>
  );
}
