import { type ReactNode, useLayoutEffect } from "react";

import { ChordIndicator } from "./ChordIndicator";
import { appKeymap } from "./keymap";

/** Binds the application registry to `window` keydown and renders the chord indicator. The
 *  listener is added in the commit that draws the shell, as each binding registers in it
 *  (`useKeymap`), so a key the reader presses once the shell has painted reaches its binding. */
export function KeymapProvider({ children }: { children: ReactNode }): ReactNode {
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
