import { type ReactNode, useLayoutEffect } from "react";

import { ChordIndicator } from "./ChordIndicator";
import { appKeymap, KeymapPersonContext } from "./keymap";
import { NO_PERSON_KEYS, type PersonKeys } from "./keymap-catalogue";
import { copyFocusedLink } from "./link-copy";
import { useModalKeys } from "./modal-keys";

export function KeymapProvider({
  children,
  login,
  personKeys = NO_PERSON_KEYS,
  update = () => undefined,
}: {
  children: ReactNode;
  login?: string;
  personKeys?: PersonKeys;
  update?: (keys: PersonKeys) => void;
}): ReactNode {
  useModalKeys();
  useLayoutEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (!copyFocusedLink(event)) appKeymap.handleKeyDown(event);
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, []);

  return (
    <KeymapPersonContext value={{ login, personKeys, update }}>
      {children}
      <ChordIndicator />
    </KeymapPersonContext>
  );
}
