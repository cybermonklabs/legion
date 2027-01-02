import { Button, PaletteScope } from "@legion/design/ui";
import { type MouseEventHandler, type ReactNode, useRef } from "react";

import { ownRead, useReadButton } from "../hooks/read-button";
import { pageFailedText } from "../theme/classes";
import { errorGoes } from "./focus-place";
import { type QueryErrorProps, RETRYING } from "./QueryError";

export function OutlineRefusal({
  message,
  onMouseDown,
  onRetry,
  reads,
  retryLabel = "Retry",
  retrying = false,
}: Pick<QueryErrorProps, "message" | "onRetry" | "reads" | "retrying"> & {
  readonly onMouseDown?: MouseEventHandler<HTMLElement> | undefined;
  readonly retryLabel?: string | undefined;
}): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const withheld = useRef(false);
  withheld.current = onRetry === undefined;
  const retry = useReadButton({
    reads: reads ?? [ownRead(retrying)],
    ref: (control) =>
      control === null || reads === undefined
        ? undefined
        : () => errorGoes(control, withheld.current ? line.current : null),
    start: () => onRetry?.(),
    words: { busy: RETRYING, idle: retryLabel, onlyPressed: reads === undefined },
  });
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${pageFailedText}`}
      onMouseDown={onMouseDown}
      ref={line}
      role="alert"
    >
      <p className="wrap-anywhere whitespace-pre-line">{message}</p>
      {onRetry === undefined ? null : (
        <PaletteScope name="page">
          <div className="flex items-center any-pointer-coarse:min-h-11">
            <Button
              {...retry.props}
              data-acts-at-once={reads === undefined ? "" : undefined}
              pending={retry.out}
            >
              {retry.label}
            </Button>
          </div>
        </PaletteScope>
      )}
    </div>
  );
}
