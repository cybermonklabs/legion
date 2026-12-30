import { type ReactNode, useLayoutEffect } from "react";

import { ChordIndicator } from "./ChordIndicator";
import { appKeymap } from "./keymap";
import { usePackageDialogKeys } from "./package-dialog-keys";

export function KeymapProvider({ children }: { children: ReactNode }): ReactNode {
  usePackageDialogKeys();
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
