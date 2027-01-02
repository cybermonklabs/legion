import { type ReactNode, useLayoutEffect, useMemo, useRef } from "react";
import { appKeymap, DIALOG_SCOPE, KeymapPersonContext, useKeymapScope } from "../hooks/keymap";
import { NO_PERSON_KEYS, type PersonKeys } from "../hooks/keymap-catalogue";
import { useInnermostModal } from "../hooks/useInnermostModal";
import { ChordIndicator } from "./ChordIndicator";

const KEEP_KEYS = () => undefined;

export function KeymapProvider({
  children,
  first,
  login,
  personKeys = NO_PERSON_KEYS,
  update = KEEP_KEYS,
}: {
  children: ReactNode;
  first?: (event: KeyboardEvent) => boolean;
  login?: string;
  personKeys?: PersonKeys;
  update?: (keys: PersonKeys) => void;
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
  const person = useMemo(() => ({ login, personKeys, update }), [login, personKeys, update]);

  return (
    <KeymapPersonContext value={person}>
      {children}
      <ChordIndicator />
    </KeymapPersonContext>
  );
}
