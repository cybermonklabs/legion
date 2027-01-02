import { type ReactNode, useLayoutEffect } from "react";
import { appKeymap, DIALOG_SCOPE, useKeymapScope } from "../hooks/keymap";
import { useInnermostModal } from "../hooks/useInnermostModal";
import { ChordIndicator } from "./ChordIndicator";

export function KeymapProvider({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope(useInnermostModal() === null ? null : DIALOG_SCOPE);
  useLayoutEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => appKeymap.handleKeyDown(event);
    const handleRowChord = (event: KeyboardEvent) => {
      if (
        event.target instanceof HTMLElement &&
        event.target.matches("[data-outline-row-mode], [data-outline-row-mode] a[href]")
      )
        appKeymap.handleKeyDown(event, { rowChord: true });
    };
    window.addEventListener("keydown", handleRowChord, true);
    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleRowChord, true);
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, []);

  return (
    <>
      {children}
      <ChordIndicator />
    </>
  );
}
