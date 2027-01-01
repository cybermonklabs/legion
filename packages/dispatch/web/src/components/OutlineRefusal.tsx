import type { MouseEvent, ReactNode } from "react";

import { pageComposerControl, pageFailedText } from "../theme/classes";
import { heldPress } from "./held-press";

export function keepFocusOnPress(event: MouseEvent<HTMLElement>): void {
  if (event.target instanceof Node && event.currentTarget.contains(event.target)) {
    event.preventDefault();
  }
}

export function OutlineRefusal({
  message,
  onRetry,
  retryLabel,
  retrying,
}: {
  readonly message: string;
  readonly onRetry?: () => void;
  readonly retryLabel: string;
  readonly retrying: boolean;
}): ReactNode {
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${pageFailedText}`}
      onMouseDown={keepFocusOnPress}
      role="alert"
    >
      <p>{message}</p>
      {onRetry === undefined ? null : (
        <button
          className={`font-medium underline refused:cursor-not-allowed refused:opacity-50 ${pageComposerControl}`}
          {...heldPress(retrying, onRetry)}
          type="button"
        >
          {retryLabel}
        </button>
      )}
    </div>
  );
}
