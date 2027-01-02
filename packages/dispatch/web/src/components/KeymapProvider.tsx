import { type ReactNode, useLayoutEffect, useMemo } from "react";
import { appKeymap, DIALOG_SCOPE, KeymapPersonContext, useKeymapScope } from "../hooks/keymap";
import { NO_PERSON_KEYS, type PersonKeys } from "../hooks/keymap-catalogue";
import { useInnermostModal } from "../hooks/useInnermostModal";
import { ChordIndicator } from "./ChordIndicator";

const takesNoPress = (): boolean => false;
const keepsNoChange = (): void => undefined;

export function KeymapProvider({
  children,
  login,
  personKeys = NO_PERSON_KEYS,
  takesPress = takesNoPress,
  update = keepsNoChange,
}: {
  children: ReactNode;
  login?: string | undefined;
  personKeys?: PersonKeys | undefined;
  takesPress?: (event: KeyboardEvent) => boolean;
  update?: (keys: PersonKeys) => void;
}): ReactNode {
  useKeymapScope(useInnermostModal() === null ? null : DIALOG_SCOPE);
  const person = useMemo(() => ({ login, personKeys, update }), [login, personKeys, update]);
  useLayoutEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (!takesPress(event)) appKeymap.handleKeyDown(event);
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [takesPress]);

  return (
    <KeymapPersonContext value={person}>
      {children}
      <ChordIndicator />
    </KeymapPersonContext>
  );
}
