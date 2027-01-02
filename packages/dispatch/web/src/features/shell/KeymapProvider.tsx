import { type ReactNode, useLayoutEffect, useMemo } from "react";

import { useInnermostModal } from "../../hooks/useInnermostModal";
import { ChordIndicator } from "./ChordIndicator";
import { appKeymap, DIALOG_SCOPE, KeymapPersonContext, useKeymapScope } from "./keymap";
import { NO_PERSON_KEYS, type PersonKeys } from "./keymap-catalogue";
import { copyFocusedLink } from "./link-copy";

const KEEP_KEYS = () => undefined;

export function KeymapProvider({
  children,
  login,
  personKeys = NO_PERSON_KEYS,
  update = KEEP_KEYS,
}: {
  children: ReactNode;
  login?: string;
  personKeys?: PersonKeys;
  update?: (keys: PersonKeys) => void;
}): ReactNode {
  useKeymapScope(useInnermostModal() === null ? null : DIALOG_SCOPE);
  useLayoutEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (!copyFocusedLink(event)) appKeymap.handleKeyDown(event);
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, []);
  const person = useMemo(() => ({ login, personKeys, update }), [login, personKeys, update]);

  return (
    <KeymapPersonContext value={person}>
      {children}
      <ChordIndicator />
    </KeymapPersonContext>
  );
}
