import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";

export function NotOpened({
  name,
  onClose,
  typed,
}: {
  name: string;
  onClose: () => void;
  typed: boolean;
}): ReactNode {
  const reload = usePersonReload();
  const lostId = useId();
  return (
    <>
      <p className={`text-sm wrap-anywhere ${textPrimaryOnSurface}`} role="alert">
        Could not open “{name}”.
      </p>
      {typed ? (
        <p className={`text-sm ${textMutedOnSurface}`} id={lostId}>
          Reload loses what you typed here.
        </p>
      ) : null}
      {reload.held ? (
        <p className={`text-sm ${dangerText}`} role="status">
          {UNSAVED_HOLD_WORDS}
        </p>
      ) : null}
      <div className="flex items-center justify-end gap-2">
        <Button onClick={onClose}>Close</Button>
        <Button aria-describedby={typed ? lostId : undefined} onClick={reload.press}>
          Reload
        </Button>
      </div>
    </>
  );
}
