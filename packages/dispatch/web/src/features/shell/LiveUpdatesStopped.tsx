import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { badgeBlocking, calloutDangerBg, calloutDangerBorder } from "../../theme/shell-classes";
import { UNSAVED_HOLD_WORDS, usePersonReload } from "./save-before-reload";

export function LiveUpdatesStopped(): ReactNode {
  const reload = usePersonReload();
  return (
    <p
      aria-live="polite"
      className={`flex items-center gap-2 rounded-full border px-3 py-1 text-xs font-medium shadow-lg xl:any-pointer-coarse:min-h-11 ${calloutDangerBorder} ${calloutDangerBg} ${badgeBlocking.text}`}
      data-testid="connection-pill"
    >
      {reload.held ? UNSAVED_HOLD_WORDS : "Live updates are not reaching this page"}
      <Button onClick={reload.press}>Reload</Button>
    </p>
  );
}
