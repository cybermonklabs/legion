import { type ReactNode, useLayoutEffect, useRef } from "react";
import {
  appKeymap,
  DIALOG_SCOPE,
  type KeymapPerson,
  KeymapPersonContext,
  NO_KEYMAP_PERSON,
  useKeymapScope,
} from "../hooks/keymap";
import { useInnermostModal } from "../hooks/useInnermostModal";
import { ChordIndicator } from "./ChordIndicator";

export function KeymapProvider({
  children,
  first,
  person = NO_KEYMAP_PERSON,
}: {
  children: ReactNode;
  first?: (event: KeyboardEvent) => boolean;
  person?: KeymapPerson;
}): ReactNode {
  useKeymapScope(useInnermostModal() === null ? null : DIALOG_SCOPE);
  const firstRef = useRef(first);
  firstRef.current = first;
  useLayoutEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (firstRef.current?.(event) !== true) appKeymap.handleKeyDown(event);
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, []);
  return (
    <KeymapPersonContext value={person}>
      {children}
      <ChordIndicator />
    </KeymapPersonContext>
  );
}
