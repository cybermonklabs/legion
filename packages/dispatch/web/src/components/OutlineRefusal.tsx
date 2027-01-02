import { Button, PaletteScope } from "@legion/design/ui";
import type { MouseEventHandler, ReactNode } from "react";

import { pageFailedText } from "../theme/classes";
import { heldPress } from "./held-press";

export function OutlineRefusal({
  message,
  onMouseDown,
  onRetry,
  retryLabel = "Retry",
  retrying = false,
}: {
  readonly message: string;
  readonly onMouseDown?: MouseEventHandler<HTMLElement> | undefined;
  readonly onRetry?: (() => void) | undefined;
  readonly retryLabel?: string | undefined;
  readonly retrying?: boolean;
}): ReactNode {
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${pageFailedText}`}
      onMouseDown={onMouseDown}
      role="alert"
    >
      <p className="wrap-anywhere whitespace-pre-line">{message}</p>
      {onRetry === undefined ? null : (
        <PaletteScope name="page">
          <div className="flex items-center any-pointer-coarse:min-h-11">
            <Button onClick={heldPress(retrying, onRetry).onClick} pending={retrying}>
              {retryLabel}
            </Button>
          </div>
        </PaletteScope>
      )}
    </div>
  );
}
